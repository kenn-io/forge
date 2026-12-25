package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/daemon"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonruntime"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/forge/internal/testutil/dbtest"
)

func runDaemonLifecycle(env []string, bin string, args ...string) (string, string, error) {
	cmd := procutil.Command(bin, append([]string{"daemon"}, args...)...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func cleanupDaemonRecords(t *testing.T, store daemon.RuntimeStore) {
	t.Helper()
	t.Cleanup(func() { killDaemonRecords(store) })
}

func killDaemonRecords(store daemon.RuntimeStore) {
	records, _ := store.List()
	for _, record := range records {
		if record.PID == os.Getpid() {
			continue
		}
		if process, err := os.FindProcess(record.PID); err == nil {
			if err := process.Kill(); err == nil {
				// Windows termination is asynchronous; wait before removing the binary.
				_, _ = process.Wait()
			}
			_ = process.Release()
		}
	}
}

type daemonLifecycleFixture struct {
	t          *testing.T
	bin        string
	root       string
	configPath string
	env        []string
	store      daemon.RuntimeStore
}

func newDaemonLifecycleFixture(t *testing.T, bin string) *daemonLifecycleFixture {
	t.Helper()
	root := t.TempDir()
	runtimeDir := filepath.Join(root, "runtime")
	require.NoError(t, os.MkdirAll(runtimeDir, 0o700))
	fixture := &daemonLifecycleFixture{
		t:          t,
		bin:        bin,
		root:       root,
		configPath: filepath.Join(runtimeDir, "config.toml"),
		env:        programEnv(t, runtimeDir),
		store:      daemon.RuntimeStore{Dir: runtimeDir},
	}
	cleanupDaemonRecords(t, fixture.store)
	return fixture
}

func (f *daemonLifecycleFixture) dataDir(name string) string {
	f.t.Helper()
	dataDir := filepath.Join(f.root, name)
	require.NoError(f.t, os.MkdirAll(dataDir, 0o700))
	canonicalDataDir, err := filepath.EvalSymlinks(dataDir)
	require.NoError(f.t, err)
	return canonicalDataDir
}

func (f *daemonLifecycleFixture) writeConfig(dataDir string) {
	f.t.Helper()
	writeMinimalConfig(f.t, f.configPath, dataDir, reserveFreePort(f.t))
}

func (f *daemonLifecycleFixture) run(args ...string) (string, string, error) {
	f.t.Helper()
	return runDaemonLifecycle(
		f.env, f.bin, append(args, "--config", f.configPath)...,
	)
}

func (f *daemonLifecycleFixture) verifiedRuntime(dataDir string) daemon.RuntimeRecord {
	f.t.Helper()
	record, _, found, err := daemonruntime.FindVerified(
		f.t.Context(), f.store, dataDir,
	)
	require.NoError(f.t, err)
	require.True(f.t, found)
	return record
}

func makeRuntimeLegacy(
	t *testing.T,
	store daemon.RuntimeStore,
	dataDir string,
) daemon.RuntimeRecord {
	t.Helper()
	record, _, found, err := daemonruntime.FindVerified(t.Context(), store, dataDir)
	require.NoError(t, err)
	require.True(t, found)
	delete(record.Metadata, "config_path")
	_, err = store.Write(record)
	require.NoError(t, err)
	status, err := runtimelock.Read(dataDir)
	require.NoError(t, err)
	require.True(t, status.Running)
	require.NotNil(t, status.Metadata)
	status.Metadata.ConfigPath = ""
	metadata, err := json.MarshalIndent(status.Metadata, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(
		runtimelock.MetadataPath(dataDir), metadata, 0o600,
	))
	return record
}

func (f *daemonLifecycleFixture) writeUnauthenticatedRuntime(
	dataDir string,
) daemon.RuntimeRecord {
	f.t.Helper()
	canonicalConfigPath, err := daemonruntime.CanonicalConfigPath(f.configPath)
	require.NoError(f.t, err)
	record := daemon.NewRuntimeRecord(
		daemonruntime.Service, "dev",
		daemon.Endpoint{Network: daemon.NetworkTCP, Address: "127.0.0.1:1"},
	)
	record.Metadata = map[string]string{
		"config_path": canonicalConfigPath,
		"data_dir":    dataDir,
		"base_path":   "/",
	}
	_, err = f.store.Write(record)
	require.NoError(f.t, err)
	return record
}

// TestStartBackgroundSerializesAndReusesCompatibleRuntime protects the
// process-level lifecycle contract. If serialization or rediscovery breaks,
// simultaneous callers can launch competing children or a later call can
// replace the verified runtime instead of reusing it.
func TestStartBackgroundSerializesAndReusesCompatibleRuntime(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	runtimeDir := filepath.Join(root, "config-home")
	require.NoError(os.MkdirAll(runtimeDir, 0o700))
	dataDir := filepath.Join(runtimeDir, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	env := programEnv(t, runtimeDir)
	configPath := filepath.Join(runtimeDir, "config.toml")
	writeMinimalConfig(t, configPath, "./data", reserveFreePort(t))

	type commandResult struct {
		stderr string
		err    error
	}
	runStart := func() commandResult {
		cmd := procutil.Command(bin, "daemon", "start", "--config", configPath)
		cmd.Dir = root
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		cmd.Env = env
		return commandResult{stderr: stderr.String(), err: cmd.Run()}
	}

	gate := make(chan struct{})
	results := make(chan commandResult, 2)
	for range 2 {
		go func() {
			<-gate
			results <- runStart()
		}()
	}
	close(gate)
	for range 2 {
		result := <-results
		require.NoError(result.err, result.stderr)
	}

	store := daemon.RuntimeStore{Dir: runtimeDir}
	records, err := store.List()
	require.NoError(err)
	require.Len(records, 1)
	record := records[0]
	t.Cleanup(func() {
		if process, findErr := os.FindProcess(record.PID); findErr == nil {
			_ = process.Kill()
		}
	})
	require.Equal("kenn-forge", record.Service)
	require.Equal(daemon.NetworkTCP, record.Network)
	canonicalDir, err := filepath.EvalSymlinks(dataDir)
	require.NoError(err)
	require.Equal(canonicalDir, record.Metadata["data_dir"])

	again := runStart()
	require.NoError(again.err, again.stderr)
	recordsAfter, err := store.List()
	require.NoError(err)
	require.Len(recordsAfter, 1)
	require.Equal(record.PID, recordsAfter[0].PID)
}

func TestDaemonStartSerializesConfigMoveBeforeRuntimePublicationE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	root := t.TempDir()
	gatePath := filepath.Join(root, "runtime-publish-gate")
	require.NoError(os.WriteFile(gatePath, []byte("hold\n"), 0o600))
	bin := forgeProgram(t, programSettings{PublishGatePath: gatePath})

	firstDataDir := filepath.Join(root, "first-data")
	secondDataDir := filepath.Join(root, "second-data")
	runtimeDir := filepath.Join(root, "runtime")
	require.NoError(os.MkdirAll(firstDataDir, 0o700))
	require.NoError(os.MkdirAll(secondDataDir, 0o700))
	require.NoError(os.MkdirAll(runtimeDir, 0o700))
	env := programEnv(t, runtimeDir)
	configPath := filepath.Join(runtimeDir, "config.toml")
	writeMinimalConfig(t, configPath, firstDataDir, reserveFreePort(t))
	store := daemon.RuntimeStore{Dir: runtimeDir}
	t.Cleanup(func() {
		_ = os.Remove(gatePath)
		killDaemonRecords(store)
	})

	type commandResult struct {
		stderr string
		err    error
	}
	runStart := func() commandResult {
		_, stderr, err := runDaemonLifecycle(env, bin, "start", "--config", configPath)
		return commandResult{stderr: stderr, err: err}
	}
	firstDone := make(chan commandResult, 1)
	go func() { firstDone <- runStart() }()
	waitForFile(t, gatePath+".ready", 10*time.Second)

	writeMinimalConfig(t, configPath, secondDataDir, reserveFreePort(t))
	secondDone := make(chan commandResult, 1)
	go func() { secondDone <- runStart() }()
	select {
	case result := <-secondDone:
		require.FailNow("second start bypassed config lifecycle lock", result.stderr)
	case <-time.After(250 * time.Millisecond): //nolint:kennlint // deadlinetest: shows the event does not happen; the first start holds the config lifecycle lock until the gate file is removed
	}
	require.NoError(os.Remove(gatePath))

	first := <-firstDone
	require.NoError(first.err, first.stderr)
	second := <-secondDone
	require.Error(second.err)
	assert.Contains(second.stderr, "daemon restart")
	records, err := store.List()
	require.NoError(err)
	require.Len(records, 1)
	canonicalFirstDataDir, err := filepath.EvalSymlinks(firstDataDir)
	require.NoError(err)
	assert.Equal(canonicalFirstDataDir, records[0].Metadata["data_dir"])

	_, stderr, err := runDaemonLifecycle(env, bin, "stop", "--config", configPath)
	require.NoError(err, stderr)
}

// TestDaemonStartReusesForegroundDuringStartupE2E protects concurrent
// foreground and background startup. If the foreground publishes before its
// identity proof endpoint is ready, daemon start rejects the authoritative
// lock holder instead of reusing it.
func TestDaemonStartReusesForegroundDuringStartupE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	gateDir := t.TempDir()
	serveGatePath := filepath.Join(gateDir, "runtime-serve-gate")
	readinessGatePath := filepath.Join(gateDir, "background-readiness-gate")
	require.NoError(os.WriteFile(serveGatePath, []byte("hold\n"), 0o600))
	require.NoError(os.WriteFile(readinessGatePath, []byte("hold\n"), 0o600))
	bin := forgeProgram(t, programSettings{
		ServeGatePath: serveGatePath, ReadinessGatePath: readinessGatePath,
	})
	fixture := newDaemonLifecycleFixture(t, bin)
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)

	foreground := procutil.Command(bin, "serve", "--config", fixture.configPath)
	var foregroundStderr bytes.Buffer
	foreground.Stderr = &foregroundStderr
	foreground.Env = fixture.env
	require.NoError(foreground.Start())
	foregroundDone := make(chan struct{})
	var foregroundErr error
	go func() {
		foregroundErr = foreground.Wait()
		close(foregroundDone)
	}()
	t.Cleanup(func() {
		_ = os.Remove(serveGatePath)
		_ = os.Remove(readinessGatePath)
		if foreground.Process != nil {
			_ = foreground.Process.Kill()
		}
		select {
		case <-foregroundDone:
		case <-time.After(5 * time.Second):
		}
	})

	waitForFile(t, serveGatePath+".ready", 10*time.Second)
	records, err := fixture.store.List()
	require.NoError(err)
	require.Len(records, 1)
	liveRecord := records[0]
	assert.True(daemon.ProcessAlive(liveRecord.PID))

	type commandResult struct {
		stderr string
		err    error
	}
	startDone := make(chan commandResult, 1)
	go func() {
		_, stderr, startErr := fixture.run("start")
		startDone <- commandResult{stderr: stderr, err: startErr}
	}()
	waitForFile(t, readinessGatePath+".ready", 10*time.Second)
	select {
	case result := <-startDone:
		require.FailNow("daemon start returned before full readiness", result.stderr)
	default:
	}

	require.NoError(os.Remove(serveGatePath))
	waitForNoFile(t, serveGatePath+".ready", 10*time.Second)
	require.NoError(os.Remove(readinessGatePath))
	result := <-startDone
	require.NoError(result.err, result.stderr)
	records, err = fixture.store.List()
	require.NoError(err)
	require.Len(records, 1)
	assert.Equal(liveRecord.PID, records[0].PID)

	_, stderr, err := fixture.run("stop")
	require.NoError(err, stderr)
	select {
	case <-foregroundDone:
		require.NoError(foregroundErr, foregroundStderr.String())
	case <-time.After(5 * time.Second):
		require.Fail("foreground daemon did not stop")
	}
}

