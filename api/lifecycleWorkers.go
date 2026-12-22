package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	duck "github.com/jmbenlloch/next_duck/pkg"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	worker "github.com/jmbenlloch/next_duck/rpc/control"
	"github.com/jmbenlloch/next_duck/rpc/control/controlconnect"
	"google.golang.org/protobuf/proto"
)

const (
	preparationTimeout   = 90 * time.Second
	runHeartbeatInterval = 30 * time.Second
)

// Use the last committed timestamp so client polls, other API processes and
// restarts all use the same heartbeat. Repair missing or skewed timestamps.
func runHeartbeatDue(updatedAt string, now time.Time) bool {
	last, err := time.Parse(time.RFC3339Nano, updatedAt)
	return err != nil || last.After(now) || now.Sub(last) >= runHeartbeatInterval
}

type workerResult struct {
	obs *worker.WorkerObservation
	err error
}

func workerCall(ctx context.Context, r *runRecord, i int, method string) workerResult {
	t := r.Workers[i]
	expected := r.Run.Services[i]
	c := controlconnect.NewLifecycleWorkerV2Client(http.DefaultClient, t.Address)
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := connect.NewRequest(&worker.WorkerCommand{Slot: t.Slot, RunInstanceId: r.Run.RunInstanceId, ConfigurationRevision: r.Run.ConfigurationRevision, RunNumber: r.Run.RunNumber})
	var reply *connect.Response[worker.WorkerObservation]
	var err error
	// Inspect must also verify the accepted table at handoff and throughout
	// acquisition. Idle inventory checks and releases have no routing requirement.
	if method != "release" && slices.Contains(expected.Requirements, duck.GDCDecoder) {
		if r.Run.TriggerRouting != nil {
			cmd.Msg.TriggerDestinations, err = duck.CompileTriggerRouting(r.Run.TriggerRouting)
			if err != nil {
				return workerResult{err: err}
			}
		}
		cmd.Msg.TriggerLinks, err = duck.CompileTriggerLinks(r.Run.TriggerLinks)
		if err != nil {
			return workerResult{err: err}
		}
		cmd.Msg.SipmReadout, err = duck.CompileSipmReadout(r.Run.SipmReadout)
		if err != nil {
			return workerResult{err: err}
		}
	}
	switch method {
	case "inspect":
		reply, err = c.Inspect(call, connect.NewRequest(&worker.InspectRequest{}))
	case "prepare":
		reply, err = c.Prepare(call, cmd)
	case "release":
		reply, err = c.Release(call, cmd)
	}
	if err != nil {
		return workerResult{err: err}
	}
	if reply.Msg.Name != expected.Name || reply.Msg.Role != expected.Role || !validID(reply.Msg.Slot) {
		return workerResult{err: fmt.Errorf("unexpected worker identity at %s", t.Address)}
	}
	if reply.Msg.State == "RUNNING" && cmd.Msg.TriggerDestinations != nil && !slices.Equal(reply.Msg.TriggerDestinations, cmd.Msg.TriggerDestinations) {
		return workerResult{err: fmt.Errorf("%s did not confirm the reserved trigger routing", expected.Name)}
	}
	if reply.Msg.State == "RUNNING" && len(cmd.Msg.TriggerLinks) > 0 && !duck.EqualTriggerLinks(cmd.Msg.TriggerLinks, reply.Msg.TriggerLinks) {
		return workerResult{err: fmt.Errorf("%s did not confirm the reserved trigger links", expected.Name)}
	}
	if reply.Msg.State == "RUNNING" && cmd.Msg.SipmReadout != nil && !proto.Equal(cmd.Msg.SipmReadout, reply.Msg.SipmReadout) {
		return workerResult{err: fmt.Errorf("%s did not confirm the reserved SiPM readout", expected.Name)}
	}
	return workerResult{obs: reply.Msg}
}
func checkAvailableWorkers(ctx context.Context, r *runRecord) error {
	results := make(chan error, len(r.Workers))
	for i := range r.Workers {
		go func() {
			res := workerCall(ctx, r, i, "inspect")
			if res.err != nil {
				results <- fmt.Errorf("%s: %w", r.Run.Services[i].Name, res.err)
				return
			}
			if res.obs.State != "INITIALIZED" || res.obs.RunInstanceId != "" {
				results <- fmt.Errorf("%s already owns a run", res.obs.Name)
				return
			}
			r.Workers[i].Slot = res.obs.Slot
			observeService(r.Run.Services[i], res.obs)
			results <- nil
		}()
	}
	var err error
	for range r.Workers {
		err = errors.Join(err, <-results)
	}
	if err != nil {
		return conflict("required workers unavailable: " + err.Error())
	}
	return nil
}

