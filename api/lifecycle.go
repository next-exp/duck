package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	duck "github.com/jmbenlloch/next_duck/pkg"
	"github.com/jmbenlloch/next_duck/pkg/database"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	"google.golang.org/protobuf/proto"
)

type lifecycleHead struct{ revision, active, latest string }
type runRecord struct {
	Run     *pb.Acquisition
	Workers []workerTarget
}
type workerTarget struct {
	Address, Slot, RestartHost string
	ID                         int
	Released                   bool
}

func timestamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func conflict(msg string) error {
	return connect.NewError(connect.CodeFailedPrecondition, errors.New(msg))
}
func validID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id.String() == s && id != uuid.Nil
}
func readHead(ctx context.Context, tx *sql.Tx, lock bool) (h lifecycleHead, err error) {
	q := "SELECT revision,active_instance,latest_request FROM runControl WHERE id=1"
	if lock {
		q += " FOR UPDATE"
	}
	err = tx.QueryRowContext(ctx, q).Scan(&h.revision, &h.active, &h.latest)
	return
}
func readRun(ctx context.Context, db database.DBTX, id string) (r runRecord, err error) {
	var data []byte
	if err = db.QueryRowContext(ctx, "SELECT record FROM runInstances WHERE instance=?", id).Scan(&data); err != nil {
		return
	}
	err = json.Unmarshal(data, &r)
	return
}
func readOperation(ctx context.Context, db database.DBTX, id string) (*pb.RunOperation, string, error) {
	var data []byte
	var pre string
	if err := db.QueryRowContext(ctx, "SELECT record,precondition_id FROM runOperations WHERE request_id=?", id).Scan(&data, &pre); err != nil {
		return nil, "", err
	}
	op := new(pb.RunOperation)
	err := json.Unmarshal(data, op)
	if err == nil && op.OperationId != "" && op.OperationId != id {
		primary, _, e := readOperation(ctx, db, op.OperationId)
		if e != nil {
			return nil, "", e
		}
		op.Outcome, op.Detail, op.UpdatedAt = primary.Outcome, primary.Detail, primary.UpdatedAt
	}
	return op, pre, err
}
func saveRun(ctx context.Context, tx *sql.Tx, r *runRecord) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE runInstances SET record=? WHERE instance=?", data, r.Run.RunInstanceId)
	return err
}
func updateOutcome(ctx context.Context, tx *sql.Tx, id, outcome, detail string) error {
	op, _, err := readOperation(ctx, tx, id)
	if err != nil {
		return err
	}
	op.Outcome = outcome
	op.Detail = detail
	op.UpdatedAt = timestamp()
	data, err := json.Marshal(op)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE runOperations SET record=? WHERE request_id=?", data, id)
	return err
}

const (
	routingRequest  = "next-daq"
	routingDefaults = "database-defaults"
)

// Resolve defaults only for a new reservation. Retries compare the original
// request with the stored instance and never consult today's decoder defaults.
func freezeTriggerRouting(run *pb.Acquisition, d duck.DecoderConfiguration, routing *pb.TriggerRouting) error {
	if routing == nil {
		routing = d.DefaultTriggerRouting()
		if _, err := duck.CompileTriggerRouting(routing); err != nil {
			return conflict("invalid decoder defaults: " + err.Error())
		}
		run.TriggerRoutingSource = routingDefaults
	} else {
		run.TriggerRoutingSource = routingRequest
	}
	run.TriggerRouting = routing
	return nil
}

