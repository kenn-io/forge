package main

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentevents"
	"go.kenn.io/forge/internal/daemonclient"
	"go.kenn.io/forge/internal/runtimelock"
)

func TestAgentEventsOnce(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dataDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(os.WriteFile(configPath, fmt.Appendf(nil, "data_dir = %q\n", filepath.ToSlash(dataDir)), 0o600))
	token, err := runtimelock.EnsureAuthToken(dataDir)
	require.NoError(err)
	run := func(workspace string) (string, error) {
		t.Helper()
		var stdout bytes.Buffer
		err := runCLI([]string{"agent", "events", "--config", configPath, "--once", "--workspace", workspace}, &stdout)
		return stdout.String(), err
	}
	_, err = run("w1")
	require.ErrorIs(err, daemonclient.ErrNotRunning)

	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal("Bearer "+token, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/prefix/api/v1/workspaces/w1/agent-sessions":
			_, _ = io.WriteString(w, `{"sessions":[{"agent":"codex","session_id":"s1","runtime_session_key":"r1","state":"working","updated_at":"2026-01-01T01:00:00+01:00","target_key":"private"}]}`)
		case "/prefix/api/v1/workspaces/denied/agent-sessions":
			http.Error(w, "private", http.StatusForbidden)
		case "/prefix/api/v1/workspaces/busy/agent-sessions":
			http.Error(w, "private", http.StatusServiceUnavailable)
		default:
			assert.Fail("unexpected request", r.URL.Path)
		}
	}))
	t.Cleanup(daemon.Close)
	lock, err := runtimelock.Acquire(t.Context(), dataDir)
	require.NoError(err)
	t.Cleanup(func() { _ = lock.Release() })
	require.NoError(lock.WriteMetadata(runtimelock.Metadata{
		ListenAddr: strings.TrimPrefix(daemon.URL, "http://"), BasePath: "/prefix",
		TokenPath: runtimelock.AuthTokenPath(dataDir), RequireAuth: true,
	}))

	out, err := run("w1")
	require.NoError(err)
	var line map[string]any
	require.NoError(json.Unmarshal([]byte(out), &line))
	assert.NotEmpty(line["observed_at"])
	delete(line, "observed_at")
	assert.Equal(map[string]any{
		"version": 1.0, "workspace_id": "w1", "reason": "initial",
		"sessions": []any{map[string]any{
			"agent": "codex", "session_id": "s1", "runtime_session_key": "r1",
			"state": "working", "updated_at": "2026-01-01T00:00:00Z",
		}},
	}, line)

	out, err = run("denied")
	require.EqualError(err, "access to agent sessions denied (HTTP 403)")
	assert.Empty(out)
	_, err = run("busy")
	require.EqualError(err, "cannot reach the Forge daemon (HTTP 503)")
	_, err = run(" ")
	require.EqualError(err, "--workspace is required")

	// Discovery still finds the runtime record after the listener goes away.
	daemon.Close()
	out, err = run("w1")
	require.ErrorIs(err, agentevents.ErrDisconnected)
	assert.Empty(out)
	assert.NotContains(err.Error(), strings.TrimPrefix(daemon.URL, "http://"))
}