// TestServeStoppedDuringStartupExitsCleanlyE2E protects service managers and
// scripts, which treat a non-zero exit after a requested stop as a crash.
func TestServeStoppedDuringStartupExitsCleanlyE2E(t *testing.T) {
	require := require.New(t)
	gatePath := filepath.Join(t.TempDir(), "runtime-serve-gate")
	require.NoError(os.WriteFile(gatePath, []byte("hold\n"), 0o600))
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{ServeGatePath: gatePath}))
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)

	serve := procutil.Command(fixture.bin, "serve", "--config", fixture.configPath)
	var stderr bytes.Buffer
	serve.Stderr = &stderr
	require.NoError(serve.Start())
	t.Cleanup(func() {
		if serve.ProcessState == nil {
			_ = serve.Process.Kill()
			_ = serve.Wait()
		}
	})

	// The gate holds startup, so the signal always arrives before it finishes.
	waitForFile(t, gatePath+".ready", 10*time.Second)
	require.NoError(serve.Process.Signal(syscall.SIGTERM))
	require.NoError(serve.Wait(), stderr.String())
	require.NoFileExists(runtimelock.MetadataPath(dataDir))
}

// TestServeHangupExitsCleanlyE2E protects context commands when a terminal
// closes: a repeated SIGHUP must not kill serve before it has shut down.
func TestServeHangupExitsCleanlyE2E(t *testing.T) {
	if runtime.GOOS == "windows" || signal.Ignored(syscall.SIGHUP) {
		t.Skip("serve cannot receive SIGHUP here")
	}
	require := require.New(t)
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{}))
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)

	serve := procutil.Command(fixture.bin, "serve", "--config", fixture.configPath)
	var stderr bytes.Buffer
	serve.Stderr = &stderr
	serve.Env = fixture.env
	require.NoError(serve.Start())
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		done <- serve.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = serve.Process.Kill()
		<-exited
	})
	// A running serve has a full shutdown for a second hangup to land in.
	require.Eventually(func() bool {
		records, err := fixture.store.List()
		return err == nil && len(records) == 1
	}, 10*time.Second, 10*time.Millisecond)

	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(10 * time.Second)
	for {
		_ = serve.Process.Signal(syscall.SIGHUP)
		select {
		case err := <-done:
			require.NoError(err, stderr.String())
			require.NoFileExists(runtimelock.MetadataPath(dataDir))
			return
		case <-deadline:
			require.FailNow("serve did not stop")
		case <-ticker.C:
		}
	}
}

