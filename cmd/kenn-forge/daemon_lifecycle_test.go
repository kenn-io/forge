package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonruntime"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/kit/daemon"
)

type recordingLifecycleLock struct {
	events *[]string
}

func (l recordingLifecycleLock) Release() error {
	*l.events = append(*l.events, "unlock")
	return nil
}

type noopLifecycleLock struct{}

func (noopLifecycleLock) Release() error { return nil }

func TestDaemonStartValidatesLoopbackBeforeAcquiringLock(t *testing.T) {
	deps, events := daemonLifecycleTestDeps(t)
	deps.loadConfig = func(string) (*config.Config, error) {
		return &config.Config{Host: "192.0.2.1", DataDir: t.TempDir()}, nil
	}

	err := newDaemonLifecycle(deps).Start(t.Context(), "/config.toml", io.Discard)

	require.ErrorContains(t, err, "loopback TCP listener")
	assert.Empty(t, *events)
}

func TestDaemonStartRestartsOlderDaemonWhenConfirmed(t *testing.T) {
	require := require.New(t)
	deps, events := daemonLifecycleTestDeps(t)
	configPath, record := recordDaemonLifecycleTestRuntime(t, &deps)
	configHeld := 0
	deps.acquireConfigLock = func(context.Context, daemon.RuntimeStore, string) (daemonLifecycleLock, error) {
		configHeld++
		return countingLock{held: &configHeld}, nil
	}
	starts := 0
	deps.ensureBackground = func(context.Context, string, *config.Config) (daemon.RuntimeRecord, error) {
		*events = append(*events, "start")
		starts++
		if starts == 1 {
			return daemon.RuntimeRecord{}, &daemonruntime.VersionMismatchError{
				Running: "v0.10.0", Expected: "v0.11.0",
			}
		}
		return daemonTestRuntime(42), nil
	}
	configHeldWhileAsking := -1
	deps.confirm = func(string) (bool, error) {
		*events = append(*events, "ask")
		configHeldWhileAsking = configHeld
		return true, nil
	}
	var stoppedPID int
	deps.stop = func(_ context.Context, target daemon.RuntimeRecord, _ string, _ time.Duration) error {
		*events = append(*events, "stop")
		stoppedPID = target.PID
		return nil
	}
	var output bytes.Buffer

	err := newDaemonLifecycle(deps).Start(t.Context(), configPath, &output)

	require.NoError(err)
	assert.Equal(t, []string{"lock", "start", "unlock", "ask", "lock", "stop", "remove", "start", "unlock"}, *events)
	assert.Equal(t, 0, configHeldWhileAsking, "config lock held while waiting for the answer")
	assert.Equal(t, record.PID, stoppedPID)
	assert.Equal(t, "kenn-forge running at http://127.0.0.1:8091 (pid 42)\n", output.String())
}

