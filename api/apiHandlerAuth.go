package main

import (
	"context"
	duck "github.com/jmbenlloch/next_duck/pkg"
	"time"

	"connectrpc.com/connect"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
)

// ===== Authentication =====

func (s *DuckAPIServer) GetToken(ctx context.Context, req *connect.Request[pb.GetTokenRequest]) (*connect.Response[pb.GetTokenResponse], error) {
	token := s.centrifugalToken
	if s.authEnabled {
		if s.messageSigningKey == "" {
			return nil, authError(connect.CodeFailedPrecondition, "DUCK message signing key is not configured")
		}
		// Signed anonymous subscribers receive telemetry. Only named workers may publish.
		token = duck.ConnToken("", time.Now().Add(5*time.Minute).Unix(), s.messageSigningKey)
	}
	return connect.NewResponse(&pb.GetTokenResponse{
		Token: token,
	}), nil
}
