//go:build integration

// This test drives an isolated zero-rate test deployment with real workers.
package lifecycle_test

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	"github.com/jmbenlloch/next_duck/rpc/api/apiconnect"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestAcquisitionOwnership(t *testing.T) {
	base := os.Getenv("DUCK_LIFECYCLE_FIXTURE_URL")
	if base == "" {
		t.Skip("requires isolated DUCK lifecycle fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	client := func() apiconnect.RunLifecycleV2Client {
		return apiconnect.NewRunLifecycleV2Client(http.DefaultClient, base+"/daq")
	}
	state := func() *pb.ControlSnapshot {
		r, e := client().GetRunControlState(ctx, connect.NewRequest(&pb.StateQuery{}))
		require.NoError(t, e)
		return r.Msg
	}
	wait := func(phase string) *pb.ControlSnapshot {
		var current *pb.ControlSnapshot
		require.Eventually(t, func() bool { current = state(); return current.Phase == phase }, 25*time.Second, 150*time.Millisecond, "waiting for %s", phase)
		return current
	}
	idle := state()
	require.Equal(t, "idle", idle.Phase)
	start := connect.NewRequest(&pb.PrepareRequest{RequestId: uuid.NewString(), ExpectedIdleRevision: idle.Revision})
	// Two fresh clients click on the same idle snapshot.
	var wg sync.WaitGroup
	var runs [2]*connect.Response[pb.RunOperation]
	var errs [2]error
	reqs := []*connect.Request[pb.PrepareRequest]{start, connect.NewRequest(&pb.PrepareRequest{RequestId: uuid.NewString(), ExpectedIdleRevision: idle.Revision})}
	for i := range reqs {
		wg.Add(1)
		go func() { defer wg.Done(); runs[i], errs[i] = client().PrepareRun(ctx, reqs[i]) }()
	}
	wg.Wait()
	index := 0
	if errs[0] != nil {
		index = 1
	}
	require.NoError(t, errs[index])
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(errs[1-index]))
	a := runs[index].Msg.RunInstanceId
	duplicate, e := client().PrepareRun(ctx, reqs[index])
	require.NoError(t, e)
	require.Equal(t, a, duplicate.Msg.RunInstanceId)
	_, e = client().PrepareRun(ctx, connect.NewRequest(&pb.PrepareRequest{RequestId: reqs[index].Msg.RequestId, ExpectedIdleRevision: uuid.NewString()}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(e))
	_, e = client().StopRunInstance(ctx, connect.NewRequest(&pb.TargetRequest{RequestId: uuid.NewString(), ExpectedRunInstanceId: uuid.NewString()}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(e))
	ready := wait("ready")
	require.Equal(t, a, ready.Current.RunInstanceId)
	require.True(t, ready.ReadyForAcquisition)
	for _, s := range ready.Current.Services {
		require.Equal(t, "RUNNING", s.State)
		require.NotEmpty(t, s.ReadyComponents)
		require.NotEmpty(t, s.Endpoint)
		require.Equal(t, a, s.RunInstanceId)
		require.Equal(t, ready.Current.ConfigurationRevision, s.ConfigurationRevision)
	}
	claim, e := client().ClaimAcquisition(ctx, connect.NewRequest(&pb.TargetRequest{RequestId: uuid.NewString(), ExpectedRunInstanceId: a}))
	require.NoError(t, e)
	require.Equal(t, "acquiring", claim.Msg.Outcome)
	// Fresh client checks must leave an unchanged run at its last checkpoint.
	acquiring := state()
	require.Equal(t, "acquiring", acquiring.Phase)
	require.NotEmpty(t, acquiring.Current.UpdatedAt)
	checked := state()
	require.Equal(t, "acquiring", checked.Phase)
	require.Equal(t, acquiring.Current.UpdatedAt, checked.Current.UpdatedAt)
	// The new client knows only the discovered instance; it has no Start ID.
	stop := connect.NewRequest(&pb.TargetRequest{RequestId: uuid.NewString(), ExpectedRunInstanceId: checked.Current.RunInstanceId})
	_, e = client().StopRunInstance(ctx, stop)
	require.NoError(t, e)
	alias := connect.NewRequest(&pb.TargetRequest{RequestId: uuid.NewString(), ExpectedRunInstanceId: a})
	otherStop, e := client().StopRunInstance(ctx, alias)
	require.NoError(t, e)
	require.Equal(t, stop.Msg.RequestId, otherStop.Msg.OperationId)
	again := wait("idle")
	replayed, e := client().GetOperation(ctx, connect.NewRequest(&pb.OperationQuery{RequestId: alias.Msg.RequestId}))
	require.NoError(t, e)
	require.Equal(t, "stopped", replayed.Msg.Outcome)
	b, e := client().PrepareRun(ctx, connect.NewRequest(&pb.PrepareRequest{RequestId: uuid.NewString(), ExpectedIdleRevision: again.Revision}))
	require.NoError(t, e)
	require.NotEqual(t, a, b.Msg.RunInstanceId)
	late, e := client().StopRunInstance(ctx, stop)
	require.NoError(t, e)
	require.Equal(t, "stopped", late.Msg.Outcome)
	newLate, e := client().StopRunInstance(ctx, connect.NewRequest(&pb.TargetRequest{RequestId: uuid.NewString(), ExpectedRunInstanceId: a}))
	require.NoError(t, e)
	require.Equal(t, "alreadyStopped", newLate.Msg.Outcome)
	require.Contains(t, newLate.Msg.Detail, "current instance differs")
	historic, e := client().GetRunInstance(ctx, connect.NewRequest(&pb.InstanceQuery{RunInstanceId: a}))
	require.NoError(t, e)
	require.Equal(t, "stopped", historic.Msg.Phase)
	require.NotEmpty(t, historic.Msg.ReadyAt)
	require.NotEmpty(t, historic.Msg.FinishedAt)
	for _, s := range historic.Msg.Services {
		require.True(t, s.StatisticsAvailable, s.Name)
	}
	view := state()
	require.Equal(t, b.Msg.RunInstanceId, view.Current.RunInstanceId)
	require.Equal(t, "preparing", view.Phase)
	_, e = client().AbortPreparation(ctx, connect.NewRequest(&pb.TargetRequest{RequestId: uuid.NewString(), ExpectedRunInstanceId: view.Current.RunInstanceId}))
	require.NoError(t, e)
	wait("idle")
}

func TestStartupFailuresWithLiveWorkers(t *testing.T) {
	base, dsn := os.Getenv("DUCK_LIFECYCLE_FIXTURE_URL"), os.Getenv("DUCK_LIFECYCLE_FIXTURE_DSN")
	if base == "" || dsn == "" {
		t.Skip("requires writable isolated DUCK lifecycle fixture")
	}
	db, e := sql.Open("mysql", dsn)
	require.NoError(t, e)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	for _, failure := range []struct{ name, read, inject, restore, worker string }{
		{"writer", "SELECT datapath FROM gdcs WHERE id=1", "UPDATE gdcs SET datapath='/dev/null/unwritable' WHERE id=1", "UPDATE gdcs SET datapath=? WHERE id=1", "test_gdc1"},
		{"input socket", "SELECT host_ip FROM equipments WHERE id=1", "UPDATE equipments SET host_ip='192.0.2.1' WHERE id=1", "UPDATE equipments SET host_ip=? WHERE id=1", "test_ldc1"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			var original string
			require.NoError(t, db.QueryRowContext(ctx, failure.read).Scan(&original))
			_, e := db.ExecContext(ctx, failure.inject)
			require.NoError(t, e)
			defer func() { _, err := db.Exec(failure.restore, original); require.NoError(t, err) }()
			assertStartupFailure(t, ctx, base, failure.worker)
		})
	}
	t.Run("decoder database", func(t *testing.T) {
		// The zero-rate fixture has a working decoder database for the writer
		// test below. Explicitly break the lookup for each channel order.
		var decode, noDB bool
		var dbName string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT decode FROM gdcs WHERE id=1").Scan(&decode))
		require.NoError(t, db.QueryRowContext(ctx, "SELECT db_name, no_db FROM decoderParams LIMIT 1").Scan(&dbName, &noDB))
		_, err := db.ExecContext(ctx, "UPDATE gdcs SET decode=1 WHERE id=1")
		require.NoError(t, err)
		defer func() {
			_, err := db.Exec("UPDATE gdcs SET decode=? WHERE id=1", decode)
			require.NoError(t, err)
		}()
		defer func() {
			_, err := db.Exec("UPDATE decoderParams SET db_name=?, no_db=?", dbName, noDB)
			require.NoError(t, err)
		}()
		for _, order := range []struct {
			name string
			noDB bool
		}{{"sensor IDs", false}, {"electronics IDs", true}} {
			t.Run(order.name, func(t *testing.T) {
				_, err := db.ExecContext(ctx, "UPDATE decoderParams SET db_name='missing_decoder_fixture', no_db=?", order.noDB)
				require.NoError(t, err)
				assertStartupFailure(t, ctx, base, "test_gdc1")
			})
		}
	})
}

func assertStartupFailure(t *testing.T, ctx context.Context, base, worker string) {
	t.Helper()
	client := apiconnect.NewRunLifecycleV2Client(http.DefaultClient, base+"/daq")
	s, e := client.GetRunControlState(ctx, connect.NewRequest(&pb.StateQuery{}))
	require.NoError(t, e)
	require.Equal(t, "idle", s.Msg.Phase)
	op, e := client.PrepareRun(ctx, connect.NewRequest(&pb.PrepareRequest{RequestId: uuid.NewString(), ExpectedIdleRevision: s.Msg.Revision}))
	require.NoError(t, e)
	for {
		snapshot, err := client.GetRunControlState(ctx, connect.NewRequest(&pb.StateQuery{}))
		require.NoError(t, err)
		require.False(t, snapshot.Msg.ReadyForAcquisition)
		if snapshot.Msg.Phase == "idle" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	run, e := client.GetRunInstance(ctx, connect.NewRequest(&pb.InstanceQuery{RunInstanceId: op.Msg.RunInstanceId}))
	require.NoError(t, e)
	require.Equal(t, "failed", run.Msg.Phase)
	var recorded bool
	for _, event := range run.Msg.Stages {
		if strings.HasSuffix(event.Service, "/"+worker) && event.Detail != "" && event.State != "ready" {
			recorded = true
		}
	}
	require.True(t, recorded, "missing failure for %s: %v", worker, run.Msg.Stages)
	for _, w := range run.Msg.Services {
		require.NotEqual(t, "RUNNING", w.State)
	}
}

func TestFrozenConfigurationAndDisabledWriters(t *testing.T) {
	base, dsn := os.Getenv("DUCK_LIFECYCLE_FIXTURE_URL"), os.Getenv("DUCK_LIFECYCLE_FIXTURE_DSN")
	if base == "" || dsn == "" {
		t.Skip("requires writable isolated DUCK lifecycle fixture")
	}
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var write, decode bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT writeOutput, decode FROM gdcs WHERE id=1").Scan(&write, &decode))
	_, err = db.ExecContext(ctx, "UPDATE gdcs SET writeOutput=0, decode=0 WHERE id=1")
	require.NoError(t, err)
	defer func() {
		_, err := db.Exec("UPDATE gdcs SET writeOutput=?, decode=? WHERE id=1", write, decode)
		require.NoError(t, err)
	}()
	// Exercise both decoded writers on the second GDC at zero event rate.
	var secondDecode, noDB, split, writeData, readSiPMs bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT decode FROM gdcs WHERE id=2").Scan(&secondDecode))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT no_db,split_trigger,write_data,read_sipms FROM decoderParams LIMIT 1").Scan(&noDB, &split, &writeData, &readSiPMs))
	_, err = db.ExecContext(ctx, "UPDATE gdcs SET decode=1 WHERE id=2")
	require.NoError(t, err)
	defer func() {
		_, err := db.Exec("UPDATE gdcs SET decode=? WHERE id=2", secondDecode)
		require.NoError(t, err)
	}()
	_, err = db.ExecContext(ctx, "UPDATE decoderParams SET no_db=1,split_trigger=1,write_data=1,read_sipms=1")
	require.NoError(t, err)
	defer func() {
		_, err := db.Exec("UPDATE decoderParams SET no_db=?,split_trigger=?,write_data=?,read_sipms=?", noDB, split, writeData, readSiPMs)
		require.NoError(t, err)
	}()
	client := apiconnect.NewRunLifecycleV2Client(http.DefaultClient, base+"/daq")
	snapshot := func() *pb.ControlSnapshot {
		s, err := client.GetRunControlState(ctx, connect.NewRequest(&pb.StateQuery{}))
		require.NoError(t, err)
		return s.Msg
	}
	idle := snapshot()
	require.Equal(t, "idle", idle.Phase)
	// The zero-rate fixture has no channel mapping. The decoding GDC must
	// acknowledge the canonical layout before the coordinator reports ready.
	request := &pb.PrepareRequest{
		RequestId: uuid.NewString(), ExpectedIdleRevision: idle.Revision,
		TriggerRouting: &pb.TriggerRouting{Trg1Codes: []uint32{1}, Trg2Codes: []uint32{9}},
		SipmReadout: &pb.SipmReadout{Febs: []*pb.SipmFeb{
			{FebId: 55, ChannelMask: "800000000000000f"},
			{FebId: 0, ChannelMask: "0000000000000001"},
		}},
	}
	expected := &pb.SipmReadout{Febs: []*pb.SipmFeb{
		{FebId: 0, ChannelMask: "0000000000000001"},
		{FebId: 55, ChannelMask: "800000000000000F"},
	}}
	op, err := client.PrepareRun(ctx, connect.NewRequest(request))
	require.NoError(t, err)
	var s *pb.ControlSnapshot
	require.Eventually(t, func() bool { s = snapshot(); return s.ReadyForAcquisition }, 20*time.Second, 100*time.Millisecond)
	require.Equal(t, "next-daq", s.Current.SipmReadoutSource)
	require.True(t, proto.Equal(expected, s.Current.SipmReadout))
	var sawDisabled, sawDecoded bool
	for _, w := range s.Current.Services {
		if w.Name == "test_gdc1" {
			require.Contains(t, w.Requirements, "binary output disabled")
			require.Contains(t, w.Requirements, "decoded output disabled")
			sawDisabled = true
		}
		if w.Name == "test_gdc2" {
			require.Contains(t, w.ReadyComponents, "decoded output writers")
			require.Contains(t, w.ReadyComponents, "decoder")
			sawDecoded = true
		}
	}
	require.True(t, sawDisabled)
	require.True(t, sawDecoded)
	_, err = db.ExecContext(ctx, "UPDATE gdcs SET writeOutput=1 WHERE id=1")
	require.NoError(t, err)
	_, err = client.ClaimAcquisition(ctx, connect.NewRequest(&pb.TargetRequest{RequestId: uuid.NewString(), ExpectedRunInstanceId: op.Msg.RunInstanceId}))
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	require.Eventually(t, func() bool { s = snapshot(); return !s.ReadyForAcquisition && s.Phase == "idle" }, 20*time.Second, 100*time.Millisecond)
	run, err := client.GetRunInstance(ctx, connect.NewRequest(&pb.InstanceQuery{RunInstanceId: op.Msg.RunInstanceId}))
	require.NoError(t, err)
	require.Equal(t, "failed", run.Msg.Phase)
	require.Contains(t, run.Msg.Detail, "configuration changed")
	require.Equal(t, "next-daq", run.Msg.SipmReadoutSource)
	require.True(t, proto.Equal(expected, run.Msg.SipmReadout))
}
