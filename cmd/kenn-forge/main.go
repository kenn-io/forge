package main

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/browserlogin"
	"go.kenn.io/forge/internal/cli/ghcli"
	"go.kenn.io/forge/internal/cli/serve"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonruntime"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/devbox"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/githubapp"
	"go.kenn.io/forge/internal/linekinds"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/profiler"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/server/fleetapi"
	"go.kenn.io/forge/internal/server/hostapi"
	"go.kenn.io/forge/internal/server/mcpapi"
	"go.kenn.io/forge/internal/server/syncevents"
	"go.kenn.io/forge/internal/shutdownbudget"
	"go.kenn.io/forge/internal/stacks"
	"go.kenn.io/forge/internal/telemetry"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/internal/web"
	"go.kenn.io/forge/platform"
	"go.kenn.io/kit/agentsetup"
	"go.kenn.io/kit/daemon"
)

type splitLogHandler struct {
	handlers []slog.Handler
}

type serveReadyListener struct {
	net.Listener
	notifyReady func()
}

func (l serveReadyListener) Accept() (net.Conn, error) {
	l.notifyReady()
	return l.Listener.Accept()
}

func newMCPStartupHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "MCP is unavailable during startup", http.StatusServiceUnavailable)
	})
}

func bindDaemonListeners(cfg *config.Config) (net.Listener, net.Listener, error) {
	primaryAddr := cfg.ListenAddr()
	network := "tcp"
	if ip := net.ParseIP(cfg.Host); ip != nil && ip.IsUnspecified() {
		network = "tcp6"
		if ip.To4() != nil {
			network = "tcp4"
		}
	}
	primary, err := (&net.ListenConfig{}).Listen(context.Background(), network, primaryAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen on %s: %w", primaryAddr, err)
	}
	if cfg.MCPPort() == 0 || cfg.MCPSharesMainListener() {
		return primary, nil, nil
	}
	mcpAddr := cfg.MCPListenAddr()
	mcpListener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", mcpAddr)
	if err != nil {
		_ = primary.Close()
		return nil, nil, fmt.Errorf("listen for MCP on %s: %w", mcpAddr, err)
	}
	return primary, mcpListener, nil
}

func (h splitLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, handler := range h.handlers {
		if handler.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (h splitLogHandler) Handle(ctx context.Context, r slog.Record) error {
	for _, handler := range h.handlers {
		if !handler.Enabled(ctx, r.Level) {
			continue
		}
		if err := handler.Handle(ctx, r.Clone()); err != nil {
			return err
		}
	}
	return nil
}

func (h splitLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	handlers := make([]slog.Handler, 0, len(h.handlers))
	for _, handler := range h.handlers {
		handlers = append(handlers, handler.WithAttrs(attrs))
	}
	return splitLogHandler{handlers: handlers}
}

func (h splitLogHandler) WithGroup(name string) slog.Handler {
	handlers := make([]slog.Handler, 0, len(h.handlers))
	for _, handler := range h.handlers {
		handlers = append(handlers, handler.WithGroup(name))
	}
	return splitLogHandler{handlers: handlers}
}

var (
	version                = "dev"
	commit                 = "unknown"
	buildDate              = "unknown"
	runtimePublishGatePath string
	runtimeServeGatePath   string
	runtimeShutdownDelay   string
)

var runServer = run

type versionOutput struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildDate string `json:"buildDate"`
}

func main() {
	os.Exit(runMain())
}

var errRestartRequested = errors.New("restart requested")

func runMain() int {
	closeLog, err := configureLogging(os.Stderr)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "configure logging: %v\n", err)
		return 1
	}
	defer func() {
		if err := closeLog(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "close log file: %v\n", err)
		}
	}()

	if err := runCLI(cliArgs(os.Args), os.Stdout); err != nil {
		if errors.Is(err, agentsetup.ErrNotReady) {
			return 1
		}
		if exit, ok := errors.AsType[*ghcli.ExitError](err); ok {
			return exit.Code
		}
		if _, ok := errors.AsType[*apiVerbError](err); ok {
			_, _ = fmt.Fprintln(os.Stderr, err)
			return exitCodeForAPIVerb(err)
		}
		slog.Error("fatal", "err", err)
		return 1
	}
	return 0
}

func configureLogging(stderr io.Writer) (func() error, error) {
	level, err := parseLogLevel(os.Getenv("KENN_FORGE_LOG_LEVEL"))
	if err != nil {
		return nil, err
	}

	var file *os.File
	logFile := strings.TrimSpace(os.Getenv("KENN_FORGE_LOG_FILE"))
	stderrLevel := level
	if logFile != "" {
		stderrLevel = slog.LevelInfo
	}
	if raw := os.Getenv("KENN_FORGE_LOG_STDERR_LEVEL"); strings.TrimSpace(raw) != "" {
		stderrLevel, err = parseLogLevel(raw)
		if err != nil {
			return nil, err
		}
	}

	handlers := []slog.Handler{
		tokenauth.NewRedactingHandler(slog.NewTextHandler(
			stderr,
			&slog.HandlerOptions{Level: stderrLevel},
		)),
	}
	if logFile != "" {
		if err := os.MkdirAll(filepath.Dir(logFile), 0o700); err != nil {
			return nil, fmt.Errorf("create log directory: %w", err)
		}
		file, err = os.OpenFile(
			logFile,
			os.O_CREATE|os.O_WRONLY|os.O_APPEND,
			0o600,
		)
		if err != nil {
			return nil, fmt.Errorf("open log file: %w", err)
		}
		handlers = append(
			handlers,
			tokenauth.NewRedactingHandler(slog.NewTextHandler(
				file,
				&slog.HandlerOptions{Level: level},
			)),
		)
	}

	slog.SetDefault(slog.New(splitLogHandler{handlers: handlers}))
	slog.Debug(
		"logging configured",
		"level", level.String(),
		"stderr_level", stderrLevel.String(),
		"file", logFile,
	)

	return func() error {
		if file == nil {
			return nil
		}
		return file.Close()
	}, nil
}

func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf(
			"unsupported KENN_FORGE_LOG_LEVEL %q", raw,
		)
	}
}

func writeVersion(stdout io.Writer, asJSON bool) error {
	if !asJSON {
		_, err := fmt.Fprintf(
			stdout,
			"kenn-forge %s (%s) built %s\n",
			version, commit, buildDate,
		)
		return err
	}
	return json.MarshalEncode(jsontext.NewEncoder(stdout), versionOutput{
		Name:      "kenn-forge",
		Version:   version,
		Commit:    commit,
		BuildDate: buildDate,
	})
}

func runPtyOwner(root, session, cwd, commandJSON, keepEnv string) error {
	if session == "" {
		return errors.New("pty-owner session is required")
	}
	if root == "" {
		return errors.New("pty-owner root is required")
	}
	if cwd == "" {
		return errors.New("pty-owner cwd is required")
	}
	var command []string
	if commandJSON != "" {
		if err := json.Unmarshal([]byte(commandJSON), &command); err != nil {
			return fmt.Errorf("parse pty-owner command-json: %w", err)
		}
	}
	// Configured variables arrive in this environment; keeping them by name
	// applies them after the owner strips credentials.
	var extraEnv map[string]string
	for name := range strings.SplitSeq(keepEnv, ",") {
		if value, ok := os.LookupEnv(name); ok && name != "" {
			if extraEnv == nil {
				extraEnv = make(map[string]string)
			}
			extraEnv[name] = value
		}
	}
	return ptyowner.RunOwner(context.Background(), ptyowner.Options{
		Root:     root,
		Session:  session,
		Cwd:      cwd,
		Command:  command,
		ExtraEnv: extraEnv,
	})
}

