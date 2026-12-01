package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/telemetry"
	"go.kenn.io/kit/telemetry/posthog"
)

const databaseOptimizeInterval = 24 * time.Hour

const setupFinishedKey = "telemetry.setup_finished"

type setupFinished struct {
	gateOnce sync.Once
	gate     chan struct{}
	database *db.DB
	reporter telemetry.Client
	hasWork  func(context.Context) (bool, error)
	accepted bool
	done     bool
}

func (s *setupFinished) capture(ctx context.Context) error {
	s.gateOnce.Do(func() { s.gate = make(chan struct{}, 1) })
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil || s.done {
		return err
	}
	if !s.accepted {
		_, found, err := s.database.AppMetadataValue(ctx, setupFinishedKey)
		if err != nil || found {
			s.done = found
			return err
		}
		ready, err := s.hasWork(ctx)
		if err != nil || !ready {
			return err
		}
		reportCtx, reportCancel := context.WithTimeout(ctx, 300*time.Millisecond)
		status, err := s.reporter.Report(reportCtx, "setup_finished", nil)
		reportCancel()
		if err != nil {
			return err
		}
		if status != posthog.StatusQueued {
			s.done = true
			return nil
		}
		s.accepted = true
	}
	markerCtx, markerCancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer markerCancel()
	_, err := s.database.GetOrCreateAppMetadataValue(markerCtx, setupFinishedKey, func() (string, error) { return "queued", nil })
	s.done = err == nil
	return err
}

func startSetupFinished(handle *backgroundLoopHandle, executionWorker bool, database *db.DB, reporter telemetry.Client, hasWork func(context.Context) (bool, error)) *setupFinished {
	if executionWorker || !reporter.Enabled() {
		return nil
	}
	setup := &setupFinished{database: database, reporter: reporter, hasWork: hasWork}
	// Setup telemetry is best effort, and spokes retry an unreachable hub every minute.
	handle.startTicker("capture setup finished", time.Minute, func(ctx context.Context) error {
		if err := setup.capture(ctx); err != nil && ctx.Err() == nil {
			slog.Debug("capture setup finished", "err", err)
		}
		return nil
	})
	return setup
}

type backgroundLoopHandle struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.Mutex
	owned  map[string]struct{}
}

type notificationLoopSettings struct {
	syncInterval        time.Duration
	propagationInterval time.Duration
	batchSize           int
}

func (h *backgroundLoopHandle) Stop(ctx context.Context) error {
	if h == nil {
		return nil
	}
	h.cancel()
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func startBackgroundLoops(ctx context.Context, database *db.DB) *backgroundLoopHandle {
	handle := newBackgroundLoopHandle(ctx)
	handle.startTickerAfterInterval("database optimize", databaseOptimizeInterval, database.Optimize)
	return handle
}

// startTelemetryHeartbeat reports daemon_active daily so long-running servers
// keep counting as active, not just at startup.
func startTelemetryHeartbeat(handle *backgroundLoopHandle, reporter telemetry.Client, repoCount func() int) {
	handle.startTickerAfterInterval("telemetry heartbeat", telemetry.HeartbeatInterval, func(context.Context) error {
		return captureDaemonActive(reporter, repoCount)
	})
}

func captureDaemonActive(reporter telemetry.Client, repoCount func() int) error {
	return reporter.Capture("daemon_active", map[string]any{"repo_count": telemetry.RepoCountBucket(repoCount())})
}

func wireSyncFailed(syncer *ghclient.Syncer, reporter telemetry.Client) {
	if syncer == nil {
		return
	}
	syncer.SetOnSyncFailed(syncFailedCapture(reporter))
}

func syncFailedCapture(reporter telemetry.Client) func(source, reason string) {
	if !reporter.Enabled() {
		return nil
	}
	return func(source, reason string) {
		if err := reporter.Capture("sync_failed", map[string]any{"sync_source": source, "reason": reason}); err != nil {
			slog.Warn("capture telemetry event", "err", err)
		}
	}
}

func startNotificationLoops(handle *backgroundLoopHandle, syncer *ghclient.Syncer, cfg *config.Config) {
	settings := notificationLoopSettingsFromConfig(cfg)
	handle.startTicker("notification sync", settings.syncInterval, func(runCtx context.Context) error {
		if !syncer.AutomaticSyncEnabled() {
			return nil
		}
		return syncer.RunNotificationSync(runCtx)
	})
	handle.startTicker("notification read propagation", settings.propagationInterval, func(runCtx context.Context) error {
		return syncer.ProcessQueuedNotificationReadsForAllHosts(runCtx, settings.batchSize)
	})
}

// relayHTTPClient keeps a subscription open indefinitely while still bounding
// connection setup and response headers. It stays untraced: a client span
// would last as long as the subscription.
func relayHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone() //nolint:forbidigo // untraced stream client
	transport.ResponseHeaderTimeout = 10 * time.Second
	// The relay's 20s keepalive keeps healthy streams under SendPingTimeout; a silent connection gets pinged and is dropped from the pool.
	transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 15 * time.Second}
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func notificationLoopSettingsFromConfig(cfg *config.Config) notificationLoopSettings {
	return notificationLoopSettings{
		syncInterval:        cfg.NotificationSyncDuration(),
		propagationInterval: cfg.NotificationPropagationDuration(),
		batchSize:           cfg.NotificationBatchSize(),
	}
}

func newBackgroundLoopHandle(parent context.Context) *backgroundLoopHandle {
	ctx, cancel := context.WithCancel(parent)
	return &backgroundLoopHandle{ctx: ctx, cancel: cancel}
}

// start runs a long-lived loop that owns its own retry schedule.
func (h *backgroundLoopHandle) start(run func(context.Context)) {
	h.wg.Go(func() {
		if h.ctx.Err() == nil {
			run(h.ctx)
		}
	})
}

// startOwned runs a loop for key unless a live loop already owns it.
func (h *backgroundLoopHandle) startOwned(key string, run func(context.Context)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.owned[key]; ok {
		return
	}
	if h.owned == nil {
		h.owned = make(map[string]struct{})
	}
	h.owned[key] = struct{}{}
	h.start(func(ctx context.Context) {
		defer func() {
			h.mu.Lock()
			delete(h.owned, key)
			h.mu.Unlock()
		}()
		run(ctx)
	})
}

func (h *backgroundLoopHandle) startTicker(name string, interval time.Duration, run func(context.Context) error) {
	h.startTickerLoop(name, interval, true, run)
}

func (h *backgroundLoopHandle) startTickerAfterInterval(
	name string,
	interval time.Duration,
	run func(context.Context) error,
) {
	h.startTickerLoop(name, interval, false, run)
}

func (h *backgroundLoopHandle) startTickerLoop(
	name string,
	interval time.Duration,
	runImmediately bool,
	run func(context.Context) error,
) {
	h.wg.Go(func() {
		ctx := h.ctx
		runOnce := func() {
			if err := run(ctx); err != nil && ctx.Err() == nil {
				slog.Warn(name+" failed", "err", err)
			}
		}
		if ctx.Err() != nil {
			return
		}
		if runImmediately {
			runOnce()
			if ctx.Err() != nil {
				return
			}
		}

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runOnce()
			}
		}
	})
}
