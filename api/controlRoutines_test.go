package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	duck "github.com/jmbenlloch/next_duck/pkg"
	"github.com/stretchr/testify/assert"
)

type MockRPCClient struct {
	GetStateFunc        func(context.Context, string, int) error
	getStateCalledCount int32
}

func (m *MockRPCClient) GetStateCalledCount() int {
	return int(atomic.LoadInt32(&m.getStateCalledCount))
}

func (m *MockRPCClient) GetState(ctx context.Context, ip string, port int) error {
	atomic.AddInt32(&m.getStateCalledCount, 1)

	if m.GetStateFunc != nil {
		return m.GetStateFunc(ctx, ip, port)
	}
	return nil
}

func TestGetServerState_Success(t *testing.T) {
	mockRPC := &MockRPCClient{
		GetStateFunc: func(ctx context.Context, ip string, port int) error {
			return nil
		},
	}

	errorChan := make(chan error, 1)

	logger = duck.NewDuckLogger("test", nil, 0)

	// Execute
	getServerState("192.168.1.100", "gdc1", 6001, errorChan, mockRPC)

	// Assert
	err := <-errorChan
	assert.NoError(t, err)
	assert.Greater(t, mockRPC.GetStateCalledCount(), 0, "GetState should be called")
}

func TestGetServerState_Error(t *testing.T) {
	mockRPC := &MockRPCClient{
		GetStateFunc: func(ctx context.Context, ip string, port int) error {
			return errors.New("get state failed")
		},
	}

	errorChan := make(chan error, 1)

	logger = duck.NewDuckLogger("test", nil, 0)

	// Execute
	getServerState("192.168.1.100", "gdc1", 6001, errorChan, mockRPC)

	// Assert
	err := <-errorChan
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "get state failed")
}

func TestGetLDCStates_Success(t *testing.T) {
	mockRPC := &MockRPCClient{
		GetStateFunc: func(ctx context.Context, ip string, port int) error {
			return nil
		},
	}

	ldcs := []duck.LDCConfiguration{
		{ID: 1, Name: "ldc1", IP: "192.168.1.101", GRPCPort: 7001},
		{ID: 2, Name: "ldc2", IP: "192.168.1.102", GRPCPort: 7002},
	}

	logger = duck.NewDuckLogger("test", nil, 0)

	// Execute
	success := getLDCStates(ldcs, mockRPC)

	// Assert
	assert.True(t, success)
	assert.Greater(t, mockRPC.GetStateCalledCount(), 0, "GetState should be called")
}

func TestGetLDCStates_PartialFailure(t *testing.T) {
	mockRPC := &MockRPCClient{
		GetStateFunc: func(ctx context.Context, ip string, port int) error {
			if ip == "192.168.1.101" {
				return nil
			}
			return errors.New("get state failed")
		},
	}

	ldcs := []duck.LDCConfiguration{
		{ID: 1, Name: "ldc1", IP: "192.168.1.101", GRPCPort: 7001},
		{ID: 2, Name: "ldc2", IP: "192.168.1.102", GRPCPort: 7002},
	}

	logger = duck.NewDuckLogger("test", nil, 0)

	// Execute
	success := getLDCStates(ldcs, mockRPC)

	// Assert
	assert.False(t, success)
}

func TestGetLDCStates_EmptyList(t *testing.T) {
	mockRPC := &MockRPCClient{}
	ldcs := []duck.LDCConfiguration{}

	logger = duck.NewDuckLogger("test", nil, 0)

	// Execute
	success := getLDCStates(ldcs, mockRPC)

	// Assert
	assert.True(t, success)
	assert.Equal(t, 0, mockRPC.GetStateCalledCount(), "GetState should not be called")
}

func TestGetGDCStates_Success(t *testing.T) {
	mockRPC := &MockRPCClient{
		GetStateFunc: func(ctx context.Context, ip string, port int) error {
			return nil
		},
	}

	gdcs := []duck.GDCConfiguration{
		{ID: 1, Name: "gdc1", IP: "192.168.1.100", GRPCPort: 6001},
		{ID: 2, Name: "gdc2", IP: "192.168.1.101", GRPCPort: 6002},
	}

	logger = duck.NewDuckLogger("test", nil, 0)

	// Execute
	success := getGDCStates(gdcs, mockRPC)

	// Assert
	assert.True(t, success)
	assert.Greater(t, mockRPC.GetStateCalledCount(), 0, "GetState should be called")
}

func TestGetGDCStates_PartialFailure(t *testing.T) {
	mockRPC := &MockRPCClient{
		GetStateFunc: func(ctx context.Context, ip string, port int) error {
			if ip == "192.168.1.100" {
				return nil
			}
			return errors.New("get state failed")
		},
	}

	gdcs := []duck.GDCConfiguration{
		{ID: 1, Name: "gdc1", IP: "192.168.1.100", GRPCPort: 6001},
		{ID: 2, Name: "gdc2", IP: "192.168.1.101", GRPCPort: 6002},
	}

	logger = duck.NewDuckLogger("test", nil, 0)

	// Execute
	success := getGDCStates(gdcs, mockRPC)

	// Assert
	assert.False(t, success)
}

func TestGetGDCStates_EmptyList(t *testing.T) {
	mockRPC := &MockRPCClient{}
	gdcs := []duck.GDCConfiguration{}

	logger = duck.NewDuckLogger("test", nil, 0)

	// Execute
	success := getGDCStates(gdcs, mockRPC)

	// Assert
	assert.True(t, success)
	assert.Equal(t, 0, mockRPC.GetStateCalledCount(), "GetState should not be called")
}
