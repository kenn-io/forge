package main

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonruntime"
	"go.kenn.io/kit/daemon"
)

// A yes to the restart question must not stop the old daemon when the
// config's new data directory already has an incompatible daemon: the
// replacement could never start, leaving nothing running.
func TestDaemonStartKeepsOldDaemonWhenMovedDataDirHasIncompatibleDaemon(t *testing.T) {
	require := require.New(t)
	deps, events := daemonLifecycleTestDeps(t)
	configPath, _ := recordDaemonLifecycleTestRuntime(t, &deps)
	recorded, err := deps.loadConfig("")
	require.NoError(err)
	moved := *recorded
	moved.DataDir = t.TempDir()
	deps.loadConfig = func(string) (*config.Config, error) { return &moved, nil }
	previous := version
	version = "v0.11.0"
	t.Cleanup(func() { version = previous })
	other := daemonTestRuntime(77)
	other.Version = "v0.12.0"
	deps.findVerified = func(_ context.Context, _ daemon.RuntimeStore, dataDir string) (daemon.RuntimeRecord, daemon.PingInfo, bool, error) {
		if dataDir == moved.DataDir {
			return other, daemon.PingInfo{PID: other.PID}, true, nil
		}
		return daemon.RuntimeRecord{}, daemon.PingInfo{}, false, nil
	}
	deps.ensureBackground = func(context.Context, string, *config.Config) (daemon.RuntimeRecord, error) {
		return daemon.RuntimeRecord{}, &daemonruntime.VersionMismatchError{
			Running: "v0.12.0", Expected: "v0.11.0",
		}
	}
	deps.confirm = func(string) (bool, error) { return true, nil }
	deps.stop = func(context.Context, daemon.RuntimeRecord, string, time.Duration) error {
		*events = append(*events, "stop")
		return nil
	}

	err = newDaemonLifecycle(deps).Start(t.Context(), configPath, io.Discard)

	assert.NotContains(t, *events, "stop", "old daemon stopped though the replacement cannot start")
	require.ErrorContains(err, "kenn-forge daemon restart")
}

// The restart question can wait on a person indefinitely, so no lifecycle
// lock may be held while it is open.
func TestDaemonStartReleasesLifecycleLocksWhileAskingToRestart(t *testing.T) {
	require := require.New(t)
	deps, _ := daemonLifecycleTestDeps(t)
	configPath, _ := recordDaemonLifecycleTestRuntime(t, &deps)
	held := 0
	deps.acquireConfigLock = func(context.Context, daemon.RuntimeStore, string) (daemonLifecycleLock, error) {
		held++
		return countingLock{held: &held}, nil
	}
	deps.acquireLock = func(context.Context, daemon.RuntimeStore, string) (daemonLifecycleLock, error) {
		held++
		return countingLock{held: &held}, nil
	}
	deps.ensureBackground = func(context.Context, string, *config.Config) (daemon.RuntimeRecord, error) {
		return daemon.RuntimeRecord{}, &daemonruntime.VersionMismatchError{
			Running: "v0.10.0", Expected: "v0.11.0",
		}
	}
	heldWhileAsking := -1
	deps.confirm = func(string) (bool, error) {
		heldWhileAsking = held
		return false, nil
	}

	err := newDaemonLifecycle(deps).Start(t.Context(), configPath, io.Discard)

	require.Error(err)
	assert.Equal(t, 0, heldWhileAsking, "lifecycle locks held while waiting for the answer")
}

type countingLock struct{ held *int }

func (l countingLock) Release() error {
	*l.held--
	return nil
}