func readConfigValue(configPath, key string, stdout io.Writer) error {
	if err := config.EnsureDefault(configPath); err != nil {
		return fmt.Errorf("ensure config: %w", err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	switch key {
	case "port":
		_, err := fmt.Fprintf(stdout, "%d\n", cfg.Port)
		return err
	default:
		return fmt.Errorf("unsupported config key %q", key)
	}
}

func writeRuntimeStatus(dataDir string, asJSON bool, stdout io.Writer) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf(
			"create data directory %s: %w", dataDir, err,
		)
	}

	st, err := runtimelock.Read(dataDir)
	if err != nil {
		return fmt.Errorf("read runtime status: %w", err)
	}

	return runtimelock.FormatStatus(stdout, st, asJSON)
}

func logRuntimeConfig(logger *slog.Logger, cfg *config.Config) {
	sources := cfg.RuntimeSources()
	endpointValue := "configured"
	if endpoint, err := url.Parse(cfg.RoborevEndpoint()); err == nil && endpoint.Host != "" {
		endpointValue = endpoint.Scheme + "://" + endpoint.Host
	}
	logger.Info("runtime configuration",
		"host", cfg.Host, "host_source", sources["host"],
		"port", cfg.Port, "port_source", sources["port"],
		"data_dir", cfg.DataDir, "data_dir_source", sources["data_dir"],
		"allowed_hosts", cfg.AllowedHosts, "allowed_hosts_source", sources["allowed_hosts"],
		"require_auth", cfg.API.RequireAuth, "require_auth_source", sources["api.require_auth"],
		"trust_reverse_proxy", cfg.TrustReverseProxy, "trust_reverse_proxy_source", sources["trust_reverse_proxy"],
		"roborev_endpoint", endpointValue, "roborev_endpoint_source", sources["roborev.endpoint"],
	)
}

func detachRuntimeSessionsForRestart(executionWorker bool) bool {
	return executionWorker || cmp.Or(os.Getenv("KENN_FORGE_DEV_RESTART"), "1") == "1"
}

// restartShutdownResult stops a restart whose shutdown did not finish. Services
// and sessions may still be running against a closed database, so the process
// must exit rather than start a second Forge beside them.
func restartShutdownResult(result error, shutdownErrs []mainShutdownError) error {
	if !errors.Is(result, errRestartRequested) || len(shutdownErrs) == 0 {
		return result
	}
	errs := make([]error, 0, len(shutdownErrs))
	for _, shutdownErr := range shutdownErrs {
		if !shutdownErr.nonBlockingRestart {
			errs = append(errs, fmt.Errorf("%s: %w", shutdownErr.message, shutdownErr.err))
		}
	}
	if len(errs) == 0 {
		return result
	}
	return fmt.Errorf("restart aborted, shutdown incomplete: %w", errors.Join(errs...))
}

func run(opts serve.Options) error {
	browserSessions := browserlogin.NewSessionStore(time.Now)
	for {
		err := runWithTelemetry(context.Background(), opts, func(opts telemetry.Options) telemetry.Client {
			return telemetry.NewReporterOrDisabled(opts)
		}, browserSessions)
		if !errors.Is(err, errRestartRequested) {
			return err
		}
	}
}

