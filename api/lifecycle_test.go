package main

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	"github.com/stretchr/testify/require"
)

func TestConditionalStopWithoutDatabaseOwnership(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	unavailable := errors.New("database unavailable")
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT revision,active_instance,latest_request FROM runControl WHERE id=1 FOR UPDATE").WillReturnError(unavailable)
	mock.ExpectRollback()
	s := &DuckAPIServer{historyDB: db}
	_, err = s.StopRunInstance(context.Background(), connect.NewRequest(&pb.TargetRequest{
		RequestId: uuid.NewString(), ExpectedRunInstanceId: uuid.NewString(),
	}))
	require.ErrorIs(t, err, unavailable)
	require.NoError(t, mock.ExpectationsWereMet())
}
