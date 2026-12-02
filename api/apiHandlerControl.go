package main

import (
	"context"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
)

// ===== Run Control Operations =====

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