func newRunRecord(ctx context.Context, tx *sql.Tx, request string, options *pb.PrepareRequest) (*runRecord, error) {
	c, err := duck.ReadConfigurationFromDB(database.New(tx))
	if err != nil {
		return nil, err
	}
	var start, stop sql.NullTime
	if err = tx.QueryRowContext(ctx, "SELECT start,stop FROM runs WHERE id=? FOR UPDATE", c.RunNumber).Scan(&start, &stop); err != nil {
		return nil, err
	}
	if start.Valid || stop.Valid {
		return nil, conflict("latest numeric run is not an unused allocation")
	}
	r, err := describeRun(c, request)
	if err != nil {
		return nil, err
	}
	if err = freezeTriggerRouting(r.Run, c.Decoder, options.TriggerRouting); err != nil {
		return nil, err
	}
	// Standalone runs can write unsuppressed SiPM events without a layout.
	// Only the decoder can tell from the event header if one is needed.
	if options.SipmReadout != nil {
		r.Run.SipmReadout = options.SipmReadout
		r.Run.SipmReadoutSource = routingRequest
	}
	if len(options.TriggerLinks) > 0 {
		r.Run.TriggerLinksSource = routingRequest
		for _, link := range options.TriggerLinks {
			r.Run.TriggerLinks = append(r.Run.TriggerLinks, proto.CloneOf(link))
		}
	} else {
		r.Run.TriggerLinksSource = "decoder-defaults"
	}
	if err = checkAvailableWorkers(ctx, r); err != nil {
		return nil, err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO runInstances(instance,run_number,record) VALUES(?,?,?)", r.Run.RunInstanceId, c.RunNumber, data)
	return r, err
}
func describeRun(c duck.Configuration, request string) (*runRecord, error) {
	now := timestamp()
	r := &runRecord{Run: &pb.Acquisition{RunInstanceId: uuid.NewString(), RunNumber: int32(c.RunNumber), Phase: "preparing", ConfigurationRevision: duck.ConfigurationRevision(c), CreatedAt: now, UpdatedAt: now, OperationId: request}}
	r.stage("", "preparing", "")
	add := func(id int, role, name, host, ip string, port int, req []string) {
		address := "http://" + net.JoinHostPort(ip, strconv.Itoa(port))
		r.Workers = append(r.Workers, workerTarget{Address: address, ID: id, RestartHost: host})
		r.Run.Services = append(r.Run.Services, &pb.ServiceObservation{Name: name, Role: role, State: "pending", Requirements: req, ServiceId: int32(id), Endpoint: address})
	}
	gdcs := duck.EnabledGDCs(c.GDCs)
	ldcs := duck.EnabledLDCs(c.LDCs)
	if len(gdcs) == 0 || len(ldcs) == 0 {
		return nil, conflict("at least one enabled GDC and LDC are required")
	}
	for _, g := range gdcs {
		req := []string{duck.GDCListener}
		if g.WriteOutput {
			req = append(req, duck.GDCBinaryWriter)
		} else {
			req = append(req, "binary output disabled")
		}
		if g.Decode {
			req = append(req, duck.GDCDecoder)
			if c.Duck.DecoderWorkers < 1 {
				return nil, conflict("decoder requires at least one worker")
			}
		}
		if g.Decode && c.Decoder.WriteData {
			req = append(req, duck.GDCDecodedWriters)
		} else {
			req = append(req, "decoded output disabled")
		}
		add(g.ID, "gdc", g.Name, g.Host, g.IP, g.GRPCPort, req)
	}
	for _, l := range ldcs {
		req := []string{duck.LDCConnections}
		for _, eq := range l.Equipments {
			if eq.Enabled {
				req = append(req, duck.EquipmentSocket(eq.ID))
			}
		}
		add(l.ID, "ldc", l.Name, l.Host, l.IP, l.GRPCPort, req)
	}
	return r, nil
}
func (s *DuckAPIServer) reserve(ctx context.Context, action, id, pre string, options *pb.PrepareRequest) (*pb.RunOperation, error) {
	if !validID(id) || !validID(pre) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request and precondition require canonical UUIDs"))
	}
	tx, err := s.historyDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	h, err := readHead(ctx, tx, true)
	if err != nil {
		return nil, err
	}
	old, prior, lookupErr := readOperation(ctx, tx, id)
	if lookupErr == nil {
		if prior != pre || old.Action != action {
			return nil, conflict("request ID already used with different inputs")
		}
		if action == "prepare" {
			original, err := readRun(ctx, tx, old.RunInstanceId)
			if err != nil {
				return nil, err
			}
			// Older records without routing could only have been prepared via defaults.
			var explicit *pb.TriggerRouting
			if original.Run.GetTriggerRoutingSource() == routingRequest {
				explicit = original.Run.TriggerRouting
			}
			if !proto.Equal(explicit, options.TriggerRouting) {
				return nil, conflict("request ID already used with different trigger routing")
			}
			if !duck.EqualTriggerLinks(original.Run.GetTriggerLinks(), options.TriggerLinks) {
				return nil, conflict("request ID already used with different trigger links")
			}
			var readout *pb.SipmReadout
			if original.Run.GetSipmReadoutSource() == routingRequest {
				readout = original.Run.SipmReadout
			}
			if !proto.Equal(readout, options.SipmReadout) {
				return nil, conflict("request ID already used with different SiPM readout")
			}
		}
		if action == "claim" {
			if h.active != old.RunInstanceId || h.latest != id {
				return nil, conflict("acquisition handoff is no longer current")
			}
			r, e := readRun(ctx, tx, h.active)
			if e != nil {
				return nil, e
			}
			if !r.stillInPhase(ctx, "acquiring") {
				return nil, conflict("original acquisition is no longer ready for handoff")
			}
		}
		return old, nil
	}
	if !errors.Is(lookupErr, sql.ErrNoRows) {
		return nil, lookupErr
	}
	if _, active, err := pendingRestart(ctx, tx, h); err != nil {
		return nil, err
	} else if active {
		return nil, conflict("service restart in progress")
	}
	var r *runRecord
	outcome, detail := "accepted", ""
	operationID := id
	if action == "prepare" {
		if h.active != "" || h.revision != pre {
			return nil, conflict("idle revision changed")
		}
		r, err = newRunRecord(ctx, tx, id, options)
		if err != nil {
			return nil, err
		}
		h.active = r.Run.RunInstanceId
	} else {
		record, e := readRun(ctx, tx, pre)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, conflict("unknown run instance")
		}
		if e != nil {
			return nil, e
		}
		r = &record
		if h.active != pre {
			if action == "claim" {
				return nil, conflict("acquisition is no longer current")
			}
			switch r.Run.Phase {
			case "aborted", "failed", "stopped":
				outcome = "alreadyStopped"
				if h.active != "" {
					detail = "target already completed; the current instance differs"
				}
			default:
				return nil, conflict("current run instance differs")
			}
		} else if (action == "stop" && (r.Run.Phase == "stopping" || r.Run.Phase == "aborting" || r.Run.Phase == "failing")) || (action == "abort" && r.Run.Phase == "aborting") {
			operationID = r.Run.OperationId
			outcome = r.Run.Phase
		} else {
			switch {
			case action == "abort" && r.Run.Phase == "preparing":
				err = updateOutcome(ctx, tx, r.Run.OperationId, "aborted", "operator requested abort")
				r.Run.Phase = "aborting"
			case action == "claim" && r.Run.Phase == "ready":
				if e := verifyConfiguration(tx, r); e != nil {
					return nil, e
				}
				if !r.stillInPhase(ctx, "ready") {
					return nil, conflict("worker readiness changed before acquisition handoff")
				}
				r.Run.Phase = "acquiring"
				outcome = "acquiring"
			case action == "stop" && (r.Run.Phase == "ready" || r.Run.Phase == "acquiring"):
				r.Run.Phase = "stopping"
			default:
				return nil, conflict("action unavailable in phase " + r.Run.Phase)
			}
			if err != nil {
				return nil, err
			}
			r.Run.OperationId = id
			r.Run.UpdatedAt = timestamp()
			r.stage("", r.Run.Phase, "")
			if err = saveRun(ctx, tx, r); err != nil {
				return nil, err
			}
		}
	}
	now := timestamp()
	op := &pb.RunOperation{RequestId: id, OperationId: operationID, Action: action, RunInstanceId: r.Run.RunInstanceId, RunNumber: r.Run.RunNumber, Outcome: outcome, Detail: detail, AcceptedAt: now, UpdatedAt: now}
	data, err := json.Marshal(op)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO runOperations(request_id,precondition_id,record) VALUES(?,?,?)", id, pre, data); err != nil {
		return nil, err
	}
	if outcome != "alreadyStopped" && operationID == id {
		if _, err = tx.ExecContext(ctx, "UPDATE runControl SET revision=?,active_instance=?,latest_request=? WHERE id=1", uuid.NewString(), h.active, id); err != nil {
			return nil, err
		}
	}
	return op, tx.Commit()
}
func (s *DuckAPIServer) PrepareRun(ctx context.Context, q *connect.Request[pb.PrepareRequest]) (*connect.Response[pb.RunOperation], error) {
	routing := q.Msg.TriggerRouting
	if routing != nil {
		if _, err := duck.CompileTriggerRouting(routing); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
		routing = proto.CloneOf(routing)
		slices.Sort(routing.Trg0Codes)
		slices.Sort(routing.Trg1Codes)
		slices.Sort(routing.Trg2Codes)
	}
	readout, err := canonicalSipmReadout(q.Msg.SipmReadout)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if _, err := duck.CompileTriggerLinks(q.Msg.TriggerLinks); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	options := &pb.PrepareRequest{TriggerRouting: routing, SipmReadout: readout, TriggerLinks: q.Msg.TriggerLinks}
	op, e := s.reserve(ctx, "prepare", q.Msg.RequestId, q.Msg.ExpectedIdleRevision, options)
	return connect.NewResponse(op), e
}
func (s *DuckAPIServer) ClaimAcquisition(ctx context.Context, q *connect.Request[pb.TargetRequest]) (*connect.Response[pb.RunOperation], error) {
	op, e := s.reserve(ctx, "claim", q.Msg.RequestId, q.Msg.ExpectedRunInstanceId, nil)
	return connect.NewResponse(op), e
}
func (s *DuckAPIServer) StopRunInstance(ctx context.Context, q *connect.Request[pb.TargetRequest]) (*connect.Response[pb.RunOperation], error) {
	op, e := s.reserve(ctx, "stop", q.Msg.RequestId, q.Msg.ExpectedRunInstanceId, nil)
	return connect.NewResponse(op), e
}
func (s *DuckAPIServer) AbortPreparation(ctx context.Context, q *connect.Request[pb.TargetRequest]) (*connect.Response[pb.RunOperation], error) {
	op, e := s.reserve(ctx, "abort", q.Msg.RequestId, q.Msg.ExpectedRunInstanceId, nil)
	return connect.NewResponse(op), e
}
func (s *DuckAPIServer) GetRunInstance(ctx context.Context, q *connect.Request[pb.InstanceQuery]) (*connect.Response[pb.Acquisition], error) {
	r, e := readRun(ctx, s.historyDB, q.Msg.RunInstanceId)
	return connect.NewResponse(r.Run), lookupError(e)
}
func (s *DuckAPIServer) GetOperation(ctx context.Context, q *connect.Request[pb.OperationQuery]) (*connect.Response[pb.RunOperation], error) {
	op, _, e := readOperation(ctx, s.historyDB, q.Msg.RequestId)
	if e == nil && op.Action == "restart" {
		e = loadRestartProgress(ctx, s.historyDB, op)
	}
	return connect.NewResponse(op), lookupError(e)
}
func lookupError(e error) error {
	if errors.Is(e, sql.ErrNoRows) {
		return connect.NewError(connect.CodeNotFound, e)
	}
	return e
}
func (s *DuckAPIServer) snapshot(ctx context.Context) (*pb.ControlSnapshot, error) {
	tx, e := s.historyDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	h, e := readHead(ctx, tx, false)
	if e != nil {
		return nil, e
	}
	snap := &pb.ControlSnapshot{Revision: h.revision, Phase: "idle", Actions: []string{"start", "restart"}}
	if h.latest != "" {
		snap.LatestOperation, _, e = readOperation(ctx, tx, h.latest)
		if e != nil {
			return nil, e
		}
	}
	if op := snap.LatestOperation; op != nil && op.Action == "restart" {
		if e = loadRestartProgress(ctx, tx, op); e != nil {
			return nil, e
		}
		if op.Outcome == "accepted" {
			snap.Phase, snap.Actions = "restarting", nil
		}
	}
	if h.active != "" {
		r, e := readRun(ctx, tx, h.active)
		if e != nil {
			return nil, e
		}
		snap.Current = r.Run
		if snap.Phase == "restarting" {
			return snap, tx.Commit()
		}
		snap.Phase = r.Run.Phase
		snap.Actions = nil
		switch {
		case canRecoverRun(r.Run):
			snap.Actions = []string{"restart"}
		case snap.Phase == "preparing":
			snap.Actions = []string{"abort"}
		case snap.Phase == "acquiring":
			snap.Actions = []string{"stop"}
		case snap.Phase == "ready":
			snap.Actions = []string{"stop"}
			snap.ReadyForAcquisition = true
		}
	}
	return snap, tx.Commit()
}
func (s *DuckAPIServer) GetRunControlState(ctx context.Context, _ *connect.Request[pb.StateQuery]) (*connect.Response[pb.ControlSnapshot], error) {
	snap, e := s.snapshot(ctx)
	if e == nil && snap.Phase == "idle" {
		c, err := duck.ReadConfigurationFromDB(s.queries)
		if err != nil {
			return nil, err
		}
		r, err := describeRun(c, "")
		if err == nil {
			err = checkAvailableWorkers(ctx, r)
		}
		if err != nil {
			snap.Phase = "unavailable"
			snap.Actions = []string{"restart"}
			snap.Detail = err.Error()
		}
	}
	if e == nil && (snap.Phase == "ready" || snap.Phase == "acquiring") { // Fresh ownership observations before a client hands off to hardware.
		if e = s.advance(ctx); e == nil {
			snap, e = s.snapshot(ctx)
		}
	}
	return connect.NewResponse(snap), e
}

func (r *runRecord) stillInPhase(ctx context.Context, expected string) bool {
	if r.Run.Phase != expected {
		return false
	}
	phase, _ := r.reconcile(ctx)
	return phase == expected
}

func verifyConfiguration(tx *sql.Tx, r *runRecord) error {
	c, e := duck.ReadConfigurationFromDB(database.New(tx))
	if e != nil {
		return e
	}
	if duck.ConfigurationRevision(c) != r.Run.ConfigurationRevision {
		return conflict("configuration changed during acquisition preparation")
	}
	return nil
}

func (r *runRecord) stage(service, state, detail string) {
	r.Run.Stages = append(r.Run.Stages, &pb.StageEvent{At: timestamp(), Service: service, State: state, Detail: detail})
}