func TestDaemonStartKeepsRunningDaemonUnlessRestartConfirmed(t *testing.T) {
	readErr := errors.New("read failed")
	for _, tt := range []struct {
		name       string
		running    string
		expected   string
		noConfirm  bool
		confirmErr error
		wantAsked  bool
	}{
		{name: "declined", running: "v0.10.0", expected: "v0.11.0", wantAsked: true},
		{name: "read failure", running: "v0.10.0", expected: "v0.11.0", confirmErr: readErr, wantAsked: true},
		{name: "no confirm hook", running: "v0.10.0", expected: "v0.11.0", noConfirm: true},
		{name: "source build upgrade reaches the question", running: "v0.11.0", expected: "v0.11.0-5-gabcdef", wantAsked: true},
		{name: "non-upgrade skips the question", running: "v0.11.0-5-gdef5678", expected: "v0.11.0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			deps, events := daemonLifecycleTestDeps(t)
			configPath, _ := recordDaemonLifecycleTestRuntime(t, &deps)
			deps.ensureBackground = func(context.Context, string, *config.Config) (daemon.RuntimeRecord, error) {
				return daemon.RuntimeRecord{}, &daemonruntime.VersionMismatchError{
					Running: tt.running, Expected: tt.expected,
				}
			}
			asked := false
			deps.confirm = func(string) (bool, error) {
				asked = true
				return false, tt.confirmErr
			}
			if tt.noConfirm {
				deps.confirm = nil
			}

			err := newDaemonLifecycle(deps).Start(t.Context(), configPath, io.Discard)

			if tt.confirmErr != nil {
				require.ErrorIs(t, err, tt.confirmErr)
			} else {
				require.ErrorContains(t, err, "kenn-forge daemon restart")
			}
			if !tt.noConfirm {
				assert.Equal(tt.wantAsked, asked)
			}
			assert.NotContains(*events, "stop")
		})
	}

	t.Run("restartIsUpgrade", func(t *testing.T) {
		for _, tt := range []struct {
			name     string
			running  string
			expected string
			want     bool
		}{
			{name: "older release", running: "v0.10.0", expected: "v0.11.0", want: true},
			{name: "source build before the release", running: "v0.10.0-5-gdef5678", expected: "v0.11.0", want: true},
			{name: "source build of the running release", running: "v0.11.0-5-gdef5678", expected: "v0.11.0"},
			{name: "dirty build of the running release", running: "v0.11.0-dirty", expected: "v0.11.0"},
			{name: "unparseable running version", running: "dev", expected: "v0.11.0"},
			{name: "source build descended from the running release", running: "v0.11.0", expected: "v0.11.0-5-gabcdef", want: true},
			{name: "dirty running build of the same tag", running: "v0.11.0-dirty", expected: "v0.11.0-5-gabcdef"},
			{name: "source builds of the same tag are unordered", running: "v0.11.0-3-g1111111", expected: "v0.11.0-5-gabcdef"},
			{name: "source build extending a source build", running: "v0.11.0-3-g1111111", expected: "v0.11.0-3-g1111111-5-gabcdef"},
			{name: "malformed suffix ending like a describe", running: "v0.11.0", expected: "v0.11.0-junk-5-gabcdef"},
			{name: "dirty source build descended from the running release", running: "v0.11.0", expected: "v0.11.0-5-gabcdef-dirty", want: true},
		} {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.want, restartIsUpgrade(tt.running, tt.expected))
			})
		}
	})
}

func TestDaemonStartRestartQuestionWhenConfigMoved(t *testing.T) {
	for _, tt := range []struct {
		name            string
		destinationBusy bool
		destinationLock bool
	}{
		{name: "destination free"},
		{name: "destination already has a daemon", destinationBusy: true},
		{name: "destination locked by a daemon from another home", destinationLock: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)
			deps, events := daemonLifecycleTestDeps(t)
			configPath, record := recordDaemonLifecycleTestRuntime(t, &deps)
			recorded, err := deps.loadConfig("")
			require.NoError(err)
			moved := *recorded
			moved.DataDir = t.TempDir()
			deps.loadConfig = func(string) (*config.Config, error) { return &moved, nil }
			previous := version
			version = "v0.11.0"
			t.Cleanup(func() { version = previous })
			if tt.destinationBusy {
				other := daemonTestRuntime(77)
				other.Version = "v0.12.0"
				deps.findVerified = func(_ context.Context, _ daemon.RuntimeStore, dataDir string) (daemon.RuntimeRecord, daemon.PingInfo, bool, error) {
					if dataDir == moved.DataDir {
						return other, daemon.PingInfo{PID: other.PID}, true, nil
					}
					return daemon.RuntimeRecord{}, daemon.PingInfo{}, false, nil
				}
			}
			recordedStatus := deps.readStatus
			deps.readStatus = func(dataDir string) (runtimelock.Status, error) {
				if dataDir == moved.DataDir {
					return runtimelock.Status{Running: tt.destinationLock}, nil
				}
				return recordedStatus(dataDir)
			}
			asked := false
			var question string
			deps.confirm = func(q string) (bool, error) {
				asked = true
				question = q
				return true, nil
			}
			var stoppedPID int
			deps.stop = func(_ context.Context, target daemon.RuntimeRecord, _ string, _ time.Duration) error {
				*events = append(*events, "stop")
				stoppedPID = target.PID
				return nil
			}

			err = newDaemonLifecycle(deps).Start(t.Context(), configPath, io.Discard)

			if tt.destinationBusy || tt.destinationLock {
				require.ErrorContains(err, "kenn-forge daemon restart")
				assert.False(t, asked, "asked to restart though the replacement cannot start")
				assert.NotContains(t, *events, "stop", "old daemon stopped though the replacement cannot start")
				return
			}
			require.NoError(err)
			assert.Contains(t, question, fmt.Sprintf(
				"It uses data_dir %q; your config now points to %q.", recorded.DataDir, moved.DataDir,
			))
			assert.Equal(t, record.PID, stoppedPID)
		})
	}
}

