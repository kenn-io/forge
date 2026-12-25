package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonruntime"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/kit/daemon"
)

const (
	expectedDataDirEnv = "KENN_FORGE_EXPECTED_DATA_DIR"
	backgroundLogName  = "forge.background.log"
)

var (
	backgroundStartTimeout      = 90 * time.Second
	backgroundReadinessGatePath string
)

func ensureBackground(
	ctx context.Context,
	configPath string,
	cfg *config.Config,
) (daemon.RuntimeRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, backgroundStartTimeout)
	defer cancel()
	// A child that dies before it publishes a runtime record would otherwise
	// leave Ensure polling until the start deadline.
	ensureCtx, cancelEnsure := context.WithCancelCause(ctx)
	defer cancelEnsure(nil)
	if err := validateBackgroundConfig(cfg); err != nil {
		return daemon.RuntimeRecord{}, err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return daemon.RuntimeRecord{}, fmt.Errorf(
			"create data directory %s: %w", cfg.DataDir, err,
		)
	}
	// Every launch appends to the same log, so only what follows its current
	// size belongs to this attempt.
	attempt := backgroundAttempt{logPath: filepath.Join(cfg.DataDir, backgroundLogName)}
	if info, err := os.Stat(attempt.logPath); err == nil {
		attempt.logOffset = info.Size()
	}
	store, err := daemonruntime.Store()
	if err != nil {
		return daemon.RuntimeRecord{}, err
	}
	store.ValidateFiles = true
	manager, err := daemonruntime.NewManager(
		store, cfg.DataDir, version,
		func(ctx context.Context) error {
			return startBackgroundProcess(
				ctx, configPath, cfg.DataDir,
				func(err error) {
					// A concurrent daemon that holds the data-directory lock
					// makes the child exit by design; Ensure attaches to it.
					if status, statusErr := runtimelock.Read(cfg.DataDir); statusErr == nil && status.Running {
						return
					}
					cancelEnsure(attempt.exited(err))
				},
			)
		},
	)
	if err != nil {
		return daemon.RuntimeRecord{}, err
	}
	record, _, err := manager.Ensure(ensureCtx, backgroundStartTimeout)
	if err == nil {
		err = waitForBackgroundReadiness(ensureCtx, record, cfg.DataDir, attempt)
	}
	if err == nil {
		return record, nil
	}
	if exitErr, ok := errors.AsType[*backgroundStartError](context.Cause(ensureCtx)); ok {
		return daemon.RuntimeRecord{}, exitErr
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		// The daemon is left running; it may still become ready.
		summary := fmt.Sprintf(
			"background daemon was not ready after %s and may still be starting", backgroundStartTimeout,
		)
		if check := lastCheckError(err); check != nil {
			summary += " (last check: " + check.Error() + ")"
		}
		return daemon.RuntimeRecord{}, attempt.failure(summary, err)
	}
	return daemon.RuntimeRecord{}, err
}

// lastCheckError returns what a timed-out start was failing on, or nil when err
// says only that time ran out. Ensure joins its deadline error to the error of
// its last discovery check.
func lastCheckError(err error) error {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		errs := joined.Unwrap()
		return errs[len(errs)-1]
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}

// backgroundStartError reports a failed start with the background log. err is
// kept for errors.Is and errors.As; the message does not print it.
type backgroundStartError struct {
	err     error
	summary string
	logPath string
	reason  string
}

func (e *backgroundStartError) Error() string {
	msg := e.summary
	if e.reason != "" {
		msg += ": " + e.reason
	}
	return msg + "; see " + e.logPath
}

func (e *backgroundStartError) Unwrap() error { return e.err }

// backgroundAttempt locates one start attempt's output in the background log.
type backgroundAttempt struct {
	logPath   string
	logOffset int64
}

func (a backgroundAttempt) failure(summary string, err error) error {
	// An unreadable log leaves the reason empty; the error still names the log.
	reason, _ := daemon.StartupError(a.logPath, a.logOffset)
	return &backgroundStartError{
		err: err, summary: summary, logPath: a.logPath, reason: fatalLogMessage(reason),
	}
}