// TestDaemonStartReportsFailureAfterAuthenticatedPublicationE2E protects
// background startup readiness. If authenticated publication alone counts as
// success, daemon start can report a running daemon before a later startup
// error terminates it, or lose the reason for that error. A daemon left running
// by an earlier start reports no exit, so only its gone process ends that wait.
func TestDaemonStartReportsFailureAfterAuthenticatedPublicationE2E(t *testing.T) {
	t.Parallel()
	for name, alreadyRunning := range map[string]bool{"launched": false, "already running": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			gateDir := t.TempDir()
			serveGatePath := filepath.Join(gateDir, "runtime-serve-gate")
			readinessGatePath := filepath.Join(gateDir, "background-readiness-gate")
			bin := forgeProgram(t, programSettings{
				ServeGatePath: serveGatePath, ReadinessGatePath: readinessGatePath,
			})
			fixture := newDaemonLifecycleFixture(t, bin)
			dataDir := fixture.dataDir("data")
			fixture.writeConfig(dataDir)
			logPath := filepath.Join(dataDir, backgroundLogName)
			appendStaleFatalLine(t, logPath)
			require.NoError(os.WriteFile(serveGatePath, []byte("hold\n"), 0o600))
			require.NoError(os.WriteFile(readinessGatePath, []byte("hold\n"), 0o600))
			t.Cleanup(func() {
				_ = os.Remove(serveGatePath)
				_ = os.Remove(readinessGatePath)
			})

			exited := make(chan struct{})
			if alreadyRunning {
				logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
				require.NoError(err)
				serve := procutil.Command(bin, "serve", "--config", fixture.configPath)
				serve.Env = fixture.env
				serve.Stdout, serve.Stderr = logFile, logFile
				require.NoError(serve.Start())
				require.NoError(logFile.Close())
				go func() {
					_ = serve.Wait()
					close(exited)
				}()
				t.Cleanup(func() {
					_ = serve.Process.Kill()
					<-exited
				})
				waitForFile(t, serveGatePath+".ready", 10*time.Second)
			}

			type commandResult struct {
				stderr string
				err    error
			}
			done := make(chan commandResult, 1)
			go func() {
				_, stderr, err := fixture.run("start")
				done <- commandResult{stderr: stderr, err: err}
			}()
			waitForFile(t, serveGatePath+".ready", 10*time.Second)
			waitForFile(t, readinessGatePath+".ready", 10*time.Second)

			// The replacement has not opened the database yet.
			dbPath := filepath.Join(dataDir, "forge.db")
			require.NoError(os.RemoveAll(dbPath))
			require.NoError(os.Mkdir(dbPath, 0o700))
			require.NoError(os.Remove(serveGatePath))
			if alreadyRunning {
				select {
				case <-exited:
				case <-time.After(10 * time.Second):
					require.Fail("daemon did not exit")
				}
				require.NoError(os.Remove(readinessGatePath))
			}
			select {
			case result := <-done:
				require.Error(result.err)
				assert.Contains(result.stderr, "background daemon exited before it was ready")
				assert.Contains(result.stderr, "see "+logPath)
				assert.Contains(result.stderr, ": open database")
				assert.NotContains(result.stderr, `msg=fatal err=\"`)
			case <-time.After(10 * time.Second):
				require.Fail("daemon start did not report the startup failure")
			}
		})
	}
}

// TestDaemonStartTimeoutNamesLogAndLeavesDaemonRunningE2E protects a slow
// start: the daemon may still become ready, so the caller is told where to
// look and is not shown an earlier attempt's error.
func TestDaemonStartTimeoutNamesLogAndLeavesDaemonRunningE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	serveGatePath := filepath.Join(t.TempDir(), "runtime-serve-gate")
	require.NoError(os.WriteFile(serveGatePath, []byte("hold\n"), 0o600))
	bin := forgeProgram(t, programSettings{
		ServeGatePath: serveGatePath, StartTimeout: "3s",
	})
	fixture := newDaemonLifecycleFixture(t, bin)
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)
	logPath := filepath.Join(dataDir, backgroundLogName)
	appendStaleFatalLine(t, logPath)

	_, stderr, err := fixture.run("start")

	require.Error(err)
	assert.Contains(stderr, "background daemon was not ready after 3s and may still be starting; see "+logPath)
	assert.NotContains(stderr, staleFatalReason)
	waitForFile(t, serveGatePath+".ready", 10*time.Second)
	records, err := fixture.store.List()
	require.NoError(err)
	require.Len(records, 1)
	assert.True(daemon.ProcessAlive(records[0].PID))
}

// TestDaemonStatusNamesLogAfterFailedWebRestartE2E protects the only trace of
// a restart requested from the web page: no command is waiting for it.
func TestDaemonStatusNamesLogAfterFailedWebRestartE2E(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	serveGatePath := filepath.Join(t.TempDir(), "runtime-serve-gate")
	bin := forgeProgram(t, programSettings{ServeGatePath: serveGatePath})
	fixture := newDaemonLifecycleFixture(t, bin)
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)
	_, stderr, err := fixture.run("start")
	require.NoError(err, stderr)
	record := fixture.verifiedRuntime(dataDir)

	require.NoError(os.WriteFile(serveGatePath, []byte("hold\n"), 0o600))
	t.Cleanup(func() { _ = os.Remove(serveGatePath) })
	baseURL := "http://" + record.Address
	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost, baseURL+"/api/v1/settings/restart", nil,
	)
	require.NoError(err)
	req.Header.Set("Origin", baseURL)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(err)
	require.NoError(resp.Body.Close())
	require.Equal(http.StatusAccepted, resp.StatusCode)

	// The restarted server has closed the database and not yet reopened it.
	waitForFile(t, serveGatePath+".ready", 30*time.Second)
	dbPath := filepath.Join(dataDir, "forge.db")
	for _, path := range []string{dbPath + "-wal", dbPath + "-shm"} {
		require.NoError(os.RemoveAll(path))
	}
	require.NoError(os.WriteFile(dbPath, []byte("this is not a database\n"), 0o600))
	require.NoError(os.Remove(serveGatePath))
	require.Eventually(func() bool {
		return !daemon.ProcessAlive(record.PID)
	}, 30*time.Second, 50*time.Millisecond)

	stdout, stderr, err := fixture.run("status")
	require.NoError(err, stderr)
	logPath := filepath.Join(dataDir, backgroundLogName)
	require.Contains(stdout, "log file:     "+logPath)
	body, err := os.ReadFile(logPath)
	require.NoError(err)
	require.Contains(string(body), "file is not a database")
}

const staleFatalReason = "failure from an earlier attempt"

func appendStaleFatalLine(t *testing.T, logPath string) {
	t.Helper()
	file, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	require.NoError(t, err)
	_, err = fmt.Fprintf(file,
		"time=2000-01-01T00:00:00Z level=ERROR msg=fatal err=%q\n", staleFatalReason)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

// TestDaemonStartPreservesUnauthenticatedLiveRuntimeE2E protects the
// fail-closed lifecycle boundary. If an unprovable record is treated as stale
// while its data-directory lock is held, daemon start can replace an ambiguous
// live owner instead of requiring authoritative identity proof.
func TestDaemonStartPreservesUnauthenticatedLiveRuntimeE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{}))
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)

	lockHandle, err := runtimelock.Acquire(t.Context(), dataDir)
	require.NoError(err)
	t.Cleanup(func() {
		assert.NoError(lockHandle.Release())
	})
	liveRecord := fixture.writeUnauthenticatedRuntime(dataDir)

	_, stderr, err := fixture.run("start")
	require.Error(err)
	assert.Contains(stderr, "no authoritative match")
	records, err := fixture.store.List()
	require.NoError(err)
	require.Len(records, 1)
	assert.Equal(liveRecord.PID, records[0].PID)
	assert.Equal(liveRecord.Address, records[0].Address)
	status, err := runtimelock.Read(dataDir)
	require.NoError(err)
	assert.True(status.Running)
}