func TestDaemonStartKeepsUnrecordedDaemonThatChangedWhileAsking(t *testing.T) {
	deps, _ := daemonLifecycleTestDeps(t)
	running := daemonTestRuntime(41)
	running.Version = "v0.10.0"
	deps.findVerified = func(context.Context, daemon.RuntimeStore, string) (daemon.RuntimeRecord, daemon.PingInfo, bool, error) {
		return running, daemon.PingInfo{PID: running.PID}, true, nil
	}
	deps.ensureBackground = func(context.Context, string, *config.Config) (daemon.RuntimeRecord, error) {
		return daemon.RuntimeRecord{}, &daemonruntime.VersionMismatchError{
			Running: "v0.10.0", Expected: "v0.11.0",
		}
	}
	asked := false
	deps.confirm = func(string) (bool, error) {
		asked = true
		running = daemonTestRuntime(99)
		running.Version = "v0.12.0"
		return true, nil
	}
	var stoppedPID int
	deps.stop = func(_ context.Context, target daemon.RuntimeRecord, _ string, _ time.Duration) error {
		stoppedPID = target.PID
		return nil
	}

	err := newDaemonLifecycle(deps).Start(t.Context(), "/config.toml", io.Discard)

	require.ErrorIs(t, err, errRestartTargetChanged)
	assert.True(t, asked)
	assert.Zero(t, stoppedPID, "stopped a daemon other than the one asked about")
}

type countingLock struct{ held *int }

func (l countingLock) Release() error {
	*l.held--
	return nil
}

type failFirstWrite struct {
	io.Writer
	failed bool
}

func (w *failFirstWrite) Write(p []byte) (int, error) {
	if !w.failed {
		w.failed = true
		return 0, io.ErrClosedPipe
	}
	return w.Writer.Write(p)
}

func TestDaemonProgress(t *testing.T) {
	const setup = "Setting up the database (first run)…\n"
	const waiting = "Still waiting for daemon startup…\n"
	const running = "kenn-forge running at http://127.0.0.1:8091 (pid 42)\n"
	startupErr := errors.New("startup failed")
	for _, tt := range []struct {
		name         string
		delay        time.Duration
		progress     string
		err          error
		restart      bool
		writeFailure bool
	}{
		{name: "immediate"},
		{name: "fast", delay: time.Second},
		{name: "slow", delay: 3 * time.Second, progress: setup},
		{name: "repeated", delay: 23 * time.Second, progress: setup + waiting + waiting, restart: true},
		{name: "failure", delay: 3 * time.Second, progress: setup, err: startupErr},
		{name: "progress write failure", delay: 23 * time.Second, writeFailure: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				assert := assert.New(t)
				deps, _ := daemonLifecycleTestDeps(t)
				ctx := t.Context()
				ready := make(chan struct{})
				deps.ensureBackground = func(_ context.Context, _ string, _ *config.Config) (daemon.RuntimeRecord, error) {
					if tt.delay > 0 {
						<-ready
					}
					if tt.err != nil {
						return daemon.RuntimeRecord{}, tt.err
					}
					return daemonTestRuntime(42), nil
				}
				var out bytes.Buffer
				var writer io.Writer = &out
				if tt.writeFailure {
					writer = &failFirstWrite{Writer: &out}
				}
				result := make(chan error, 1)
				run := newDaemonLifecycle(deps).Start
				if tt.restart {
					run = newDaemonLifecycle(deps).Restart
				}
				go func() { result <- run(ctx, "/config.toml", writer) }()
				synctest.Wait()
				time.Sleep(tt.delay)
				synctest.Wait()
				if tt.delay > 0 {
					assert.Equal(tt.progress, out.String())
				}
				close(ready)
				err := <-result
				want := tt.progress
				if tt.err == nil {
					require.NoError(t, err)
					if tt.restart {
						want += "kenn-forge daemon was not running before start\n"
					}
					want += running
				} else {
					require.ErrorIs(t, err, tt.err)
				}
				assert.Equal(want, out.String())
				time.Sleep(30 * time.Second)
				synctest.Wait()
				assert.Equal(want, out.String())
			})
		})
	}
}