func runWithTelemetry(parent context.Context, opts serve.Options, newReporter func(telemetry.Options) telemetry.Client, browserSessions *browserlogin.Store) (runErr error) {
	configPath := opts.ConfigPath
	cfg, err := config.LoadOrCreateWithOverrides(configPath, opts.ConfigOverrides)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	logRuntimeConfig(slog.Default(), cfg)
	if err := validateBackgroundLaunchConfig(cfg); err != nil {
		return err
	}
	if cfg.ExecutionWorker.Enabled && (runtime.GOOS != "linux" || uint32(os.Getuid()) != cfg.ExecutionWorker.UID) {
		return errors.New("execution worker must run as its configured non-root Linux account")
	}
	slog.Debug(
		"config loaded",
		"config_path", configPath,
		"data_dir", cfg.DataDir,
		"db_path", cfg.DBPath(),
		"listen_addr", cfg.ListenAddr(),
		"repo_count", len(cfg.Repos),
	)

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf(
			"create data directory %s: %w", cfg.DataDir, err,
		)
	}

	lockHandle, err := runtimelock.Acquire(parent, cfg.DataDir)
	if err != nil {
		if cerr, ok := errors.AsType[*runtimelock.CollisionError](err); ok {
			runtimelock.FormatCollisionBanner(
				os.Stderr, cerr, configPath, config.DefaultConfigPath(),
			)
			return fmt.Errorf(
				"another kenn-forge is already running on %s",
				cfg.DataDir,
			)
		}
		return fmt.Errorf("acquire runtime lock: %w", err)
	}
	defer func() {
		if err := lockHandle.Release(); err != nil {
			slog.Warn("release runtime lock", "err", err)
		}
	}()

	ctx, stopSignals := signal.NotifyContext(
		parent,
		syscall.SIGINT,
		syscall.SIGTERM,
	)
	ctx, cancelRestart := context.WithCancelCause(ctx)
	defer cancelRestart(nil)
	stopSignalsOnce := sync.OnceFunc(stopSignals)
	defer stopSignalsOnce()

	assets, err := web.Assets()
	if err != nil {
		return fmt.Errorf("load frontend assets: %w", err)
	}

	// API auth: the token is always minted (thin clients read it from
	// the well-known data_dir path), but only enforced when
	// [api].require_auth is set.
	authToken, err := runtimelock.EnsureAuthToken(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("ensure auth token: %w", err)
	}
	var federationCredentials *federationauth.Store
	var federationEnrollments *federation.Store
	if !cfg.ExecutionWorker.Enabled {
		federationCredentials, err = federationauth.Open(
			federationauth.DefaultStorePath(cfg.DataDir),
		)
		if err != nil {
			return fmt.Errorf("open federation credential store: %w", err)
		}
		federationEnrollments, err = federation.Open(
			federation.DefaultStorePath(cfg.DataDir), federation.StoreOptions{},
		)
		if err != nil {
			return fmt.Errorf("open federation enrollment store: %w", err)
		}
		if err := validateFederationHubOrigin(cfg, federationEnrollments); err != nil {
			return err
		}
	}
	ln, mcpLn, err := bindDaemonListeners(cfg)
	if err != nil {
		return err
	}
	ownedAddrs := []string{ln.Addr().String()}
	if mcpLn != nil {
		ownedAddrs = append(ownedAddrs, mcpLn.Addr().String())
	}
	mcpListenAddr := cfg.MCPListenAddr()
	mcpURL := cfg.MCPURL()
	if cfg.MCP.Enabled == nil && cfg.MCPEnabled() {
		slog.Info("MCP companion enabled by default; set [mcp] enabled = false to disable", "url", mcpURL)
	}
	closeListeners := func() {
		_ = ln.Close()
		if mcpLn != nil {
			_ = mcpLn.Close()
		}
	}
	if ip := net.ParseIP(cfg.Host); ip != nil && !ip.IsLoopback() && !cfg.API.RequireAuth {
		slog.Warn(
			"binding a non-loopback address: the API has no"+
				" authentication, so the bound network is the trust"+
				" boundary (e.g. a tailnet with ACLs)",
			"host", cfg.Host,
		)
	}

	runtimeIdentity, err := daemonruntime.NewIdentity(ln.Addr(), daemonruntime.IdentityOptions{
		Version: version, Commit: commit, DataDir: cfg.DataDir, ConfigPath: configPath,
		BasePath: cfg.BasePath, RequireAuth: cfg.API.RequireAuth,
		MCPListenAddr: mcpListenAddr,
	})
	if err != nil {
		closeListeners()
		return fmt.Errorf("build daemon runtime identity: %w", err)
	}
	if err := lockHandle.WriteMetadata(runtimeIdentity.LockMetadata); err != nil {
		slog.Warn("write runtime metadata", "err", err)
	}
	proof, err := daemon.NewProof([]byte(authToken))
	if err != nil {
		closeListeners()
		return fmt.Errorf("initialize daemon proof: %w", err)
	}
	daemonProofHandler, err := proof.NewPingHandler(runtimeIdentity.Record)
	if err != nil {
		closeListeners()
		return fmt.Errorf("initialize daemon ping: %w", err)
	}
	daemonAccess := authapi.DaemonAccessOptions{
		Token: authToken, RequireAPIAuth: cfg.API.RequireAuth,
		ProofHandler:                daemonProofHandler,
		TailscaleServeEnabled:       cfg.API.TailscaleServe.Enabled,
		TailscaleServeUsers:         cfg.API.TailscaleServe.AllowedUsers,
		TailscaleServeAppCapability: cfg.API.TailscaleServe.AppCapability,
	}

	startupOptions := server.ServerOptions{DaemonAccess: daemonAccess, MCPURL: mcpURL, ExecutionWorker: cfg.ExecutionWorker.Enabled}
	if cfg.ExecutionWorker.Enabled {
		assets = nil
	}
	buildInfo := server.BuildInfo{
		Name: "kenn-forge", Version: version, Commit: commit, BuildDate: buildDate,
	}
	const primaryReadTimeout = 15 * time.Second
	switcher := hostapi.NewStartupSwitch(
		server.NewStartupHandler(cfg, startupOptions, ln, buildInfo), primaryReadTimeout,
	)
	httpSrv := &http.Server{
		Handler:     switcher,
		ReadTimeout: primaryReadTimeout,
		// WriteTimeout is 0 (disabled) because SSE and proxy
		// responses are long-lived by design.
		IdleTimeout: 60 * time.Second,
	}
	hostapi.CloseUnusedConnsOnShutdown(httpSrv)

	var mcpHTTPSrv *http.Server
	var mcpSwitcher *hostapi.SwitchHandler
	var mcpGuard mcpapi.MCPHTTPGuardOptions
	mcpRequestsCtx, cancelMCPRequests := context.WithCancel(context.Background())
	defer cancelMCPRequests()
	// MCP handlers on the primary listener follow the MCP shutdown contract
	// rather than the primary listener's drain.
	mainMCPGate := mcpapi.NewRequestGate(mcpRequestsCtx)
	agentMCPLn, agentMCPHTTPSrv, agentMCPSwitcher, err := newAgentMCPHTTP(mcpRequestsCtx, authToken)
	if err != nil {
		closeListeners()
		return fmt.Errorf("listen for agent MCP: %w", err)
	}
	defer agentMCPLn.Close()
	if mcpListenAddr != "" {
		bind, parseErr := config.ParseHostKey(mcpListenAddr)
		if parseErr != nil {
			closeListeners()
			return fmt.Errorf("parse MCP listener address %s: %w", mcpListenAddr, parseErr)
		}
		mcpGuard = mcpapi.MCPHTTPGuardOptions{
			Bind: bind, Token: authToken, RequireAuth: cfg.API.RequireAuth,
		}
	}
	if mcpLn != nil {
		mcpSwitcher = hostapi.NewSwitchHandler(newMCPStartupHandler())
		mcpHTTPSrv = &http.Server{
			Handler:           mcpapi.NewMCPHTTPGuard(mcpSwitcher, mcpGuard),
			ReadHeaderTimeout: 5 * time.Second,
			// Handlers inherit this context so shutdown can cancel
			// long-running MCP requests once the grace period expires.
			BaseContext: func(net.Listener) context.Context { return mcpRequestsCtx },
		}
		hostapi.CloseUnusedConnsOnShutdown(mcpHTTPSrv)
	}

	readyCount := 2
	if mcpLn != nil {
		readyCount++
	}
	serveReady := make(chan struct{}, readyCount)
	errCh := make(chan error, readyCount)
	primaryReadyListener := serveReadyListener{
		Listener:    ln,
		notifyReady: sync.OnceFunc(func() { serveReady <- struct{}{} }),
	}
	go func() {
		if serveErr := httpSrv.Serve(primaryReadyListener); !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- fmt.Errorf("primary HTTP server: %w", serveErr)
		}
	}()
	if mcpLn != nil {
		mcpReadyListener := serveReadyListener{
			Listener:    mcpLn,
			notifyReady: sync.OnceFunc(func() { serveReady <- struct{}{} }),
		}
		go func() {
			if serveErr := mcpHTTPSrv.Serve(mcpReadyListener); !errors.Is(serveErr, http.ErrServerClosed) {
				errCh <- fmt.Errorf("MCP HTTP server: %w", serveErr)
			}
		}()
	}

	agentMCPReadyListener := serveReadyListener{
		Listener:    agentMCPLn,
		notifyReady: sync.OnceFunc(func() { serveReady <- struct{}{} }),
	}
	go func() {
		if serveErr := agentMCPHTTPSrv.Serve(agentMCPReadyListener); !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- fmt.Errorf("agent MCP HTTP server: %w", serveErr)
		}
	}()

	var database *db.DB
	var srv *server.Server
	var mcpSrv *mcpserver.Server
	var syncer *ghclient.Syncer
	var providerPlane *providerControlPlane
	var hostRecovery *providerHostRecovery
	var telemetryReporter telemetry.Client
	var setup *setupFinished
	var profilerSrv *profiler.Server
	var backgroundLoops *backgroundLoopHandle
	var semanticIndexer *semantic.Indexer
	defer func() {
		if err := waitForRuntimeShutdownDelay(); err != nil {
			slog.Warn("test shutdown delay", "err", err)
		}
		shutdownErrs := runMainShutdown(
			context.Background(),
			mainShutdownCallbacks{
				StopSignals: stopSignalsOnce,
				StopBackgroundLoops: func(ctx context.Context) error {
					if backgroundLoops == nil {
						return nil
					}
					return backgroundLoops.Stop(ctx)
				},
				ShutdownMCPHTTP: func(shutdownCtx context.Context) error {
					// Every MCP surface must stop before the shared backend closes.
					mainMCPGate.Stop()
					var shutdownErr error
					for _, httpServer := range []*http.Server{agentMCPHTTPSrv, mcpHTTPSrv} {
						if httpServer == nil {
							continue
						}
						shutdownErr = errors.Join(shutdownErr, httpServer.Shutdown(shutdownCtx), httpServer.Close())
					}
					shutdownErr = errors.Join(shutdownErr, mainMCPGate.Wait(shutdownCtx))
					cancelMCPRequests()
					return shutdownErr
				},
				ShutdownPrimaryHTTP: func(shutdownCtx context.Context) error {
					if srv != nil {
						return srv.Shutdown(shutdownCtx)
					}
					return httpSrv.Shutdown(shutdownCtx)
				},
				StopSyncer: func() {
					if syncer != nil {
						syncer.Stop()
					}
				},
				ShutdownProfiler: func(ctx context.Context) error {
					if profilerSrv != nil {
						return profilerSrv.Shutdown(ctx)
					}
					return nil
				},
				CloseTelemetry: func() error {
					if telemetryReporter == nil {
						return nil
					}
					if setup != nil {
						ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
						if err := setup.capture(ctx); err != nil {
							slog.Debug("capture setup finished", "err", err)
						}
						cancel()
					}
					return telemetryReporter.Close()
				},
				CloseMCP: func() error {
					if mcpSrv == nil {
						return nil
					}
					return mcpSrv.Close()
				},
				CloseDatabase: func() error {
					var err error
					if semanticIndexer != nil {
						err = semanticIndexer.Close()
					}
					if database == nil {
						return err
					}
					if providerPlane != nil {
						providerPlane.flushRateTrackers()
					}
					if hostRecovery != nil {
						hostRecovery.flushRateTrackers()
					}
					return errors.Join(err, database.Close())
				},
			},
		)
		for _, shutdownErr := range shutdownErrs {
			slog.Warn(shutdownErr.message, "err", shutdownErr.err)
		}
		runErr = restartShutdownResult(runErr, shutdownErrs)
	}()

	for range readyCount {
		select {
		case <-serveReady:
		case <-ctx.Done():
			return fmt.Errorf("wait for HTTP server readiness: %w", ctx.Err())
		case serveErr := <-errCh:
			return fmt.Errorf("start HTTP server: %w", serveErr)
		}
	}
	if err := waitForRuntimeGate(ctx, runtimePublishGatePath, "publish"); err != nil {
		return err
	}
	runtimePath, err := daemonruntime.Publish(runtimeIdentity.Record)
	if err != nil {
		return fmt.Errorf("write daemon runtime record: %w", err)
	}
	defer func() {
		if err := os.Remove(runtimePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("remove daemon runtime record", "err", err)
		}
	}()
	if err := waitForRuntimeGate(ctx, runtimeServeGatePath, "serve"); err != nil {
		return err
	}

	slog.Info("starting server at http://" + ln.Addr().String())
	if mcpListenAddr != "" {
		slog.Info("starting MCP listener", "url", mcpURL)
	}

	if ctx.Err() != nil {
		slog.Info("shutting down")
		if errors.Is(context.Cause(ctx), errRestartRequested) {
			return errRestartRequested
		}
		return nil
	}

	profilerSrv, err = profiler.Start(opts.ProfilerAddr)
	if err != nil {
		return err
	}
	if profilerSrv != nil {
		profilerAddr := ""
		if addr := profilerSrv.Addr(); addr != nil {
			profilerAddr = addr.String()
		}
		slog.Info(
			"starting profiler listener",
			"addr", profilerAddr,
		)
	}

	database, err = db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	backgroundLoops = newBackgroundLoopHandle(ctx)
	tokenSources := tokenauth.NewSourceSet(tokenauth.Options{
		GitHubCLI:  config.GitHubCLITokenForHost,
		GitLabCLI:  config.GitLabCLITokenForHost,
		ForgejoCLI: config.ForgejoCLITokenForHost,
		GitHubApp: func(
			ctx context.Context, candidate tokenauth.Candidate,
		) (string, time.Time, error) {
			return githubapp.MintInstallationToken(
				ctx, candidate.Host, candidate.AppID,
				candidate.FilePath, candidate.InstallationID,
			)
		},
	})
	var identityResolver ghclient.IdentityResolver
	if !opts.DisableSync {
		identityResolver = ghclient.HTTPIdentityResolver{}
	}
	controlPlanes, err := prepareServeControlPlanes(
		ctx, database, cfg, tokenSources, defaultProviderFactories(),
	)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			slog.Info("shutting down")
			return nil
		}
		return err
	}
	if ctx.Err() != nil {
		slog.Info("shutting down")
		return nil
	}
	cloneMgr := gitclone.New(
		filepath.Join(cfg.DataDir, "clones"), controlPlanes.Git,
	)
	if broker, ok := controlPlanes.Git.(*devbox.BrokerClient); ok {
		defer broker.Close()
	}
	configureCloneTransportPolicy(cloneMgr, cfg)

	// Preparation checks Git credential routes, so a declared spoke checks
	// local enrollment state once the clone manager exists; outbound hub
	// enrollment and activation run in the background after HTTP readiness.
	spokeStartupConfig := declaredSpokeStartup{
		database: database, cfg: cfg, configPath: configPath,
		nodeID:      runtimeIdentity.LockMetadata.NodeID,
		enrollments: federationEnrollments, credentials: federationCredentials,
		clones: cloneMgr,
	}
	spokeStartup := federationSpokeStartup{}
	spokeNeedsBackgroundStart := false
	if federationEnrollments != nil {
		spokeStartup, spokeNeedsBackgroundStart, err = prepareFederationSpokeAtStartup(ctx, spokeStartupConfig)
		if err != nil {
			return err
		}
	}
	if cfg.Fleet.RoleOrDefault() == config.FleetRoleSpoke && !spokeStartup.Active() && !spokeNeedsBackgroundStart {
		slog.Warn(
			"fleet spoke started with local execution only",
			"state", spokeStartup.State, "reason", spokeStartup.Reason,
		)
	}

	var archiveService *archive.Service
	var repos []ghclient.RepoRef
	if controlPlanes.Provider != nil {
		controlPlane := controlPlanes.Provider
		providerPlane = controlPlane
		syncer = ghclient.NewSyncerWithRegistry(
			controlPlane.registry, database, cloneMgr, nil,
			cfg.SyncDuration(), controlPlane.rateTrackers, controlPlane.budgets,
		)
		syncer.SetAirplaneMode(cfg.AirplaneMode)
		if !cfg.NotificationPollingEnabled() {
			syncer.DisableNotificationSync()
		}
		if opts.DisableSync {
			syncer.DisableSync()
		}
		repos = resolveStartupRepos(
			ctx, cfg, database, controlPlane.githubRouters,
		)
		slog.Debug("startup repos resolved", "count", len(repos))
		syncer.SetBranchActivityLimits(
			cfg.BranchActivityRetention(), cfg.Activity.DefaultBranchMaxCommits,
		)
		syncer.SetWatchInterval(cfg.ActivePRRefreshDuration())
		syncer.SetActiveMRWindow(cfg.ActivePRWindowDuration())
		syncer.SetActiveMRRefreshPolicy(cfg.ActivePRHotWindowDuration(), cfg.ActivePRWarmRefreshDuration())
		syncer.SetPreferGitHubNativeStacks(cfg.PullRequests.GitHubNativeStacksEnabled())
		syncer.SetFetchers(controlPlane.fetchers)
		syncer.SetGitHubRouters(controlPlane.githubRouters)
		syncer.SetRatePrincipalLabels(controlPlane.ratePrincipalLabels)
		syncer.SetQuotaRegistry(controlPlane.quotaRegistry)
		syncer.SetWriteRateTrackers(controlPlane.writeRateTrackers)
		syncer.SetWriteGQLRateTrackers(controlPlane.writeGQLRateTrackers)
		archiveService, err = archive.NewService(
			database, controlPlane.registry, syncer, syncer, nil, nil,
		)
		if err != nil {
			return fmt.Errorf("create archive service: %w", err)
		}
		archiveService.SetMaintenanceInterval(cfg.SyncDuration())
		archiveService.SetWake(syncer.WakeArchive)
		syncer.SetArchiveService(archiveService)
		syncer.SetStartupRepos(repos)
		hostRecovery = &providerHostRecovery{
			database: database, set: tokenSources,
			factories: defaultProviderFactories(), resolver: identityResolver,
			syncer: syncer, quota: controlPlane.quotaRegistry,
			git: controlPlanes.GitRoutes, now: time.Now, wait: waitUntil,
		}
		for _, key := range controlPlanes.PendingHosts {
			hostRecovery.markStarting(key)
		}
	}

	telemetryReporter = newReporter(telemetry.Options{
		Database:        database,
		DailyClaimsPath: filepath.Join(cfg.DataDir, "telemetry-daily.json"),
		Version:         version,
		Commit:          commit,
	})
	wireSyncFailed(syncer, telemetryReporter)
	if telemetryReporter.Enabled() {
		repoCount := func() int {
			if syncer == nil {
				return 0
			}
			return len(syncer.TrackedRepos())
		}
		if err := captureDaemonActive(telemetryReporter, repoCount); err != nil {
			slog.Warn("capture telemetry event", "err", err)
		}
		startTelemetryHeartbeat(backgroundLoops, telemetryReporter, repoCount)
	}

	// Only the provider owner syncs pull requests and issues, so only it
	// embeds them; spokes forward semantic list requests to their hub.
	if syncer != nil {
		semanticIndexer, err = openSemanticSearch(ctx, cfg, database, defaultLocalEmbeddingDeps())
		if err != nil {
			slog.Warn("semantic search disabled", "err", err)
		}
	}

	var devboxConnections *devbox.Connections
	if !cfg.ExecutionWorker.Enabled && cfg.Fleet.RoleOrDefault() != config.FleetRoleSpoke {
		devboxConnections, err = devbox.OpenConnections(cfg.DataDir)
		if err != nil {
			return err
		}
		defer devboxConnections.Close()
	}
	// Clone cfg before server construction so background spoke enrollment and
	// revocation re-enrollment never read or mutate srv's live config without cfgMu.
	bgSpokeCfg := configreload.CloneReloadedConfig(cfg)
	var spokeImmediateRenewal atomic.Bool
	spokeImmediateRenewal.Store(spokeStartup.Active() && cfg.Fleet.Enabled)
	srvReady := make(chan struct{})
	srv = server.NewWithConfig(
		database, syncer, cloneMgr, assets,
		cfg, configPath, server.ServerOptions{
			ExecutionWorker:                  cfg.ExecutionWorker.Enabled,
			Restart:                          func() { cancelRestart(errRestartRequested) },
			BrowserSessions:                  browserSessions,
			OwnedAddrs:                       ownedAddrs,
			Devboxes:                         devboxConnections,
			DaemonAccess:                     daemonAccess,
			FederationCredentials:            federationCredentials,
			FederationEnrollments:            federationEnrollments,
			FederationSpokeID:                runtimeIdentity.LockMetadata.NodeID,
			FederationSpokeActive:            spokeStartup.Active(),
			FederationSpokeUnavailableReason: spokeStartup.Reason,
			MaintainFederationSpokeActivation: newSpokeActivationLeaseMaintainer(
				&srv, srvReady, database, federationEnrollments, federationCredentials,
				nil, &spokeImmediateRenewal, spokeStartupConfig, &bgSpokeCfg,
			),
			MCPURL:                          mcpURL,
			AgentMCPURL:                     "http://" + agentMCPLn.Addr().String() + "/mcp",
			WorktreeDir:                     filepath.Join(cfg.DataDir, "worktrees"),
			PtyOwnerManagerPath:             os.Getenv("KENN_FORGE_PTY_MANAGER"),
			Telemetry:                       telemetryReporter,
			TokenSources:                    tokenSources,
			Archive:                         archiveService,
			SemanticSearch:                  semanticIndexer,
			DetachRuntimeSessionsForRestart: detachRuntimeSessionsForRestart(cfg.ExecutionWorker.Enabled),
		},
	)
	revokedSpokeNotices := srv.ReconcileDeclaredSpokesLocal(ctx)
	srv.AttachHTTPServer(httpSrv, ln)
	setup = startSetupFinished(backgroundLoops, cfg.ExecutionWorker.Enabled, database, telemetryReporter, srv.HasSetupWork)
	slog.Debug(
		"server initialized",
		"base_path", cfg.BasePath,
		"worktree_dir", filepath.Join(cfg.DataDir, "worktrees"),
	)

	if syncer != nil {
		// Wire status callbacks only when this process owns a provider plane.
		wireSyncStatus(syncer, srv.Hub())
		syncer.SetOnNotificationSyncComplete(func() {
			srv.Hub().Broadcast(syncevents.Event{Type: "data_changed", Data: struct{}{}})
		})
		syncer.SetOnWatchedMRSyncCompleted(func() {
			srv.Hub().Broadcast(syncevents.Event{Type: "data_changed", Data: struct{}{}})
		})
		syncer.SetOnProviderHostOutageChanged(func() {
			srv.Hub().Broadcast(syncevents.Event{Type: "data_changed", Data: struct{}{}})
		})
		wireRepoSynced(ctx, syncer, database, srv.Hub())
		syncCompleted := fleetapi.WorktreeLinksSyncHook(
			ctx, database, syncer,
			srv.Fleet().NotifyWorktreeLinksChanged,
			stacks.DetectionHook(ctx, database, nil),
		)
		// A sync can fetch the commits of new diffs, so line counting runs
		// after each one.
		lineKinds := linekinds.New(database, cloneMgr)
		syncer.SetOnSyncCompleted(func(results []ghclient.RepoSyncResult) {
			syncCompleted(results)
			lineKinds.Wake()
			if semanticIndexer != nil {
				semanticIndexer.Wake()
			}
		})
		backgroundLoops.start(lineKinds.Run)
		if semanticIndexer != nil {
			backgroundLoops.start(semanticIndexer.Run)
		}
		if !opts.DisableSync && cfg.Relay.URL != "" {
			backgroundLoops.start(func(runCtx context.Context) {
				syncer.RunRelay(runCtx, ghclient.RelayOptions{URL: cfg.Relay.URL, Client: relayHTTPClient()})
			})
		}
		if !opts.DisableSync && cfg.NotificationsEnabled() {
			startNotificationLoops(backgroundLoops, syncer, cfg)
		}
	}

	stopTelemetry, err := initTelemetry(ctx, "kenn-forge")
	if err != nil {
		return err
	}
	defer stopTelemetry()

	srv.SetBuildInfo(buildInfo)
	mcpSrv, err = mcpserver.New(mcpserver.Options{
		Backend: srv.MCPBackend(), Version: version,
		DiffCacheBytes: cfg.MCPDiffCacheBytes(),
	})
	if err != nil {
		return fmt.Errorf("initialize MCP server: %w", err)
	}
	agentMCPSwitcher.Swap(mcpSrv.HTTPHandler())
	if cfg.MCPEnabled() {
		srv.SetTailnetMCPHandler(mainMCPGate.Wrap(mcpSrv.TailnetHTTPHandler()))
	}
	if mcpSwitcher != nil {
		mcpSwitcher.Swap(mcpSrv.HTTPHandler())
	} else if mcpListenAddr != "" {
		srv.SetLocalMCPHandler(mainMCPGate.Wrap(mcpSrv.HTTPHandler()), mcpGuard)
	}
	if hostRecovery != nil {
		srv.SetProviderAccountConnector(hostRecovery.validateAccount, func(runCtx context.Context, current *config.Config, kind, host string) error {
			return hostRecovery.publish(runCtx, current, providerHostKey(kind, host))
		})
	}
	switcher.Swap(srv)
	close(srvReady)

	startDatabaseOptimizeLoop(backgroundLoops, database)
	if len(revokedSpokeNotices) > 0 {
		backgroundLoops.start(func(runCtx context.Context) {
			srv.NotifyRevokedDeclaredSpokes(runCtx, revokedSpokeNotices)
		})
	}
	if spokeNeedsBackgroundStart {
		bgSpokeStartup := spokeStartupConfig
		bgSpokeStartup.cfg = &bgSpokeCfg
		bgSpokeStartup.persistHubBinding = srv.PersistFederationHubBinding
		srv.StartFederationSpokeStartup(func(runCtx context.Context) {
			runFederationSpokeStartup(
				runCtx,
				bgSpokeStartup,
				srv.ActivateFederationSpoke,
				srv.SetFederationSpokeUnavailable,
			)
		})
	}

	// syncer and hostRecovery are built together, so both are set or neither.
	if syncer != nil && hostRecovery != nil {
		startProviderPlaneBackground(
			backgroundLoops, srv, syncer, database, hostRecovery, controlPlanes.PendingHosts, !opts.DisableSync,
		)
	}

	select {
	case <-ctx.Done():
		slog.Info("shutting down")
		if errors.Is(context.Cause(ctx), errRestartRequested) {
			return errRestartRequested
		}
		return nil
	case err := <-profilerSrvDone(profilerSrv):
		return fmt.Errorf("profiler: %w", err)
	case err := <-errCh:
		return fmt.Errorf("server: %w", err)
	}
}

