package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	worker "github.com/jmbenlloch/next_duck/rpc/control"
	"github.com/jmbenlloch/next_duck/rpc/control/controlconnect"
	"github.com/stretchr/testify/require"
)

func TestRunHeartbeatDue(t *testing.T) {
	now := time.Now().UTC()
	at := func(offset time.Duration) string { return now.Add(offset).Format(time.RFC3339Nano) }
	require.False(t, runHeartbeatDue(at(-30*time.Second+time.Nanosecond), now))
	require.True(t, runHeartbeatDue(at(-30*time.Second), now))
	require.True(t, runHeartbeatDue(at(time.Second), now))
	require.True(t, runHeartbeatDue("", now))
	require.True(t, runHeartbeatDue("invalid", now))
}

type checkpointWorker struct {
	controlconnect.UnimplementedLifecycleWorkerV2Handler
	observation *worker.WorkerObservation
	checks      atomic.Int32
}

func (w *checkpointWorker) Inspect(context.Context, *connect.Request[worker.InspectRequest]) (*connect.Response[worker.WorkerObservation], error) {
	w.checks.Add(1)
	return connect.NewResponse(w.observation), nil
}

func (w *checkpointWorker) Release(context.Context, *connect.Request[worker.WorkerCommand]) (*connect.Response[worker.WorkerObservation], error) {
	return connect.NewResponse(w.observation), nil
}

func serveCheckpointWorker(t *testing.T, w *checkpointWorker) string {
	t.Helper()
	_, handler := controlconnect.NewLifecycleWorkerV2Handler(w)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL
}

func TestAdvanceRunPersistence(t *testing.T) {
	for _, tt := range []struct {
		name       string
		age        time.Duration
		components []string
		wantWrite  bool
	}{
		{"fresh observation and live counters only", time.Second, []string{"listener"}, false},
		{"heartbeat", time.Minute, []string{"listener"}, true},
		{"component added", time.Second, []string{"listener", "writer"}, true},
		{"component removed without a new stage", time.Second, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()
			id, slot := uuid.NewString(), uuid.NewString()
			w := &checkpointWorker{observation: &worker.WorkerObservation{
				Name: "gdc1", Role: "gdc", State: "RUNNING", Slot: slot, RunInstanceId: id,
				ConfigurationRevision: "config", ReadyComponents: tt.components, Events: 42, Bytes: 100,
			}}
			last := time.Now().UTC().Add(-tt.age).Format(time.RFC3339Nano)
			record, err := json.Marshal(runRecord{
				Run: &pb.Acquisition{
					RunInstanceId: id, Phase: "acquiring", ConfigurationRevision: "config", UpdatedAt: last,
					Services: []*pb.ServiceObservation{{
						Name: "gdc1", Role: "gdc", State: "RUNNING", RunInstanceId: id,
						ConfigurationRevision: "config", ReadyComponents: []string{"listener"}, ObservedAt: last,
					}},
				},
				Workers: []workerTarget{{Address: serveCheckpointWorker(t, w), Slot: slot}},
			})
			require.NoError(t, err)
			mock.ExpectBegin()
			mock.ExpectQuery("SELECT revision,active_instance,latest_request FROM runControl WHERE id=1 FOR UPDATE").
				WillReturnRows(sqlmock.NewRows([]string{"revision", "active_instance", "latest_request"}).AddRow("rev", id, ""))
			mock.ExpectQuery("SELECT record FROM runInstances WHERE instance=?").WithArgs(id).
				WillReturnRows(sqlmock.NewRows([]string{"record"}).AddRow(record))
			if tt.wantWrite {
				mock.ExpectExec("UPDATE runInstances SET record=? WHERE instance=?").WithArgs(sqlmock.AnyArg(), id).
					WillReturnResult(sqlmock.NewResult(0, 1))
			}
			mock.ExpectCommit()
			s := &DuckAPIServer{historyDB: db}
			require.NoError(t, s.advance(t.Context()))
			require.Equal(t, int32(1), w.checks.Load())
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestPartialReleaseIsProgressEvenWhenStateUnchanged(t *testing.T) {
	id, slot := uuid.NewString(), uuid.NewString()
	w := &checkpointWorker{observation: &worker.WorkerObservation{
		Name: "ldc1", Role: "ldc", State: "INITIALIZED", Slot: slot, RunInstanceId: id,
		Events: 42, Bytes: 100, Errors: 2,
	}}
	// The GDC must wait for the LDC, so this pass cannot change the run phase.
	r := runRecord{
		Run: &pb.Acquisition{RunInstanceId: id, Phase: "stopping", Services: []*pb.ServiceObservation{
			{Name: "ldc1", Role: "ldc", State: "INITIALIZED", RunInstanceId: id},
			{Name: "gdc1", Role: "gdc", State: "RUNNING", RunInstanceId: id},
		}},
		Workers: []workerTarget{{Address: serveCheckpointWorker(t, w), Slot: slot}, {Slot: uuid.NewString()}},
	}
	phase, changed := r.reconcile(t.Context())
	require.Equal(t, "stopping", phase)
	require.True(t, changed)
	require.Empty(t, r.Run.Stages)
	require.True(t, r.Workers[0].Released)
	require.False(t, r.Workers[1].Released)
	s := r.Run.Services[0]
	require.True(t, s.StatisticsAvailable)
	require.Equal(t, int64(42), s.Events)
	require.Equal(t, int64(100), s.Bytes)
	require.Equal(t, int64(2), s.Errors)
}
