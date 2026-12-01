package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"sync"

	"connectrpc.com/connect"
	"github.com/centrifugal/centrifuge-go"
	duck "github.com/jmbenlloch/next_duck/pkg"
	pb "github.com/jmbenlloch/next_duck/rpc/control"
	pbconnect "github.com/jmbenlloch/next_duck/rpc/control/controlconnect"
)

type server struct {
	lifecycle      duck.WorkerLifecycle
	startPending   bool
	ctx            context.Context
	cancelCtx      context.CancelFunc
	configFilename string
	serverName     string

	// Thread-safe state management
	state      duck.StateType
	stateMutex sync.RWMutex
	ctxMutex   sync.RWMutex // Protects ctx and cancelCtx fields
	logger     duck.DuckLogger
	metrics    *MetricsRegistry

	// Singleton gdcServer control
	runActive     bool
	runActiveCond *sync.Cond
}

// Thread-safe state access
func (s *server) getState() duck.StateType {
	s.stateMutex.RLock()
	defer s.stateMutex.RUnlock()
	return s.state
}

// Thread-safe context access
// Uses ctxMutex for synchronization if context was set via StartRun/StopRun.
// Also works correctly if tests set s.ctx directly without using the mutex.
func (s *server) getContext() context.Context {
	s.ctxMutex.RLock()
	ctx := s.ctx
	s.ctxMutex.RUnlock()
	return ctx
}

func (s *server) setState(newState duck.StateType) {
	s.stateMutex.Lock()
	defer s.stateMutex.Unlock()

	s.state = newState
	s.logger.State(newState)
}

// A cancellation can arrive at any point during listener/writer initialization.
func (s *server) markReady() {
	s.stateMutex.Lock()
	defer s.stateMutex.Unlock()
	if s.state == duck.STARTING && s.getContext().Err() == nil {
		s.state = duck.RUNNING
		s.logger.State(s.state)
	}
}

// stopOnLocalError handles errors that occur during data processing.
// It cancels the context to stop all goroutines and signals gdcServer to exit.
// The error is logged to Centrifuge so API can coordinate system-wide stop.
// This is idempotent - safe to call multiple times.
func (s *server) stopOnLocalError(errMsg string) {
	duck.Attempt(s.getContext()).Fail(fmt.Errorf("%s", errMsg))
	s.logger.Slog.Error(errMsg)

	// Cancel context to stop local goroutines
	s.ctxMutex.Lock()
	if s.cancelCtx != nil {
		s.cancelCtx()
	}
	s.ctxMutex.Unlock()

	// Signal gdcServer to exit its wait loop and return to INITIALIZED
	s.runActiveCond.L.Lock()
	s.runActive = false
	s.runActiveCond.Broadcast()
	s.runActiveCond.L.Unlock()
}

func (s *server) StartRun(ctx context.Context, in *connect.Request[pb.DuckRequest]) (*connect.Response[pb.DuckReply], error) {
	var result *connect.Response[pb.DuckReply]
	err := s.lifecycle.Legacy(func() error { result = s.start(nil); return nil })
	return result, err
}

func (s *server) start(attempt *duck.WorkerAttempt) *connect.Response[pb.DuckReply] {
	s.stateMutex.Lock()

	if s.state != duck.INITIALIZED {
		s.stateMutex.Unlock()
		return connect.NewResponse(&pb.DuckReply{Message: "Cannot start before stop"})
	}

	// Setup context (protected by ctxMutex to prevent data race with changeStateOnStop)
	s.ctxMutex.Lock()
	s.ctx = duck.WithAttempt(context.Background(), attempt)
	s.ctx, s.cancelCtx = context.WithCancel(s.ctx)
	s.ctx = context.WithValue(s.ctx, "cancelCtx", s.cancelCtx)
	s.ctx = context.WithValue(s.ctx, "server", s)
	s.ctxMutex.Unlock()

	// Reset counters
	s.metrics.Reset()

	// Transition state to STARTING (will become RUNNING after listener is ready)
	s.state = duck.STARTING
	s.logger.State(duck.STARTING)

	s.stateMutex.Unlock()

	// Signal gdcServer singleton to start accepting connections
	s.runActiveCond.L.Lock()
	s.startPending = true
	s.runActive = true
	s.runActiveCond.Broadcast()
	s.runActiveCond.L.Unlock()

	return connect.NewResponse(&pb.DuckReply{Message: "Started"})
}

func (s *server) StopRun(ctx context.Context, in *connect.Request[pb.DuckRequest]) (*connect.Response[pb.DuckReply], error) {
	var result *connect.Response[pb.DuckReply]
	err := s.lifecycle.Legacy(func() error { result = s.stop(); return nil })
	return result, err
}
func (s *server) stop() *connect.Response[pb.DuckReply] {
	s.stateMutex.Lock()

	// Already stopped - return success (idempotent, handles local error recovery)
	if s.state == duck.INITIALIZED {
		s.stateMutex.Unlock()
		return connect.NewResponse(&pb.DuckReply{Message: "Stopped"})
	}

	if s.state != duck.RUNNING && s.state != duck.STARTING && !(s.state == duck.STOPPING && duck.Attempt(s.getContext()) != nil) {
		s.stateMutex.Unlock()
		return connect.NewResponse(&pb.DuckReply{Message: "Can not stop before start"})
	}

	// Transition state to STOPPING while cleanup happens
	s.state = duck.STOPPING
	s.logger.State(duck.STOPPING)

	s.stateMutex.Unlock()

	// Cancel context (protected by ctxMutex to prevent data race)
	s.ctxMutex.Lock()
	s.cancelCtx()
	s.ctxMutex.Unlock()

	// Signal gdcServer singleton to stop accepting connections
	s.runActiveCond.L.Lock()
	s.runActive = false
	s.runActiveCond.Broadcast()
	s.runActiveCond.L.Unlock()

	return connect.NewResponse(&pb.DuckReply{Message: "Stopped"})
}