// Report changes to persisted observations, excluding the time of the check.
// Only release saves final counters. Live rates have their own storage.
func observeService(s *pb.ServiceObservation, o *worker.WorkerObservation) bool {
	changed := s.State != o.State || s.Detail != o.Detail ||
		s.RunInstanceId != o.RunInstanceId || s.ConfigurationRevision != o.ConfigurationRevision ||
		!slices.Equal(s.ReadyComponents, o.ReadyComponents)
	s.State = o.State
	s.Detail = o.Detail
	s.RunInstanceId = o.RunInstanceId
	s.ConfigurationRevision = o.ConfigurationRevision
	s.ObservedAt = timestamp()
	s.ReadyComponents = o.ReadyComponents
	return changed
}

// reconcile returns the next phase and whether worker progress needs saving
// even if the run stays in the same phase.
func (r *runRecord) reconcile(ctx context.Context) (string, bool) {
	phase := r.Run.Phase
	changed := false
	cleanup := phase == "stopping" || phase == "aborting" || phase == "failing"

	gdcsReady := true
	ldcsReleased := true
	for i, s := range r.Run.Services {
		if s.Role == "gdc" && s.State != "RUNNING" {
			gdcsReady = false
		}
		if s.Role == "ldc" && !r.Workers[i].Released {
			ldcsReleased = false
		}
	}
	results := make([]workerResult, len(r.Workers))
	var wg sync.WaitGroup
	for i, t := range r.Workers {
		role := r.Run.Services[i].Role
		method := "inspect"
		switch {
		case cleanup:
			if t.Released {
				continue
			}
			if t.Slot == "" {
				r.Workers[i].Released = true
				changed = true
				continue
			}
			if phase == "stopping" && role == "gdc" && !ldcsReleased {
				continue
			}
			method = "release"
		case phase == "preparing" && (role == "gdc" || gdcsReady):
			method = "prepare"
		case phase == "preparing" && role == "ldc":
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			result := workerCall(ctx, r, i, method)
			// After a lost Release response or a restart the old slot is gone.
			if cleanup && connect.CodeOf(result.err) == connect.CodeFailedPrecondition {
				result = workerCall(ctx, r, i, "inspect")
				if result.err == nil && (result.obs.State != "INITIALIZED" || result.obs.RunInstanceId != "" || result.obs.Slot == t.Slot) {
					result.err = errors.New("worker cleanup ownership uncertain")
				}
			}
			results[i] = result
		}()
	}
	wg.Wait()
	allReady := true
	var problem string
	for i, result := range results {
		s, t := r.Run.Services[i], &r.Workers[i]
		if result.err != nil {
			detail := result.err.Error()
			if s.State != "unknown" || s.Detail != detail {
				changed = true
			}
			if s.State != "unknown" {
				r.stage(s.Role+"/"+s.Name, "unknown", detail)
			}
			s.Detail = detail
			s.State = "unknown"
			s.ObservedAt = timestamp()
			problem = s.Name + ": " + s.Detail
			allReady = false
			continue
		}
		o := result.obs
		if o == nil {
			allReady = false
			continue
		}
		if s.State != o.State || s.Detail != o.Detail {
			r.stage(s.Role+"/"+s.Name, o.State, o.Detail)
		}
		for _, component := range o.ReadyComponents {
			if !slices.Contains(s.ReadyComponents, component) {
				r.stage(s.Role+"/"+s.Name, "ready", component)
			}
		}
		if observeService(s, o) {
			changed = true
		}
		switch {
		case cleanup:
			// A writer can fail while draining its final queue after Stop.
			// Record that failure even if it is first seen on the last Release.
			if phase == "stopping" && s.Role == "gdc" && o.RunInstanceId == r.Run.RunInstanceId && o.Detail != "" {
				r.Run.Detail = s.Name + ": " + o.Detail
				phase = "failing"
			}
			if o.State == "INITIALIZED" {
				t.Released = true
				changed = true
				if o.RunInstanceId == r.Run.RunInstanceId {
					s.StatisticsAvailable = true
					s.Events = o.Events
					s.Bytes = o.Bytes
					s.Errors = o.Errors
				}
			}
		default:
			if o.Slot != t.Slot || o.RunInstanceId != r.Run.RunInstanceId || o.ConfigurationRevision != r.Run.ConfigurationRevision || o.Detail != "" || o.State == "INITIALIZED" || o.State == "STOPPING" {
				problem = fmt.Sprintf("%s reported %s for instance %s: %s", s.Name, o.State, o.RunInstanceId, o.Detail)
			}
			if o.State == "RUNNING" {
				for _, component := range s.Requirements {
					if !strings.HasSuffix(component, " disabled") && !slices.Contains(o.ReadyComponents, component) {
						problem = fmt.Sprintf("%s has not acknowledged %s", s.Name, component)
						break
					}
				}
			}
			if o.State != "RUNNING" {
				if phase == "ready" || phase == "acquiring" {
					problem = fmt.Sprintf("%s lost readiness: %s %s", s.Name, o.State, o.Detail)
				}
				allReady = false
			}
		}
	}
	if cleanup {
		for _, t := range r.Workers {
			if !t.Released {
				return phase, changed
			}
		}
		switch phase {
		case "aborting":
			return "aborted", changed
		case "failing":
			return "failed", changed
		default:
			return "stopped", changed
		}
	}
	created, _ := time.Parse(time.RFC3339Nano, r.Run.CreatedAt)
	if phase == "preparing" && time.Since(created) > preparationTimeout {
		problem = "preparation timed out"
	}
	if problem != "" {
		r.Run.Detail = problem
		return "failing", changed
	}
	if allReady && phase != "acquiring" {
		return "ready", changed
	}
	return phase, changed
}

