package duck

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	pb "github.com/jmbenlloch/next_duck/rpc/control"
	"github.com/stretchr/testify/require"
)

func TestWorkerFencesDelayedCommandsAndReboot(t *testing.T) {
	ctx := context.Background()
	state := INITIALIZED
	starts, stops := 0, 0
	makeWorker := func() *WorkerLifecycle {
		return &WorkerLifecycle{State: func() StateType { return state }, Start: func(*WorkerAttempt) error { starts++; state = RUNNING; return nil }, Stop: func() error { stops++; state = INITIALIZED; return nil }, Statistics: func() *pb.RunStatisticsReply { return &pb.RunStatisticsReply{Events: 17} }}
	}
	w := makeWorker()
	command := func() *connect.Request[pb.WorkerCommand] {
		o, err := w.Inspect(ctx, nil)
		require.NoError(t, err)
		return connect.NewRequest(&pb.WorkerCommand{Slot: o.Msg.Slot, RunInstanceId: uuid.NewString(), RunNumber: 1, ConfigurationRevision: "revision"})
	}
	a := command()
	_, err := w.Release(ctx, a)
	require.NoError(t, err)
	_, err = w.Prepare(ctx, a)
	require.Error(t, err)
	a = command()
	_, err = w.Prepare(ctx, a)
	require.NoError(t, err)
	_, err = w.Prepare(ctx, a)
	require.NoError(t, err)
	require.Equal(t, 1, starts)
	_, err = w.Release(ctx, a)
	require.NoError(t, err)
	saved, err := w.Release(ctx, a)
	require.NoError(t, err)
	require.Equal(t, int64(17), saved.Msg.Events)
	b := command()
	_, err = w.Prepare(ctx, b)
	require.NoError(t, err)
	_, err = w.Release(ctx, a)
	require.NoError(t, err)
	require.Equal(t, 1, stops)
	require.Error(t, w.Legacy(func() error { t.Fatal("unconditional command reached owned run"); return nil }))
	state = INITIALIZED
	w = makeWorker()
	_, err = w.Prepare(ctx, b)
	require.Error(t, err)
	_, err = w.Release(ctx, b)
	require.Error(t, err)
	require.Equal(t, 2, starts)
	require.Equal(t, 1, stops)
}