func startProviderPlaneBackground(
	backgroundLoops *backgroundLoopHandle,
	srv *server.Server,
	syncer *ghclient.Syncer,
	database *db.DB,
	hostRecovery *providerHostRecovery,
	pendingHosts []string,
	startSyncer bool,
) {
	var discoveredHosts sync.Map
	isHostStartingForDiscovery := func(kind platform.Kind, host string) bool {
		if _, started := discoveredHosts.Load(ghclient.NewProviderHostKey(kind, host)); started {
			return false
		}
		return syncer.IsProviderHostStarting(kind, host)
	}
	var startSyncerOnce sync.Once
	ensureSyncerStarted := func() {
		if !startSyncer {
			return
		}
		startSyncerOnce.Do(func() {
			syncer.Start(backgroundLoops.ctx)
		})
	}
	// hostStarted records that a host's own repository pass ran, so the
	// pass after every initial attempt is needed only when none started.
	var hostStarted atomic.Bool

	hostRecovery.withConfig = srv.WithConfig
	hostRecovery.restartRequired = func(current *config.Config, kind platform.Kind, host string) bool {
		return srv.ProviderHostRestartRequired(current, string(kind), host)
	}
	hostRecovery.onStarted = func(runCtx context.Context, kind platform.Kind, host string) {
		// Mark this host ready for live repository discovery before clearing
		// the syncer's Starting gate, so wildcard and pinned-ID entries expand
		// against the provider while scheduled syncs still wait for ETags and
		// saved completion times.
		discoveredHosts.Store(ghclient.NewProviderHostKey(kind, host), true)
		hostStarted.Store(true)
		pauseUntil, err := initializeProviderRepositoriesWithStartupState(
			runCtx, srv, syncer, database, isHostStartingForDiscovery,
			providerHostKey(string(kind), host),
		)
		if err != nil {
			slog.Warn("resolve repositories of started provider host", "platform", kind, "host", host, "err", err)
		}
		if !startSyncer {
			syncer.ClearProviderHostOutage(kind, host)
		} else {
			// Start the syncer loop while keeping this host's Starting gate
			// active until OnStartupHostReady stages its saved ETags and
			// completion times under runMu, so an overlapping host's pass
			// cannot re-sync recently synced repositories on the first host.
			ensureSyncerStarted()
			syncer.OnStartupHostReady(runCtx, kind, host)
			backgroundLoops.start(func(notifCtx context.Context) {
				if err := syncer.TriggerStartupNotificationSync(notifCtx); err != nil && notifCtx.Err() == nil {
					slog.Warn("startup provider notification sync failed", "platform", kind, "host", host, "err", err)
				}
			})
		}
		if !pauseUntil.IsZero() {
			backgroundLoops.start(func(retryCtx context.Context) {
				retryProviderRepositoriesWithStartupState(
					retryCtx, srv, syncer, database, isHostStartingForDiscovery, pauseUntil,
				)
			})
		}
	}

	attemptDone := make(chan struct{}, len(pendingHosts))
	for _, key := range pendingHosts {
		backgroundLoops.start(func(runCtx context.Context) {
			hostRecovery.runInitial(runCtx, key, func() {
				attemptDone <- struct{}{}
			})
		})
	}
	backgroundLoops.start(func(runCtx context.Context) {
		for range pendingHosts {
			select {
			case <-attemptDone:
			case <-runCtx.Done():
				return
			}
		}
		if runCtx.Err() != nil || hostStarted.Load() {
			return
		}
		pauseUntil, err := initializeProviderRepositoriesWithStartupState(
			runCtx, srv, syncer, database, isHostStartingForDiscovery, "",
		)
		if err != nil {
			slog.Warn("initialize provider repositories", "err", err)
		}
		ensureSyncerStarted()
		retryProviderRepositoriesWithStartupState(
			runCtx, srv, syncer, database, isHostStartingForDiscovery, pauseUntil,
		)
	})
}