// TestForegroundAndBackgroundStartShareAuthToken protects a fresh data
// directory started through both lifecycle paths at once. If token creation
// has multiple winners, discovery cannot authenticate the runtime that won the
// authoritative data-directory lock.
func TestForegroundAndBackgroundStartShareAuthToken(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	require.NoError(os.Chmod(root, 0o700))
	dataDir := filepath.Join(root, "data")
	runtimeDir := filepath.Join(root, "config-home")
	require.NoError(os.MkdirAll(runtimeDir, 0o700))
	env := programEnv(t, runtimeDir)
	configPath := filepath.Join(runtimeDir, "config.toml")
	writeMinimalConfig(t, configPath, dataDir, reserveFreePort(t))
	store := daemon.RuntimeStore{Dir: runtimeDir}

	foreground := procutil.Command(bin, "serve", "--config", configPath)
	var foregroundStderr bytes.Buffer
	foreground.Stderr = &foregroundStderr
	foreground.Env = env
	background := procutil.Command(
		bin, "daemon", "start", "--config", configPath,
	)
	var backgroundStderr bytes.Buffer
	background.Stderr = &backgroundStderr
	background.Env = env
	t.Cleanup(func() {
		killDaemonRecords(store)
		if foreground.Process != nil {
			_ = foreground.Process.Kill()
			_ = foreground.Wait()
		}
	})

	gate := make(chan struct{})
	foregroundStarted := make(chan error, 1)
	backgroundDone := make(chan error, 1)
	go func() {
		<-gate
		foregroundStarted <- foreground.Start()
	}()
	go func() {
		<-gate
		backgroundDone <- background.Run()
	}()
	close(gate)
	require.NoError(<-foregroundStarted)
	require.NoError(<-backgroundDone, backgroundStderr.String())

	records, err := store.List()
	require.NoError(err)
	require.Len(records, 1)
	record := records[0]
	token, err := runtimelock.ReadAuthToken(dataDir)
	require.NoError(err)
	proof, err := daemon.NewProof([]byte(token))
	require.NoError(err)
	ping, err := proof.Probe(t.Context(), record, daemon.ProbeOptions{
		Path: daemonruntime.ProofPingPath,
	})
	require.NoError(err)
	assert.Equal(record.PID, ping.PID)
}

// TestStartBackgroundReportsConfiguredBasePath protects the operator-facing
// URL. If discovery drops the startup-bound prefix, the reported location
// points at an unmounted route and returns 404.
func TestStartBackgroundReportsConfiguredBasePath(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	runtimeDir := filepath.Join(root, "config-home")
	require.NoError(os.MkdirAll(runtimeDir, 0o700))
	env := programEnv(t, runtimeDir)
	configPath := filepath.Join(runtimeDir, "config.toml")
	port := reserveFreePort(t)
	writeMinimalConfigWithBasePath(
		t, configPath, dataDir, port, "/console/",
	)
	store := daemon.RuntimeStore{Dir: runtimeDir}
	cleanupDaemonRecords(t, store)

	cmd := procutil.Command(
		bin, "daemon", "start", "--config", configPath,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Env = env
	require.NoError(cmd.Run(), stderr.String())

	records, err := store.List()
	require.NoError(err)
	require.Len(records, 1)
	wantURL := fmt.Sprintf("http://127.0.0.1:%d/console", port)
	require.Contains(strings.TrimSpace(stdout.String()), wantURL+" (pid ")
	client := &http.Client{Timeout: 5 * time.Second}
	request, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, wantURL, nil,
	)
	require.NoError(err)
	response, err := client.Do(request)
	require.NoError(err)
	t.Cleanup(func() { require.NoError(response.Body.Close()) })
	_, err = io.Copy(io.Discard, response.Body)
	require.NoError(err)
	assert.Equal(http.StatusOK, response.StatusCode)
}

func TestDaemonLifecycleStartStatusRestartStopE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	oldBin := forgeProgram(t, programSettings{Version: "v-old"})
	newBin := forgeProgram(t, programSettings{Version: "v-new"})
	fixture := newDaemonLifecycleFixture(t, oldBin)
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)

	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_, _, _ = runDaemonLifecycle(
				fixture.env, newBin, "stop", "--config", fixture.configPath,
			)
		}
	})

	stdout, stderr, err := fixture.run("start")
	require.NoError(err, stderr)
	assert.Contains(stdout, "kenn-forge running at")
	first := makeRuntimeLegacy(t, fixture.store, dataDir)
	assert.Equal("v-old", first.Version)

	stdout, stderr, err = runDaemonLifecycle(
		fixture.env, newBin, "status", "--json", "--config", fixture.configPath,
	)
	require.NoError(err, stderr)
	assert.Contains(stdout, `"running": true`)
	assert.Contains(stdout, fmt.Sprintf(`"pid": %d`, first.PID))

	stdout, stderr, err = runDaemonLifecycle(
		fixture.env, newBin, "stop", "--config", fixture.configPath,
	)
	require.NoError(err, stderr)
	assert.Contains(stdout, fmt.Sprintf("pid %d", first.PID))
	assert.False(daemon.ProcessAlive(first.PID))

	_, stderr, err = fixture.run("start")
	require.NoError(err, stderr)
	first = makeRuntimeLegacy(t, fixture.store, dataDir)
	stdout, stderr, err = runDaemonLifecycle(
		fixture.env, newBin, "restart", "--config", fixture.configPath,
	)
	require.NoError(err, stderr)
	assert.Contains(stdout, "kenn-forge running at")
	second := fixture.verifiedRuntime(dataDir)
	assert.Equal("v-new", second.Version)
	assert.NotEqual(first.PID, second.PID)
	assert.False(daemon.ProcessAlive(first.PID))

	stdout, stderr, err = runDaemonLifecycle(
		fixture.env, newBin, "stop", "--config", fixture.configPath,
	)
	require.NoError(err, stderr)
	assert.Contains(stdout, fmt.Sprintf("pid %d", second.PID))
	stopped = true
	status, err := runtimelock.Read(dataDir)
	require.NoError(err)
	assert.False(status.Running)
	_, err = os.Stat(runtimelock.LockPath(dataDir))
	require.NoError(err)

	stdout, stderr, err = runDaemonLifecycle(
		fixture.env, newBin, "status", "--json", "--config", fixture.configPath,
	)
	require.NoError(err, stderr)
	assert.Contains(stdout, `"running": false`)
}

func TestDaemonStatusAndStopSurviveInvalidConfigE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{}))
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)

	_, stderr, err := fixture.run("start")
	require.NoError(err, stderr)
	record := fixture.verifiedRuntime(dataDir)
	require.NoError(os.WriteFile(
		fixture.configPath, []byte("[invalid\n"), 0o600,
	))

	stdout, stderr, err := fixture.run("status", "--json")
	require.NoError(err, stderr)
	assert.Contains(stdout, `"running": true`)
	assert.Contains(stdout, fmt.Sprintf(`"pid": %d`, record.PID))

	stdout, stderr, err = fixture.run("stop")
	require.NoError(err, stderr)
	assert.Contains(stdout, fmt.Sprintf("pid %d", record.PID))
	assert.False(daemon.ProcessAlive(record.PID))
}

func TestDaemonStopWaitsForSlowGracefulShutdownE2E(t *testing.T) {
	t.Parallel()
	bin := forgeProgram(t, programSettings{ShutdownDelay: "1s"})
	fixture := newDaemonLifecycleFixture(t, bin)
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)

	_, stderr, err := fixture.run("start")
	require.NoError(t, err, stderr)
	record := fixture.verifiedRuntime(dataDir)

	_, stderr, err = fixture.run("stop")
	require.NoError(t, err, stderr)
	assert.False(t, daemon.ProcessAlive(record.PID))
}

