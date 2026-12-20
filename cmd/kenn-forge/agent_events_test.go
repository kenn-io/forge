package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentevents"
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
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(http.MethodGet, r.Method)
		assert.Equal("Bearer "+token, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/prefix/api/v1/workspaces/w1/agent-sessions":
			_, _ = io.WriteString(w, `{"sessions":[{"agent":"codex","session_id":"s1","runtime_session_key":"r1","state":"working","updated_at":"2026-01-01T01:00:00+01:00","target_key":"private-initial-message"}]}`)
		case "/prefix/api/v1/workspaces/w2/agent-sessions":
			http.Error(w, "private-message", http.StatusForbidden)
		case "/prefix/api/v1/workspaces/w1/targets", "/prefix/api/v1/workspaces/w2/targets":
			_, _ = io.WriteString(w, `{"targets":[]}`)
		default:
			assert.Fail("unexpected request", r.URL.Path)
		}
	}))
	t.Cleanup(daemon.Close)
	lock, err := runtimelock.Acquire(t.Context(), dataDir)
	require.NoError(err)
	t.Cleanup(func() { _ = lock.Release() })
	require.NoError(lock.WriteMetadata(runtimelock.Metadata{ListenAddr: strings.TrimPrefix(daemon.URL, "http://"), BasePath: "/prefix", TokenPath: runtimelock.AuthTokenPath(dataDir), RequireAuth: true}))
	var stdout bytes.Buffer
	base := []string{"agent", "events", "--config", configPath, "--once", "--workspace"}
	args := slices.Concat(base, []string{"w1"})
	require.NoError(runCLI(args, &stdout))
	assert.Contains(stdout.String(), `"updated_at":"2026-01-01T00:00:00Z"`)
	assert.Contains(stdout.String(), `"unknown":[]`)
	assert.Contains(stdout.String(), `"failures":[]`)
	assert.NotContains(stdout.String(), "possible_stall")
	stdout.Reset()
	require.NoError(runCLI(append(args, "--stall-after", "20m"), &stdout))
	assert.Contains(stdout.String(), `"possible_stall":true`)
	stdout.Reset()
	err = runCLI(append(base, "w2", "--workspace", "w1"), &stdout)
	require.Error(err)
	assert.NotContains(stdout.String()+err.Error(), "private")
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	require.Len(lines, 2)
	var first map[string]any
	require.NoError(json.Unmarshal([]byte(lines[0]), &first))
	assert.Equal("w2", first["workspace_id"])
	assert.Contains(lines[0], `"http_status":403`)
	assert.Contains(lines[0], `"sessions":[]`)
	assert.Contains(lines[1], `"workspace_id":"w1"`)
	assert.Contains(lines[1], `"session_id":"s1"`)
	for _, extra := range [][]string{{"--workspace", "w1"}, {"--workspace", " "}, {"--stall-after", "0s"}, {"--stall-after", "-1m"}} {
		stdout.Reset()
		require.Error(runCLI(append(args, extra...), &stdout))
		assert.Empty(stdout.String())
	}
	// Discovery still sees the runtime record after the listener goes away.
	daemon.Close()
	stdout.Reset()
	err = runCLI(append(args, "--workspace", "w2"), &stdout)
	require.ErrorIs(err, agentevents.ErrDisconnected)
	assert.Equal(75, reportFatal(io.Discard, err))
	lines = strings.Split(strings.TrimSpace(stdout.String()), "\n")
	require.Len(lines, 2)
	assert.Contains(lines[0], `"workspace_id":"w1"`)
	assert.Contains(lines[1], `"workspace_id":"w2"`)
	for _, line := range lines {
		assert.Contains(line, `"component":"sessions","code":"unavailable"`)
		assert.Contains(line, `"component":"ci","code":"unavailable"`)
		assert.NotContains(line, daemon.URL)
	}
}

func TestAgentEventsExit(t *testing.T) {
	var stderr bytes.Buffer
	assert.Equal(t, 75, reportFatal(&stderr, agentevents.ErrDisconnected))
	assert.Equal(t, 1, reportFatal(&stderr, errors.New("agent observations denied (HTTP 403)")))
}
