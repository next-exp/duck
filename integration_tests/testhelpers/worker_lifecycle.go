package testhelpers

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	duck "github.com/jmbenlloch/next_duck/pkg"
	pb "github.com/jmbenlloch/next_duck/rpc/control"
	"github.com/jmbenlloch/next_duck/rpc/control/controlconnect"
)

// Isolated worker tests play the coordinator and retain the exact command for release.
type testWorkerLifecycle struct {
	client  controlconnect.LifecycleWorkerV2Client
	command *pb.WorkerCommand
}

func (w *testWorkerLifecycle) prepare(configFile string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	config, err := duck.ReadConfigurationWithoutRetry(configFile)
	if err != nil {
		return err
	}
	idle, err := w.client.Inspect(ctx, connect.NewRequest(&pb.InspectRequest{}))
	if err != nil {
		return err
	}
	cmd := &pb.WorkerCommand{
		Slot:                  idle.Msg.Slot,
		RunInstanceId:         uuid.NewString(),
		RunNumber:             int32(config.RunNumber),
		ConfigurationRevision: duck.ConfigurationRevision(config),
	}
	obs, err := w.client.Prepare(ctx, connect.NewRequest(cmd))
	if err != nil {
		return err
	}
	w.command = cmd
	for {
		if obs.Msg.Detail != "" {
			return fmt.Errorf("worker preparation failed: %s", obs.Msg.Detail)
		}
		if obs.Msg.State == "RUNNING" && obs.Msg.RunInstanceId == cmd.RunInstanceId {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
		obs, err = w.client.Inspect(ctx, connect.NewRequest(&pb.InspectRequest{}))
		if err != nil {
			return err
		}
	}
}

func (w *testWorkerLifecycle) release() error {
	if w.command == nil {
		return fmt.Errorf("worker has no prepared instance")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for {
		obs, err := w.client.Release(ctx, connect.NewRequest(w.command))
		if err != nil {
			return err
		}
		if obs.Msg.State == "INITIALIZED" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