// The common row lock serializes all controllers. Persist idle slots in a
// separate commit before dispatch. A rollback can safely replay any worker RPC.
func (s *DuckAPIServer) advance(ctx context.Context) error {
	tx, e := s.historyDB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	h, e := readHead(ctx, tx, true)
	if e != nil {
		return e
	}
	id, pending, err := pendingRestart(ctx, tx, h)
	if err != nil {
		return err
	}
	if pending {
		// Release the lifecycle head so other clients can see and reject conflicts immediately.
		if err := tx.Commit(); err != nil {
			return err
		}
		return s.executeRestart(ctx, id)
	}
	if h.active == "" {
		return nil
	}
	r, e := readRun(ctx, tx, h.active)
	if e != nil {
		return e
	}
	previous := r.Run.Phase
	phase, changed := r.reconcile(ctx)
	if phase == "ready" {
		if err := verifyConfiguration(tx, &r); err != nil {
			phase = "failing"
			r.Run.Detail = err.Error()
		}
	}
	// Always check ownership, readiness and timeouts. Only the JSON write
	// can wait when the checks produced no new information.
	now := time.Now().UTC()
	if phase == previous && !changed && !runHeartbeatDue(r.Run.UpdatedAt, now) {
		return tx.Commit()
	}
	r.Run.Phase = phase
	r.Run.UpdatedAt = now.Format(time.RFC3339Nano)
	terminal := phase == "failed" || phase == "aborted" || phase == "stopped"
	if phase != previous {
		r.stage("", phase, r.Run.Detail)
		if phase == "ready" {
			r.Run.ReadyAt = r.Run.UpdatedAt
			_, e = tx.ExecContext(ctx, "UPDATE runs SET start=CURRENT_TIMESTAMP WHERE id=? AND start IS NULL", r.Run.RunNumber)
			if e != nil {
				return e
			}
		}
		if terminal {
			r.Run.FinishedAt = r.Run.UpdatedAt
			if e = finishRun(ctx, tx, &r); e != nil {
				return e
			}
			h.active = ""
		}
		if e = updateOutcome(ctx, tx, r.Run.OperationId, phase, r.Run.Detail); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "UPDATE runControl SET active_instance=?,revision=? WHERE id=1", h.active, uuid.NewString()); e != nil {
			return e
		}
	}
	if e = saveRun(ctx, tx, &r); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	if previous != phase {
		s.onRunPhaseChange(r.Run)
	}
	return nil
}

// Run external side effects only after the new phase is committed.
func (s *DuckAPIServer) onRunPhaseChange(run *pb.Acquisition) {
	switch run.Phase {
	case "ready":
		s.notifyTopi("start", run.RunNumber)
		if !s.devVersion {
			if err := os.WriteFile("/tmp/date_runnumber.txt", []byte(strconv.Itoa(int(run.RunNumber))), 0644); err != nil {
				log.Printf("write run number: %v", err)
			}
		}
	case "stopped", "failed":
		if run.ReadyAt != "" {
			s.notifyTopi("stop", run.RunNumber)
		}
	}
}

func finishRun(ctx context.Context, tx *sql.Tx, r *runRecord) error {
	for i, s := range r.Run.Services {
		if !s.StatisticsAvailable {
			continue
		}
		column := "ldc_id"
		if s.Role == "gdc" {
			column = "gdc_id"
		}
		for _, metric := range []struct {
			table, field string
			value        int64
		}{{"events", "events", s.Events}, {"data", "bytes", s.Bytes}, {"errors", "errors", s.Errors}} {
			q := fmt.Sprintf("INSERT INTO %s(run,%s,%s) VALUES(?,?,?)", metric.table, column, metric.field)
			if _, e := tx.ExecContext(ctx, q, r.Run.RunNumber, r.Workers[i].ID, metric.value); e != nil {
				return e
			}
		}
	}
	if _, e := tx.ExecContext(ctx, "UPDATE runs SET stop=CURRENT_TIMESTAMP WHERE id=?", r.Run.RunNumber); e != nil {
		return e
	}
	_, e := tx.ExecContext(ctx, "INSERT INTO runs (start,stop) VALUES(NULL,NULL)")
	return e
}
func (s *DuckAPIServer) driveLifecycle(ctx context.Context) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if e := s.advance(ctx); e != nil {
				log.Printf("run lifecycle: %v", e)
				select {
				case <-ctx.Done():
					return
				case <-time.After(3 * time.Second):
				}
			}
		}
	}
}
