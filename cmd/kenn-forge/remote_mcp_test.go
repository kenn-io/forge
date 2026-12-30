package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/mcpapi"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
)

func remoteMCPSession(t *testing.T, args ...string) *mcp.ClientSession {
	t.Helper()
	// The test context is canceled before cleanup. Keep the relay alive until
	// cleanup closes stdio and waits for it to finish reading HTTP responses.
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancel)
	input, send := io.Pipe()
	receive, output := io.Pipe()
	var stderr bytes.Buffer
	cmd := newRootCommand(cliOptions{Stdin: input, Stdout: output, Stderr: &stderr})
	cmd.SetArgs(append([]string{"mcp", "serve"}, args...))
	done := make(chan error, 1)
	go func() {
		err := cmd.ExecuteContext(ctx)
		_ = output.CloseWithError(err)
		_ = input.CloseWithError(err)
		done <- err
	}()
	t.Cleanup(func() {
		_ = send.Close()
		_ = receive.Close()
		assert.NoError(t, <-done)
		assert.Empty(t, stderr.String())
	})
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: receive, Writer: send}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, session.Close()) })
	return session
}

func TestRemoteMCPForge(t *testing.T) {
	t.Setenv("KENN_FORGE_SERVER", "")
	t.Setenv("KENN_FORGE_TOKEN", "")
	t.Setenv("KENN_FORGE_HOME", t.TempDir())
	endpoint := httptest.NewUnstartedServer(nil)
	bind, err := config.ParseHostKey(endpoint.Listener.Addr().String())
	require.NoError(t, err)
	srv, database := servertest.SetupTestServerWithReposAndOptions(t, &serverfake.MockGH{}, serverfake.DefaultTestRepos,
		server.ServerOptions{
			WorktreeDir:                        filepath.Join(t.TempDir(), "worktrees"),
			HostCheck:                          authapi.HostCheckOptions{Bind: bind},
			DisableWorkspaceBackgroundMonitors: true,
		})
	repo := serverfake.DefaultTestRepos[0]
	serverfake.SeedPR(t, database, repo.Owner, repo.Name, 7)
	companion, err := mcpserver.New(mcpserver.Options{Backend: srv.MCPBackend(), Version: "test"})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, companion.Close()) })
	srv.SetLocalMCPHandler(companion.HTTPHandler(), mcpapi.MCPHTTPGuardOptions{
		Bind: bind, Token: "writer", ReadToken: "reader", RequireAuth: true,
	})

	var received sync.Map
	endpoint.Config.Handler = http.StripPrefix("/base", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/mcp", r.URL.Path)
		if r.Header.Get("MCP-Method") == "tools/call" {
			received.Store(r.Header.Get("MCP-Name"), r.Header.Get("Authorization"))
		}
		srv.ServeHTTP(w, r)
	}))
	endpoint.StartTLS()
	t.Cleanup(endpoint.Close)
	pin := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: endpoint.Certificate().Raw}))
	base := endpoint.URL + "/base"
	require.NoError(t, config.SaveRemote(config.DefaultConfigPath(), &config.Remote{URL: base, Certificate: pin, Token: "writer"}))
	session := remoteMCPSession(t)
	created, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "kenn_forge_put_worklist", Arguments: map[string]any{
			"title": "Review queue", "recipe": "Open pull requests", "items": []any{map[string]any{"item": map[string]any{
				"type": "pr", "provider": "github", "platform_host": repo.PlatformHost, "owner": repo.Owner, "name": repo.Name, "number": 7,
			}}},
		},
	})
	require.NoError(t, err)
	require.False(t, created.IsError, "%+v", created.Content[0])
	listed, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_worklists"})
	require.NoError(t, err)
	assert.Contains(t, listed.Content[0].(*mcp.TextContent).Text, "Review queue")

	// Exercise the transport for every advertised tool. Calls without
	// required arguments reach the daemon's own input validation.
	for tool, err := range session.Tools(t.Context(), nil) {
		require.NoError(t, err)
		if _, ok := received.Load(tool.Name); !ok {
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool.Name, Arguments: map[string]any{}})
			require.NoError(t, err, tool.Name)
			assert.NotEmpty(t, result.Content, tool.Name)
		}
		auth, _ := received.Load(tool.Name)
		assert.Equal(t, "Bearer writer", auth, tool.Name)
	}

	reader := remoteMCPSession(t, "--server", base, "--token", "reader")
	repos, err := reader.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_repos"})
	require.NoError(t, err)
	assert.Contains(t, repos.Content[0].(*mcp.TextContent).Text, repo.Name)
	tools, err := reader.ListTools(t.Context(), nil)
	require.NoError(t, err)
	for _, tool := range tools.Tools {
		assert.NotEqual(t, "kenn_forge_put_worklist", tool.Name)
	}
	entries, err := os.ReadDir(config.DefaultDataDir())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "config.toml", entries[0].Name())
}

