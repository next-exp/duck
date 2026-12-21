package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestSipmReadoutFreeze(t *testing.T) {
	t.Setenv(sipmFileEnv, "")
	c := duck.Configuration{GDCs: []duck.GDCConfiguration{{Enabled: true, Decode: true}}, Decoder: duck.DecoderConfiguration{ReadSiPMs: true, WriteData: true, NoDB: true}}
	run := &pb.Acquisition{RunNumber: 42}
	require.ErrorContains(t, freezeSipmReadout(t.Context(), run, c, nil), "mapping database")
	require.NoError(t, freezeSipmReadout(t.Context(), run, c, &pb.SipmReadout{}))
	require.NotNil(t, run.SipmReadout)
	require.Equal(t, routingRequest, run.SipmReadoutSource)
	for _, skip := range []func(*duck.Configuration){
		func(c *duck.Configuration) { c.Decoder.ReadSiPMs = false },
		func(c *duck.Configuration) { c.Decoder.WriteData = false },
		func(c *duck.Configuration) { c.Decoder.NoDB = false },
		func(c *duck.Configuration) { c.GDCs = nil },
		func(c *duck.Configuration) { c.GDCs = []duck.GDCConfiguration{{Decode: true}, {Enabled: true}} },
	} {
		run = &pb.Acquisition{RunNumber: 42}
		copy := c
		skip(&copy)
		require.NoError(t, freezeSipmReadout(t.Context(), run, copy, nil))
		require.Nil(t, run.SipmReadout)
		require.Empty(t, run.SipmReadoutSource)
	}
}

func TestSavedSipmReadout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "febs.json")
	t.Setenv(sipmFileEnv, path)
	c := duck.Configuration{GDCs: []duck.GDCConfiguration{{Enabled: true, Decode: true}}, Decoder: duck.DecoderConfiguration{ReadSiPMs: true, WriteData: true, NoDB: true}}
	run := &pb.Acquisition{RunNumber: 616}
	require.ErrorContains(t, freezeSipmReadout(t.Context(), run, c, nil), sipmFileEnv)
	const valid = `{"febs":[{"febId":12,"channelMask":"800000000000000a"},{"febId":0,"channelMask":"0000000000000000"}]}`
	for _, invalid := range []string{
		"{}", "null", valid + valid, strings.Repeat(" ", 16<<10) + valid,
		`{"febs":[{"channelMask":"FFFFFFFFFFFFFFFF"}]}`,
		`{"febs":[{"febId":1}]}`, `{"febs":[null]}`, `{"febs":[],"typo":1}`,
	} {
		require.NoError(t, os.WriteFile(path, []byte(invalid), 0600))
		require.ErrorContains(t, freezeSipmReadout(t.Context(), run, c, nil), sipmFileEnv)
	}
	require.NoError(t, freezeSipmReadout(t.Context(), run, c, &pb.SipmReadout{}))
	require.Equal(t, routingRequest, run.SipmReadoutSource)
	require.NoError(t, os.WriteFile(path, []byte(valid), 0600))
	require.NoError(t, freezeSipmReadout(t.Context(), run, c, nil))
	require.Equal(t, sipmSavedSource, run.SipmReadoutSource)
	require.Len(t, run.SipmReadout.Febs, 2)
	require.Equal(t, uint32(12), run.SipmReadout.Febs[1].FebId)
	require.Equal(t, "800000000000000A", run.SipmReadout.Febs[1].ChannelMask)
}

func TestReadSipmMapping(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	rows := func() *sqlmock.Rows { return sqlmock.NewRows([]string{"SensorID", "ElecID"}) }
	complete := rows()
	for ch := 63; ch >= 0; ch-- {
		complete.AddRow(ch+100, 56000+ch).AddRow(ch, 1000+ch)
	}
	for _, tc := range []struct {
		name    string
		rows    *sqlmock.Rows
		problem string
	}{
		{"two FEBs", complete, ""},
		{"missing", rows(), "no SiPM mapping"},
		{"no electronics", rows().AddRow(1, nil), "invalid or missing"},
		{"duplicate sensor", rows().AddRow(1, 1000).AddRow(1, 1001), "duplicate SiPM sensor"},
		{"duplicate channel", rows().AddRow(1, 1000).AddRow(2, 1000), "duplicate SiPM electronics"},
		{"partial FEB", rows().AddRow(1, 1001), "all 64 channels"},
		{"channel out of range", rows().AddRow(1, 1064), "invalid SiPM electronics"},
		{"FEB too high", rows().AddRow(1, 57001), "invalid SiPM electronics"},
		{"FEB too low", rows().AddRow(1, 62), "invalid SiPM electronics"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock.ExpectQuery("SELECT cp.SensorID, cm.ElecID FROM ChannelPosition .* JOIN ChannelMapping .* LIMIT 3585").WithArgs(59, 59, 59, 59).WillReturnRows(tc.rows).RowsWillBeClosed()
			got, err := readSipmMapping(t.Context(), db, 59)
			if tc.problem != "" {
				require.ErrorContains(t, err, tc.problem)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			expected := &pb.SipmReadout{Febs: []*pb.SipmFeb{{FebId: 0, ChannelMask: "FFFFFFFFFFFFFFFF"}, {FebId: 55, ChannelMask: "FFFFFFFFFFFFFFFF"}}}
			require.True(t, proto.Equal(expected, got))
		})
	}
	require.NoError(t, mock.ExpectationsWereMet())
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
		{"new explicit", sipmMappingSource, canonical, canonical, true},
		{"mapping frozen", sipmMappingSource, canonical, nil, false},
		{"saved layout frozen", sipmSavedSource, canonical, nil, false},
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