func TestDaemonRestartReplacesRuntimeAfterConfiguredDataDirectoryChangesE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{}))
	firstDataDir := fixture.dataDir("first-data")
	secondDataDir := fixture.dataDir("second-data")
	fixture.writeConfig(firstDataDir)

	_, stderr, err := fixture.run("start")
	require.NoError(err, stderr)
	first := fixture.verifiedRuntime(firstDataDir)

	fixture.writeConfig(secondDataDir)
	stdout, stderr, err := fixture.run("restart")
	require.NoError(err, stderr)
	assert.Contains(stdout, "kenn-forge running at")
	second := fixture.verifiedRuntime(secondDataDir)
	assert.NotEqual(first.PID, second.PID)
	assert.False(daemon.ProcessAlive(first.PID))
	records, err := fixture.store.List()
	require.NoError(err)
	assert.Len(records, 1)
}

func TestDaemonRestartTreatsConfigAliasesAsSameIdentityE2E(t *testing.T) {
	t.Parallel()
	bin := forgeProgram(t, programSettings{})
	aliases := []struct {
		name  string
		build func(*testing.T, *daemonLifecycleFixture) string
	}{
		{name: "symlink", build: func(t *testing.T, fixture *daemonLifecycleFixture) string {
			t.Helper()
			configPath := fixture.configPath
			alias := filepath.Join(filepath.Dir(configPath), "config-alias.toml")
			if err := os.Symlink(configPath, alias); err != nil {
				t.Skipf("config symlink unavailable: %v", err)
			}
			return alias
		}},
		{name: "case", build: func(t *testing.T, fixture *daemonLifecycleFixture) string {
			t.Helper()
			configPath := fixture.configPath
			alias := filepath.Join(filepath.Dir(configPath), "CONFIG.TOML")
			if _, err := os.Stat(alias); os.IsNotExist(err) {
				t.Skip("filesystem is case-sensitive")
			} else {
				require.NoError(t, err)
			}
			return alias
		}},
		{name: "unicode-normalization", build: func(
			t *testing.T, fixture *daemonLifecycleFixture,
		) string {
			t.Helper()
			decomposed := filepath.Join(filepath.Dir(fixture.configPath), "Cafe\u0301.toml")
			require.NoError(t, os.Rename(fixture.configPath, decomposed))
			fixture.configPath = decomposed
			alias := filepath.Join(filepath.Dir(decomposed), "Caf\u00e9.toml")
			if _, err := os.Stat(alias); os.IsNotExist(err) {
				t.Skip("filesystem distinguishes Unicode normalization forms")
			} else {
				require.NoError(t, err)
			}
			return alias
		}},
	}
	for _, alias := range aliases {
		t.Run(alias.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			fixture := newDaemonLifecycleFixture(t, bin)
			firstDataDir := fixture.dataDir("first-data")
			secondDataDir := fixture.dataDir("second-data")
			fixture.writeConfig(firstDataDir)
			configAlias := alias.build(t, fixture)

			_, stderr, err := runDaemonLifecycle(
				fixture.env, bin, "start", "--config", configAlias,
			)
			require.NoError(err, stderr)
			first := fixture.verifiedRuntime(firstDataDir)

			fixture.writeConfig(secondDataDir)
			_, stderr, err = fixture.run("restart")
			require.NoError(err, stderr)
			second := fixture.verifiedRuntime(secondDataDir)
			assert.NotEqual(first.PID, second.PID)
			assert.False(daemon.ProcessAlive(first.PID))
			records, err := fixture.store.List()
			require.NoError(err)
			assert.Len(records, 1)
		})
	}
}

func TestDaemonLifecycleTreatsDataDirectoryCaseAliasesAsSameIdentityE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{}))
	dataDir := fixture.dataDir("DataDir")
	caseAlias := filepath.Join(fixture.root, "datadir")
	if _, err := os.Stat(caseAlias); os.IsNotExist(err) {
		t.Skip("filesystem is case-sensitive")
	} else {
		require.NoError(err)
	}
	fixture.writeConfig(dataDir)

	_, stderr, err := fixture.run("start")
	require.NoError(err, stderr)
	first := fixture.verifiedRuntime(dataDir)
	writeMinimalConfig(
		t, fixture.configPath, caseAlias, reserveFreePort(t),
	)

	_, stderr, err = fixture.run("start")
	require.NoError(err, stderr)
	reused := fixture.verifiedRuntime(dataDir)
	assert.Equal(first.PID, reused.PID)

	_, stderr, err = fixture.run("restart")
	require.NoError(err, stderr)
	replacement := fixture.verifiedRuntime(dataDir)
	assert.NotEqual(first.PID, replacement.PID)
	assert.False(daemon.ProcessAlive(first.PID))

	_, stderr, err = fixture.run("stop")
	require.NoError(err, stderr)
}

func TestDaemonStartRejectsRuntimeAfterConfiguredDataDirectoryChangesE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{}))
	firstDataDir := fixture.dataDir("first-data")
	secondDataDir := fixture.dataDir("second-data")
	fixture.writeConfig(firstDataDir)

	_, stderr, err := fixture.run("start")
	require.NoError(err, stderr)
	first := fixture.verifiedRuntime(firstDataDir)

	fixture.writeConfig(secondDataDir)
	_, stderr, err = fixture.run("start")
	require.Error(err)
	assert.Contains(stderr, "daemon restart")
	assert.True(daemon.ProcessAlive(first.PID))
	records, err := fixture.store.List()
	require.NoError(err)
	require.Len(records, 1)
	assert.Equal(first.PID, records[0].PID)
}

func TestDaemonStartDiscardsUnauthenticatedRuntimeE2E(t *testing.T) {
	t.Parallel()
	bin := forgeProgram(t, programSettings{})
	tests := []struct {
		name        string
		sameDataDir bool
		legacy      bool
	}{
		{name: "same-data-dir", sameDataDir: true},
		{name: "moved-data-dir"},
		{name: "moved-legacy-runtime", legacy: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			fixture := newDaemonLifecycleFixture(t, bin)
			dataDir := fixture.dataDir("configured-data")
			staleDataDir := fixture.dataDir("stale-data")
			if test.sameDataDir {
				staleDataDir = dataDir
			}
			fixture.writeConfig(dataDir)
			stale := fixture.writeUnauthenticatedRuntime(staleDataDir)
			if test.legacy {
				delete(stale.Metadata, "config_path")
				_, err := fixture.store.Write(stale)
				require.NoError(err)
			}

			_, stderr, err := fixture.run("start")
			require.NoError(err, stderr)
			running := fixture.verifiedRuntime(dataDir)
			records, err := fixture.store.List()
			require.NoError(err)
			require.Len(records, 1)
			assert.Equal(running.PID, records[0].PID)
			assert.NotEqual(stale.PID, running.PID)

			_, stderr, err = fixture.run("stop")
			require.NoError(err, stderr)
		})
	}
}

func TestDaemonStatusDiscardsUnauthenticatedConfigRuntimeE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{}))
	configuredDataDir := fixture.dataDir("configured-data")
	staleDataDir := fixture.dataDir("stale-data")
	fixture.writeConfig(configuredDataDir)
	fixture.writeUnauthenticatedRuntime(staleDataDir)

	stdout, stderr, err := fixture.run("status", "--json")
	require.NoError(err, stderr)
	assert.Contains(stdout, `"running": false`)
	records, err := fixture.store.List()
	require.NoError(err)
	assert.Empty(records)
}

