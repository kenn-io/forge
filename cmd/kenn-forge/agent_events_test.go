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
		assert.Equal("GET", r.Method)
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
	args := []string{"agent", "events", "--config", configPath, "--once", "--workspace", "w1"}
	require.NoError(runCLI(args, &stdout))
	assert.Contains(stdout.String(), `"updated_at":"2026-01-01T00:00:00Z"`)
	assert.Contains(stdout.String(), `"unknown":[]`)
	stdout.Reset()
	err = runCLI(append(args, "--workspace", "w2"), &stdout)
	require.Error(err)
	assert.NotContains(stdout.String()+err.Error(), "private")
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	require.Len(lines, 2)
	var last map[string]any
	require.NoError(json.Unmarshal([]byte(lines[1]), &last))
	assert.Equal("w2", last["workspace_id"])
	assert.Contains(lines[1], `"http_status":403`)
	assert.Contains(lines[1], `"sessions":[]`)
	for _, extra := range [][]string{{"--workspace", "w1"}, {"--workspace", " "}} {
		stdout.Reset()
		require.Error(runCLI(append(args, extra...), &stdout))
		assert.Empty(stdout.String())
	}
}

func TestAgentEventsExit(t *testing.T) {
	var stderr bytes.Buffer
	assert.Equal(t, 75, reportFatal(&stderr, agentevents.ErrDisconnected))
	assert.Equal(t, 1, reportFatal(&stderr, errors.New("agent observations denied (HTTP 403)")))
}
