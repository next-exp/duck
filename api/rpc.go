package main

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"
	pb "github.com/jmbenlloch/next_duck/rpc/control"
	pbconnect "github.com/jmbenlloch/next_duck/rpc/control/controlconnect"
)

func getStateRPC(ip string, port int) error {
	addr := fmt.Sprintf("%s:%d", ip, port)
	client := pbconnect.NewRunControlClient(
		http.DefaultClient,
		"http://"+addr,
	)

	// Contact the server and print out its response.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	message := fmt.Sprintf("Getting state from to %s", addr)
	logger.Slog.Debug(message)

	r, err := client.GetState(ctx, connect.NewRequest(&pb.DuckRequest{}))
	if err != nil {
		message := fmt.Errorf("could not get server state via ConnectRPC: %w", err)
		return message
	}
	message = fmt.Sprintf("message from %s: %s", addr, r.Msg.GetMessage())
	logger.Slog.Debug(message)
	return err
}
