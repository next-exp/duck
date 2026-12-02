package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
)

type restartWorkerFixture struct {
	controlconnect.UnimplementedLifecycleWorkerV2Handler
	mu                             sync.Mutex
	name, role, slot, state, owner string
}

func (w *restartWorkerFixture) Inspect(context.Context, *connect.Request[worker.InspectRequest]) (*connect.Response[worker.WorkerObservation], error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == "offline" {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("offline"))
	}
	return connect.NewResponse(&worker.WorkerObservation{Name: w.name, Role: w.role, State: w.state, Slot: w.slot, RunInstanceId: w.owner}), nil
}
func (w *restartWorkerFixture) Release(_ context.Context, req *connect.Request[worker.WorkerCommand]) (*connect.Response[worker.WorkerObservation], error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if req.Msg.Slot != w.slot {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("old slot"))
	}
	return nil, connect.NewError(connect.CodeUnavailable, errors.New("cleanup stalled"))
}

func (w *restartWorkerFixture) reboot() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.slot, w.state, w.owner = uuid.NewString(), "INITIALIZED", ""
}
func (w *restartWorkerFixture) setState(state string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.state = state
}
func restartFixture(t *testing.T) (restartTarget, *restartWorkerFixture) {
	t.Helper()
	return restartFixtureAt(t, "gdc", "127.0.0.1")
}
func restartFixtureAt(t *testing.T, role, ip string) (restartTarget, *restartWorkerFixture) {
	t.Helper()
	w := &restartWorkerFixture{name: "test-" + role, role: role}
	w.reboot()
	_, handler := controlconnect.NewLifecycleWorkerV2Handler(w)
	server := httptest.NewUnstartedServer(handler)
	require.NoError(t, server.Listener.Close())
	listener, err := net.Listen("tcp4", net.JoinHostPort(ip, "0"))
	require.NoError(t, err)
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	port := server.Listener.Addr().(*net.TCPAddr).Port
	return restartTarget{name: w.name, role: role, host: "test-host", ip: ip, port: int32(port), state: "queued"}, w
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

func TestRestartSSHSetupFailureIsTerminal(t *testing.T) {
	t.Setenv("DUCK_RESTART_SSH_DIR", t.TempDir())
	target, _ := restartFixture(t)
	state, detail := target.restartAndVerify(context.Background(), runRestartSSH, "next100")
	require.Equal(t, "failed", state)
	require.Contains(t, detail, "SSH command was not dispatched")
}

func TestRestartFleetSerializesSSHHost(t *testing.T) {
	t.Setenv("DUCK_RESTART_PROFILE", "next100")
	gdc, gw := restartFixture(t)
	ldc, lw := restartFixtureAt(t, "ldc", "127.0.0.2")
	ldc.host = "TEST-HOST."
	events := make(chan string, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	remote := func(_ context.Context, _ string, cmd string) (string, error) {
		events <- cmd
		switch cmd {
		case composeProject + " restart gdc":
			gw.reboot()
		case composeProject + " restart ldc":
			lw.reboot()
		default:
			return "", errNotDispatched
		}
		return "", nil
	}
	save := func(target restartTarget, state, _ string) error {
		if state == "ready" {
			events <- target.role + " ready"
		}
		return nil
	}
	require.NoError(t, restartFleet(ctx, []restartTarget{gdc, ldc}, save, remote))
	close(events)
	var sequence []string
	for event := range events {
		sequence = append(sequence, event)
	}
	require.Equal(t, []string{composeProject + " restart gdc", "gdc ready", composeProject + " restart ldc", "ldc ready"}, sequence)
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
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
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
	// Model an API exit after the dispatch was journaled but before a replacement appeared.
	r, err := other.RestartServices(ctx, connect.NewRequest(&pb.RestartServicesRequest{}))
	require.NoError(t, err)
	ids = append(ids, r.Msg.OperationId)
	_, err = db.ExecContext(ctx, "UPDATE serviceRestartTargets SET state='restarting',previous_slot=? WHERE operation_id=?", w.slot, r.Msg.OperationId)
	require.NoError(t, err)
	other.restartRemote = func(context.Context, string, string) (string, error) {
		t.Error("second controller replayed SSH")
		return "", errors.New("unexpected SSH command")
	}
	require.NoError(t, other.advance(ctx))
	interrupted, err := s.GetOperation(ctx, connect.NewRequest(&pb.OperationQuery{RequestId: r.Msg.OperationId}))
	require.NoError(t, err)
	require.Equal(t, "accepted", interrupted.Msg.Outcome)
	require.Equal(t, "unconfirmed", interrupted.Msg.RestartTargets[0].State)
	w.reboot()
	require.NoError(t, other.advance(ctx))
	recovered, err := s.GetOperation(ctx, connect.NewRequest(&pb.OperationQuery{RequestId: r.Msg.OperationId}))
	require.NoError(t, err)
	require.Equal(t, "succeeded", recovered.Msg.Outcome)
	require.Contains(t, recovered.Msg.RestartTargets[0].Detail, "verified replacement")

	// Two RPC addresses share an SSH destination. Lose the first acknowledgement
	// and keep its original worker alive past the full verification window.
	ldc, _ := restartFixtureAt(t, "ldc", "127.0.0.2")
	const sshHost = "demo-daq"
	gdcs, err := s.GetGDCs(ctx, connect.NewRequest(&pb.GetGDCsRequest{}))
	require.NoError(t, err)
	require.Len(t, gdcs.Msg.Gdcs, 1)
	require.Empty(t, gdcs.Msg.Gdcs[0].RestartSshHost)
	route := sshHost
	gdcUpdate := &pb.UpdateGDCRequest{Id: gdcs.Msg.Gdcs[0].Id, Name: target.name, Hostname: "gdc1demo", Ip: target.ip, GrpcPort: target.port, Enabled: true, RestartSshHost: &route}
	_, err = s.UpdateGDC(ctx, connect.NewRequest(gdcUpdate))
	require.NoError(t, err)
	_, err = s.CreateLDC(ctx, connect.NewRequest(&pb.CreateLDCRequest{Name: ldc.name, Hostname: "ldc1demo", Ip: ldc.ip, GrpcPort: ldc.port, Enabled: true, RestartSshHost: sshHost}))
	require.NoError(t, err)
	defer func() {
		_, err := db.Exec("DELETE FROM ldcs WHERE name=? AND grpc_port=?", ldc.name, ldc.port)
		require.NoError(t, err)
	}()
	ldcs, err := other.GetLDCs(ctx, connect.NewRequest(&pb.GetLDCsRequest{}))
	require.NoError(t, err)
	require.Len(t, ldcs.Msg.Ldcs, 1)
	require.Equal(t, "ldc1demo", ldcs.Msg.Ldcs[0].Hostname)
	require.Equal(t, sshHost, ldcs.Msg.Ldcs[0].RestartSshHost)
	// An update from a client that omits the management field preserves it.
	gdcUpdate.RestartSshHost = nil
	_, err = other.UpdateGDC(ctx, connect.NewRequest(gdcUpdate))
	require.NoError(t, err)
	lostReply := connect.NewRequest(&pb.RestartServicesRequest{RequestId: uuid.NewString()})
	r, err = s.RestartServices(ctx, lostReply)
	require.NoError(t, err)
	ids = append(ids, r.Msg.OperationId)
	// Clearing the route affects future operations, including after a controller switch.
	route = ""
	gdcUpdate.RestartSshHost = &route
	_, err = other.UpdateGDC(ctx, connect.NewRequest(gdcUpdate))
	require.NoError(t, err)
	gdc, err := other.GetGDC(ctx, connect.NewRequest(&pb.GetGDCRequest{Id: gdcUpdate.Id}))
	require.NoError(t, err)
	require.Empty(t, gdc.Msg.Gdc.RestartSshHost)
	require.Equal(t, "gdc1demo", gdc.Msg.Gdc.Hostname)
	commands := make(chan string, 2)
	s.restartRemote = func(_ context.Context, host, cmd string) (string, error) {
		commands <- host + " " + cmd
		return "", errors.New("lost SSH acknowledgement")
	}
	require.NoError(t, s.advance(ctx))
	require.Len(t, commands, 1)
	require.Equal(t, sshHost+" "+composeProject+" restart gdc", <-commands)
	require.NoError(t, other.advance(ctx))
	pending, err := other.GetRunControlState(ctx, connect.NewRequest(&pb.StateQuery{}))
	require.NoError(t, err)
	require.Equal(t, "restarting", pending.Msg.Phase)
	require.Empty(t, pending.Msg.Actions)
	require.Equal(t, "accepted", pending.Msg.LatestOperation.Outcome)
	targets := pending.Msg.LatestOperation.RestartTargets
	require.Len(t, targets, 2)
	require.Equal(t, sshHost, targets[0].Host)
	require.Equal(t, sshHost, targets[1].Host)
	require.Equal(t, "unconfirmed", targets[0].State)
	require.Equal(t, "skipped", targets[1].State)
	registry := prometheus.NewRegistry()
	registry.MustRegister(newAPIMetrics(other.queries, other))
	scrape := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(scrape, httptest.NewRequest("GET", "/metrics", nil))
	require.Equal(t, 200, scrape.Code)
	require.Contains(t, scrape.Body.String(), `duck_api_run_transition_state{state="restarting"} 1`)
	require.Contains(t, scrape.Body.String(), `duck_api_run_transition_state{state="idle"} 0`)
	_, err = other.PrepareRun(ctx, connect.NewRequest(&pb.PrepareRequest{RequestId: uuid.NewString(), ExpectedIdleRevision: pending.Msg.Revision}))
	require.ErrorContains(t, err, "service restart in progress")
	_, err = other.RestartServices(ctx, connect.NewRequest(&pb.RestartServicesRequest{}))
	require.ErrorContains(t, err, "service restart in progress")
	retry, err = other.RestartServices(ctx, lostReply)
	require.NoError(t, err)
	require.Equal(t, r.Msg.OperationId, retry.Msg.OperationId)
	w.reboot()
	require.NoError(t, other.advance(ctx))
	after, err = other.snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, "idle", after.Phase)
	require.NotEqual(t, pending.Msg.Revision, after.Revision)
	require.Equal(t, "ready", after.LatestOperation.RestartTargets[0].State)
	require.Equal(t, "skipped", after.LatestOperation.RestartTargets[1].State)
	require.Equal(t, "failed", after.LatestOperation.Outcome)
}

func TestUnresponsiveContainerMustActuallyRestart(t *testing.T) {
	target, w := restartFixture(t)
	target.recoverUnresponsive = true
	w.setState("offline")
	boot := "2026-01-01T10:00:00Z"
	remote := func(_ context.Context, _ string, cmd string) (string, error) {
		switch cmd {
		case composeProject + " ps --all --format '{{.State}}' gdc":
			return "running", nil
		case `docker container inspect --format '{{.State.StartedAt}}' "$(docker compose --project-directory /home/duck/duck-daq -p duck-daq ps --all --quiet gdc)"`:
			return boot, nil
		default:
			return "", fmt.Errorf("unexpected command %s", cmd)
		}
	}
	ctx := context.Background()
	_, err := target.preflight(ctx, remote, "next100")
	require.NoError(t, err)
	require.Equal(t, boot, target.previousBoot)
	w.setState("INITIALIZED")
	require.ErrorContains(t, target.checkReplacement(ctx), "previous start time")
	boot = "2026-01-01T10:01:00Z"
	require.NoError(t, target.checkReplacement(ctx))
	w.setState("RUNNING")
	w.owner = uuid.NewString()
	target.owner = uuid.NewString()
	_, err = target.preflight(ctx, remote, "next100")
	require.ErrorContains(t, err, "with run instance")
}

func TestRestartDuringRunCleanup(t *testing.T) {
	dsn := os.Getenv("DUCK_RESTART_TEST_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL restart fixture")
	}
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s := NewDuckAPIServer(db, "", "", true)
	var runs int
	require.NoError(t, db.QueryRow("SELECT (SELECT COUNT(*) FROM runs)+(SELECT COUNT(*) FROM runOperations)+(SELECT COUNT(*) FROM gdcs)+(SELECT COUNT(*) FROM ldcs)").Scan(&runs))
	require.Zero(t, runs, "requires an empty restart fixture")
	initial, err := s.snapshot(ctx)
	require.NoError(t, err)
	instance, primary := uuid.NewString(), uuid.NewString()
	target, w := restartFixture(t)
	w.setState("RUNNING")
	w.owner = instance
	result, err := db.Exec("INSERT INTO gdcs(name,hostname,ip,grpc_port,enabled) VALUES(?,?,?,?,1)", target.name, target.host, target.ip, target.port)
	require.NoError(t, err)
	gdc, err := result.LastInsertId()
	require.NoError(t, err)
	result, err = db.Exec("INSERT INTO runs (start) VALUES(CURRENT_TIMESTAMP)")
	require.NoError(t, err)
	n, err := result.LastInsertId()
	require.NoError(t, err)
	var restartID string
	defer func() {
		_, err := db.Exec("UPDATE runControl SET active_instance='',latest_request='',revision=? WHERE id=1", initial.Revision)
		require.NoError(t, err)
		for _, q := range []string{"DELETE FROM serviceRestartTargets WHERE operation_id=?", "DELETE FROM runOperations WHERE request_id=?"} {
			_, err = db.Exec(q, restartID)
			require.NoError(t, err)
		}
		_, err = db.Exec("DELETE FROM runOperations WHERE request_id=?", primary)
		require.NoError(t, err)
		_, err = db.Exec("DELETE FROM runInstances WHERE instance=?", instance)
		require.NoError(t, err)
		_, err = db.Exec("DELETE FROM gdcs WHERE id=?", gdc)
		require.NoError(t, err)
		_, err = db.Exec("DELETE FROM runs WHERE id IN (?,?)", n, n+1)
		require.NoError(t, err)
	}()
	addr := fmt.Sprintf("http://%s:%d", target.ip, target.port)
	service := &pb.ServiceObservation{Name: target.name, Role: "gdc", ServiceId: int32(gdc), Endpoint: addr, State: "RUNNING"}
	record := runRecord{Run: &pb.Acquisition{RunInstanceId: instance, RunNumber: int32(n), OperationId: primary, Phase: "acquiring", Services: []*pb.ServiceObservation{service}}, Workers: []workerTarget{{ID: int(gdc), Address: addr, Slot: w.slot, RestartHost: target.host}}}
	raw, err := json.Marshal(record)
	require.NoError(t, err)
	_, err = db.Exec("INSERT INTO runInstances VALUES(?,?,?)", instance, n, raw)
	require.NoError(t, err)
	raw, err = json.Marshal(&pb.RunOperation{RequestId: primary, OperationId: primary, RunInstanceId: instance, Action: "stop", RunNumber: int32(n)})
	require.NoError(t, err)
	_, err = db.Exec("INSERT INTO runOperations VALUES(?,'',?)", primary, raw)
	require.NoError(t, err)
	_, err = db.Exec("UPDATE runControl SET active_instance=?,latest_request=? WHERE id=1", instance, primary)
	require.NoError(t, err)
	req := connect.NewRequest(&pb.RestartServicesRequest{RequestId: uuid.NewString(), ExpectedIdleRevision: initial.Revision, ExpectedRunInstanceId: instance, RecoverUnresponsive: true})
	_, err = s.RestartServices(ctx, req)
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	record.Run.Phase = "stopping"
	record.stage("", "stopping", "")
	require.False(t, canRecoverRun(record.Run), "ordinary cleanup must stay protected")
	record.Run.Stages[0].At = time.Now().Add(-stalledCleanupTimeout - time.Second).Format(time.RFC3339Nano)
	require.True(t, canRecoverRun(record.Run), "a stalled cleanup must be recoverable")
	raw, err = json.Marshal(record)
	require.NoError(t, err)
	_, err = db.Exec("UPDATE runInstances SET record=? WHERE instance=?", raw, instance)
	require.NoError(t, err)
	before, err := s.GetRunControlState(ctx, connect.NewRequest(&pb.StateQuery{}))
	require.NoError(t, err)
	require.Contains(t, before.Msg.Actions, "restart")
	_, err = db.ExecContext(ctx, "UPDATE gdcs SET restart_ssh_host='cleanup-host' WHERE id=?", gdc)
	require.NoError(t, err)
	accepted, err := s.RestartServices(ctx, req)
	require.NoError(t, err)
	restartID = accepted.Msg.OperationId
	during, err := s.snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, "restarting", during.Phase)
	require.Empty(t, during.Actions)
	require.Equal(t, "cleanup-host", during.LatestOperation.RestartTargets[0].Host)
	s.restartRemote = func(_ context.Context, host, _ string) (string, error) {
		if host != "cleanup-host" {
			return "", fmt.Errorf("unexpected SSH host %s", host)
		}
		w.reboot()
		return "", nil
	}
	require.NoError(t, s.advance(ctx))
	op, err := s.GetOperation(ctx, connect.NewRequest(&pb.OperationQuery{RequestId: restartID}))
	require.NoError(t, err)
	require.Equal(t, "succeeded", op.Msg.Outcome)
	var states []string
	for _, ev := range op.Msg.RestartEvents {
		states = append(states, ev.State)
		require.NotEmpty(t, ev.At)
	}
	require.Equal(t, []string{"queued", "restarting", "ready"}, states)
	require.NoError(t, s.advance(ctx))
	after, err := s.snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, "idle", after.Phase)
	run, err := readRun(ctx, db, instance)
	require.NoError(t, err)
	require.Equal(t, "failed", run.Run.Phase)
}
