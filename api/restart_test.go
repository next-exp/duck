package main

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	worker "github.com/jmbenlloch/next_duck/rpc/control"
	"github.com/jmbenlloch/next_duck/rpc/control/controlconnect"
	"github.com/stretchr/testify/require"
)

type restartWorkerFixture struct {
	controlconnect.UnimplementedLifecycleWorkerV2Handler
	mu                sync.Mutex
	name, slot, state string
}

func (w *restartWorkerFixture) Inspect(context.Context, *connect.Request[worker.InspectRequest]) (*connect.Response[worker.WorkerObservation], error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == "offline" {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("offline"))
	}
	return connect.NewResponse(&worker.WorkerObservation{Name: w.name, Role: "gdc", State: w.state, Slot: w.slot}), nil
}
func (w *restartWorkerFixture) reboot() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.slot, w.state = uuid.NewString(), "INITIALIZED"
}
func (w *restartWorkerFixture) setState(state string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.state = state
}
func restartFixture(t *testing.T) (restartTarget, *restartWorkerFixture) {
	t.Helper()
	w := &restartWorkerFixture{name: "test-gdc"}
	w.reboot()
	_, handler := controlconnect.NewLifecycleWorkerV2Handler(w)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	port := server.Listener.Addr().(*net.TCPAddr).Port
	return restartTarget{name: w.name, role: "gdc", host: "test-host", ip: "127.0.0.1", port: int32(port), state: "queued"}, w
}

func TestRestartCommands(t *testing.T) {
	for _, role := range []string{"ldc", "gdc"} {
		for profile, want := range map[string]string{"": composeProject + " restart " + role, "next100": composeProject + " restart " + role, "duck-prod": "docker container restart duck-prod-" + role + "-1", "legacy": "/home/dateuser/duck/restart_" + role + ".sh"} {
			cmd, _, err := restartCommands(profile, role)
			require.NoError(t, err)
			require.Equal(t, want, cmd)
		}
	}
	_, _, err := restartCommands("duck-prod", "api")
	require.Error(t, err)
}

func TestRestartPreflightAndReplacement(t *testing.T) {
	target, w := restartFixture(t)
	slot, err := target.preflight(context.Background(), nil, "next100")
	require.NoError(t, err)
	require.Equal(t, w.slot, slot)
	target.slot = slot
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	require.ErrorContains(t, target.waitForReplacement(ctx), "restart unconfirmed")
	w.reboot()
	require.NoError(t, target.waitForReplacement(context.Background()))
	w.setState("RUNNING")
	_, err = target.preflight(context.Background(), nil, "next100")
	require.ErrorContains(t, err, "RUNNING")
	w.setState("offline")
	for _, state := range []string{"exited", "created", "running", "paused", "", "exited\nrunning"} {
		slot, err = target.preflight(context.Background(), func(_ context.Context, host, cmd string) (string, error) {
			require.Equal(t, target.host, host)
			require.Equal(t, composeProject+" ps --all --format '{{.State}}' gdc", cmd)
			return state, nil
		}, "next100")
		if state == "exited" || state == "created" {
			require.NoError(t, err)
			require.Empty(t, slot)
		} else {
			require.Error(t, err)
		}
	}
	_, err = target.preflight(context.Background(), nil, "legacy")
	require.Error(t, err)
}

