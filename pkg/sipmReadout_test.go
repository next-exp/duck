package duck

import (
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	api "github.com/jmbenlloch/next_duck/rpc/api"
	pb "github.com/jmbenlloch/next_duck/rpc/control"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestSipmReadoutMaskAndAcknowledgement(t *testing.T) {
	layout, err := CompileSipmReadout(&api.SipmReadout{Febs: []*api.SipmFeb{
		{FebId: 55, ChannelMask: "8000000000000001"},
		{FebId: 0, ChannelMask: "00000000000000a0"},
		{FebId: 1, ChannelMask: "0000000000000000"},
	}})
	require.NoError(t, err)
	require.Len(t, layout.Febs, 3)
	require.Equal(t, uint32(0), layout.Febs[0].FebId)
	require.Equal(t, uint32(1), layout.Febs[1].FebId)
	require.Zero(t, layout.Febs[1].ChannelMask)
	ctx := t.Context()
	var attempt *WorkerAttempt
	w := &WorkerLifecycle{State: func() StateType { return INITIALIZED }, Start: func(a *WorkerAttempt) error { attempt = a; return nil }, Statistics: func() *pb.RunStatisticsReply { return &pb.RunStatisticsReply{} }}
	idle, err := w.Inspect(ctx, nil)
	require.NoError(t, err)
	cmd := &pb.WorkerCommand{Slot: idle.Msg.Slot, RunInstanceId: uuid.NewString(), RunNumber: 1, ConfigurationRevision: "v1", SipmReadout: layout}
	starting, err := w.Prepare(ctx, connect.NewRequest(cmd))
	require.NoError(t, err)
	require.Nil(t, starting.Msg.SipmReadout)
	ids, err := attempt.SipmReadout()
	require.NoError(t, err)
	require.Equal(t, []uint16{1005, 1007, 56000, 56063}, ids)
	ready, err := w.Inspect(ctx, nil)
	require.NoError(t, err)
	require.True(t, proto.Equal(layout, ready.Msg.SipmReadout))
	changed := proto.CloneOf(cmd)
	changed.SipmReadout.Febs[0].ChannelMask = 1
	_, err = w.Prepare(ctx, connect.NewRequest(changed))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
}

func TestSipmReadoutAbsentEmptyAndInvalid(t *testing.T) {
	for _, a := range []*WorkerAttempt{nil, {}, {Command: &pb.WorkerCommand{}}} {
		ids, err := a.SipmReadout()
		require.NoError(t, err)
		require.Nil(t, ids)
	}
	for _, febs := range [][]*pb.SipmFeb{nil, {{FebId: 1, ChannelMask: 0}}} {
		a := &WorkerAttempt{Command: &pb.WorkerCommand{SipmReadout: &pb.SipmReadout{Febs: febs}}}
		ids, err := a.SipmReadout()
		require.NoError(t, err)
		require.NotNil(t, ids)
		require.Empty(t, ids)
		require.NotNil(t, a.sipmReadout)
	}
	for _, febs := range [][]*pb.SipmFeb{{nil}, {{FebId: 56}}, {{FebId: 1}, {FebId: 0}}, {{FebId: 0}, {FebId: 0}}} {
		a := &WorkerAttempt{Command: &pb.WorkerCommand{SipmReadout: &pb.SipmReadout{Febs: febs}}}
		_, err := a.SipmReadout()
		require.Error(t, err)
		require.Nil(t, a.sipmReadout)
	}
}
