package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/daemonruntime"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/kit/daemon"
	"go.kenn.io/kit/safefileio"
	"golang.org/x/sys/windows"
)

func TestDaemonStartDefersCloneRepairUntilPublicationWindowsE2E(t *testing.T) {
	root := filepath.Join(t.TempDir(), "with spaces")
	require.NoError(t, os.Mkdir(root, 0o700))
	gatePath := filepath.Join(root, "publish-gate")
	require.NoError(t, os.WriteFile(gatePath, nil, 0o600))
	bin := buildForgeWithLDFlags(t, fmt.Sprintf(
		`-X main.version=v-clone-repair -X "main.runtimePublishGatePath=%s"`, gatePath,
	))
	fixture := newDaemonLifecycleFixture(t, bin)
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)
	require.NoError(t, safefileio.EnsurePrivateDir(fixture.store.Dir))
	fixture.store.ValidateFiles = true

	// Move an inherited broad-access clone into an already private home.
	source := filepath.Join(root, "source")
	require.NoError(t, os.Mkdir(source, 0o700))
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	require.NoError(t, err)
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + tokenUser.User.Sid.String() + ")(A;OICI;GR;;;WD)")
	require.NoError(t, err)
	acl, _, err := sd.DACL()
	require.NoError(t, err)
	require.NoError(t, windows.SetNamedSecurityInfo(source, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil))
	moved := filepath.Join(source, "clone")
	require.NoError(t, os.Mkdir(moved, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(moved, "file"), nil, 0o600))
	cloneDir := filepath.Join(fixture.store.Dir, "clone")
	require.NoError(t, os.Rename(moved, cloneDir))
	cloneFile := filepath.Join(cloneDir, "file")
	before := cloneFileDACL(t, cloneFile)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := procutil.CommandContext(ctx, bin, "daemon", "start", "--config", fixture.configPath)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waited := false
	t.Cleanup(func() {
		cancel()
		if !waited {
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				assert.Fail(t, "start caller did not exit during cleanup")
			}
		}
		_ = os.Remove(gatePath)
		status, err := runtimelock.Read(dataDir)
		if err == nil && status.Running && status.Metadata != nil {
			if process, err := os.FindProcess(status.Metadata.PID); err == nil {
				_ = process.Kill()
				_, _ = process.Wait()
				_ = process.Release()
			}
		}
	})
	const windowsDaemonStartupTimeout = 60 * time.Second
	gateReadyPath := gatePath + ".ready"
	gateDeadline := time.After(windowsDaemonStartupTimeout)
	gateTicker := time.NewTicker(50 * time.Millisecond)
	defer gateTicker.Stop()
	for {
		if _, err := os.Stat(gateReadyPath); err == nil {
			break
		}
		select {
		case err := <-done:
			waited = true
			require.FailNowf(
				t,
				"start caller exited before publish gate became ready",
				"err=%v output=%q background_log=%q",
				err,
				output.String(),
				readBackgroundLogForTest(dataDir),
			)
		case <-gateDeadline:
			require.FailNowf(
				t,
				"publish gate did not become ready",
				"path=%s timeout=%s background_log=%q",
				gateReadyPath,
				windowsDaemonStartupTimeout,
				readBackgroundLogForTest(dataDir),
			)
		case <-gateTicker.C:
		}
	}
	require.Equal(t, before, cloneFileDACL(t, cloneFile))
	status, err := runtimelock.Read(dataDir)
	require.NoError(t, err)
	require.True(t, status.Running)
	require.NotNil(t, status.Metadata)
	pid := status.Metadata.PID
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+status.Metadata.ListenAddr+"/healthz", nil)
	require.NoError(t, err)
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
	records, err := fixture.store.List()
	require.NoError(t, err)
	require.Empty(t, records)
	select {
	case err := <-done:
		waited = true
		require.FailNowf(
			t,
			"start caller exited while daemon was held at publish gate",
			"err=%v output=%q",
			err,
			output.String(),
		)
	default:
	}

	cancel()
	select {
	case err := <-done:
		waited = true
		require.Error(t, err, output.String())
		require.ErrorIs(t, ctx.Err(), context.Canceled)
	case <-time.After(15 * time.Second):
		require.FailNow(t, "start caller did not stop after cancellation")
	}
	stdout, stderr, err := fixture.run("status", "--json")
	require.NoError(t, err, stderr)
	require.Contains(t, stdout, `"running": true`)
	require.Contains(t, stdout, fmt.Sprintf(`"pid": %d`, pid))
	require.Equal(t, before, cloneFileDACL(t, cloneFile))

	require.NoError(t, os.Remove(gatePath))
	var published daemon.RuntimeRecord
	var lastState string
	readyDeadline := time.After(windowsDaemonStartupTimeout)
	readyTicker := time.NewTicker(100 * time.Millisecond)
	defer readyTicker.Stop()
	for {
		record, _, found, err := daemonruntime.FindVerified(t.Context(), fixture.store, dataDir)
		switch {
		case err != nil:
			lastState = fmt.Sprintf("FindVerified error: %v", err)
		case !found:
			lastState = "FindVerified: runtime record not found"
		default:
			isReady, readyErr := daemonruntime.IsVerifiedReady(t.Context(), record, dataDir)
			switch {
			case readyErr != nil:
				lastState = fmt.Sprintf("IsVerifiedReady(pid=%d) error: %v", record.PID, readyErr)
			case !isReady:
				lastState = fmt.Sprintf("IsVerifiedReady(pid=%d): not ready", record.PID)
			default:
				published = record
			}
		}
		if published.PID != 0 {
			break
		}
		select {
		case <-readyDeadline:
			lockStatus, lockErr := runtimelock.Read(dataDir)
			require.FailNowf(
				t,
				"daemon did not publish and become ready after releasing publish gate",
				"timeout=%s last_state=%s lock_running=%v lock_err=%v background_log=%q",
				windowsDaemonStartupTimeout,
				lastState,
				lockStatus.Running,
				lockErr,
				readBackgroundLogForTest(dataDir),
			)
		case <-readyTicker.C:
		}
	}
	require.Equal(t, pid, published.PID)
	require.Equal(t, "v-clone-repair", published.Version)
	require.NotEqual(t, before, cloneFileDACL(t, cloneFile))
	fresh := filepath.Join(source, "fresh")
	require.NoError(t, os.WriteFile(fresh, nil, 0o600))
	cloneFile = filepath.Join(cloneDir, "fresh")
	require.NoError(t, os.Rename(fresh, cloneFile))
	before = cloneFileDACL(t, cloneFile)
	_, stderr, err = fixture.run("stop")
	require.NoError(t, err, stderr)
	require.Equal(t, before, cloneFileDACL(t, cloneFile))

	// Stopped status and stop also leave the moved-in file untouched.
	stdout, stderr, err = fixture.run("status", "--json")
	require.NoError(t, err, stderr)
	require.Contains(t, stdout, `"running": false`)
	for _, args := range [][]string{{"status"}, {"status", "--json"}, {"stop"}} {
		_, stderr, err := fixture.run(args...)
		require.NoError(t, err, stderr)
		require.Equal(t, before, cloneFileDACL(t, cloneFile))
	}
}

func cloneFileDACL(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	require.NoError(t, err)
	return sd.String()
}

func readBackgroundLogForTest(dataDir string) string {
	body, err := os.ReadFile(filepath.Join(dataDir, backgroundLogName))
	if err != nil {
		return fmt.Sprintf("<unavailable: %v>", err)
	}
	return string(bytes.TrimSpace(body))
}
