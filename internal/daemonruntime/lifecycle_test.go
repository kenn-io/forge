package daemonruntime

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/kit/daemon"
)

func TestManagerRejectsProvenRuntimeWithDifferentVersion(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	store, dataDir := newProofRuntime(t, "daemon-secret", "v-old")
	manager, err := NewManager(store, dataDir, "v-new", nil)
	require.NoError(err)

	_, _, found, err := manager.Find(t.Context())

	require.Error(err)
	assert.False(found)
	var mismatch *VersionMismatchError
	require.ErrorAs(err, &mismatch)
	assert.Equal("v-old", mismatch.Running)
	assert.Equal("v-new", mismatch.Expected)
}

func TestFindVerifiedAcceptsProvenRuntimeWithDifferentVersion(t *testing.T) {
	assert := assert.New(t)
	store, dataDir := newProofRuntime(t, "daemon-secret", "v-old")

	record, ping, found, err := FindVerified(t.Context(), store, dataDir)

	require.NoError(t, err)
	assert.True(found)
	assert.Equal("v-old", record.Version)
	assert.Equal(record.PID, ping.PID)
}

func TestStopSignalsOnlyAProvenDaemon(t *testing.T) {
	require := require.New(t)
	store, dataDir := newProofRuntime(t, "daemon-secret", "dev")
	record, _, found, err := FindVerified(t.Context(), store, dataDir)
	require.NoError(err)
	require.True(found)
	wrongDataDir := t.TempDir()
	require.NoError(os.WriteFile(runtimelock.AuthTokenPath(wrongDataDir), []byte("wrong-secret\n"), 0o600))
	var requested []int
	request := func(pid int) error {
		requested = append(requested, pid)
		return nil
	}

	err = Stop(t.Context(), record, wrongDataDir, request, time.Second)
	require.Error(err)
	require.Empty(requested)

	unjudged := record
	unjudged.ProcessIdentityV2 = "not-an-identity"
	err = Stop(t.Context(), unjudged, dataDir, request, time.Second)
	require.ErrorContains(err, "no process was signaled")
	require.Empty(requested)

	err = Stop(t.Context(), record, dataDir, request, time.Second)
	require.ErrorIs(err, context.DeadlineExceeded)
	require.Equal([]int{record.PID}, requested)
}

func TestIsVerifiedReadySendsForwardedHostAndHandlesStatusCodes(t *testing.T) {
	t.Run("sends X-Forwarded-Host matching listener for reverse-proxy configs", func(t *testing.T) {
		require := require.New(t)
		var gotForwardedHost string
		record, dataDir := newReadinessRuntime(t, func(w http.ResponseWriter, r *http.Request) {
			gotForwardedHost = r.Header.Get("X-Forwarded-Host")
			if gotForwardedHost != r.Host {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusOK)
		})

		ready, err := IsVerifiedReady(t.Context(), record, dataDir)
		require.NoError(err)
		assert.True(t, ready)
		assert.Equal(t, record.Address, gotForwardedHost)
	})

	t.Run("treats 503 as still starting", func(t *testing.T) {
		require := require.New(t)
		record, dataDir := newReadinessRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})

		ready, err := IsVerifiedReady(t.Context(), record, dataDir)
		require.NoError(err)
		assert.False(t, ready)
	})

	t.Run("fails fast on 403 instead of polling until timeout", func(t *testing.T) {
		require := require.New(t)
		record, dataDir := newReadinessRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		})

		ready, err := IsVerifiedReady(t.Context(), record, dataDir)
		require.ErrorContains(err, "HTTP 403")
		assert.False(t, ready)
	})
}

func newReadinessRuntime(
	t *testing.T,
	healthHandler http.HandlerFunc,
) (daemon.RuntimeRecord, string) {
	t.Helper()
	const token = "daemon-secret"
	dataDir := t.TempDir()
	require.NoError(t, os.WriteFile(
		runtimelock.AuthTokenPath(dataDir), []byte(token+"\n"), 0o600,
	))
	server := httptest.NewUnstartedServer(nil)
	identity, err := NewIdentity(server.Listener.Addr(), IdentityOptions{
		Version: "dev", DataDir: dataDir,
		ConfigPath: filepath.Join(dataDir, "config.toml"), RequireAuth: true,
	})
	require.NoError(t, err)
	proof, err := daemon.NewProof([]byte(token))
	require.NoError(t, err)
	pingHandler, err := proof.NewPingHandler(identity.Record)
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.Handle(ProofPingPath, pingHandler)
	mux.HandleFunc("/healthz", healthHandler)
	server.Config.Handler = mux
	server.Start()
	t.Cleanup(server.Close)
	return identity.Record, dataDir
}

func newProofRuntime(
	t *testing.T,
	token, runtimeVersion string,
) (daemon.RuntimeStore, string) {
	t.Helper()
	dataDir := t.TempDir()
	require.NoError(t, os.WriteFile(
		runtimelock.AuthTokenPath(dataDir), []byte(token+"\n"), 0o600,
	))
	server := httptest.NewUnstartedServer(nil)
	identity, err := NewIdentity(server.Listener.Addr(), IdentityOptions{
		Version: runtimeVersion, DataDir: dataDir,
		ConfigPath: filepath.Join(dataDir, "config.toml"), RequireAuth: true,
	})
	require.NoError(t, err)
	proof, err := daemon.NewProof([]byte(token))
	require.NoError(t, err)
	handler, err := proof.NewPingHandler(identity.Record)
	require.NoError(t, err)
	server.Config.Handler = handler
	server.Start()
	t.Cleanup(server.Close)
	store := daemon.RuntimeStore{Dir: t.TempDir()}
	_, err = store.Write(identity.Record)
	require.NoError(t, err)
	return store, dataDir
}

func TestEnsureStartsDaemonOverExposedAuthToken(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits")
	}
	require := require.New(t)
	dataDir := t.TempDir()
	path := runtimelock.AuthTokenPath(dataDir)
	require.NoError(os.WriteFile(path, []byte("old-secret\n"), 0o600))
	require.NoError(os.Chmod(path, 0o644))
	started := errors.New("server startup reached")
	manager, err := NewManager(
		daemon.RuntimeStore{Dir: t.TempDir()}, dataDir, "dev",
		func(context.Context) error { return started },
	)
	require.NoError(err)

	_, _, err = manager.Ensure(t.Context(), time.Second)

	require.ErrorIs(err, started)
	token, err := runtimelock.ReadAuthToken(dataDir)
	require.NoError(err)
	require.Equal("old-secret", token)
}
