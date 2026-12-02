package main

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	duck "github.com/jmbenlloch/next_duck/pkg"
	"github.com/jmbenlloch/next_duck/pkg/database"
	"github.com/jmbenlloch/next_duck/pkg/database/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

func createTestServer(t *testing.T, devVersion bool) (*DuckAPIServer, *mocks.Querier, *MockRPCClient) {
	mockQuerier := mocks.NewQuerier(t)
	mockRPC := &MockRPCClient{}
	server := NewDuckAPIServerWithMocks(mockQuerier, mockRPC, "test_config.yml", "test_token", devVersion)
	logger = duck.NewDuckLogger("test", nil, 0)
	return server, mockQuerier, mockRPC
}

func setupConfigMocks(mockQuerier *mocks.Querier) {
	mockQuerier.On("ListGDCs", mock.Anything).Return([]database.Gdc{
		{ID: 1, Name: sql.NullString{String: "gdc1", Valid: true}, Ip: sql.NullString{String: "192.168.1.100", Valid: true}, GrpcPort: sql.NullInt32{Int32: 6001, Valid: true}, Enabled: sql.NullBool{Bool: true, Valid: true}},
	}, nil)
	mockQuerier.On("ListLDCs", mock.Anything).Return([]database.Ldc{
		{ID: 1, Name: sql.NullString{String: "ldc1", Valid: true}, Ip: sql.NullString{String: "192.168.1.101", Valid: true}, GrpcPort: sql.NullInt32{Int32: 7001, Valid: true}, Enabled: sql.NullBool{Bool: true, Valid: true}},
	}, nil)
	mockQuerier.On("ListEquipments", mock.Anything).Return([]database.Equipment{}, nil)
	mockQuerier.On("GetLatestRun", mock.Anything).Return(int32(1), nil)
	mockQuerier.On("GetDuckParams", mock.Anything).Return(database.Duckparam{}, nil)
	mockQuerier.On("GetDecoderParams", mock.Anything).Return(database.Decoderparam{}, nil)
	mockQuerier.On("GetTestDeviceParams", mock.Anything).Return([]database.Testdeviceparam{}, nil)
}

func TestGetProcessStates_ConfigReadFailure(t *testing.T) {
	mockQuerier := mocks.NewQuerier(t)
	mockRPC := &MockRPCClient{}
	server := NewDuckAPIServerWithMocks(mockQuerier, mockRPC, "test", "token", false)
	logger = duck.NewDuckLogger("test", nil, 0)

	// Mock configuration read to fail
	mockQuerier.On("ListGDCs", mock.Anything).
		Return([]database.Gdc{}, errors.New("database connection failed"))

	// Execute
	getProcessStates(server)

	// Assert: No RPC calls
	assert.Equal(t, 0, mockRPC.GetStateCalledCount())
}

func TestGetProcessStates_Success(t *testing.T) {
	server, mockQuerier, mockRPC := createTestServer(t, false)

	setupConfigMocks(mockQuerier)

	mockRPC.GetStateFunc = func(ctx context.Context, ip string, port int) error {
		return nil
	}

	// Execute
	getProcessStates(server)

	// Assert: GetState called for both LDCs and GDCs
	assert.Equal(t, 2, mockRPC.GetStateCalledCount(), "expected 1 GDC + 1 LDC getState calls")
}
