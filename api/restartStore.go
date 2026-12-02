package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jmbenlloch/next_duck/pkg/database"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
)

// All admissions serialize on the same runControl row as PrepareRun.
func pendingRestart(ctx context.Context, tx *sql.Tx, h lifecycleHead) (string, bool, error) {
	if h.latest == "" || h.active != "" {
		return "", false, nil
	}
	op, _, err := readOperation(ctx, tx, h.latest)
	if err != nil {
		return "", false, err
	}
	return h.latest, op.Action == "restart" && op.Outcome == "accepted", nil
}

func (s *DuckAPIServer) reserveRestart(ctx context.Context, req *pb.RestartServicesRequest) (*pb.RunOperation, error) {
	id, pre := req.RequestId, req.ExpectedIdleRevision
	if id == "" {
		id = uuid.NewString()
	}
	if !validID(id) || (pre != "" && !validID(pre)) {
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
		if old.Action != "restart" || prior != pre {
			return nil, conflict("request ID already used with different inputs")
		}
		return old, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if h.active != "" || (pre != "" && pre != h.revision) {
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
	if run.Start.Valid && !run.Stop.Valid {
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
	data, err := json.Marshal(op)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO runOperations(request_id,precondition_id,record) VALUES(?,?,?)", id, pre, data); err != nil {
		return nil, err
	}
	count := 0
	add := func(name, role, host, ip string, port int32) error {
		if name == "" || host == "" || ip == "" || port < 1 || port > 65535 {
			return conflict("incomplete restart inventory for " + role + " " + name)
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO serviceRestartTargets(operation_id,target_index,name,role,host,ip,port,detail) VALUES(?,?,?,?,?,?,?,'')", id, count, name, role, host, ip, port)
		count++
		return err
	}
	for _, g := range gdcs {
		if g.Enabled.Bool {
			if err := add(g.Name.String, "gdc", g.Hostname.String, g.Ip.String, g.GrpcPort.Int32); err != nil {
				return nil, err
			}
		}
	}
	for _, l := range ldcs {
		if l.Enabled.Bool {
			if err := add(l.Name.String, "ldc", l.Hostname.String, l.Ip.String, l.GrpcPort.Int32); err != nil {
				return nil, err
			}
		}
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

func readRestartTargets(ctx context.Context, db database.DBTX, id string) ([]restartTarget, error) {
	rows, err := db.QueryContext(ctx, "SELECT target_index,name,role,host,ip,port,state,previous_slot,detail FROM serviceRestartTargets WHERE operation_id=? ORDER BY target_index", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []restartTarget
	for rows.Next() {
		var t restartTarget
		if err = rows.Scan(&t.index, &t.name, &t.role, &t.host, &t.ip, &t.port, &t.state, &t.slot, &t.detail); err != nil {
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
	return nil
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
	save := func(t restartTarget, state, detail string) error {
		res, err := s.historyDB.ExecContext(ctx, "UPDATE serviceRestartTargets SET state=?,previous_slot=?,detail=? WHERE operation_id=? AND target_index=? AND state=?", state, t.slot, detail, id, t.index, t.state)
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
		return nil
	}
	if err := restartFleet(ctx, targets, save, s.restartRemote); err != nil {
		return err
	}
	targets, err = readRestartTargets(ctx, tx, id)
	if err != nil {
		return err
	}
	var problems error
	for _, t := range targets {
		switch t.state {
		case "ready":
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
	if err = updateOutcome(ctx, tx, id, outcome, detail); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE runControl SET revision=? WHERE id=1 AND latest_request=?", uuid.NewString(), id); err != nil {
		return err
	}
	return tx.Commit()
}