func TestDaemonRestartDiscardsShadowedUnauthenticatedRuntimeE2E(t *testing.T) {
	t.Parallel()
	bin := forgeProgram(t, programSettings{})
	for _, deletedDataDir := range []bool{false, true} {
		name := "same-data-dir"
		if deletedDataDir {
			name = "deleted-data-dir"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			fixture := newDaemonLifecycleFixture(t, bin)
			dataDir := fixture.dataDir("data")
			fixture.writeConfig(dataDir)

			_, stderr, err := fixture.run("start")
			require.NoError(err, stderr)
			first := fixture.verifiedRuntime(dataDir)
			staleDataDir := dataDir
			if deletedDataDir {
				staleDataDir = fixture.dataDir("deleted-data")
			}
			stale := fixture.writeUnauthenticatedRuntime(staleDataDir)
			if deletedDataDir {
				require.NoError(os.RemoveAll(staleDataDir))
			}
			records, err := fixture.store.List()
			require.NoError(err)
			require.Len(records, 2)

			_, stderr, err = fixture.run("restart")
			require.NoError(err, stderr)
			running := fixture.verifiedRuntime(dataDir)
			assert.NotEqual(first.PID, running.PID)
			assert.NotEqual(stale.PID, running.PID)

			stdout, stderr, err := fixture.run("status", "--json")
			require.NoError(err, stderr)
			assert.Contains(stdout, `"running": true`)
			assert.Contains(stdout, fmt.Sprintf(`"pid": %d`, running.PID))

			_, stderr, err = fixture.run("stop")
			require.NoError(err, stderr)
			records, err = fixture.store.List()
			require.NoError(err)
			assert.Empty(records)
		})
	}
}

func TestDaemonLifecycleCreatesRuntimeStoreForExplicitConfigE2E(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	homeDir := filepath.Join(root, "home")
	runtimeDir := filepath.Join(homeDir, ".kenn", "forge")
	configDir := filepath.Join(root, "explicit-config")
	dataDir := filepath.Join(root, "custom-data")
	require.NoError(os.MkdirAll(configDir, 0o700))
	env := programEnv(t, "", "HOME="+homeDir)
	configPath := filepath.Join(configDir, "config.toml")
	writeMinimalConfig(t, configPath, dataDir, reserveFreePort(t))
	store := daemon.RuntimeStore{Dir: runtimeDir}

	cleanupDaemonRecords(t, store)

	_, stderr, err := runDaemonLifecycle(env, bin, "start", "--config", configPath)
	require.NoError(err, stderr)
	require.DirExists(runtimeDir)
	runtimeInfo, err := os.Stat(runtimeDir)
	require.NoError(err)
	if runtime.GOOS != "windows" {
		require.Equal(os.FileMode(0o700), runtimeInfo.Mode().Perm())
	}
	require.DirExists(dataDir)
	records, err := store.List()
	require.NoError(err)
	require.Len(records, 1)

	_, stderr, err = runDaemonLifecycle(env, bin, "stop", "--config", configPath)
	require.NoError(err, stderr)
	require.Eventually(func() bool {
		return !daemon.ProcessAlive(records[0].PID)
	}, 5*time.Second, 20*time.Millisecond)
}

func TestDaemonStartMigratesLegacyDefaultThroughSymlinkedHomeE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	realHome := filepath.Join(root, "real-home")
	homeAlias := filepath.Join(root, "home")
	require.NoError(os.MkdirAll(realHome, 0o700))
	if err := os.Symlink(realHome, homeAlias); err != nil {
		t.Skipf("home symlink unavailable: %v", err)
	}
	env := programEnv(t, "", "HOME="+homeAlias)

	legacyHome := filepath.Join(homeAlias, ".config", "middleman")
	forgeHome := filepath.Join(homeAlias, ".kenn", "forge")
	require.NoError(os.MkdirAll(legacyHome, 0o700))
	legacyPort := reserveFreePort(t)
	legacyConfig := fmt.Sprintf(`host = "127.0.0.1"
port = %d
data_dir = %q
base_path = "/legacy/"
`, legacyPort, legacyHome)
	require.NoError(os.WriteFile(
		filepath.Join(legacyHome, "config.toml"), []byte(legacyConfig), 0o600,
	))
	legacyDatabasePath := filepath.Join(legacyHome, "middleman.db")
	require.NoError(dbtest.OpenAt(t, legacyDatabasePath).Close())
	store := daemon.RuntimeStore{Dir: forgeHome}
	cleanupDaemonRecords(t, store)

	_, stderr, err := runDaemonLifecycle(env, bin, "start")
	if err != nil {
		backgroundLog, _ := os.ReadFile(filepath.Join(forgeHome, "forge.background.log"))
		require.NoError(err, stderr+"\n"+string(backgroundLog))
	}
	migrated, err := config.Load(filepath.Join(forgeHome, "config.toml"))
	require.NoError(err)
	assert.Equal(legacyPort, migrated.Port)
	assert.Equal("/legacy/", migrated.BasePath)
	assert.FileExists(filepath.Join(forgeHome, ".legacy-config-migrated"))
	assert.FileExists(filepath.Join(migrated.DataDir, "forge.db"))
	assert.NoFileExists(legacyDatabasePath)
}

func TestDaemonStatusAndStopFindRuntimeAfterConfiguredDataDirectoryChangesE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{}))
	firstDataDir := fixture.dataDir("first-data")
	secondDataDir := fixture.dataDir("second-data")
	fixture.writeConfig(firstDataDir)

	_, stderr, err := fixture.run("start")
	require.NoError(err, stderr)
	first := fixture.verifiedRuntime(firstDataDir)

	fixture.writeConfig(secondDataDir)
	stdout, stderr, err := fixture.run("status", "--json")
	require.NoError(err, stderr)
	assert.Contains(stdout, `"running": true`)
	assert.Contains(stdout, fmt.Sprintf(`"pid": %d`, first.PID))
	assert.Contains(stdout, `"data_dir": "`+firstDataDir+`"`)

	stdout, stderr, err = fixture.run("stop")
	require.NoError(err, stderr)
	assert.Contains(stdout, fmt.Sprintf("pid %d", first.PID))
	assert.False(daemon.ProcessAlive(first.PID))
	records, err := fixture.store.List()
	require.NoError(err)
	assert.Empty(records)
}

func TestDaemonRestartRejectsForgedConfigRedirectToAnotherRuntimeE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	firstDataDir := filepath.Join(root, "first-data")
	secondDataDir := filepath.Join(root, "second-data")
	runtimeDir := filepath.Join(root, "config-home")
	require.NoError(os.MkdirAll(firstDataDir, 0o700))
	require.NoError(os.MkdirAll(secondDataDir, 0o700))
	require.NoError(os.MkdirAll(runtimeDir, 0o700))
	var err error
	firstDataDir, err = filepath.EvalSymlinks(firstDataDir)
	require.NoError(err)
	secondDataDir, err = filepath.EvalSymlinks(secondDataDir)
	require.NoError(err)
	env := programEnv(t, runtimeDir)
	firstConfigPath := filepath.Join(root, "first.toml")
	secondConfigPath := filepath.Join(root, "second.toml")
	writeMinimalConfig(t, firstConfigPath, firstDataDir, reserveFreePort(t))
	writeMinimalConfig(t, secondConfigPath, secondDataDir, reserveFreePort(t))
	store := daemon.RuntimeStore{Dir: runtimeDir}

	cleanupDaemonRecords(t, store)

	_, stderr, err := runDaemonLifecycle(env, bin, "start", "--config", secondConfigPath)
	require.NoError(err, stderr)
	second, _, found, err := daemonruntime.FindVerified(t.Context(), store, secondDataDir)
	require.NoError(err)
	require.True(found)
	second.Metadata["config_path"] = firstConfigPath
	_, err = store.Write(second)
	require.NoError(err)

	_, stderr, err = runDaemonLifecycle(env, bin, "restart", "--config", firstConfigPath)
	require.Error(err)
	assert.Contains(stderr, "no authoritative match")
	assert.True(daemon.ProcessAlive(second.PID))
	records, err := store.List()
	require.NoError(err)
	require.Len(records, 1)
	assert.Equal(second.PID, records[0].PID)
}