func TestRestartPreflightWithRefusedConnection(t *testing.T) {
	target, _ := restartFixture(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	target.port = int32(listener.Addr().(*net.TCPAddr).Port)
	require.NoError(t, listener.Close())
	slot, err := target.preflight(context.Background(), func(context.Context, string, string) (string, error) {
		return "exited", nil
	}, "next100")
	require.NoError(t, err)
	require.Empty(t, slot)
}

func TestRestartVerifiesAfterLostSSHReply(t *testing.T) {
	target, worker := restartFixture(t)
	target.slot = worker.slot
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	state, detail := target.restartAndVerify(ctx, func(context.Context, string, string) (string, error) {
		worker.reboot()
		return "", errors.New("connection closed before acknowledgement")
	}, "next100")
	require.Equal(t, "ready", state)
	require.Contains(t, detail, "verified replacement")
}

func TestRestartFleetAbortsBeforeFirstCommand(t *testing.T) {
	first, _ := restartFixture(t)
	second, w := restartFixture(t)
	second.index = 1
	w.setState("RUNNING")
	states := make([]string, 2)
	err := restartFleet(context.Background(), []restartTarget{first, second}, func(t restartTarget, state, detail string) error {
		states[t.index] = state
		return nil
	}, func(context.Context, string, string) (string, error) {
		t.Fatal("unexpected SSH command")
		return "", nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"skipped", "failed"}, states)
}

// Set DUCK_RESTART_TEST_DSN to an empty disposable schema initialized with database/schema.sql.
func TestDurableServiceRestart(t *testing.T) {
	dsn := os.Getenv("DUCK_RESTART_TEST_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL restart fixture")
	}
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	defer db.Close()
	otherDB, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	defer otherDB.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM gdcs)+(SELECT COUNT(*) FROM ldcs)+(SELECT COUNT(*) FROM runOperations)").Scan(&count))
	require.Zero(t, count, "fixture must be empty")
	target, w := restartFixture(t)
	_, err = db.ExecContext(ctx, "INSERT INTO gdcs(name,hostname,ip,grpc_port,enabled) VALUES(?,?,?,?,1)", target.name, target.host, target.ip, target.port)
	require.NoError(t, err)
	s := NewDuckAPIServer(db, "", "", true)
	other := NewDuckAPIServer(otherDB, "", "", true)
	before, err := s.snapshot(ctx)
	require.NoError(t, err)
	var ids []string
	var numericRun int64
	defer func() {
		for _, id := range ids {
			_, e := db.Exec("UPDATE runControl SET revision=?,latest_request='' WHERE id=1 AND latest_request=?", before.Revision, id)
			require.NoError(t, e)
			_, e = db.Exec("DELETE FROM serviceRestartTargets WHERE operation_id=?", id)
			require.NoError(t, e)
			_, e = db.Exec("DELETE FROM runOperations WHERE request_id=?", id)
			require.NoError(t, e)
		}
		_, e := db.Exec("DELETE FROM gdcs WHERE name=? AND grpc_port=?", target.name, target.port)
		require.NoError(t, e)
		if numericRun != 0 {
			_, e = db.Exec("DELETE FROM runs WHERE id=?", numericRun)
			require.NoError(t, e)
		}
	}()
	request := connect.NewRequest(&pb.RestartServicesRequest{RequestId: uuid.NewString(), ExpectedIdleRevision: before.Revision})
	accepted, err := s.RestartServices(ctx, request)
	require.NoError(t, err)
	id := accepted.Msg.OperationId
	ids = append(ids, id)
	entered, release := make(chan struct{}), make(chan struct{})
	w.setState("offline")
	t.Setenv("DUCK_RESTART_PROFILE", "next100")
	s.restartRemote = func(ctx context.Context, host, cmd string) (string, error) {
		if strings.Contains(cmd, " ps ") {
			return "exited", nil
		}
		if host != target.host || cmd != composeProject+" restart gdc" {
			return "", errors.New("unexpected restart destination or command")
		}
		close(entered)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
		}
		w.reboot()
		return "", nil
	}
	done := make(chan error, 1)
	go func() { done <- s.advance(ctx) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("executor exited before dispatch: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	retry, err := other.RestartServices(ctx, request)
	require.NoError(t, err)
	require.Equal(t, id, retry.Msg.OperationId)
	fresh, err := other.GetRunControlState(ctx, connect.NewRequest(&pb.StateQuery{}))
	require.NoError(t, err)
	require.Equal(t, "restarting", fresh.Msg.Phase)
	require.Empty(t, fresh.Msg.Actions)
	require.Equal(t, "restarting", fresh.Msg.LatestOperation.RestartTargets[0].State)
	require.Equal(t, id, fresh.Msg.LatestOperation.OperationId)
	_, err = other.PrepareRun(ctx, connect.NewRequest(&pb.PrepareRequest{RequestId: uuid.NewString(), ExpectedIdleRevision: fresh.Msg.Revision}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	_, err = other.StopRunInstance(ctx, connect.NewRequest(&pb.TargetRequest{RequestId: uuid.NewString(), ExpectedRunInstanceId: uuid.NewString()}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	require.ErrorContains(t, err, "service restart in progress")
	_, err = other.RestartServices(ctx, connect.NewRequest(&pb.RestartServicesRequest{}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	require.NoError(t, other.advance(ctx)) // another executor must skip the locked operation
	close(release)
	require.NoError(t, <-done)
	after, err := other.snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, "idle", after.Phase)
	require.NotEqual(t, fresh.Msg.Revision, after.Revision)
	require.Equal(t, "ready", after.LatestOperation.RestartTargets[0].State)
	require.Equal(t, "succeeded", after.LatestOperation.Outcome)
	_, err = s.RestartServices(ctx, connect.NewRequest(&pb.RestartServicesRequest{ExpectedIdleRevision: before.Revision}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	// A legacy numeric acquisition without a lifecycle owner must also exclude restart.
	row, err := db.ExecContext(ctx, "INSERT INTO runs (start,stop) VALUES(CURRENT_TIMESTAMP,NULL)")
	require.NoError(t, err)
	numericRun, err = row.LastInsertId()
	require.NoError(t, err)
	_, err = other.RestartServices(ctx, connect.NewRequest(&pb.RestartServicesRequest{}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	_, err = db.ExecContext(ctx, "UPDATE runs SET stop=CURRENT_TIMESTAMP WHERE id=?", numericRun)
	require.NoError(t, err)
	// Model an API exit after dispatch was durably recorded and the worker rebooted.
	r, err := other.RestartServices(ctx, connect.NewRequest(&pb.RestartServicesRequest{}))
	require.NoError(t, err)
	ids = append(ids, r.Msg.OperationId)
	_, err = db.ExecContext(ctx, "UPDATE serviceRestartTargets SET state='restarting',previous_slot=? WHERE operation_id=?", uuid.NewString(), r.Msg.OperationId)
	require.NoError(t, err)
	other.restartRemote = func(context.Context, string, string) (string, error) { return "", errors.New("must not replay SSH") }
	require.NoError(t, other.advance(ctx))
	recovered, err := s.GetOperation(ctx, connect.NewRequest(&pb.OperationQuery{RequestId: r.Msg.OperationId}))
	require.NoError(t, err)
	require.Equal(t, "succeeded", recovered.Msg.Outcome)
	require.Contains(t, recovered.Msg.RestartTargets[0].Detail, "interruption")
}
