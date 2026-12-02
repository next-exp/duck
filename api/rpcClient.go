package main

import (
	"context"
)

// RPCClient interface for all RPC operations to LDCs/GDCs
// This allows mocking in tests, similar to SSHClient in restart.go
type RPCClient interface {
	GetState(ctx context.Context, ip string, port int) error
}

// RealRPCClient implements RPCClient using actual RPC calls
type RealRPCClient struct{}

func NewRealRPCClient() RPCClient {
	return &RealRPCClient{}
}

func (r *RealRPCClient) GetState(ctx context.Context, ip string, port int) error {
	return getStateRPC(ip, port)
}
