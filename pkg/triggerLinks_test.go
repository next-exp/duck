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

func TestTriggerLinksWorker(t *testing.T) {
	for _, bad := range [][]*pb.TriggerLink{{{}}, {{}, {}, nil, {}}, {{}, {}, {}, {HighGainMask: 4096}}} {
		a := &WorkerAttempt{Command: &pb.WorkerCommand{TriggerLinks: bad}}
		_, err := a.AcceptTriggerLinks()
		require.Error(t, err)
		require.Empty(t, a.triggerLinks)
	}
	links, err := CompileTriggerLinks([]*api.TriggerLink{{Sum: true}, {HighGainMask: 4095}, {}, {}})
	require.NoError(t, err)
	require.Len(t, links, 4)
	require.True(t, links[0].Sum)
	require.Equal(t, uint32(4095), links[1].HighGainMask)
	var attempt *WorkerAttempt
	w := &WorkerLifecycle{State: func() StateType { return INITIALIZED }, Start: func(a *WorkerAttempt) error { attempt = a; return nil }, Statistics: func() *pb.RunStatisticsReply { return &pb.RunStatisticsReply{} }}
	idle, err := w.Inspect(t.Context(), nil)
	require.NoError(t, err)
	cmd := &pb.WorkerCommand{Slot: idle.Msg.Slot, RunInstanceId: uuid.NewString(), RunNumber: 1, ConfigurationRevision: "v1", TriggerLinks: links}
	starting, err := w.Prepare(t.Context(), connect.NewRequest(cmd))
	require.NoError(t, err)
	require.Empty(t, starting.Msg.TriggerLinks)
	_, err = attempt.AcceptTriggerLinks()
	require.NoError(t, err)
	ready, err := w.Inspect(t.Context(), nil)
	require.NoError(t, err)
	require.True(t, EqualTriggerLinks(links, ready.Msg.TriggerLinks))
	changed := proto.CloneOf(cmd)
	changed.TriggerLinks[0].Sum = false
	_, err = w.Prepare(t.Context(), connect.NewRequest(changed))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
}
