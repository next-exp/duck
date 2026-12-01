package main

import (
	"context"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
)

// ===== Run Control Operations =====

func (s *DuckAPIServer) StartRun(ctx context.Context, req *connect.Request[pb.StartRunRequest]) (*connect.Response[pb.StartRunResponse], error) {
	if s.historyDB != nil {
		snap, err := s.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		_, err = s.reserve(ctx, "prepare", uuid.NewString(), snap.Revision)
		if connect.CodeOf(err) == connect.CodeFailedPrecondition {
			return connect.NewResponse(&pb.StartRunResponse{Message: err.Error()}), nil
		}
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(&pb.StartRunResponse{Success: true, Message: "starting processes"}), nil
	}

	ok, conflictMsg := s.runTransition.tryBeginStart()
	if !ok {
		return connect.NewResponse(&pb.StartRunResponse{
			Success: false,
			Message: conflictMsg,
		}), nil
	}
	hub := cloneSentryHub(ctx)
	go func() {
		defer recoverToErrorWithHub(&s.runTransition, hub, "start")
		startProcesses(s)
		s.runTransition.setDone()
	}()
	return connect.NewResponse(&pb.StartRunResponse{
		Success: true,
		Message: "starting processes",
	}), nil
}

func (s *DuckAPIServer) StopRun(ctx context.Context, req *connect.Request[pb.StopRunRequest]) (*connect.Response[pb.StopRunResponse], error) {
	if s.historyDB != nil {
		snap, err := s.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		if snap.Current == nil {
			return connect.NewResponse(&pb.StopRunResponse{Success: true, Message: "already idle"}), nil
		}
		_, err = s.reserve(ctx, "stop", uuid.NewString(), snap.Current.RunInstanceId)
		if connect.CodeOf(err) == connect.CodeFailedPrecondition {
			return connect.NewResponse(&pb.StopRunResponse{Message: err.Error()}), nil
		}
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(&pb.StopRunResponse{Success: true, Message: "stopping processes"}), nil
	}

	ok, conflictMsg := s.runTransition.tryBeginStop()
	if !ok {
		return connect.NewResponse(&pb.StopRunResponse{
			Success: false,
			Message: conflictMsg,
		}), nil
	}
	hub := cloneSentryHub(ctx)
	go func() {
		defer recoverToErrorWithHub(&s.runTransition, hub, "stop")
		stopProcesses(s)
		s.runTransition.setDone()
	}()
	return connect.NewResponse(&pb.StopRunResponse{
		Success: true,
		Message: "stopping processes",
	}), nil
}

func (s *DuckAPIServer) ForceStopRun(ctx context.Context, req *connect.Request[pb.ForceStopRunRequest]) (*connect.Response[pb.ForceStopRunResponse], error) {
	if s.historyDB != nil {
		snap, err := s.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		if snap.Current == nil {
			return connect.NewResponse(&pb.ForceStopRunResponse{Success: true, Message: "already idle"}), nil
		}
		action := "stop"
		if snap.Phase == "preparing" {
			action = "abort"
		}
		_, err = s.reserve(ctx, action, uuid.NewString(), snap.Current.RunInstanceId)
		if connect.CodeOf(err) == connect.CodeFailedPrecondition {
			return connect.NewResponse(&pb.ForceStopRunResponse{Message: err.Error()}), nil
		}
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(&pb.ForceStopRunResponse{Success: true, Message: "stopping processes"}), nil
	}

	forceStopProcesses(s)
	return connect.NewResponse(&pb.ForceStopRunResponse{
		Success: true,
		Message: "force stopping processes",
	}), nil
}

func (s *DuckAPIServer) GetProcessStates(ctx context.Context, req *connect.Request[pb.GetProcessStatesRequest]) (*connect.Response[pb.GetProcessStatesResponse], error) {
	getProcessStates(s)
	return connect.NewResponse(&pb.GetProcessStatesResponse{
		Success: true,
		Message: "get processes states",
	}), nil
}

func (s *DuckAPIServer) RestartServices(ctx context.Context, req *connect.Request[pb.RestartServicesRequest]) (*connect.Response[pb.RestartServicesResponse], error) {
	if s.historyDB != nil {
		// Keep a newly reserved acquisition out of the service restart window.
		tx, err := s.historyDB.BeginTx(context.WithoutCancel(ctx), nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		h, err := readHead(ctx, tx, true)
		if err != nil {
			return nil, err
		}
		if h.active != "" {
			return nil, conflict("finish the active acquisition before restarting services")
		}
		if err = restartServices(s.configFilename); err != nil {
			return nil, err
		}
		if _, err = tx.Exec("UPDATE runControl SET revision=? WHERE id=1", uuid.NewString()); err != nil {
			return nil, err
		}
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		return connect.NewResponse(&pb.RestartServicesResponse{Success: true, Message: "restarted services"}), nil
	}
	restartServices(s.configFilename)
	return connect.NewResponse(&pb.RestartServicesResponse{
		Success: true,
		Message: "restarting services",
	}), nil
}

func (s *DuckAPIServer) GetRunTransitionStatus(ctx context.Context, req *connect.Request[pb.GetRunTransitionStatusRequest]) (*connect.Response[pb.GetRunTransitionStatusResponse], error) {
	if s.historyDB != nil {
		snap, e := s.snapshot(ctx)
		if e != nil {
			return nil, e
		}
		phase, message := legacyPhase(snap)
		return connect.NewResponse(&pb.GetRunTransitionStatusResponse{State: phase, Message: message}), nil
	}
	state, errMsg := s.runTransition.Status()
	return connect.NewResponse(&pb.GetRunTransitionStatusResponse{
		State:   stateString(state),
		Message: errMsg,
	}), nil
}

func legacyPhase(snap *pb.ControlSnapshot) (string, string) {
	phase := "idle"
	message := ""
	switch snap.Phase {
	case "preparing":
		phase = "starting"
	case "aborting", "stopping", "failing":
		phase = "stopping"
	}
	if snap.LatestOperation != nil && snap.LatestOperation.Outcome == "failed" {
		phase = "error"
		message = snap.LatestOperation.Detail
	}
	return phase, message
}