func TestDaemonRestartIgnoresUnrelatedLegacyRuntimeE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	firstDataDir := filepath.Join(root, "first-data")
	secondDataDir := filepath.Join(root, "second-data")
	runtimeDir := filepath.Join(root, "config-home")
	require.NoError(os.MkdirAll(firstDataDir, 0o700))
	require.NoError(os.MkdirAll(secondDataDir, 0o700))
	require.NoError(os.MkdirAll(runtimeDir, 0o700))
	var err error
	firstDataDir, err = filepath.EvalSymlinks(firstDataDir)
	require.NoError(err)
	secondDataDir, err = filepath.EvalSymlinks(secondDataDir)
	require.NoError(err)
	env := programEnv(t, runtimeDir)
	firstConfigPath := filepath.Join(root, "first.toml")
	secondConfigPath := filepath.Join(root, "second.toml")
	writeMinimalConfig(t, firstConfigPath, firstDataDir, reserveFreePort(t))
	writeMinimalConfig(t, secondConfigPath, secondDataDir, reserveFreePort(t))
	store := daemon.RuntimeStore{Dir: runtimeDir}

	cleanupDaemonRecords(t, store)

	_, stderr, err := runDaemonLifecycle(env, bin, "start", "--config", firstConfigPath)
	require.NoError(err, stderr)
	_, stderr, err = runDaemonLifecycle(env, bin, "start", "--config", secondConfigPath)
	require.NoError(err, stderr)
	first := makeRuntimeLegacy(t, store, firstDataDir)
	second := makeRuntimeLegacy(t, store, secondDataDir)

	_, stderr, err = runDaemonLifecycle(env, bin, "restart", "--config", firstConfigPath)
	require.NoError(err, stderr)
	replacement, _, found, err := daemonruntime.FindVerified(
		t.Context(), store, firstDataDir,
	)
	require.NoError(err)
	require.True(found)
	assert.NotEqual(first.PID, replacement.PID)
	assert.False(daemon.ProcessAlive(first.PID))
	assert.True(daemon.ProcessAlive(second.PID))
}

// TestDaemonStartReportsChildStartupFailureE2E protects start failure
// reporting. If start stops watching the launched child, a child that dies on
// startup leaves the caller waiting out the whole start deadline and reporting
// only a context deadline instead of why the daemon died.
func TestDaemonStartReportsChildStartupFailureE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{}))
	occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(err)
	t.Cleanup(func() { _ = occupied.Close() })
	port := occupied.Addr().(*net.TCPAddr).Port
	writeMinimalConfig(t, fixture.configPath, fixture.dataDir("data"), port)

	_, stderr, err := fixture.run("start")

	require.Error(err)
	assert.Contains(stderr, "background daemon exited before it was ready")
	assert.Contains(stderr, fmt.Sprintf("listen on 127.0.0.1:%d", port))
}

func TestDaemonRestartRejectsMovedLegacyRuntimeE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	firstDataDir := filepath.Join(root, "first-data")
	secondDataDir := filepath.Join(root, "second-data")
	runtimeDir := filepath.Join(root, "config-home")
	require.NoError(os.MkdirAll(firstDataDir, 0o700))
	require.NoError(os.MkdirAll(secondDataDir, 0o700))
	require.NoError(os.MkdirAll(runtimeDir, 0o700))
	var err error
	firstDataDir, err = filepath.EvalSymlinks(firstDataDir)
	require.NoError(err)
	secondDataDir, err = filepath.EvalSymlinks(secondDataDir)
	require.NoError(err)
	env := programEnv(t, runtimeDir)
	configPath := filepath.Join(runtimeDir, "config.toml")
	writeMinimalConfig(t, configPath, firstDataDir, reserveFreePort(t))
	store := daemon.RuntimeStore{Dir: runtimeDir}

	cleanupDaemonRecords(t, store)

	_, stderr, err := runDaemonLifecycle(env, bin, "start", "--config", configPath)
	require.NoError(err, stderr)
	first := makeRuntimeLegacy(t, store, firstDataDir)

	writeMinimalConfig(t, configPath, secondDataDir, reserveFreePort(t))
	_, stderr, err = runDaemonLifecycle(env, bin, "restart", "--config", configPath)
	require.Error(err)
	assert.Contains(stderr, "stop it before changing data_dir")
	assert.True(daemon.ProcessAlive(first.PID))
	records, err := store.List()
	require.NoError(err)
	require.Len(records, 1)
	assert.Equal(first.PID, records[0].PID)
}