func TestDaemonStartRetriesWhenConfigDataDirectoryChangesUnderLock(t *testing.T) {
	deps, events := daemonLifecycleTestDeps(t)
	firstDataDir := t.TempDir()
	secondDataDir := t.TempDir()
	loads := 0
	deps.loadConfig = func(string) (*config.Config, error) {
		loads++
		dataDir := secondDataDir
		if loads == 1 {
			dataDir = firstDataDir
		}
		return &config.Config{Host: "127.0.0.1", DataDir: dataDir}, nil
	}
	deps.acquireLock = func(
		_ context.Context,
		_ daemon.RuntimeStore,
		dataDir string,
	) (daemonLifecycleLock, error) {
		*events = append(*events, "lock:"+dataDir)
		return recordingLifecycleLock{events: events}, nil
	}
	deps.ensureBackground = func(
		_ context.Context,
		_ string,
		cfg *config.Config,
	) (daemon.RuntimeRecord, error) {
		*events = append(*events, "start:"+cfg.DataDir)
		return daemonTestRuntime(42), nil
	}

	err := newDaemonLifecycle(deps).Start(t.Context(), "/config.toml", io.Discard)

	require.NoError(t, err)
	assert.Equal(t, []string{
		"lock:" + firstDataDir,
		"unlock",
		"lock:" + secondDataDir,
		"start:" + secondDataDir,
		"unlock",
	}, *events)
}

func TestDaemonStartRetriesWhenConfigSymlinkIdentityChanges(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	root := t.TempDir()
	firstConfigDir := filepath.Join(root, "first")
	secondConfigDir := filepath.Join(root, "second")
	configAlias := filepath.Join(root, "config-home")
	require.NoError(os.MkdirAll(firstConfigDir, 0o700))
	require.NoError(os.MkdirAll(secondConfigDir, 0o700))
	if err := os.Symlink(firstConfigDir, configAlias); err != nil {
		t.Skipf("config symlink unavailable: %v", err)
	}
	configPath := filepath.Join(configAlias, "config.toml")
	firstConfigPath := filepath.Join(firstConfigDir, "config.toml")
	secondConfigPath := filepath.Join(secondConfigDir, "config.toml")
	firstConfigPath, err := daemonruntime.CanonicalConfigPath(firstConfigPath)
	require.NoError(err)
	secondConfigPath, err = daemonruntime.CanonicalConfigPath(secondConfigPath)
	require.NoError(err)
	dataDir := t.TempDir()

	deps, _ := daemonLifecycleTestDeps(t)
	var lockedPaths, loadedPaths []string
	deps.acquireConfigLock = func(
		_ context.Context,
		_ daemon.RuntimeStore,
		path string,
	) (daemonLifecycleLock, error) {
		lockedPaths = append(lockedPaths, path)
		return noopLifecycleLock{}, nil
	}
	deps.loadConfig = func(path string) (*config.Config, error) {
		loadedPaths = append(loadedPaths, path)
		if len(loadedPaths) == 1 {
			require.NoError(os.Remove(configAlias))
			require.NoError(os.Symlink(secondConfigDir, configAlias))
		}
		return &config.Config{Host: "127.0.0.1", DataDir: dataDir}, nil
	}
	startedPath := ""
	deps.ensureBackground = func(
		_ context.Context,
		path string,
		_ *config.Config,
	) (daemon.RuntimeRecord, error) {
		startedPath = path
		return daemonTestRuntime(42), nil
	}

	err = newDaemonLifecycle(deps).Start(t.Context(), configPath, io.Discard)

	require.NoError(err)
	assert.Equal([]string{firstConfigPath, secondConfigPath}, lockedPaths)
	assert.Equal([]string{configPath, configPath, secondConfigPath}, loadedPaths)
	assert.Equal(secondConfigPath, startedPath)
}