// initializeProviderRepositoriesWithStartupState replaces the tracked
// repositories with the configured ones. A non-empty startedHost (a
// providerHostKey) resolves only that host's entries against the provider;
// the other running hosts keep the repositories the syncer tracks, which
// their own passes or config reloads resolved under the same reload lock.
func initializeProviderRepositoriesWithStartupState(
	ctx context.Context,
	srv *server.Server,
	syncer *ghclient.Syncer,
	database *db.DB,
	isHostStarting func(platform.Kind, string) bool,
	startedHost string,
) (time.Time, error) {
	var pauseUntil time.Time
	err := srv.InitializeProviderRepositories(ctx, func(resolveCtx context.Context, current *config.Config) []ghclient.RepoRef {
		started := startedProviderHost{key: startedHost}
		if startedHost != "" {
			started.otherHosts = make(map[string][]ghclient.RepoRef)
			for _, repo := range syncer.TrackedRepos() {
				identity := repo.Identity()
				key := providerHostKey(identity.Provider, identity.PlatformHost)
				started.otherHosts[key] = append(started.otherHosts[key], repo)
			}
		}
		return resolveProviderReposWithStartupState(
			resolveCtx, current, syncer.SyncRegistry(), database, syncer.GitHubRouters(),
			isHostStarting, started, &pauseUntil,
		)
	})
	return pauseUntil, err
}

