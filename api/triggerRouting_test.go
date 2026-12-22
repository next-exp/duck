package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	duck "github.com/jmbenlloch/next_duck/pkg"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	worker "github.com/jmbenlloch/next_duck/rpc/control"
	"github.com/jmbenlloch/next_duck/rpc/control/controlconnect"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestPrepareRejectsInvalidTriggerRoutingBeforeReservation(t *testing.T) {
	for _, routes := range []*pb.TriggerRouting{
		{},
		{Trg0Codes: []uint32{0, 0}},
		{Trg1Codes: []uint32{9}, Trg2Codes: []uint32{9}},
		{Trg2Codes: []uint32{16}},
	} {
		s := &DuckAPIServer{}
		_, err := s.PrepareRun(context.Background(), connect.NewRequest(&pb.PrepareRequest{RequestId: uuid.NewString(), ExpectedIdleRevision: uuid.NewString(), TriggerRouting: routes}))
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	}
}

func TestTriggerRoutingSnapshotAndRetry(t *testing.T) {
	ctx := context.Background()
	explicit := &pb.TriggerRouting{Trg0Codes: []uint32{0, 3}, Trg1Codes: []uint32{1}, Trg2Codes: []uint32{9}}
	reordered := &pb.TriggerRouting{Trg0Codes: []uint32{3, 0}, Trg1Codes: []uint32{1}, Trg2Codes: []uint32{9}}
	saved := duck.DecoderConfiguration{SplitTrigger: true, TrgCode1: 1, TrgCode2: 9}
	for _, tc := range []struct {
		name           string
		source         string
		initial, retry *pb.TriggerRouting
		conflict       bool
	}{
		{"same codes in different order", routingRequest, explicit, reordered, false},
		{"different codes", routingRequest, explicit, saved.DefaultTriggerRouting(), true},
		{"explicit to omitted", routingRequest, saved.DefaultTriggerRouting(), nil, true},
		{"omitted to explicit", routingDefaults, nil, saved.DefaultTriggerRouting(), true},
		{"omitted retry uses original instance", routingDefaults, nil, nil, false},
		{"pre-routing history", "", nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			s := &DuckAPIServer{historyDB: db}
			id, pre, instance := uuid.NewString(), uuid.NewString(), uuid.NewString()
			run := &pb.Acquisition{RunInstanceId: instance, Phase: "stopped"}
			if tc.source != "" {
				require.NoError(t, freezeTriggerRouting(run, saved, tc.initial))
			}
			original, err := json.Marshal(&runRecord{Run: run})
			require.NoError(t, err)
			operation, err := json.Marshal(&pb.RunOperation{RequestId: id, Action: "prepare", RunInstanceId: instance})
			require.NoError(t, err)
			lookup := func() {
				mock.ExpectQuery("SELECT record FROM runInstances").WithArgs(instance).WillReturnRows(sqlmock.NewRows([]string{"record"}).AddRow(original))
			}
			// The original run is already complete and the current revision changed.
			// No configuration lookup should occur during replay or history retrieval.
			mock.ExpectBegin()
			mock.ExpectQuery("SELECT revision,active_instance,latest_request FROM runControl").WillReturnRows(sqlmock.NewRows([]string{"revision", "active_instance", "latest_request"}).AddRow(uuid.NewString(), "", ""))
			mock.ExpectQuery("SELECT record,precondition_id FROM runOperations").WithArgs(id).WillReturnRows(sqlmock.NewRows([]string{"record", "precondition_id"}).AddRow(operation, pre))
			lookup()
			mock.ExpectRollback()
			op, err := s.PrepareRun(ctx, connect.NewRequest(&pb.PrepareRequest{RequestId: id, ExpectedIdleRevision: pre, TriggerRouting: tc.retry}))
			if tc.conflict {
				require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
			} else {
				require.NoError(t, err)
				require.Equal(t, instance, op.Msg.RunInstanceId)
			}
			lookup()
			history, err := s.GetRunInstance(ctx, connect.NewRequest(&pb.InstanceQuery{RunInstanceId: instance}))
			require.NoError(t, err)
			require.Equal(t, tc.source, history.Msg.TriggerRoutingSource)
			expected := tc.initial
			if tc.source == routingDefaults {
				expected = saved.DefaultTriggerRouting()
			}
			require.True(t, proto.Equal(expected, history.Msg.TriggerRouting))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

type routingWorker struct {
	controlconnect.UnimplementedLifecycleWorkerV2Handler
	response *worker.WorkerObservation
}

func (w routingWorker) Prepare(_ context.Context, q *connect.Request[worker.WorkerCommand]) (*connect.Response[worker.WorkerObservation], error) {
	if len(q.Msg.TriggerDestinations) != 16 || q.Msg.TriggerDestinations[3] != 0 || q.Msg.TriggerDestinations[1] != 1 || q.Msg.TriggerDestinations[9] != 2 {
		return nil, conflict("missing worker routing")
	}
	return connect.NewResponse(w.response), nil
}
func (w routingWorker) Inspect(context.Context, *connect.Request[worker.InspectRequest]) (*connect.Response[worker.WorkerObservation], error) {
	return connect.NewResponse(w.response), nil
}

func TestDecodingGDCMustConfirmExactTriggerRouting(t *testing.T) {
	routing := &pb.TriggerRouting{Trg0Codes: []uint32{3}, Trg1Codes: []uint32{1}, Trg2Codes: []uint32{9}}
	table, err := duck.CompileTriggerRouting(routing)
	require.NoError(t, err)
	for _, tc := range []struct {
		name         string
		destinations []int32
		phase, want  string
	}{
		{"legacy worker", nil, "preparing", "failing"},
		{"wrong mapping", make([]int32, 16), "preparing", "failing"},
		{"confirmed", table, "preparing", "ready"},
		{"lost confirmation", nil, "ready", "failing"},
		{"handoff", table, "ready", "ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := &worker.WorkerObservation{Slot: uuid.NewString(), RunInstanceId: uuid.NewString(), ConfigurationRevision: "v1", Name: "gdc1", Role: "gdc", State: "RUNNING", ReadyComponents: []string{duck.GDCDecoder, duck.GDCDecodedWriters}, TriggerDestinations: tc.destinations}
			_, handler := controlconnect.NewLifecycleWorkerV2Handler(routingWorker{response: obs})
			srv := httptest.NewServer(handler)
			defer srv.Close()
			run := &pb.Acquisition{RunInstanceId: obs.RunInstanceId, ConfigurationRevision: obs.ConfigurationRevision, Phase: tc.phase, CreatedAt: timestamp(), TriggerRouting: routing, Services: []*pb.ServiceObservation{{Role: obs.Role, Name: obs.Name, Requirements: obs.ReadyComponents}}}
			r := &runRecord{Run: run, Workers: []workerTarget{{Slot: obs.Slot, Address: srv.URL}}}
			phase, _ := r.reconcile(t.Context())
			require.Equal(t, tc.want, phase, run.Detail)
			if tc.want == "failing" {
				require.Contains(t, run.Detail, "did not confirm the reserved trigger routing")
			}
		})
	}
}

func (w routingWorker) Release(context.Context, *connect.Request[worker.WorkerCommand]) (*connect.Response[worker.WorkerObservation], error) {
	return connect.NewResponse(w.response), nil
}

func TestFinalWriterFailureDuringStop(t *testing.T) {
	for _, tc := range []struct{ state, detail, phase string }{
		{"INITIALIZED", "", "stopped"},
		{"STOPPING", "failed to write subrun", "failing"},
		{"INITIALIZED", "failed to close subrun", "failed"},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			obs := &worker.WorkerObservation{Slot: uuid.NewString(), RunInstanceId: uuid.NewString(), ConfigurationRevision: "v1", Name: "gdc1", Role: "gdc", State: tc.state, Detail: tc.detail}
			_, handler := controlconnect.NewLifecycleWorkerV2Handler(routingWorker{response: obs})
			srv := httptest.NewServer(handler)
			defer srv.Close()
			run := &pb.Acquisition{RunInstanceId: obs.RunInstanceId, ConfigurationRevision: obs.ConfigurationRevision, Phase: "stopping", Services: []*pb.ServiceObservation{{Role: obs.Role, Name: obs.Name}}}
			r := &runRecord{Run: run, Workers: []workerTarget{{Slot: obs.Slot, Address: srv.URL}}}
			phase, _ := r.reconcile(t.Context())
			require.Equal(t, tc.phase, phase)
			if tc.detail != "" {
				require.Equal(t, "gdc1: "+tc.detail, run.Detail)
			}
		})
	}
}