func TestDaemonStartSerializesConfigAcrossDataDirectoryChanges(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	firstDataDir := t.TempDir()
	secondDataDir := t.TempDir()
	store := daemon.RuntimeStore{Dir: t.TempDir()}
	deps := defaultDaemonLifecycleDeps()
	deps.store = func() (daemon.RuntimeStore, error) { return store, nil }
	var configMu sync.RWMutex
	currentDataDir := firstDataDir
	deps.loadConfig = func(string) (*config.Config, error) {
		configMu.RLock()
		defer configMu.RUnlock()
		return &config.Config{
			Host: "127.0.0.1", DataDir: currentDataDir,
		}, nil
	}
	firstEntered := make(chan struct{})
	secondEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	deps.ensureBackground = func(
		_ context.Context,
		_ string,
		cfg *config.Config,
	) (daemon.RuntimeRecord, error) {
		if cfg.DataDir == firstDataDir {
			close(firstEntered)
			<-releaseFirst
		} else {
			close(secondEntered)
		}
		return daemon.RuntimeRecord{}, errors.New("test start complete")
	}
	lifecycle := newDaemonLifecycle(deps)
	firstResult := make(chan error, 1)
	go func() {
		firstResult <- lifecycle.Start(t.Context(), "/config.toml", io.Discard)
	}()
	<-firstEntered

	configMu.Lock()
	currentDataDir = secondDataDir
	configMu.Unlock()
	secondResult := make(chan error, 1)
	go func() {
		secondResult <- lifecycle.Start(t.Context(), "/config.toml", io.Discard)
	}()
	enteredConcurrently := false
	select {
	case <-secondEntered:
		enteredConcurrently = true
	case <-time.After(250 * time.Millisecond): //nolint:kennlint // deadlinetest: shows the event does not happen; the first start holds the lifecycle lock until releaseFirst
	}
	close(releaseFirst)
	require.Error(<-firstResult)
	require.Error(<-secondResult)
	assert.False(enteredConcurrently, "second start entered before the first published its runtime")
}

func TestDaemonStopReportsNotRunning(t *testing.T) {
	deps, _ := daemonLifecycleTestDeps(t)
	var output bytes.Buffer

	err := newDaemonLifecycle(deps).Stop(t.Context(), "/config.toml", &output)

	require.NoError(t, err)
	assert.Contains(t, output.String(), "not running")
}

func TestDaemonStopRefusesUnauthenticatedRunningProcess(t *testing.T) {
	deps, events := daemonLifecycleTestDeps(t)
	deps.readStatus = func(string) (runtimelock.Status, error) {
		return runtimelock.Status{Running: true}, nil
	}

	err := newDaemonLifecycle(deps).Stop(t.Context(), "/config.toml", io.Discard)

	require.ErrorContains(t, err, "could not be authenticated")
	assert.NotContains(t, *events, "stop")
}

func TestDaemonStopRemovesOnlyVerifiedRuntimeRecordAfterExit(t *testing.T) {
	deps, _ := daemonLifecycleTestDeps(t)
	recordPath := filepath.Join(t.TempDir(), "daemon.41.json")
	deps.findVerified = func(context.Context, daemon.RuntimeStore, string) (daemon.RuntimeRecord, daemon.PingInfo, bool, error) {
		return daemon.RuntimeRecord{PID: 41, SourcePath: recordPath}, daemon.PingInfo{PID: 41}, true, nil
	}
	var removed []string
	deps.remove = func(path string) error {
		removed = append(removed, path)
		return nil
	}

	err := newDaemonLifecycle(deps).Stop(t.Context(), "/config.toml", io.Discard)

	require.NoError(t, err)
	assert.Equal(t, []string{recordPath}, removed)
}