// startedProviderHost narrows a repository pass to the host that just
// started. With an empty key the pass resolves every running host.
type startedProviderHost struct {
	// key is the providerHostKey of the started host.
	key string
	// otherHosts holds the tracked repositories of every host, keyed by
	// providerHostKey; running hosts other than key keep them.
	otherHosts map[string][]ghclient.RepoRef
}

func retryProviderRepositoriesWithStartupState(
	ctx context.Context,
	srv *server.Server,
	syncer *ghclient.Syncer,
	database *db.DB,
	isHostStarting func(platform.Kind, string) bool,
	pauseUntil time.Time,
) {
	for !pauseUntil.IsZero() && waitUntil(ctx, pauseUntil) {
		var err error
		pauseUntil, err = initializeProviderRepositoriesWithStartupState(
			ctx, srv, syncer, database, isHostStarting, "",
		)
		if err != nil {
			slog.Warn("retry provider repositories", "err", err)
			return
		}
	}
}

// waitForRuntimeGate is enabled only by an ldflags-injected test build.
func waitForRuntimeGate(ctx context.Context, gatePath, phase string) error {
	if gatePath == "" {
		return nil
	}
	if err := os.WriteFile(gatePath+".ready", []byte("ready\n"), 0o600); err != nil {
		return fmt.Errorf("%s runtime gate readiness: %w", phase, err)
	}
	defer func() { _ = os.Remove(gatePath + ".ready") }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(gatePath); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return fmt.Errorf("inspect runtime %s gate: %w", phase, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for runtime %s gate: %w", phase, ctx.Err())
		case <-ticker.C:
		}
	}
}

