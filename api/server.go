package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/centrifugal/centrifuge-go"
	"github.com/getsentry/sentry-go"
	sentryhttp "github.com/getsentry/sentry-go/http"
	_ "github.com/go-sql-driver/mysql"
	duck "github.com/jmbenlloch/next_duck/pkg"
	pbconnect "github.com/jmbenlloch/next_duck/rpc/api/apiconnect"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

var logger duck.DuckLogger
var configFilename string

// corsMiddleware adds CORS headers to all responses
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, Connect-Protocol-Version, Connect-Timeout-Ms")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Expose-Headers", "Connect-Protocol-Version, Connect-Timeout-Ms")

		// Handle preflight requests
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// loggingMiddleware logs HTTP requests
func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("method=%s, uri=%s, remote_ip=%s", r.Method, r.URL.Path, r.RemoteAddr)
		next.ServeHTTP(w, r)
	})
}

func isWorkerFailureMessage(message *duck.Message, localHost string) bool {
	if message == nil {
		return false
	}
	if message.Type != duck.MessageError || !message.StopProcesses {
		return false
	}
	// The API subscribes to the global error stream. Ignore its own error
	// publications to avoid recursive failure notifications from local control errors.
	return message.Host != localHost
}

func main() {
	configFilenameFlag := flag.String("config", "", "Configuration file path")
	printMessages := flag.Bool("messages", false, "Print to stdout Centrifuge messages")
	debug := flag.Bool("debug", false, "Change port to 1324 instead of 1323")
	portFlag := flag.Int("port", 0, "Port to listen on (default: 1323, or 1324 if debug)")
	bootstrap := flag.String("bootstrap-admin", "", "Create the first administrator and exit (read password from standard input)")
	flag.Parse()
	sentryEnabled := initializeSentry()
	if sentryEnabled {
		defer sentry.Flush(sentryFlushTimeout)
	}

	configFilename = *configFilenameFlag
	configuration, err := duck.ReadConfigurationFile(configFilename)
	if err != nil {
		captureFatalSentryError(err, "read-configuration")
		panic(err)
	}
	// Use retry logic with 10 retries and 1 second initial delay
	// Total max wait time: ~63 seconds (1+2+4+8+16+32)
	db, err := duck.ParseDatabaseConfigurationWithRetry(configuration.Database, 10, 1*time.Second, nil, nil)
	if err != nil {
		captureFatalSentryError(err, "connect-database")
		panic(err)
	}

	auth := newAuthServer(db, configuration.AuthEnabled)
	if *bootstrap != "" {
		// Allow CRLF and read one extra byte so oversized input fails validation.
		password, err := io.ReadAll(io.LimitReader(os.Stdin, maxPasswordBytes+3))
		if err != nil {
			log.Fatal("Cannot read bootstrap password")
		}
		if err := auth.bootstrap(context.Background(), *bootstrap, strings.TrimSuffix(strings.TrimSuffix(string(password), "\n"), "\r")); err != nil {
			log.Fatal(err)
		}
		log.Print("Created initial DUCK administrator")
		return
	}
	if auth.enabled {
		if err := auth.checkInstallation(context.Background()); err != nil {
			log.Fatal(err)
		}
	}
	userCentrifugal := "api"

	var centrifugalToken string
	if !auth.enabled {
		centrifugalToken = duck.ConnToken("js", 0, configuration.Centrifugal.Token)
	}

	apiServer := NewDuckAPIServer(db, configFilename, centrifugalToken, *debug)

	apiServer.authEnabled = auth.enabled
	apiServer.messageSigningKey = configuration.Centrifugal.Token
	fn := func(message *duck.Message) {
		if message.Type == duck.MessageMetric {
			return
		}
		if *printMessages {
			log.Printf("Message: %s", message)
		}
		if isWorkerFailureMessage(message, "api") {
			log.Printf(
				"worker failure reported by message host=%s type=%s stop_processes=%t value=%q run=%d",
				message.Host,
				message.Type,
				message.StopProcesses,
				message.Value,
				message.RunNumber,
			)
			if validID(message.RunInstanceID) {
				// The worker retains the failure in its observation. Wake reconciliation
				// promptly; a delayed publication can never retarget the active instance.
				go func(target string) {
					snap, err := apiServer.snapshot(context.Background())
					if err != nil || snap.Current == nil || snap.Current.RunInstanceId != target {
						return
					}
					_ = apiServer.advance(context.Background())
				}(message.RunInstanceID)
			}
		}
	}
	var sub *centrifuge.Subscription
	if configuration.Centrifugal.Port != 0 {
		var errSub error
		sub, errSub = duck.CreateNewSubscriptionWithFnReadout(configuration.Centrifugal, userCentrifugal, fn)
		if errSub != nil {
			captureFatalSentryError(errSub, "connect-centrifuge")
			panic(errSub)
		}
	}
	logger = duck.NewDuckLogger("api", sub, configuration.LogLevel)
	path, handler := pbconnect.NewDuckAPIHandler(
		apiServer,
		connect.WithInterceptors(sentryConnectInterceptor(), auth.interceptor()),
	)

	// Create HTTP mux and mount ConnectRPC handler
	mux := http.NewServeMux()

	// Mount ConnectRPC handler with /daq prefix for reverse proxy compatibility
	// Use StripPrefix to remove /daq before passing to the ConnectRPC handler
	pathPrefix := "/daq"
	mux.Handle(pathPrefix+path, http.StripPrefix(pathPrefix, handler))
	lifecyclePath, lifecycleHandler := pbconnect.NewRunLifecycleV2Handler(apiServer, connect.WithInterceptors(sentryConnectInterceptor(), auth.interceptor()))
	mux.Handle(pathPrefix+lifecyclePath, http.StripPrefix(pathPrefix, lifecycleHandler))
	authPath, authHandler := pbconnect.NewAuthHandler(auth, connect.WithInterceptors(sentryConnectInterceptor(), auth.interceptor()))
	mux.Handle(pathPrefix+authPath, http.StripPrefix(pathPrefix, authHandler))
	go apiServer.driveLifecycle(context.Background())

	// Add health check endpoint for Docker healthchecks (with prefix)
	mux.HandleFunc(pathPrefix+"/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	})

	// Also keep health check at root for backward compatibility
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	})
	metricsRegistry := prometheus.NewRegistry()
	metrics := newAPIMetrics(apiServer.queries, apiServer)
	metricsRegistry.MustRegister(metrics)
	mux.Handle("/metrics", auth.metrics(promhttp.HandlerFor(metricsRegistry, promhttp.HandlerOpts{})))

	// Apply middleware
	handlerWithMiddleware := loggingMiddleware(corsMiddleware(mux))
	sentryMiddleware := sentryhttp.New(sentryhttp.Options{
		Repanic:         true,
		WaitForDelivery: false,
	})
	instrumentedHandler := sentryMiddleware.Handle(handlerWithMiddleware)

	// Start server with HTTP/2 support for ConnectRPC
	port := 1323
	if *debug {
		port = 1324
	}
	if *portFlag != 0 {
		port = *portFlag
	}

	// Use h2c (HTTP/2 Cleartext) to support both HTTP/1.1 and HTTP/2 without TLS
	h2s := &http2.Server{}
	server := &http.Server{
		Addr:    fmt.Sprintf(":%d", port),
		Handler: h2c.NewHandler(instrumentedHandler, h2s),
	}

	log.Printf("Starting server on :%d with ConnectRPC endpoints", port)
	err = server.ListenAndServe()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		captureFatalSentryError(err, "serve-http")
		log.Fatal(err)
	}
}