func TestDaemonStopDoesNotEscalateAfterGracefulTimeout(t *testing.T) {
	record := daemon.RuntimeRecord{
		PID: 41, SourcePath: "/runtime/daemon.41.json",
		Network: daemon.NetworkTCP, Address: "127.0.0.1:8090",
	}
	for _, tt := range []struct {
		name       string
		err        error
		checkError func(*testing.T, error)
	}{
		{
			name: "exit timeout",
			err:  fmt.Errorf("wait for daemon exit: %w", context.DeadlineExceeded),
			checkError: func(t *testing.T, err error) {
				t.Helper()

				require.ErrorContains(t, err, "will not force-kill")
				require.ErrorContains(t, err, "terminate it manually")
			},
		},
		{
			name: "proof timeout",
			err:  &daemon.UnreachableError{Record: record, Endpoint: record.Endpoint(), Err: context.DeadlineExceeded},
			checkError: func(t *testing.T, err error) {
				t.Helper()

				require.ErrorContains(t, err, "stop process 41:")
				require.ErrorIs(t, err, daemon.ErrDaemonUnreachable)
				assert.NotContains(t, err.Error(), "will not force-kill")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			deps, _ := daemonLifecycleTestDeps(t)
			deps.findVerified = func(context.Context, daemon.RuntimeStore, string) (daemon.RuntimeRecord, daemon.PingInfo, bool, error) {
				return record, daemon.PingInfo{PID: 41}, true, nil
			}
			stops := 0
			var waitTimeout time.Duration
			deps.stop = func(_ context.Context, record daemon.RuntimeRecord, dataDir string, timeout time.Duration) error {
				stops++
				assert.Equal(41, record.PID)
				assert.NotEmpty(dataDir)
				waitTimeout = timeout
				return tt.err
			}
			removes := 0
			deps.remove = func(string) error { removes++; return nil }

			err := newDaemonLifecycle(deps).Stop(t.Context(), "/config.toml", io.Discard)

			require.Error(err)
			tt.checkError(t, err)
			assert.Equal(1, stops)
			assert.GreaterOrEqual(waitTimeout, 50*time.Second)
			assert.Zero(removes)
		})
	}
}

func TestDaemonRestartValidatesBeforeSignaling(t *testing.T) {
	for _, tt := range []struct {
		name        string
		host        string
		nodeIDErr   error
		wantError   string
		checkEvents func(*testing.T, []string)
	}{
		{
			name:      "loopback listener",
			host:      "192.0.2.1",
			wantError: "loopback TCP listener",
			checkEvents: func(t *testing.T, events []string) {
				t.Helper()

				assert.Empty(t, events)
			},
		},
		{
			name:      "node ID",
			host:      "127.0.0.1",
			nodeIDErr: errors.New("invalid node ID"),
			wantError: "invalid node ID",
			checkEvents: func(t *testing.T, events []string) {
				t.Helper()

				assert.NotContains(t, events, "stop")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			deps, events := daemonLifecycleTestDeps(t)
			dataDir := t.TempDir()
			deps.loadConfig = func(string) (*config.Config, error) {
				return &config.Config{Host: tt.host, DataDir: dataDir}, nil
			}
			deps.ensureNodeID = func(string) (string, error) {
				return "0123456789abcdef0123456789abcdef", tt.nodeIDErr
			}
			deps.findVerified = func(context.Context, daemon.RuntimeStore, string) (daemon.RuntimeRecord, daemon.PingInfo, bool, error) {
				return daemon.RuntimeRecord{PID: 41, SourcePath: "/runtime/daemon.41.json"}, daemon.PingInfo{PID: 41}, true, nil
			}

			err := newDaemonLifecycle(deps).Restart(t.Context(), "/config.toml", io.Discard)

			require.ErrorContains(t, err, tt.wantError)
			tt.checkEvents(t, *events)
		})
	}
}

func TestDaemonRestartStartsWhenNotRunning(t *testing.T) {
	assert := assert.New(t)
	deps, events := daemonLifecycleTestDeps(t)
	var output bytes.Buffer

	err := newDaemonLifecycle(deps).Restart(t.Context(), "/config.toml", &output)

	require.NoError(t, err)
	assert.Equal([]string{"lock", "find", "status", "start", "unlock"}, *events)
	assert.Contains(output.String(), "was not running")
	assert.Contains(output.String(), "kenn-forge running at")
}

