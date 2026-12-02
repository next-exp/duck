package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jmbenlloch/next_duck/pkg/database"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
)

// All admissions serialize on the same runControl row as PrepareRun.
func pendingRestart(ctx context.Context, tx *sql.Tx, h lifecycleHead) (string, bool, error) {
	if h.latest == "" {
		return "", false, nil
	}
	op, _, err := readOperation(ctx, tx, h.latest)
	if err != nil {
		return "", false, err
	}
	return h.latest, op.Action == "restart" && op.Outcome == "accepted", nil
}

const stalledCleanupTimeout = 30 * time.Second

func canRecoverRun(run *pb.Acquisition) bool {
	if run.Phase == "failing" {
		return true
	}
	if run.Phase != "stopping" && run.Phase != "aborting" {
		return false
	}
	for _, service := range run.Services {
		if service.State == "unknown" || service.Detail != "" {
			return true
		}
	}
	for i := len(run.Stages) - 1; i >= 0; i-- {
		stage := run.Stages[i]
		if stage.Service == "" && stage.State == run.Phase {
			start, err := time.Parse(time.RFC3339Nano, stage.At)
			return err == nil && time.Since(start) >= stalledCleanupTimeout
		}
	}
	return false
}

func (s *DuckAPIServer) reserveRestart(ctx context.Context, req *pb.RestartServicesRequest) (*pb.RunOperation, error) {
	id, pre := req.RequestId, req.ExpectedIdleRevision
	if id == "" {
		id = uuid.NewString()
	}
	if !validID(id) || (pre != "" && !validID(pre)) || (req.ExpectedRunInstanceId != "" && !validID(req.ExpectedRunInstanceId)) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid request ID or idle revision"))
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
	old, prior, err := readOperation(ctx, tx, id)
	if err == nil {
		if old.Action != "restart" || prior != pre || old.RunInstanceId != req.ExpectedRunInstanceId || old.RecoverUnresponsive != req.RecoverUnresponsive {
			return nil, conflict("request ID already used with different inputs")
		}
		return old, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if h.active != req.ExpectedRunInstanceId || (pre != "" && pre != h.revision) {
		return nil, conflict("acquisition or idle revision changed")
	}
	if _, pending, err := pendingRestart(ctx, tx, h); err != nil {
		return nil, err
	} else if pending {
		return nil, conflict("service restart in progress")
	}
	q := database.New(tx)
	run, err := q.GetLatestRunWithTimestamp(ctx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var runWorkers map[string]workerTarget
	var current *pb.Acquisition
	if h.active != "" {
		record, err := readRun(ctx, tx, h.active)
		if err != nil {
			return nil, err
		}
		current = record.Run
		if !canRecoverRun(current) || pre == "" || !req.RecoverUnresponsive {
			return nil, conflict("restart requires a failed run or stalled cleanup and confirmation of the current run")
		}
		if len(current.Services) != len(record.Workers) {
			return nil, conflict("incomplete worker inventory for this run")
		}
		runWorkers = make(map[string]workerTarget, len(record.Workers))
		checkedConfig := false
		for i, service := range current.Services {
			worker := record.Workers[i]
			if worker.RestartHost == "" && !checkedConfig {
				// Older runs stored the RPC endpoint and configuration digest only.
				if err := verifyConfiguration(tx, &record); err != nil {
					return nil, err
				}
				checkedConfig = true
			}
			runWorkers[service.Role+"/"+service.Name] = worker
		}
	}
	if run.Start.Valid && !run.Stop.Valid && (current == nil || current.RunNumber != run.ID) {
		return nil, conflict("acquisition is active")
	}
	gdcs, err := q.ListGDCs(ctx)
	if err != nil {
		return nil, err
	}
	ldcs, err := q.ListLDCs(ctx)
	if err != nil {
		return nil, err
	}
	now := timestamp()
	op := &pb.RunOperation{RequestId: id, OperationId: id, Action: "restart", Outcome: "accepted", AcceptedAt: now, UpdatedAt: now}
	op.RecoverUnresponsive = req.RecoverUnresponsive
	if current != nil {
		op.RunInstanceId, op.RunNumber = current.RunInstanceId, current.RunNumber
	}
	data, err := json.Marshal(op)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO runOperations(request_id,precondition_id,record) VALUES(?,?,?)", id, pre, data); err != nil {
		return nil, err
	}
	count := 0
	add := func(name, role, host, sshHost, ip string, port, serviceID int32, enabled bool) error {
		if current != nil {
			worker, found := runWorkers[role+"/"+name]
			if !found {
				return nil
			}
			addr := "http://" + net.JoinHostPort(ip, strconv.Itoa(int(port)))
			if worker.ID != int(serviceID) || worker.Address != addr {
				return conflict("restart inventory changed for " + name)
			}
			if worker.RestartHost != "" {
				host = worker.RestartHost
			}
			delete(runWorkers, role+"/"+name)
		} else if !enabled {
			return nil
		}
		if name == "" || host == "" || ip == "" || port < 1 || port > 65535 {
			return conflict("incomplete restart inventory for " + role + " " + name)
		}
		if err := validateRestartSSHHost(sshHost); err != nil {
			return conflict(name + ": " + err.Error())
		}
		if sshHost == "" {
			sshHost = host
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO serviceRestartTargets(operation_id,target_index,name,role,host,ip,port,detail) VALUES(?,?,?,?,?,?,?,'')", id, count, name, role, sshHost, ip, port)
		if err != nil {
			return err
		}
		err = recordRestartEvent(ctx, tx, id, restartTarget{index: count}, "queued", "")
		count++
		return err
	}
	for _, g := range gdcs {
		if err := add(g.Name.String, "gdc", g.Hostname.String, g.RestartSshHost.String, g.Ip.String, g.GrpcPort.Int32, g.ID, g.Enabled.Bool); err != nil {
			return nil, err
		}
	}
	for _, l := range ldcs {
		if err := add(l.Name.String, "ldc", l.Hostname.String, l.RestartSshHost.String, l.Ip.String, l.GrpcPort.Int32, l.ID, l.Enabled.Bool); err != nil {
			return nil, err
		}
	}
	if len(runWorkers) != 0 {
		return nil, conflict("restart inventory differs from the active run")
	}
	if count == 0 {
		return nil, conflict("no enabled acquisition services")
	}
	_, err = tx.ExecContext(ctx, "UPDATE runControl SET revision=?,latest_request=? WHERE id=1", uuid.NewString(), id)
	if err != nil {
		return nil, err
	}
	return op, tx.Commit()
}

func recordRestartEvent(ctx context.Context, tx *sql.Tx, id string, t restartTarget, state, detail string) error {
	at := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	_, err := tx.ExecContext(ctx, "INSERT INTO serviceRestartEvents(operation_id,target_index,state,at_utc,detail,previous_container_start) VALUES(?,?,?,?,?,?)", id, t.index, state, at, detail, t.previousBoot)
	return err
}

func readRestartTargets(ctx context.Context, db database.DBTX, id string) ([]restartTarget, error) {
	rows, err := db.QueryContext(ctx, `SELECT t.target_index,t.name,t.role,t.host,t.ip,t.port,t.state,t.previous_slot,t.detail,COALESCE(e.previous_container_start,'')
	FROM serviceRestartTargets t LEFT JOIN serviceRestartEvents e
	ON e.operation_id=t.operation_id AND e.target_index=t.target_index AND e.state='restarting'
	WHERE t.operation_id=? ORDER BY t.target_index`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []restartTarget
	for rows.Next() {
		var t restartTarget
		if err = rows.Scan(&t.index, &t.name, &t.role, &t.host, &t.ip, &t.port, &t.state, &t.slot, &t.detail, &t.previousBoot); err != nil {
			return nil, err
		}
		targets = append(targets, t)
	}
	return targets, rows.Err()
}

func loadRestartProgress(ctx context.Context, db database.DBTX, op *pb.RunOperation) error {
	targets, err := readRestartTargets(ctx, db, op.RequestId)
	if err != nil {
		return err
	}
	for _, t := range targets {
		op.RestartTargets = append(op.RestartTargets, &pb.RestartTargetStatus{Name: t.name, Role: t.role, Host: t.host, State: t.state, Detail: t.detail})
	}
	rows, err := db.QueryContext(ctx, `SELECT e.at_utc,CONCAT(t.name,' on ',t.host),e.state,e.detail FROM serviceRestartEvents e
	JOIN serviceRestartTargets t USING(operation_id,target_index)
	WHERE e.operation_id=? ORDER BY e.at_utc,e.target_index`, op.RequestId)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		event := new(pb.StageEvent)
		if err := rows.Scan(&event.At, &event.Service, &event.State, &event.Detail); err != nil {
			return err
		}
		op.RestartEvents = append(op.RestartEvents, event)
	}
	return rows.Err()
}

// Lock the operation, not the lifecycle head, for the duration of execution.
// MySQL releases this lock if the API dies. Target dispatch is journaled outside
// this transaction so a replacement executor never repeats an in-flight command.
func (s *DuckAPIServer) executeRestart(ctx context.Context, id string) error {
	tx, err := s.historyDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked string
	err = tx.QueryRowContext(ctx, "SELECT request_id FROM runOperations WHERE request_id=? FOR UPDATE SKIP LOCKED", id).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	op, _, err := readOperation(ctx, tx, id)
	if err != nil {
		return err
	}
	if op.Outcome != "accepted" {
		return nil
	}
	targets, err := readRestartTargets(ctx, tx, id)
	if err != nil {
		return err
	}
	for i := range targets {
		targets[i].owner = op.RunInstanceId
		targets[i].recoverUnresponsive = op.RecoverUnresponsive
	}
	save := func(t restartTarget, state, detail string) error {
		progress, err := s.historyDB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer progress.Rollback()
		res, err := progress.ExecContext(ctx, "UPDATE serviceRestartTargets SET state=?,previous_slot=?,detail=? WHERE operation_id=? AND target_index=? AND state=?", state, t.slot, detail, id, t.index, t.state)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("restart target %s changed concurrently", t.name)
		}
		if err := recordRestartEvent(ctx, progress, id, t, state, detail); err != nil {
			return err
		}
		return progress.Commit()
	}
	if err := restartFleet(ctx, targets, save, s.restartRemote); err != nil {
		return err
	}
	targets, err = readRestartTargets(ctx, tx, id)
	if err != nil {
		return err
	}
	var problems error
	verified := false
	for _, t := range targets {
		switch t.state {
		case "ready":
			verified = true
		case "unconfirmed":
			// Keep the operation accepted and the lifecycle reservation intact.
			// Target observations were journaled outside this transaction.
			return nil
		case "failed", "skipped":
			problems = errors.Join(problems, fmt.Errorf("%s: %s (%s)", t.name, t.state, t.detail))
		default:
			return fmt.Errorf("restart %s has unfinished target %s", id, t.name)
		}
	}
	outcome, detail := "succeeded", ""
	if problems != nil {
		outcome, detail = "failed", problems.Error()
	}
	if verified && op.RunInstanceId != "" {
		record, err := readRun(ctx, tx, op.RunInstanceId)
		if err != nil {
			return err
		}
		if record.Run.Phase != "failing" {
			record.Run.Phase = "failing"
			record.Run.Detail = "Operator restarted acquisition services during run cleanup"
			record.Run.UpdatedAt = timestamp()
			record.stage("", record.Run.Phase, record.Run.Detail)
			if err := saveRun(ctx, tx, &record); err != nil {
				return err
			}
		}
	}
	if err = updateOutcome(ctx, tx, id, outcome, detail); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE runControl SET revision=? WHERE id=1 AND latest_request=?", uuid.NewString(), id); err != nil {
		return err
	}
	return tx.Commit()
}
