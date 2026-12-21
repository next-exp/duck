package duck

import (
	"context"
	"slices"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	api "github.com/jmbenlloch/next_duck/rpc/api"
	pb "github.com/jmbenlloch/next_duck/rpc/control"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestTriggerRoutingDefaultsAndExplicitOverride(t *testing.T) {
	var legacy *WorkerAttempt
	c := Configuration{}
	got, err := legacy.TriggerDestinations(c)
	require.NoError(t, err)
	require.Equal(t, [16]int{}, got)

	c.Decoder = DecoderConfiguration{SplitTrigger: true, TrgCode1: 1, TrgCode2: 9}
	got, err = legacy.TriggerDestinations(c)
	require.NoError(t, err)
	require.Equal(t, [16]int{-1, 1, -1, -1, -1, -1, -1, -1, -1, 2, -1, -1, -1, -1, -1, -1}, got)
	c.Decoder.TrgCode2 = 1
	_, err = legacy.TriggerDestinations(c)
	require.Error(t, err)

	wire, err := CompileTriggerRouting(&api.TriggerRouting{Trg0Codes: []uint32{0, 3}, Trg1Codes: []uint32{1, 15}, Trg2Codes: []uint32{9}})
	require.NoError(t, err)
	a := &WorkerAttempt{Command: &pb.WorkerCommand{TriggerDestinations: wire}}
	got, err = a.TriggerDestinations(c)
	require.NoError(t, err)
	require.Equal(t, [16]int{0, 1, -1, 0, -1, -1, -1, -1, -1, 2, -1, -1, -1, -1, -1, 1}, got)
	require.Equal(t, wire, a.destinations)
}

func TestTriggerDestinationsRejectInvalidCommand(t *testing.T) {
	empty := make([]int32, 16)
	for i := range empty {
		empty[i] = -1
	}
	for _, wire := range [][]int32{{1}, empty, append(slices.Clone(empty[1:]), -2), append(slices.Clone(empty[1:]), 3)} {
		a := &WorkerAttempt{Command: &pb.WorkerCommand{TriggerDestinations: wire}}
		_, err := a.TriggerDestinations(Configuration{})
		require.Error(t, err)
		require.Empty(t, a.destinations)
	}
}

func TestTriggerRoutingAcknowledgementAndRetry(t *testing.T) {
	ctx := context.Background()
	var attempt *WorkerAttempt
	w := &WorkerLifecycle{State: func() StateType { return INITIALIZED }, Start: func(a *WorkerAttempt) error { attempt = a; return nil }, Statistics: func() *pb.RunStatisticsReply { return &pb.RunStatisticsReply{} }}
	idle, err := w.Inspect(ctx, nil)
	require.NoError(t, err)
	cmd := &pb.WorkerCommand{Slot: idle.Msg.Slot, RunInstanceId: uuid.NewString(), RunNumber: 1, ConfigurationRevision: "revision", TriggerDestinations: make([]int32, 16)}
	starting, err := w.Prepare(ctx, connect.NewRequest(cmd))
	require.NoError(t, err)
	require.Empty(t, starting.Msg.TriggerDestinations, "wait for decoder to apply routing")
	_, err = attempt.TriggerDestinations(Configuration{})
	require.NoError(t, err)
	ready, err := w.Prepare(ctx, connect.NewRequest(proto.CloneOf(cmd)))
	require.NoError(t, err)
	require.Equal(t, cmd.TriggerDestinations, ready.Msg.TriggerDestinations)
	changed := proto.CloneOf(cmd)
	changed.TriggerDestinations[3] = 2
	_, err = w.Prepare(ctx, connect.NewRequest(changed))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
}