func TestDetachedServeRejectsChangedDataDirectoryE2E(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	dataDir := filepath.Join(root, "configured-data")
	expectedDataDir := filepath.Join(root, "locked-data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	require.NoError(os.MkdirAll(expectedDataDir, 0o700))
	cfgPath := filepath.Join(root, "config.toml")
	writeMinimalConfig(t, cfgPath, dataDir, reserveFreePort(t))
	expectedDataDir, err := filepath.EvalSymlinks(expectedDataDir)
	require.NoError(err)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := procutil.CommandContext(ctx, bin, "serve", "--config", cfgPath)
	cmd.Env = programEnv(
		t, filepath.Join(root, "home"),
		"KENN_FORGE_EXPECTED_DATA_DIR="+expectedDataDir,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()

	require.Error(err)
	require.NoError(ctx.Err(), "serve must reject the mismatch without waiting for cancellation")
	assert.Contains(stderr.String(), "background launch expected data_dir")
}

var nextTestPort atomic.Uint32

// reserveFreePort returns a loopback port no other caller in this process
// gets. It picks below the ranges Linux, macOS and Windows use for port 0 and
// for outgoing connections, so nothing else running in parallel takes the port
// before the launched program listens on it.
func reserveFreePort(t *testing.T) int {
	t.Helper()
	const first, count = 20000, 12000
	for range count { //nolint:kennlint // benchtest: port search, stops at the first free one
		port := first + (os.Getpid()*61+int(nextTestPort.Add(1)))%count
		ln, err := (&net.ListenConfig{}).Listen(
			t.Context(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		)
		if err != nil {
			continue
		}
		require.NoError(t, ln.Close())
		return port
	}
	require.FailNow(t, "no free loopback port")
	return 0
}

// writeMinimalConfig writes a config that binds to the chosen port
// with no provider repos. The dataDir is set so it does not collide
// with the developer's real ~/.kenn/forge.
func writeMinimalConfig(t *testing.T, configPath, dataDir string, port int) {
	t.Helper()
	writeMinimalConfigWithBasePath(t, configPath, dataDir, port, "")
}

func writeMinimalConfigWithBasePath(
	t *testing.T, configPath, dataDir string, port int, basePath string,
) {
	t.Helper()
	basePathConfig := ""
	if basePath != "" {
		basePathConfig = fmt.Sprintf("base_path = %q\n", basePath)
	}
	body := fmt.Sprintf(`host = "127.0.0.1"
port = %d
data_dir = %q
%ssync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_LOCK_E2E"

[activity]
view_mode = "threaded"
time_range = "7d"

[terminal]
`, port, dataDir, basePathConfig)
	require.NoError(t, os.WriteFile(configPath, []byte(body), 0o600))
}

const lockE2ETokenEnv = "KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_LOCK_E2E"

// failingGitHubCLIPath returns a PATH whose gh always fails.
func failingGitHubCLIPath(t *testing.T) string {
	t.Helper()
	binDir := t.TempDir()
	ghName := "gh"
	ghBody := "#!/bin/sh\nexit 1\n"
	if runtime.GOOS == "windows" {
		ghName = "gh.bat"
		ghBody = "@exit /b 1\r\n"
	}
	require.NoError(t, os.WriteFile(
		filepath.Join(binDir, ghName), []byte(ghBody), 0o700,
	))
	return binDir + string(os.PathListSeparator) + os.Getenv("PATH")
}

// installFailingGitHubCLI is for tests that run the server in this process.
func installFailingGitHubCLI(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", failingGitHubCLIPath(t))
	t.Setenv(lockE2ETokenEnv, "")
}

// programEnv returns the environment for a launched kenn-forge with its own
// KENN_FORGE_HOME and no GitHub login. Passing it to each command, instead of
// changing this process's environment, lets these tests run in parallel.
func programEnv(t *testing.T, home string, extra ...string) []string {
	t.Helper()
	return append(append(os.Environ(),
		"KENN_FORGE_HOME="+home,
		"KENN_FORGE_LOG_LEVEL=warn",
		"PATH="+failingGitHubCLIPath(t),
		lockE2ETokenEnv+"=",
	), extra...)
}

func TestStartupLockCollisionAndStatus(t *testing.T) {
	t.Parallel()
	require := require.New(t)

	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	env := programEnv(t, filepath.Join(root, "home"))
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	canonicalDataDir, err := filepath.EvalSymlinks(dataDir)
	require.NoError(err)
	cfgPath := filepath.Join(root, "config.toml")

	port := reserveFreePort(t)
	writeMinimalConfig(t, cfgPath, dataDir, port)

	startupLock, err := runtimelock.Acquire(t.Context(), dataDir)
	require.NoError(err)
	startupLockReleased := false
	t.Cleanup(func() {
		if !startupLockReleased {
			require.NoError(startupLock.Release())
		}
	})

	// `kenn-forge daemon status` while the lock is held before WriteMetadata:
	// reports running, but metadata is unavailable.
	startupStatusCmd := procutil.Command(bin, "daemon", "status", "--config", cfgPath)
	startupStatusCmd.Env = env
	var startupStatusOut bytes.Buffer
	startupStatusCmd.Stdout = &startupStatusOut
	startupStatusCmd.Stderr = os.Stderr
	require.NoError(startupStatusCmd.Run())
	require.Contains(startupStatusOut.String(), "running (metadata unavailable: missing")
	require.Contains(startupStatusOut.String(), dataDir)
	require.Contains(startupStatusOut.String(), runtimelock.LockPath(dataDir))

	// `kenn-forge daemon status --json`: same lock-held/missing-metadata state.
	startupJSONCmd := procutil.Command(bin, "daemon", "status", "--json", "--config", cfgPath)
	startupJSONCmd.Env = env
	var startupJSONOut bytes.Buffer
	startupJSONCmd.Stdout = &startupJSONOut
	startupJSONCmd.Stderr = os.Stderr
	require.NoError(startupJSONCmd.Run())
	require.Contains(startupJSONOut.String(), "\"running\": true")
	require.Contains(startupJSONOut.String(), "\"data_dir\": \""+canonicalDataDir+"\"")
	require.Contains(startupJSONOut.String(), "\"metadata\": null")
	require.Contains(startupJSONOut.String(), "\"metadata_error\": \"missing\"")

	require.NoError(startupLock.Release())
	startupLockReleased = true

	// First subprocess: should start and hold the lock. Don't use
	// CommandContext here because its default Cancel sends SIGKILL,
	// which bypasses signal.NotifyContext + defer chains in main.go and
	// leaves the metadata file behind. Send SIGTERM explicitly when we
	// want a graceful shutdown.
	first := procutil.Command(bin, "serve", "--config", cfgPath)
	first.Env = env
	first.Stdout = os.Stderr
	first.Stderr = os.Stderr
	require.NoError(first.Start())
	firstStopped := false
	t.Cleanup(func() {
		if !firstStopped && first.Process != nil {
			_ = first.Process.Signal(syscall.SIGKILL)
			_ = first.Wait()
		}
	})

	// Wait until the metadata file appears (means Acquire +
	// WriteMetadata both completed).
	waitForFile(t, runtimelock.MetadataPath(dataDir), 10*time.Second)

	// Second subprocess against the same data_dir + port. Should exit 1
	// with the banner on stderr.
	second := procutil.Command(bin, "serve", "--config", cfgPath)
	second.Env = env
	var stderr bytes.Buffer
	second.Stderr = &stderr
	err = second.Run()
	require.Error(err)
	var exitErr *exec.ExitError
	require.ErrorAs(err, &exitErr)
	require.Equal(1, exitErr.ExitCode())
	require.Contains(stderr.String(), "another kenn-forge instance is already running")
	require.Contains(stderr.String(), dataDir)
	require.Contains(stderr.String(), "running pid:")
	require.Contains(stderr.String(), "listening on: 127.0.0.1:"+strconv.Itoa(port))

	// `kenn-forge daemon status` against the same config: reports running with
	// metadata.
	statusCmd := procutil.Command(bin, "daemon", "status", "--config", cfgPath)
	statusCmd.Env = env
	var statusOut bytes.Buffer
	statusCmd.Stdout = &statusOut
	statusCmd.Stderr = os.Stderr
	require.NoError(statusCmd.Run())
	require.Contains(statusOut.String(), "running")
	require.Contains(statusOut.String(), dataDir)
	require.Contains(statusOut.String(), "pid:")
	require.Contains(statusOut.String(), "port:         "+strconv.Itoa(port))

	// `kenn-forge daemon status --json`: same data, JSON shape.
	jsonCmd := procutil.Command(bin, "daemon", "status", "--json", "--config", cfgPath)
	jsonCmd.Env = env
	var jsonOut bytes.Buffer
	jsonCmd.Stdout = &jsonOut
	jsonCmd.Stderr = os.Stderr
	require.NoError(jsonCmd.Run())
	require.Contains(jsonOut.String(), "\"running\": true")
	require.Contains(jsonOut.String(), "\"data_dir\": \""+canonicalDataDir+"\"")
	require.Contains(jsonOut.String(), "\"port\": "+strconv.Itoa(port))

	// Shut down the first process gracefully so the deferred Release
	// path runs (which removes the metadata file). The kernel releases
	// the lock itself on exit.
	require.NoError(first.Process.Signal(syscall.SIGTERM))
	require.NoError(first.Wait())
	firstStopped = true

	// Wait for the metadata file to disappear (clean Release path).
	waitForNoFile(t, runtimelock.MetadataPath(dataDir), 10*time.Second)

	// `kenn-forge daemon status` now reports not-running.
	statusCmd2 := procutil.Command(bin, "daemon", "status", "--config", cfgPath)
	statusCmd2.Env = env
	var statusOut2 bytes.Buffer
	statusCmd2.Stdout = &statusOut2
	statusCmd2.Stderr = os.Stderr
	require.NoError(statusCmd2.Run())
	require.Contains(statusOut2.String(), "no running daemon")
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-deadline:
			require.FailNowf(t, "file did not appear", "path=%s timeout=%s", path, timeout)
			return
		case <-ticker.C:
		}
	}
}

func waitForNoFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(path); err != nil && os.IsNotExist(err) {
			return
		}
		select {
		case <-deadline:
			require.FailNowf(t, "file did not disappear", "path=%s timeout=%s", path, timeout)
			return
		case <-ticker.C:
		}
	}
}