func TestDaemonRestartHoldsOneLockAcrossStopAndStart(t *testing.T) {
	deps, events := daemonLifecycleTestDeps(t)
	deps.findVerified = func(context.Context, daemon.RuntimeStore, string) (daemon.RuntimeRecord, daemon.PingInfo, bool, error) {
		*events = append(*events, "find")
		return daemon.RuntimeRecord{
			PID: 41, SourcePath: "/runtime/daemon.41.json",
		}, daemon.PingInfo{PID: 41}, true, nil
	}
	deps.stop = func(context.Context, daemon.RuntimeRecord, string, time.Duration) error {
		*events = append(*events, "stop")
		return nil
	}
	deps.ensureBackground = func(context.Context, string, *config.Config) (daemon.RuntimeRecord, error) {
		*events = append(*events, "start")
		return daemonTestRuntime(42), nil
	}

	err := newDaemonLifecycle(deps).Restart(t.Context(), "/config.toml", io.Discard)

	require.NoError(t, err)
	assert.Equal(t, []string{
		"lock", "find", "stop", "remove", "start", "unlock",
	}, *events)
}

func TestDaemonRestartReturnsReplacementFailureWithoutSuccessOutput(t *testing.T) {
	deps, _ := daemonLifecycleTestDeps(t)
	deps.findVerified = func(context.Context, daemon.RuntimeStore, string) (daemon.RuntimeRecord, daemon.PingInfo, bool, error) {
		return daemon.RuntimeRecord{PID: 41, SourcePath: "/runtime/daemon.41.json"}, daemon.PingInfo{PID: 41}, true, nil
	}
	deps.ensureBackground = func(context.Context, string, *config.Config) (daemon.RuntimeRecord, error) {
		return daemon.RuntimeRecord{}, errors.New("replacement failed")
	}
	var output bytes.Buffer

	err := newDaemonLifecycle(deps).Restart(t.Context(), "/config.toml", &output)

	require.ErrorContains(t, err, "replacement failed")
	assert.Empty(t, output.String())
}

func TestDaemonStatusUsesConfigAttributedRuntimeDataDirectory(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	deps, _ := daemonLifecycleTestDeps(t)
	currentDataDir := t.TempDir()
	runtimeDataDir := t.TempDir()
	canonicalRuntimeDataDir, err := config.CanonicalDataDir(runtimeDataDir)
	require.NoError(err)
	configPath := filepath.Join(t.TempDir(), "config.toml")
	canonicalConfigPath, err := daemonruntime.CanonicalConfigPath(configPath)
	require.NoError(err)
	store := daemon.RuntimeStore{Dir: t.TempDir()}
	record := daemon.NewRuntimeRecord(
		daemonruntime.Service, "dev",
		daemon.Endpoint{Network: daemon.NetworkTCP, Address: "127.0.0.1:8091"},
	)
	record.Metadata = map[string]string{
		"config_path": canonicalConfigPath,
		"data_dir":    runtimeDataDir,
		"base_path":   "/",
	}
	_, err = store.Write(record)
	require.NoError(err)
	deps.loadConfig = func(string) (*config.Config, error) {
		return &config.Config{DataDir: currentDataDir}, nil
	}
	deps.store = func() (daemon.RuntimeStore, error) { return store, nil }
	deps.findVerifiedRecord = func(
		context.Context, daemon.RuntimeRecord, string,
	) (daemon.PingInfo, bool, error) {
		return daemon.PingInfo{}, true, nil
	}
	deps.readStatus = func(string) (runtimelock.Status, error) {
		return runtimelock.Status{
			Running: true,
			Metadata: &runtimelock.Metadata{
				PID: record.PID, ConfigPath: canonicalConfigPath,
			},
		}, nil
	}
	var gotDataDir string
	var gotJSON bool
	var gotWriter io.Writer
	deps.writeRuntimeStatus = func(dataDir string, asJSON bool, stdout io.Writer) error {
		gotDataDir, gotJSON, gotWriter = dataDir, asJSON, stdout
		return nil
	}
	var output bytes.Buffer

	err = newDaemonLifecycle(deps).Status(t.Context(), configPath, true, &output)

	require.NoError(err)
	assert.Equal(canonicalRuntimeDataDir, gotDataDir)
	assert.True(gotJSON)
	assert.Same(&output, gotWriter)
}