func (s *server) GetState(ctx context.Context, in *connect.Request[pb.DuckRequest]) (*connect.Response[pb.DuckReply], error) {
	s.logger.State(s.getState())
	return connect.NewResponse(&pb.DuckReply{Message: s.getState().String()}), nil
}

func (s *server) GetRunStatistics(ctx context.Context, in *connect.Request[pb.DuckRequest]) (*connect.Response[pb.RunStatisticsReply], error) {
	response := pb.RunStatisticsReply{
		Events: s.metrics.GetEventCounter(),
		Bytes:  s.metrics.GetBytesCounter(),
		Errors: s.metrics.GetEvtErrorCounter(),
	}
	return connect.NewResponse(&response), nil
}

func (s *server) PingDevices(ctx context.Context, in *connect.Request[pb.DuckRequest]) (*connect.Response[pb.PingReply], error) {
	// GDC doesn't implement ping functionality, but returns true for compatibility
	return connect.NewResponse(&pb.PingReply{Success: true}), nil
}

func main() {
	configFilename := flag.String("config", "", "Configuration file path")
	serverName := flag.String("name", "", "Server name")
	flag.Parse()

	configuration, err := duck.ReadConfiguration(*configFilename, nil, nil)
	if err != nil {
		log.Fatalf("error reading configuration: %v", err)
		return
	}

	gdcConfiguration, err := duck.GetGDCConfiguration(configuration.GDCs, *serverName)
	if err != nil {
		log.Fatalf("error reading GDC configuration: %v", err)
	}
	logger := duck.NewDuckLogger(gdcConfiguration.Name, nil, slog.LevelInfo)

	configFile, err := duck.ReadConfigurationFile(*configFilename)
	if err != nil {
		log.Fatalf("error reading configuration file: %v", err)
		return
	}

	// Only connect to Centrifuge if port is configured (allow disabling in tests)
	var sub *centrifuge.Subscription
	if configFile.Centrifugal.Port != 0 {
		sub, err = duck.CreateNewSubscription(configFile.Centrifugal, gdcConfiguration.Name)
		if err != nil {
			log.Fatalf("error starting centrifuge: %v", err)
		}
	}
	logger = duck.NewDuckLogger(gdcConfiguration.Name, sub, configFile.LogLevel)

	// Create metrics registry
	metrics := NewMetricsRegistry()

	// Start ConnectRPC listener (HTTP server)
	// Note: GRPCPort field name is historical - this is actually an HTTP/ConnectRPC port
	lis, err := net.Listen("tcp", fmt.Sprintf(":%d", gdcConfiguration.GRPCPort))
	if err != nil {
		log.Fatalf("Error listening on ConnectRPC port: %v", err)
	}

	startPrometheus(metrics, gdcConfiguration.PrometheusPort, configFile.GoStats, logger)

	s := &server{
		configFilename: *configFilename,
		serverName:     *serverName,
		state:          duck.INITIALIZED,
		logger:         logger,
		metrics:        metrics,
		runActiveCond:  sync.NewCond(&sync.Mutex{}),
	}

	// Start gdcServer as singleton - runs once for the lifetime of the process
	go gdcServer(s, s.configFilename, s.serverName)

	mux := http.NewServeMux()
	s.lifecycle.Name = s.serverName
	s.lifecycle.Role = "gdc"
	s.lifecycle.State = s.getState
	s.lifecycle.Start = func(a *duck.WorkerAttempt) error {
		if result := s.start(a); result.Msg.Message != "Started" {
			return fmt.Errorf("%s", result.Msg.Message)
		}
		return nil
	}
	s.lifecycle.Stop = func() error { s.stop(); return nil }
	s.lifecycle.Statistics = func() *pb.RunStatisticsReply { r, _ := s.GetRunStatistics(context.Background(), nil); return r.Msg }
	workerPath, workerHandler := pbconnect.NewLifecycleWorkerV2Handler(&s.lifecycle)
	mux.Handle(workerPath, workerHandler)
	path, handler := pbconnect.NewRunControlHandler(s)
	mux.Handle(path, handler)
	httpServer := &http.Server{
		Addr:    fmt.Sprintf(":%d", gdcConfiguration.GRPCPort),
		Handler: mux,
	}
	err = httpServer.Serve(lis)
	if err != nil {
		message := fmt.Errorf("failed to serve ConnectRPC server: %w", err)
		logger.Slog.Error(message.Error())
	}
}
