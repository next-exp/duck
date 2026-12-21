package main

import (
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
)

func TestPrepareSipmReadoutInvalid(t *testing.T) {
	feb := &pb.SipmFeb{ChannelMask: "AAAAAAAAAAAAAAAA"}
	for _, febs := range [][]*pb.SipmFeb{
		{nil}, {feb, feb}, {{FebId: 56, ChannelMask: feb.ChannelMask}}, {{ChannelMask: ""}}, {{ChannelMask: "0x00000000000001"}}, {{ChannelMask: "000000000000000G"}}, {{ChannelMask: "00000000000000000"}},
	} {
		s := &DuckAPIServer{}
		_, err := s.PrepareRun(t.Context(), connect.NewRequest(&pb.PrepareRequest{RequestId: uuid.NewString(), ExpectedIdleRevision: uuid.NewString(), SipmReadout: &pb.SipmReadout{Febs: febs}}))
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	}
}

func TestSipmReadoutRetry(t *testing.T) {
	canonical := &pb.SipmReadout{Febs: []*pb.SipmFeb{{ChannelMask: "0000000000000000"}, {FebId: 1, ChannelMask: "00000000000000AB"}}}
	reordered := &pb.SipmReadout{Febs: []*pb.SipmFeb{{FebId: 1, ChannelMask: "00000000000000ab"}, {ChannelMask: "0000000000000000"}}}
	for _, tc := range []struct {
		name, source  string
		stored, retry *pb.SipmReadout
		conflict      bool
	}{
		{"reordered", routingRequest, canonical, reordered, false},
		{"different masks", routingRequest, canonical, &pb.SipmReadout{Febs: []*pb.SipmFeb{{ChannelMask: "FFFFFFFFFFFFFFFF"}}}, true},
		{"omission", routingRequest, &pb.SipmReadout{}, nil, true},
		{"new explicit", "", nil, canonical, true},
		{"standalone", "", nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			s := &DuckAPIServer{historyDB: db}
			id, pre, instance := uuid.NewString(), uuid.NewString(), uuid.NewString()
			run := &pb.Acquisition{RunInstanceId: instance, Phase: "stopped", SipmReadout: tc.stored, SipmReadoutSource: tc.source}
			original, err := json.Marshal(&runRecord{Run: run})
			require.NoError(t, err)
			op, err := json.Marshal(&pb.RunOperation{RequestId: id, Action: "prepare", RunInstanceId: instance})
			require.NoError(t, err)
			mock.ExpectBegin()
			mock.ExpectQuery("SELECT revision,active_instance,latest_request FROM runControl").WillReturnRows(sqlmock.NewRows([]string{"revision", "active_instance", "latest_request"}).AddRow(uuid.NewString(), "", ""))
			mock.ExpectQuery("SELECT record,precondition_id FROM runOperations").WithArgs(id).WillReturnRows(sqlmock.NewRows([]string{"record", "precondition_id"}).AddRow(op, pre))
			mock.ExpectQuery("SELECT record FROM runInstances").WithArgs(instance).WillReturnRows(sqlmock.NewRows([]string{"record"}).AddRow(original))
			mock.ExpectRollback()
			reply, err := s.PrepareRun(t.Context(), connect.NewRequest(&pb.PrepareRequest{RequestId: id, ExpectedIdleRevision: pre, SipmReadout: tc.retry}))
			if tc.conflict {
				require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
			} else {
				require.NoError(t, err)
				require.Equal(t, instance, reply.Msg.RunInstanceId)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestSipmReadoutWorkerAcknowledgement(t *testing.T) {
	routing := &pb.TriggerRouting{Trg0Codes: []uint32{3}, Trg1Codes: []uint32{1}, Trg2Codes: []uint32{9}}
	table, err := duck.CompileTriggerRouting(routing)
	require.NoError(t, err)
	layout := &pb.SipmReadout{Febs: []*pb.SipmFeb{{ChannelMask: "0000000000000001"}}}
	wire, err := duck.CompileSipmReadout(layout)
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		ack  *worker.SipmReadout
		want string
	}{
		{"unsupported", nil, "failing"},
		{"different", &worker.SipmReadout{}, "failing"},
		{"confirmed", wire, "ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := &worker.WorkerObservation{Slot: uuid.NewString(), RunInstanceId: uuid.NewString(), ConfigurationRevision: "v1", Name: "gdc1", Role: "gdc", State: "RUNNING", ReadyComponents: []string{duck.GDCDecoder, duck.GDCDecodedWriters}, TriggerDestinations: table, SipmReadout: tc.ack}
			_, handler := controlconnect.NewLifecycleWorkerV2Handler(routingWorker{response: obs})
			srv := httptest.NewServer(handler)
			defer srv.Close()
			run := &pb.Acquisition{RunInstanceId: obs.RunInstanceId, ConfigurationRevision: obs.ConfigurationRevision, Phase: "preparing", CreatedAt: timestamp(), TriggerRouting: routing, SipmReadout: layout, Services: []*pb.ServiceObservation{{Role: obs.Role, Name: obs.Name, Requirements: obs.ReadyComponents}}}
			r := &runRecord{Run: run, Workers: []workerTarget{{Slot: obs.Slot, Address: srv.URL}}}
			phase, _ := r.reconcile(t.Context())
			require.Equal(t, tc.want, phase, run.Detail)
			if tc.want == "failing" {
				require.Contains(t, run.Detail, "did not confirm the reserved SiPM readout")
			}
		})
	}
}
