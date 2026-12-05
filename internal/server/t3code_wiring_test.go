package server

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// installRunningT3Code makes the host look like it runs T3 Code: a live
// server runtime file and the server's own t3 CLI.
func installRunningT3Code(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "userdata"), 0o755))
	state, err := json.Marshal(map[string]any{
		"version": 1, "pid": os.Getpid(), "port": 3774,
		"origin": "http://127.0.0.1:3774", "serverVersion": "0.1.13",
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(home, "userdata", "server-runtime.json"), state, 0o600))
	versionDir := filepath.Join(home, "runtime", "versions", "0.1.13")
	require.NoError(t, os.MkdirAll(versionDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(versionDir, "t3"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	t.Setenv("T3CODE_HOME", home)
}

func TestServerOffersT3CodeWhenTheHostRunsIt(t *testing.T) { //nolint:paralleltest // t.Setenv sets T3CODE_HOME
	installRunningT3Code(t)
	srv, _, _, _ := setupTestServerWithConfigContentAndOptions(t, serverfake.DefaultTestConfigContent, &serverfake.MockGH{},
		ServerOptions{HostCheckAllowLoopbackAnyPort: true, WorktreeDir: t.TempDir()})

	var t3 *localruntime.LaunchTarget
	for _, target := range srv.runtime.LaunchTargets() {
		if target.Kind == localruntime.LaunchTargetT3Code {
			t3 = &target
		}
	}
	require.NotNil(t, t3, "the built-in T3 Code target is listed")
	assert.True(t, t3.Available, t3.DisabledReason)
}

func TestServerRejectsCrossSiteT3CodeWebSocketWithoutAPIAuth(t *testing.T) { //nolint:paralleltest // t.Setenv sets T3CODE_HOME
	installRunningT3Code(t)
	srv, _, _, _ := setupTestServerWithConfigContentAndOptions(t, serverfake.DefaultTestConfigContent, &serverfake.MockGH{},
		ServerOptions{HostCheckAllowLoopbackAnyPort: true, WorktreeDir: t.TempDir()})
	require.False(t, srv.daemonRequests.RequireAPIAuth)

	handshake := func(origin, fetchSite string) int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:8091/api/t3code/ws?orchestrationProtocol=2", nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", fetchSite)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec.Code
	}
	assert.Equal(t, http.StatusForbidden, handshake("https://evil.example", "cross-site"))
	// A same-origin page passes the origin check and reaches the proxy, which
	// then fails to reach the fake server's address.
	assert.NotEqual(t, http.StatusForbidden, handshake("http://127.0.0.1:8091", "same-origin"))
}