func daemonLifecycleTestDeps(t *testing.T) (daemonLifecycleDeps, *[]string) {
	t.Helper()
	events := &[]string{}
	dataDir := t.TempDir()
	return daemonLifecycleDeps{
		loadConfig: func(string) (*config.Config, error) {
			return &config.Config{Host: "127.0.0.1", DataDir: dataDir}, nil
		},
		store: func() (daemon.RuntimeStore, error) {
			return daemon.RuntimeStore{Dir: t.TempDir()}, nil
		},
		acquireConfigLock: func(
			context.Context,
			daemon.RuntimeStore,
			string,
		) (daemonLifecycleLock, error) {
			return noopLifecycleLock{}, nil
		},
		acquireLock: func(context.Context, daemon.RuntimeStore, string) (daemonLifecycleLock, error) {
			*events = append(*events, "lock")
			return recordingLifecycleLock{events: events}, nil
		},
		findVerified: func(context.Context, daemon.RuntimeStore, string) (daemon.RuntimeRecord, daemon.PingInfo, bool, error) {
			*events = append(*events, "find")
			return daemon.RuntimeRecord{}, daemon.PingInfo{}, false, nil
		},
		readStatus: func(string) (runtimelock.Status, error) {
			*events = append(*events, "status")
			return runtimelock.Status{}, nil
		},
		ensureNodeID: func(string) (string, error) {
			return "0123456789abcdef0123456789abcdef", nil
		},
		ensureBackground: func(context.Context, string, *config.Config) (daemon.RuntimeRecord, error) {
			*events = append(*events, "start")
			return daemonTestRuntime(42), nil
		},
		stop: func(context.Context, daemon.RuntimeRecord, string, time.Duration) error {
			*events = append(*events, "stop")
			return nil
		},
		remove: func(string) error {
			*events = append(*events, "remove")
			return nil
		},
		writeRuntimeStatus: writeRuntimeStatus,
	}, events
}

// recordDaemonLifecycleTestRuntime records a running daemon that deps
// authenticates, and returns the config path that identifies it.
func recordDaemonLifecycleTestRuntime(
	t *testing.T,
	deps *daemonLifecycleDeps,
) (string, daemon.RuntimeRecord) {
	t.Helper()
	cfg, err := deps.loadConfig("")
	require.NoError(t, err)
	configPath := filepath.Join(t.TempDir(), "config.toml")
	canonicalConfigPath, err := daemonruntime.CanonicalConfigPath(configPath)
	require.NoError(t, err)
	dataDir, err := config.CanonicalDataDir(cfg.DataDir)
	require.NoError(t, err)
	cfg.DataDir = dataDir
	deps.loadConfig = func(string) (*config.Config, error) { return cfg, nil }
	store := daemon.RuntimeStore{Dir: t.TempDir()}
	record := daemon.NewRuntimeRecord(
		daemonruntime.Service, "v0.10.0",
		daemon.Endpoint{Network: daemon.NetworkTCP, Address: "127.0.0.1:8091"},
	)
	record.Metadata = map[string]string{
		"config_path": canonicalConfigPath,
		"data_dir":    dataDir,
		"base_path":   "/",
	}
	_, err = store.Write(record)
	require.NoError(t, err)
	deps.store = func() (daemon.RuntimeStore, error) { return store, nil }
	deps.findVerifiedRecord = func(
		context.Context, daemon.RuntimeRecord, string,
	) (daemon.PingInfo, bool, error) {
		return daemon.PingInfo{}, true, nil
	}
	deps.readStatus = func(string) (runtimelock.Status, error) {
		return runtimelock.Status{
			Running: true,
			Metadata: &runtimelock.Metadata{
				PID: record.PID, ConfigPath: canonicalConfigPath,
			},
		}, nil
	}
	return configPath, record
}

func daemonTestRuntime(pid int) daemon.RuntimeRecord {
	return daemon.RuntimeRecord{
		PID: pid, Network: daemon.NetworkTCP, Address: "127.0.0.1:8091",
		Metadata: map[string]string{"base_path": "/"},
	}
}
