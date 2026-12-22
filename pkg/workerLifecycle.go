package duck

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	pb "github.com/jmbenlloch/next_duck/rpc/control"
	"google.golang.org/protobuf/proto"
)

// WorkerLifecycle serializes preparation and release. The
// idle slot is single use and process-local, so reboot invalidates old commands.
type WorkerLifecycle struct {
	mu             sync.Mutex
	slot           string
	attempt        *WorkerAttempt
	released       *pb.WorkerObservation
	releasedTarget string
	Name, Role     string
	State          func() StateType
	Start          func(*WorkerAttempt) error
	Stop           func() error
	Statistics     func() *pb.RunStatisticsReply
}

type WorkerAttempt struct {
	Command      *pb.WorkerCommand
	mu           sync.Mutex
	failure      string
	ready        []string
	destinations []int32
	sipmReadout  *pb.SipmReadout
	triggerLinks []*pb.TriggerLink
}
type attemptKey struct{}

func WithAttempt(ctx context.Context, a *WorkerAttempt) context.Context {
	if a == nil {
		return ctx
	}
	return context.WithValue(ctx, attemptKey{}, a)
}
func Attempt(ctx context.Context) *WorkerAttempt {
	if ctx == nil {
		return nil
	}
	a, _ := ctx.Value(attemptKey{}).(*WorkerAttempt)
	return a
}
func (a *WorkerAttempt) Fail(err error) {
	if a == nil || err == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failure == "" {
		a.failure = err.Error()
	}
}

const (
	GDCListener       = "TCP listener"
	GDCDecoder        = "decoder"
	GDCBinaryWriter   = "binary writer"
	GDCDecodedWriters = "decoded output writers"
	LDCConnections    = "connections to enabled GDCs"
)

func EquipmentSocket(id int) string { return fmt.Sprintf("equipment %d UDP socket", id) }

func (a *WorkerAttempt) Confirm(component string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !slices.Contains(a.ready, component) {
		a.ready = append(a.ready, component)
	}
}

func ConfigurationRevision(c Configuration) string {
	// Test device settings drive the simulator independently of collector configuration.
	c.TestDeviceParams = nil
	data, err := json.Marshal(c)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func (a *WorkerAttempt) Verify(c Configuration) error {
	if a != nil && (int32(c.RunNumber) != a.Command.RunNumber || ConfigurationRevision(c) != a.Command.ConfigurationRevision) {
		return errors.New("run number or configuration differs from reserved snapshot")
	}
	return nil
}
func (w *WorkerLifecycle) observe() *pb.WorkerObservation {
	if w.slot == "" {
		w.slot = uuid.NewString()
	}
	state := w.State()
	o := &pb.WorkerObservation{Slot: w.slot, Name: w.Name, Role: w.Role, State: state.String()}
	if a := w.attempt; a != nil {
		o.RunInstanceId = a.Command.RunInstanceId
		o.ConfigurationRevision = a.Command.ConfigurationRevision
		a.mu.Lock()
		o.Detail = a.failure
		o.ReadyComponents = slices.Clone(a.ready)
		o.TriggerDestinations = slices.Clone(a.destinations)
		o.SipmReadout = a.sipmReadout
		o.TriggerLinks = a.triggerLinks
		a.mu.Unlock()
		st := w.Statistics()
		o.Events = st.Events
		o.Bytes = st.Bytes
		o.Errors = st.Errors
	}
	return o
}
func (w *WorkerLifecycle) Inspect(context.Context, *connect.Request[pb.InspectRequest]) (*connect.Response[pb.WorkerObservation], error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return connect.NewResponse(w.observe()), nil
}
func mismatch() error {
	return connect.NewError(connect.CodeFailedPrecondition, errors.New("worker ownership changed"))
}
func (w *WorkerLifecycle) Prepare(_ context.Context, r *connect.Request[pb.WorkerCommand]) (*connect.Response[pb.WorkerObservation], error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := r.Msg
	o := w.observe()
	if _, err := uuid.Parse(c.RunInstanceId); err != nil || c.ConfigurationRevision == "" || c.RunNumber < 1 || c.Slot != o.Slot {
		return nil, mismatch()
	}
	if a := w.attempt; a != nil {
		if a.Command.RunInstanceId != c.RunInstanceId || a.Command.RunNumber != c.RunNumber || a.Command.ConfigurationRevision != c.ConfigurationRevision ||
			!slices.Equal(a.Command.TriggerDestinations, c.TriggerDestinations) || !proto.Equal(a.Command.SipmReadout, c.SipmReadout) ||
			!EqualTriggerLinks(a.Command.TriggerLinks, c.TriggerLinks) {
			return nil, mismatch()
		}
		return connect.NewResponse(o), nil
	}
	if w.State() != INITIALIZED {
		return nil, mismatch()
	}
	a := &WorkerAttempt{Command: c}
	if err := w.Start(a); err != nil {
		return nil, err
	}
	w.attempt = a
	return connect.NewResponse(w.observe()), nil
}
func (w *WorkerLifecycle) Release(_ context.Context, r *connect.Request[pb.WorkerCommand]) (*connect.Response[pb.WorkerObservation], error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := r.Msg
	o := w.observe()
	if w.released != nil && w.releasedTarget == c.RunInstanceId && w.released.Slot == c.Slot {
		return connect.NewResponse(w.released), nil
	}
	if c.RunInstanceId == "" || o.Slot != c.Slot || (o.RunInstanceId != "" && o.RunInstanceId != c.RunInstanceId) {
		return nil, mismatch()
	}
	if w.State() == INITIALIZED {
		// Invalidate even a reserved but unused slot. A delayed Prepare now fails.
		w.slot = uuid.NewString()
		w.released = o
		w.releasedTarget = c.RunInstanceId
		w.attempt = nil
		return connect.NewResponse(o), nil
	}
	if w.attempt == nil {
		return nil, mismatch()
	}
	if err := w.Stop(); err != nil {
		return nil, err
	}
	// Even if cleanup just finished, require another Release to retire the
	// slot and retain the final counter snapshot before acknowledging release.
	o = w.observe()
	o.State = "STOPPING"
	return connect.NewResponse(o), nil
}