type mainShutdownCallbacks struct {
	StopSignals         func()
	StopBackgroundLoops func(context.Context) error
	ShutdownMCPHTTP     func(context.Context) error
	ShutdownPrimaryHTTP func(context.Context) error
	StopSyncer          func()
	ShutdownProfiler    func(context.Context) error
	CloseTelemetry      func() error
	CloseMCP            func() error
	CloseDatabase       func() error
}

type mainShutdownError struct {
	message            string
	err                error
	nonBlockingRestart bool
}

func runMainShutdown(
	ctx context.Context,
	callbacks mainShutdownCallbacks,
) []mainShutdownError {
	var errs []mainShutdownError
	if callbacks.StopSignals != nil {
		callbacks.StopSignals()
	}
	if callbacks.StopBackgroundLoops != nil {
		if err := runContextShutdown(
			ctx, shutdownbudget.BackgroundLoops,
			callbacks.StopBackgroundLoops,
		); err != nil {
			errs = append(errs, mainShutdownError{
				message: "background loops shutdown",
				err:     err,
			})
		}
	}
	if callbacks.ShutdownMCPHTTP != nil {
		if err := runContextShutdown(
			ctx, shutdownbudget.MCPHTTP, callbacks.ShutdownMCPHTTP,
		); err != nil {
			errs = append(errs, mainShutdownError{
				message: "MCP HTTP shutdown",
				err:     err,
			})
		}
	}
	if callbacks.ShutdownPrimaryHTTP != nil {
		if err := runContextShutdown(
			ctx, shutdownbudget.PrimaryHTTP, callbacks.ShutdownPrimaryHTTP,
		); err != nil {
			errs = append(errs, mainShutdownError{
				message: "server shutdown",
				err:     err,
			})
		}
	}
	if callbacks.StopSyncer != nil {
		callbacks.StopSyncer()
	}
	if callbacks.ShutdownProfiler != nil {
		if err := runContextShutdown(
			ctx, shutdownbudget.Profiler, callbacks.ShutdownProfiler,
		); err != nil {
			errs = append(errs, mainShutdownError{
				message: "profiler shutdown",
				err:     err,
			})
		}
	}
	if callbacks.CloseTelemetry != nil {
		if err := runBoundedShutdown(
			ctx, shutdownbudget.TelemetryReporter, callbacks.CloseTelemetry,
		); err != nil {
			errs = append(errs, mainShutdownError{
				message:            "close telemetry",
				err:                err,
				nonBlockingRestart: true,
			})
		}
	}
	if callbacks.CloseMCP != nil {
		if err := runBoundedShutdown(
			ctx, shutdownbudget.MCPStore, callbacks.CloseMCP,
		); err != nil {
			errs = append(errs, mainShutdownError{
				message: "close MCP temp store",
				err:     err,
			})
		}
	}
	if callbacks.CloseDatabase != nil {
		if err := runBoundedShutdown(
			ctx, shutdownbudget.Database, callbacks.CloseDatabase,
		); err != nil {
			errs = append(errs, mainShutdownError{
				message: "close database",
				err:     err,
			})
		}
	}
	return errs
}

func runContextShutdown(
	parent context.Context,
	timeout time.Duration,
	shutdown func(context.Context) error,
) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	return shutdown(ctx)
}

func runBoundedShutdown(
	parent context.Context,
	timeout time.Duration,
	shutdown func() error,
) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- shutdown() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func waitForRuntimeShutdownDelay() error {
	if runtimeShutdownDelay == "" {
		return nil
	}
	delay, err := time.ParseDuration(runtimeShutdownDelay)
	if err != nil {
		return fmt.Errorf("parse duration %q: %w", runtimeShutdownDelay, err)
	}
	time.Sleep(delay)
	return nil
}

func profilerSrvDone(srv *profiler.Server) <-chan error {
	if srv == nil {
		return nil
	}
	return srv.Done()
}

func configureCloneTransportPolicy(clones *gitclone.Manager, cfg *config.Config) {
	if clones == nil || cfg == nil {
		return
	}
	for _, configured := range cfg.Platforms {
		if configured.AllowInsecure {
			clones.SetAllowInsecureHTTP(
				configured.Type, configured.Host, true,
			)
		}
	}
}

// resolveStartupRepos restores the configured catalog without contacting a provider.
// Live discovery runs after the ready handler is installed.
func resolveStartupRepos(
	ctx context.Context,
	cfg *config.Config,
	database *db.DB,
	githubRouters map[string]*ghclient.HostRouter,
) []ghclient.RepoRef {
	set := ghclient.NewExpandedRepoSet()
	for _, raw := range cfg.Repos {
		var repos []ghclient.RepoRef
		if raw.HasNameGlob() {
			repos = fallbackGlobFromDB(ctx, database, raw)
		} else {
			repos = fallbackExactFromDB(ctx, database, raw)
		}
		ghclient.RegisterConfiguredRepoCredentialAliases(githubRouters, raw, repos)
		for _, repo := range repos {
			if repo.Key.IsZero() {
				continue
			}
			set.Add(repo, false)
		}
	}
	return set.Refs()
}

