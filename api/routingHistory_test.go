package main

import (
	"context"
	"encoding/json"
	"testing"

	"connectrpc.com/connect"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	"github.com/jmbenlloch/next_duck/rpc/api/apiconnect"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestGetRunRoutingHistory(t *testing.T) {
	require.Equal(t, readRole, rolesByProcedure[apiconnect.RunLifecycleV2GetRunRoutingHistoryProcedure])
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	s := &DuckAPIServer{historyDB: db}
	query := func(n int32) (*connect.Response[pb.GetRunRoutingHistoryResponse], error) {
		return s.GetRunRoutingHistory(context.Background(), connect.NewRequest(&pb.GetRunRoutingHistoryRequest{RunNumber: n}))
	}
	for _, n := range []int32{-1, 0} {
		_, err := query(n)
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	}
	const sqlPattern = "SELECT instance, run_number, .* FROM runInstances WHERE run_number = \\? ORDER BY .* DESC, instance DESC LIMIT 20"
	cols := []string{"instance", "run_number", "phase", "created", "routing", "source", "readout", "readout_source", "links", "links_source"}
	mock.ExpectQuery(sqlPattern).WithArgs(123).WillReturnRows(sqlmock.NewRows(cols)).RowsWillBeClosed()
	empty, err := query(123)
	require.NoError(t, err)
	require.Empty(t, empty.Msg.Runs)

	recent := &pb.Acquisition{RunInstanceId: uuid.NewString(), RunNumber: 42, Phase: "stopped", CreatedAt: "2026-12-10T09:00:00.1Z", TriggerRouting: &pb.TriggerRouting{Trg0Codes: []uint32{3}, Trg1Codes: []uint32{1}, Trg2Codes: []uint32{9}}, TriggerRoutingSource: routingRequest}
	recent.SipmReadout = &pb.SipmReadout{Febs: []*pb.SipmFeb{{FebId: 0, ChannelMask: "0000000000000001"}}}
	recent.SipmReadoutSource = routingRequest
	recent.TriggerLinks = []*pb.TriggerLink{{Sum: true}, {HighGainMask: 256}, {}, {}}
	recent.TriggerLinksSource = routingRequest
	links, err := json.Marshal(recent.TriggerLinks)
	require.NoError(t, err)
	readout, err := json.Marshal(recent.SipmReadout)
	require.NoError(t, err)
	old := &pb.Acquisition{RunInstanceId: uuid.NewString(), RunNumber: 42, Phase: "aborted", CreatedAt: "2026-12-10T09:00:00Z"}
	wire, err := json.Marshal(recent.TriggerRouting)
	require.NoError(t, err)
	mock.ExpectQuery(sqlPattern).WithArgs(42).WillReturnRows(sqlmock.NewRows(cols).
		AddRow(recent.RunInstanceId, 42, recent.Phase, recent.CreatedAt, wire, recent.TriggerRoutingSource, readout, recent.SipmReadoutSource, links, recent.TriggerLinksSource).
		AddRow(old.RunInstanceId, 42, old.Phase, old.CreatedAt, nil, "", nil, "", nil, "")).RowsWillBeClosed()
	history, err := query(42)
	require.NoError(t, err)
	require.Len(t, history.Msg.Runs, 2)
	require.True(t, proto.Equal(recent, history.Msg.Runs[0]))
	require.True(t, proto.Equal(old, history.Msg.Runs[1]))
	require.NoError(t, mock.ExpectationsWereMet())
}
