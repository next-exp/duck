package main

import (
	"context"
	"database/sql"
	"testing"

	"github.com/jmbenlloch/next_duck/pkg/database"
	"github.com/jmbenlloch/next_duck/pkg/database/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

func setupMixedDeviceMocks(mockQuerier *mocks.Querier) {
	mockQuerier.On("ListGDCs", mock.Anything).Return([]database.Gdc{
		{
			ID:       1,
			Name:     sql.NullString{String: "gdc1-enabled", Valid: true},
			Ip:       sql.NullString{String: "192.168.1.100", Valid: true},
			GrpcPort: sql.NullInt32{Int32: 6001, Valid: true},
			Enabled:  sql.NullBool{Bool: true, Valid: true},
		},
		{
			ID:       2,
			Name:     sql.NullString{String: "gdc2-disabled", Valid: true},
			Ip:       sql.NullString{String: "192.168.1.101", Valid: true},
			GrpcPort: sql.NullInt32{Int32: 6002, Valid: true},
			Enabled:  sql.NullBool{Bool: false, Valid: true},
		},
	}, nil)
	mockQuerier.On("ListLDCs", mock.Anything).Return([]database.Ldc{
		{
			ID:       1,
			Name:     sql.NullString{String: "ldc1-enabled", Valid: true},
			Ip:       sql.NullString{String: "192.168.1.110", Valid: true},
			GrpcPort: sql.NullInt32{Int32: 7001, Valid: true},
			Enabled:  sql.NullBool{Bool: true, Valid: true},
		},
		{
			ID:       2,
			Name:     sql.NullString{String: "ldc2-disabled", Valid: true},
			Ip:       sql.NullString{String: "192.168.1.111", Valid: true},
			GrpcPort: sql.NullInt32{Int32: 7002, Valid: true},
			Enabled:  sql.NullBool{Bool: false, Valid: true},
		},
	}, nil)
	mockQuerier.On("ListEquipments", mock.Anything).Return([]database.Equipment{}, nil)
	mockQuerier.On("GetLatestRun", mock.Anything).Return(int32(1), nil)
	mockQuerier.On("GetDuckParams", mock.Anything).Return(database.Duckparam{}, nil)
	mockQuerier.On("GetDecoderParams", mock.Anything).Return(database.Decoderparam{}, nil)
	mockQuerier.On("GetTestDeviceParams", mock.Anything).Return([]database.Testdeviceparam{}, nil)
}

func TestGetProcessStates_DisabledDevices_Skipped(t *testing.T) {
	server, mockQuerier, mockRPC := createTestServer(t, false)

	setupMixedDeviceMocks(mockQuerier)

	// Track which IPs had state fetched
	var stateFetchedIPs []string
	mockRPC.GetStateFunc = func(ctx context.Context, ip string, port int) error {
		stateFetchedIPs = append(stateFetchedIPs, ip)
		return nil
	}

	getProcessStates(server)

	// Assert: Only enabled devices had state fetched
	assert.Contains(t, stateFetchedIPs, "192.168.1.100", "enabled GDC should have state fetched")
	assert.NotContains(t, stateFetchedIPs, "192.168.1.101", "disabled GDC should not have state fetched")
	assert.Contains(t, stateFetchedIPs, "192.168.1.110", "enabled LDC should have state fetched")
	assert.NotContains(t, stateFetchedIPs, "192.168.1.111", "disabled LDC should not have state fetched")
}

func TestGetProcessStates_GetStateTimeout(t *testing.T) {
	server, mockQuerier, mockRPC := createTestServer(t, false)

	setupConfigMocks(mockQuerier)

	// GetState blocks until context is cancelled
	mockRPC.GetStateFunc = func(ctx context.Context, ip string, port int) error {
		<-ctx.Done()
		return ctx.Err()
	}

	getProcessStates(server)

	// Assert: GetState was called
	assert.Greater(t, mockRPC.GetStateCalledCount(), 0, "GetState should be called")
}