func TestRemoteMCPRenewsAfterUnauthorizedWithoutReplay(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX helper")
	}
	t.Setenv("KENN_FORGE_SERVER", "")
	t.Setenv("KENN_FORGE_TOKEN", "")
	dir := t.TempDir()
	helper := filepath.Join(dir, "helper")
	require.NoError(t, os.WriteFile(helper, []byte(`#!/bin/sh
read -r request || exit 2
if [ -f "$1" ]; then token=second; else token=first; fi
echo "$token" >> "$1"
printf '{"version":1,"token":"%s"}\n' "$token"
`), 0o700))
	var calls atomic.Int32
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var msg struct {
			ID int `json:"id"`
		}
		assert.NoError(t, json.UnmarshalRead(r.Body, &msg))
		assert.Equal(t, int(n), msg.ID)
		if n <= 2 {
			assert.Equal(t, "Bearer first", r.Header.Get("Authorization"))
		} else {
			assert.Equal(t, "Bearer second", r.Header.Get("Authorization"))
		}
		if n == 2 {
			http.Error(w, "expired", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{}}`, msg.ID)
	}))
	t.Cleanup(endpoint.Close)
	cfg := filepath.Join(dir, "client.toml")
	log := filepath.Join(dir, "calls")
	pin := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: endpoint.Certificate().Raw}))
	require.NoError(t, config.SaveRemote(cfg, &config.Remote{URL: endpoint.URL, Certificate: pin, CredentialProvider: []string{helper, log}}))
	var input strings.Builder
	// Initialize messages are processed in order by the stdio relay.
	for id := 1; id <= 3; id++ {
		fmt.Fprintf(&input, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"method\":\"initialize\",\"params\":{}}\n", id)
	}
	out := runRemoteCLI(t, input.String(), "mcp", "serve", "--config", cfg)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 3)
	assert.Contains(t, lines[1], "401")
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":3,"result":{}}`, lines[2])
	assert.Equal(t, int32(3), calls.Load())
	invocations, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, "first\nsecond\n", string(invocations))
}

func TestRemoteMCPExplicitServer(t *testing.T) {
	t.Setenv("KENN_FORGE_HOME", t.TempDir())
	t.Setenv("KENN_FORGE_SERVER", "")
	t.Setenv("KENN_FORGE_TOKEN", "")
	endpoint, calls := startGuardedStatelessMCPServer(t, "test", true, "remote")
	session := remoteMCPSession(t, "--server", endpoint.URL, "--token", "test")
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "kenn_forge_echo", Arguments: map[string]any{"query": "hello"},
	})
	require.NoError(t, err)
	assert.Equal(t, "remote:hello", result.Content[0].(*mcp.TextContent).Text)
	assert.Equal(t, int32(1), calls.Load())
	assert.NoFileExists(t, config.DefaultConfigPath())
}