// fatalLogMessage returns the error text of a fatal log record, without its
// timestamp, level, and quoting. Anything else is returned unchanged.
func fatalLogMessage(reason string) string {
	_, value, found := strings.Cut(reason, " level=ERROR msg=fatal err=")
	if !found {
		return reason
	}
	if message, err := strconv.Unquote(value); err == nil {
		return message
	}
	return value
}

// exited reports a daemon that is gone. exitErr is nil when another command
// launched it, so its exit status is unknown.
func (a backgroundAttempt) exited(exitErr error) error {
	summary := "background daemon exited before it was ready"
	if exitErr != nil {
		summary += " (" + exitErr.Error() + ")"
	}
	return a.failure(summary, exitErr)
}

func waitForBackgroundReadiness(
	ctx context.Context,
	record daemon.RuntimeRecord,
	dataDir string,
	attempt backgroundAttempt,
) error {
	readinessGatePath := backgroundReadinessGatePath
	gone := false
	for {
		ready, err := daemonruntime.IsVerifiedReady(ctx, record, dataDir)
		if err != nil {
			return fmt.Errorf("verify daemon readiness: %w", err)
		}
		if ready {
			return nil
		}
		status, err := runtimelock.Read(dataDir)
		if err != nil {
			return fmt.Errorf("inspect daemon readiness: %w", err)
		}
		// A failing daemon releases the lock before it logs why, so wait
		// until its process is gone.
		if !status.Running && !daemon.RuntimeProcessAlive(record) {
			// For a daemon this command launched, the exit callback cancels
			// ctx with the exit status just after the process goes.
			if gone {
				return attempt.exited(nil)
			}
			gone = true
		}
		if readinessGatePath != "" {
			if err := waitForRuntimeGate(
				ctx, readinessGatePath, "background readiness",
			); err != nil {
				return err
			}
			readinessGatePath = ""
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func validateBackgroundConfig(cfg *config.Config) error {
	if !config.IsLoopbackHostname(cfg.Host) {
		return fmt.Errorf(
			"background start requires a loopback TCP listener, got %q",
			cfg.Host,
		)
	}
	return nil
}

func validateBackgroundLaunchConfig(cfg *config.Config) error {
	expectedDataDir := os.Getenv(expectedDataDirEnv)
	if expectedDataDir == "" {
		return nil
	}
	if err := os.Unsetenv(expectedDataDirEnv); err != nil {
		return fmt.Errorf("clear background launch identity: %w", err)
	}
	if cfg.DataDir != expectedDataDir {
		return fmt.Errorf(
			"background launch expected data_dir %q, but config resolved %q",
			expectedDataDir, cfg.DataDir,
		)
	}
	return validateBackgroundConfig(cfg)
}

func startBackgroundProcess(
	ctx context.Context, configPath, dataDir string, exited func(error),
) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve kenn-forge executable: %w", err)
	}
	logFile, err := os.OpenFile(
		filepath.Join(dataDir, backgroundLogName),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600,
	)
	if err != nil {
		return fmt.Errorf("open background log: %w", err)
	}
	defer func() { _ = logFile.Close() }()
	return daemon.StartDetached(ctx, daemon.StartDetachedOptions{
		Executable:      executable,
		Args:            []string{"serve", "--config", configPath},
		Env:             backgroundProcessEnvironment(dataDir),
		Stdout:          logFile,
		Stderr:          logFile,
		RefuseEphemeral: true,
		Exited:          exited,
	})
}

func backgroundProcessEnvironment(dataDir string) []string {
	prefix := expectedDataDirEnv + "="
	inherited := os.Environ()
	env := make([]string, 0, len(inherited)+1)
	for _, entry := range inherited {
		if !strings.HasPrefix(entry, prefix) {
			env = append(env, entry)
		}
	}
	return append(env, prefix+dataDir)
}