func resolveProviderReposWithStartupState(
	ctx context.Context,
	cfg *config.Config,
	registry *platform.Registry,
	database *db.DB,
	githubRouters map[string]*ghclient.HostRouter,
	isHostStarting func(platform.Kind, string) bool,
	started startedProviderHost,
	pauseUntil *time.Time,
) []ghclient.RepoRef {
	set := ghclient.NewExpandedRepoSet()
	keptHosts := make(map[string]struct{})
	for _, raw := range cfg.Repos {
		hostStarting := isHostStarting != nil && isHostStarting(
			platform.Kind(raw.PlatformOrDefault()), raw.PlatformHostOrDefault(),
		)
		if hostKey := providerHostKey(raw.PlatformOrDefault(), raw.PlatformHostOrDefault()); started.key != "" &&
			hostKey != started.key && !hostStarting {
			// The tracked refs of another running host cover all its
			// entries, so add them once.
			if _, added := keptHosts[hostKey]; !added {
				keptHosts[hostKey] = struct{}{}
				for _, repo := range started.otherHosts[hostKey] {
					set.Add(repo, true)
				}
			}
			continue
		}
		resolveCtx := ctx
		if raw.PlatformOrDefault() == string(platform.KindGitHub) &&
			cfg.ResolveGitHubArchiveTokenSource(raw).Key.Host != "" {
			// A repository with no ordinary PAT may still be discoverable
			// through its dedicated archive App on a fresh startup.
			resolveCtx = ghclient.WithArchiveSyncBudget(ctx)
		}
		pinnedKey := raw.RepositoryKey()
		var expanded []ghclient.RepoRef
		var err error
		if !cfg.AirplaneMode && !hostStarting {
			_, expanded, err = ghclient.ResolveConfiguredRepoWithRegistry(
				resolveCtx, registry, raw,
			)
		}
		if cfg.AirplaneMode || hostStarting || err != nil {
			if err != nil {
				ghclient.EarlierBackgroundPause(pauseUntil, err)
				slog.Warn("resolve configured repo", "err", err)
			}
			if raw.HasNameGlob() {
				expanded = fallbackGlobFromDB(
					ctx, database, raw,
				)
			} else {
				expanded = fallbackExactFromDB(ctx, database, raw)
				if len(expanded) == 0 {
					if pinnedKey.IsZero() {
						expanded = ghclient.FallbackConfiguredRepoRefs(nil, raw)
					}
				} else {
					// The catalog recovered a stable identity on a renamed
					// route; without the alias, repo-scoped credentials for
					// the configured route would fall through to owner or
					// host credentials.
					ghclient.RegisterConfiguredRepoCredentialAliases(
						githubRouters, raw, expanded,
					)
				}
			}
		} else {
			ghclient.RegisterConfiguredRepoCredentialAliases(
				githubRouters, raw, expanded,
			)
		}
		for _, repo := range expanded {
			set.Add(repo, err == nil && !cfg.AirplaneMode)
		}
	}
	return set.Refs()
}

func providerHostKey(platformName, host string) string {
	return strings.ToLower(platformName) + "\x00" + strings.ToLower(host)
}

func splitProviderHostKey(key string) (string, string) {
	platformName, host, ok := strings.Cut(key, "\x00")
	if !ok {
		return key, ""
	}
	return platformName, host
}

// fallbackExactFromDB recovers the stored identity for an exact config
// entry whose provider resolution failed at startup. Catalog route history
// follows a provider-side rename, so the fallback keeps the stable provider
// id — deduplicating against overlapping resolved entries — instead of
// synthesizing an identity-less ref under the stale configured route.
func fallbackExactFromDB(
	ctx context.Context,
	database *db.DB,
	raw config.Repo,
) []ghclient.RepoRef {
	if database == nil {
		return nil
	}
	repoPath := strings.TrimSpace(raw.RepoPath)
	if repoPath == "" {
		repoPath = raw.Owner + "/" + raw.Name
	}
	filter := db.RepositoryCatalogFilter{
		Platform:     raw.PlatformOrDefault(),
		PlatformHost: raw.PlatformHostOrDefault(),
		Lifecycle:    db.RepositoryLifecycleActive,
	}
	if pinned := raw.RepositoryKey(); !pinned.IsZero() {
		filter.RepoKey = pinned
	} else {
		filter.RepoPath = repoPath
	}
	entries, err := database.ListRepositoryCatalog(ctx, filter)
	if err != nil {
		slog.Warn("fallback exact from db", "err", err)
		return nil
	}
	// An ID filter matches one row, and a route has at most one active
	// occupant.
	if len(entries) != 1 {
		return nil
	}
	entry := &entries[0]
	return []ghclient.RepoRef{{
		Platform:           platform.Kind(raw.PlatformOrDefault()),
		Owner:              entry.Repository.Owner,
		Name:               entry.Repository.Name,
		PlatformHost:       entry.Repository.PlatformHost,
		RepoPath:           entry.Repository.RepoPath,
		Key:                entry.Repository.Key,
		WebURL:             entry.Repository.WebURL,
		CloneURL:           entry.Repository.CloneURL,
		DefaultBranch:      entry.Repository.DefaultBranch,
		ConfiguredRepoPath: repoPath,
	}}
}

// fallbackGlobFromDB returns repos from the database that match
// the glob config entry, preserving previously tracked matches
// when GitHub is unreachable at startup.
func fallbackGlobFromDB(
	ctx context.Context,
	database *db.DB,
	raw config.Repo,
) []ghclient.RepoRef {
	if database == nil {
		return nil
	}
	dbRepos, err := database.ListRepos(ctx)
	if err != nil {
		slog.Warn("fallback glob from db", "err", err)
		return nil
	}
	rawPlatform := platform.Kind(raw.PlatformOrDefault())
	host := raw.PlatformHostOrDefault()
	var matches []ghclient.RepoRef
	for _, r := range dbRepos {
		dbPlatform := platform.Kind(r.Platform)
		if dbPlatform == "" {
			dbPlatform = platform.KindGitHub
		}
		dbHost := r.PlatformHost
		if dbHost == "" {
			dbHost = platform.DefaultGitHubHost
		}
		if dbPlatform != rawPlatform ||
			!strings.EqualFold(dbHost, host) ||
			!strings.EqualFold(r.Owner, raw.Owner) {
			continue
		}
		matched, _ := path.Match(
			strings.ToLower(raw.Name),
			strings.ToLower(r.Name),
		)
		if matched {
			repo := ghclient.RepoRef{
				Platform:      rawPlatform,
				Owner:         r.Owner,
				Name:          r.Name,
				PlatformHost:  dbHost,
				RepoPath:      r.RepoPath,
				Key:           r.Key,
				WebURL:        r.WebURL,
				CloneURL:      r.CloneURL,
				DefaultBranch: r.DefaultBranch,
			}
			matches = append(matches, repo)
		}
	}
	if len(matches) > 0 {
		slog.Info(
			"using DB-persisted repos for offline glob",
			"pattern", raw.Owner+"/"+raw.Name,
			"count", len(matches),
		)
	}
	return matches
}
