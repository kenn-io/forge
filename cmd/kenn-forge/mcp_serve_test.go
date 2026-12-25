package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/forge/internal/server/mcpapi"
	"go.kenn.io/forge/internal/testutil/secrettest"
)

func startGuardedStatelessMCPServer(t *testing.T, token string, requireAuth bool, toolReply string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := mcp.NewServer(
		&mcp.Implementation{Name: "kenn-forge", Version: "test"},
		&mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{},
			Prompts:   &mcp.PromptCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
		}},
	)
	type echoInput struct {
		Query string `json:"query"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "kenn_forge_echo", Description: "Echo test tool"},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoInput) (*mcp.CallToolResult, any, error) {
			calls.Add(1)
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: toolReply + ":" + in.Query}},
			}, nil, nil
		},
	)
	srv.AddPrompt(&mcp.Prompt{Name: "kenn_forge_demo_prompt", Description: "Demo prompt"},
		func(_ context.Context, _ *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{
				Messages: []*mcp.PromptMessage{{
					Role:    "user",
					Content: &mcp.TextContent{Text: toolReply + ":prompt"},
				}},
			}, nil
		},
	)
	srv.AddResource(&mcp.Resource{URI: "kenn-forge://mcp/demo", Name: "demo"},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{
				Contents: []*mcp.ResourceContents{{
					URI:  req.Params.URI,
					Text: toolReply + ":resource",
				}},
			}, nil
		},
	)
	stream := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true},
	)
	var handler http.Handler
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	parsed, err := url.Parse(server.URL)
	require.NoError(t, err)
	bind, err := config.ParseHostKey(parsed.Host)
	require.NoError(t, err)
	handler = mcpapi.NewMCPHTTPGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		stream.ServeHTTP(w, r)
	}), mcpapi.MCPHTTPGuardOptions{
		Bind:        bind,
		Token:       token,
		RequireAuth: requireAuth,
	})
	return server, &calls
}

func TestMCPServeRelaysEndToEndWithAuthGuard(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	// Prove the relay reads the token from disk rather than any shell env var.
	t.Setenv(mcpTokenEnvironment, "")

	const secret = "test-daemon-bearer-token-01"
	tokenPath := filepath.Join(t.TempDir(), "auth_token")
	require.NoError(os.WriteFile(tokenPath, []byte(secret+"\n"), 0o600))

	httpSrv, calls := startGuardedStatelessMCPServer(t, secret, true, "ok")

	clientToRelayR, clientToRelayW := io.Pipe()
	relayToClientR, relayToClientW := io.Pipe()
	var stderr bytes.Buffer

	cmd := newMCPCommand(io.Discard, func(_ context.Context, _ string, _ time.Duration) (mcpQuickstartInfo, error) {
		return daemonMCPQuickstart(mcpSettingsInfo{
			Enabled:            true,
			ActiveURL:          httpSrv.URL + "/mcp",
			ActiveRequiresAuth: true,
		}, tokenPath), nil
	})
	cmd.SetIn(clientToRelayR)
	cmd.SetOut(relayToClientW)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"serve"})

	relayDone := make(chan error, 1)
	go func() {
		defer func() { _ = relayToClientW.Close() }()
		relayDone <- cmd.ExecuteContext(t.Context())
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "stdio-test-client", Version: "1.0"}, nil)
	session, err := client.Connect(t.Context(), &mcp.IOTransport{
		Reader: relayToClientR,
		Writer: clientToRelayW,
	}, nil)
	require.NoError(err)
	assert.Equal("2026-07-28", session.InitializeResult().ProtocolVersion)

	tools, err := session.ListTools(t.Context(), nil)
	require.NoError(err)
	require.Len(tools.Tools, 1)
	assert.Equal("kenn_forge_echo", tools.Tools[0].Name)

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "kenn_forge_echo",
		Arguments: map[string]any{"query": "hello"},
	})
	require.NoError(err)
	assert.False(result.IsError)
	require.Len(result.Content, 1)
	text, ok := result.Content[0].(*mcp.TextContent)
	require.True(ok)
	assert.Equal("ok:hello", text.Text)
	assert.Equal(int32(1), calls.Load())

	promptRes, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{
		Name: "kenn_forge_demo_prompt",
	})
	require.NoError(err)
	require.Len(promptRes.Messages, 1)
	promptText, ok := promptRes.Messages[0].Content.(*mcp.TextContent)
	require.True(ok)
	assert.Equal("ok:prompt", promptText.Text)

	resourceRes, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{
		URI: "kenn-forge://mcp/demo",
	})
	require.NoError(err)
	require.Len(resourceRes.Contents, 1)
	assert.Equal("ok:resource", resourceRes.Contents[0].Text)

	require.NoError(session.Close())
	require.NoError(<-relayDone)
	assert.Empty(stderr.String())
}

func TestMCPServeRecoversAfterDaemonRestartWithNewPortAndToken(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	tokenPath := filepath.Join(t.TempDir(), "auth_token")
	require.NoError(os.WriteFile(tokenPath, []byte("token-v1\n"), 0o600))

	srv1, _ := startGuardedStatelessMCPServer(t, "token-v1", true, "v1")
	srv2, _ := startGuardedStatelessMCPServer(t, "token-v2", true, "v2")

	var mu sync.Mutex
	activeURL := srv1.URL + "/mcp"
	var discoveries atomic.Int32

	clientToRelayR, clientToRelayW := io.Pipe()
	relayToClientR, relayToClientW := io.Pipe()

	cmd := newMCPCommand(io.Discard, func(_ context.Context, _ string, _ time.Duration) (mcpQuickstartInfo, error) {
		discoveries.Add(1)
		mu.Lock()
		endpoint := activeURL
		mu.Unlock()
		return daemonMCPQuickstart(mcpSettingsInfo{
			Enabled:            true,
			ActiveURL:          endpoint,
			ActiveRequiresAuth: true,
		}, tokenPath), nil
	})
	cmd.SetIn(clientToRelayR)
	cmd.SetOut(relayToClientW)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"serve"})

	relayDone := make(chan error, 1)
	go func() {
		defer func() { _ = relayToClientW.Close() }()
		relayDone <- cmd.ExecuteContext(t.Context())
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "restart-test", Version: "1.0"}, nil)
	session, err := client.Connect(t.Context(), &mcp.IOTransport{
		Reader: relayToClientR,
		Writer: clientToRelayW,
	}, nil)
	require.NoError(err)
	assert.Equal("2026-07-28", session.InitializeResult().ProtocolVersion)

	res1, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "kenn_forge_echo",
		Arguments: map[string]any{"query": "before"},
	})
	require.NoError(err)
	require.Len(res1.Content, 1)
	assert.Equal("v1:before", res1.Content[0].(*mcp.TextContent).Text)
	assert.Equal(int32(1), discoveries.Load())

	// Simulate daemon restart on a different port with a rotated auth token.
	srv1.Close()
	require.NoError(os.WriteFile(tokenPath, []byte("token-v2\n"), 0o600))
	mu.Lock()
	activeURL = srv2.URL + "/mcp"
	mu.Unlock()

	res2, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "kenn_forge_echo",
		Arguments: map[string]any{"query": "after"},
	})
	require.NoError(err)
	require.Len(res2.Content, 1)
	assert.Equal("v2:after", res2.Content[0].(*mcp.TextContent).Text)
	assert.Equal(int32(2), discoveries.Load())

	require.NoError(session.Close())
	require.NoError(<-relayDone)
}

func TestMCPServeRecoversAfterTokenRotationOnSameEndpoint(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	tokenPath := filepath.Join(t.TempDir(), "auth_token")
	require.NoError(os.WriteFile(tokenPath, []byte("old-secret\n"), 0o600))

	var mu sync.RWMutex
	expectedToken := "old-secret"
	var serverHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverHits.Add(1)
		mu.RLock()
		want := "Bearer " + expectedToken
		mu.RUnlock()
		if r.Header.Get("Authorization") != want {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if !assert.NoError(err) {
			http.Error(w, "read failed", http.StatusInternalServerError)
			return
		}
		msg, err := jsonrpc.DecodeMessage(raw)
		if !assert.NoError(err) {
			http.Error(w, "decode failed", http.StatusBadRequest)
			return
		}
		req, ok := msg.(*jsonrpc.Request)
		if !assert.True(ok) {
			http.Error(w, "not a request", http.StatusBadRequest)
			return
		}
		reply, err := jsonrpc.EncodeMessage(&jsonrpc.Response{
			ID:     req.ID,
			Result: []byte(`{"ok":true}`),
		})
		if !assert.NoError(err) {
			http.Error(w, "encode failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
	}))
	t.Cleanup(server.Close)

	clientToRelayR, clientToRelayW := io.Pipe()
	relayToClientR, relayToClientW := io.Pipe()

	relay := newMCPStdioRelay(
		clientToRelayR,
		relayToClientW,
		io.Discard,
		5*time.Second,
		func(_ context.Context) (mcpRelayTarget, error) {
			raw, err := os.ReadFile(tokenPath)
			if err != nil {
				return mcpRelayTarget{}, err
			}
			parsed, err := url.Parse(server.URL)
			if err != nil {
				return mcpRelayTarget{}, err
			}
			return mcpRelayTarget{
				endpoint:    server.URL + "/mcp",
				origin:      parsed.Scheme + "://" + parsed.Host,
				token:       strings.TrimSpace(string(raw)),
				requireAuth: true,
			}, nil
		},
	)

	relayDone := make(chan error, 1)
	go func() {
		defer func() { _ = relayToClientW.Close() }()
		relayDone <- relay.run(t.Context())
	}()

	clientConn, err := (&mcp.IOTransport{Reader: relayToClientR, Writer: clientToRelayW}).Connect(t.Context())
	require.NoError(err)

	// First request primes the cached target with old-secret.
	id1, err := jsonrpc.MakeID("req-1")
	require.NoError(err)
	require.NoError(clientConn.Write(t.Context(), &jsonrpc.Request{ID: id1, Method: "ping"}))
	msg1, err := clientConn.Read(t.Context())
	require.NoError(err)
	resp1, ok := msg1.(*jsonrpc.Response)
	require.True(ok)
	require.NoError(resp1.Error)

	// Rotate the daemon token on disk and in the server before sending the second request.
	mu.Lock()
	expectedToken = "new-secret"
	mu.Unlock()
	require.NoError(os.WriteFile(tokenPath, []byte("new-secret\n"), 0o600))

	id2, err := jsonrpc.MakeID("req-2")
	require.NoError(err)
	require.NoError(clientConn.Write(t.Context(), &jsonrpc.Request{ID: id2, Method: "ping"}))
	msg2, err := clientConn.Read(t.Context())
	require.NoError(err)
	resp2, ok := msg2.(*jsonrpc.Response)
	require.True(ok)
	require.NoError(resp2.Error)

	require.NoError(clientConn.Close())
	require.NoError(<-relayDone)

	// 1st request succeeds, 2nd hits 401 and retries with rotated token -> 3 HTTP posts.
	assert.Equal(int32(3), serverHits.Load())
}

func TestMCPServeReportsStoppedDaemonWithoutCreatingState(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	cfgPath := filepath.Join(root, "config.toml")
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, "host = \"127.0.0.1\"\nport = 8091\ndata_dir = %q\n", dataDir), 0o600))

	var stdout, stderr bytes.Buffer
	cmd := newMCPCommand(io.Discard, loadMCPQuickstart)
	cmd.SetIn(strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}` + "\n"))
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"serve", "--config", cfgPath})

	require.NoError(cmd.ExecuteContext(t.Context()))

	msg, err := jsonrpc.DecodeMessage(bytes.TrimSpace(stdout.Bytes()))
	require.NoError(err)
	rpcResp, ok := msg.(*jsonrpc.Response)
	require.True(ok)
	require.Error(rpcResp.Error)
	wireErr, ok := errors.AsType[*jsonrpc.Error](rpcResp.Error)
	require.True(ok)
	assert.Equal(int64(jsonrpc.CodeInternalError), wireErr.Code)
	assert.Contains(wireErr.Message, "Forge daemon is not running")
	assert.Contains(wireErr.Message, "kenn-forge daemon start")

	// The relay must never create runtime locks, metadata, or a SQLite database.
	_, err = os.Stat(runtimelock.LockPath(dataDir))
	require.ErrorIs(err, os.ErrNotExist)
	_, err = os.Stat(runtimelock.MetadataPath(dataDir))
	require.ErrorIs(err, os.ErrNotExist)
	entries, err := os.ReadDir(dataDir)
	require.NoError(err)
	assert.Empty(entries)
	assert.Empty(stderr.String())
}

func TestMCPServeHandlesSSEResponseAndForwardsProtocolVersion(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	var mu sync.Mutex
	var gotVersions []string
	var gotAccepts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if !assert.NoError(err) {
			http.Error(w, "read failed", http.StatusInternalServerError)
			return
		}
		msg, err := jsonrpc.DecodeMessage(raw)
		if !assert.NoError(err) {
			http.Error(w, "decode failed", http.StatusBadRequest)
			return
		}
		req, ok := msg.(*jsonrpc.Request)
		if !assert.True(ok) {
			http.Error(w, "not a request", http.StatusBadRequest)
			return
		}

		mu.Lock()
		gotVersions = append(gotVersions, r.Header.Get(mcpProtocolVersionHeader))
		gotAccepts = append(gotAccepts, r.Header.Get("Accept"))
		mu.Unlock()

		switch req.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"kenn-forge","version":"test"}}}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, _ = io.WriteString(w, ": keepalive comment\n\n")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":1}}\n\n")
			_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":2,\ndata: \"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}\n\n")
		default:
			http.Error(w, "unexpected method", http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"demo"}}`,
	}, "\n") + "\n"

	var stdout bytes.Buffer
	cmd := newMCPCommand(io.Discard, func(_ context.Context, _ string, _ time.Duration) (mcpQuickstartInfo, error) {
		return daemonMCPQuickstart(mcpSettingsInfo{Enabled: true, ActiveURL: server.URL + "/mcp"}, ""), nil
	})
	cmd.SetIn(strings.NewReader(input))
	cmd.SetOut(&stdout)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"serve"})

	require.NoError(cmd.ExecuteContext(t.Context()))

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	require.Len(lines, 3)

	// 1) initialize response, 2) SSE progress notification, 3) final tools/call response (no output for 202).
	var methods, texts []string
	for _, line := range lines {
		var envelope map[string]any
		require.NoError(json.Unmarshal([]byte(line), &envelope))
		if m, ok := envelope["method"].(string); ok {
			methods = append(methods, m)
		}
		if strings.Contains(line, `"done"`) {
			texts = append(texts, line)
		}
	}
	assert.Equal([]string{"notifications/progress"}, methods)
	assert.Len(texts, 1)

	mu.Lock()
	defer mu.Unlock()
	require.Len(gotVersions, 3)
	assert.Empty(gotVersions[0])
	assert.Equal("2025-11-25", gotVersions[1])
	assert.Equal("2025-11-25", gotVersions[2])
	for _, accept := range gotAccepts {
		assert.Equal("application/json, text/event-stream", accept)
	}
}

func TestMCPServeDoesNotFollowRedirectsWithBearerToken(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	var redirectedHits atomic.Int32
	otherOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectedHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(otherOrigin.Close)

	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otherOrigin.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirecting.Close)

	tokenPath := filepath.Join(t.TempDir(), "auth_token")
	require.NoError(os.WriteFile(tokenPath, []byte("secret-token\n"), 0o600))

	var stdout bytes.Buffer
	cmd := newMCPCommand(io.Discard, func(_ context.Context, _ string, _ time.Duration) (mcpQuickstartInfo, error) {
		return daemonMCPQuickstart(mcpSettingsInfo{
			Enabled:            true,
			ActiveURL:          redirecting.URL + "/mcp",
			ActiveRequiresAuth: true,
		}, tokenPath), nil
	})
	cmd.SetIn(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"))
	cmd.SetOut(&stdout)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"serve"})

	require.NoError(cmd.ExecuteContext(t.Context()))
	assert.Equal(int32(0), redirectedHits.Load())

	msg, err := jsonrpc.DecodeMessage(bytes.TrimSpace(stdout.Bytes()))
	require.NoError(err)
	rpcResp, ok := msg.(*jsonrpc.Response)
	require.True(ok)
	require.Error(rpcResp.Error)
	assert.Contains(rpcResp.Error.Error(), "307")
}

func TestMCPServeErrorSnippetDropsSplitCharacter(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	// The relay reads mcpServeMaxErrorBytes, which ends inside the last letter.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, strings.Repeat("a", mcpServeMaxErrorBytes-1)+"é")
	}))
	t.Cleanup(server.Close)

	var stdout bytes.Buffer
	cmd := newMCPCommand(io.Discard, func(_ context.Context, _ string, _ time.Duration) (mcpQuickstartInfo, error) {
		return daemonMCPQuickstart(mcpSettingsInfo{Enabled: true, ActiveURL: server.URL + "/mcp"}, ""), nil
	})
	cmd.SetIn(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"))
	cmd.SetOut(&stdout)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"serve"})

	require.NoError(cmd.ExecuteContext(t.Context()))

	msg, err := jsonrpc.DecodeMessage(bytes.TrimSpace(stdout.Bytes()))
	require.NoError(err)
	rpcResp, ok := msg.(*jsonrpc.Response)
	require.True(ok)
	require.Error(rpcResp.Error)
	message := rpcResp.Error.Error()
	assert.True(strings.HasSuffix(message, "aaa"), "message ends %q", message[max(len(message)-12, 0):])
}

func TestMCPServeRejectsNonPositiveTimeout(t *testing.T) {
	for _, flag := range []string{"0s", "-1s"} {
		t.Run(flag, func(t *testing.T) {
			cmd := newMCPCommand(io.Discard, loadMCPQuickstart)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{"serve", "--timeout", flag})
			err := cmd.ExecuteContext(t.Context())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "--timeout")
		})
	}
}

func TestMCPServeDoesNotReplayAfterPostConnectFailure(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	var srv1Executions atomic.Int32
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if !assert.NoError(err) {
			http.Error(w, "read failed", http.StatusInternalServerError)
			return
		}
		msg, err := jsonrpc.DecodeMessage(raw)
		if !assert.NoError(err) {
			http.Error(w, "decode failed", http.StatusBadRequest)
			return
		}
		req, ok := msg.(*jsonrpc.Request)
		if !assert.True(ok) {
			http.Error(w, "not a request", http.StatusBadRequest)
			return
		}
		if req.Method == "tools/call" {
			// Simulate a daemon crash after executing a mutating tool and before
			// writing HTTP response headers.
			srv1Executions.Add(1)
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, hijackErr := hj.Hijack(); hijackErr == nil {
					_ = conn.Close()
					return
				}
			}
			return
		}
		reply, err := jsonrpc.EncodeMessage(&jsonrpc.Response{ID: req.ID, Result: []byte(`{"server":"v1"}`)})
		if !assert.NoError(err) {
			http.Error(w, "encode failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
	}))
	t.Cleanup(srv1.Close)

	var srv2Hits atomic.Int32
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv2Hits.Add(1)
		raw, err := io.ReadAll(r.Body)
		if !assert.NoError(err) {
			http.Error(w, "read failed", http.StatusInternalServerError)
			return
		}
		msg, err := jsonrpc.DecodeMessage(raw)
		if !assert.NoError(err) {
			http.Error(w, "decode failed", http.StatusBadRequest)
			return
		}
		req, ok := msg.(*jsonrpc.Request)
		if !assert.True(ok) {
			http.Error(w, "not a request", http.StatusBadRequest)
			return
		}
		reply, err := jsonrpc.EncodeMessage(&jsonrpc.Response{ID: req.ID, Result: []byte(`{"server":"v2"}`)})
		if !assert.NoError(err) {
			http.Error(w, "encode failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
	}))
	t.Cleanup(srv2.Close)

	var mu sync.Mutex
	activeURL := srv1.URL + "/mcp"
	var discoveries atomic.Int32

	clientToRelayR, clientToRelayW := io.Pipe()
	relayToClientR, relayToClientW := io.Pipe()

	cmd := newMCPCommand(io.Discard, func(_ context.Context, _ string, _ time.Duration) (mcpQuickstartInfo, error) {
		discoveries.Add(1)
		mu.Lock()
		endpoint := activeURL
		mu.Unlock()
		return daemonMCPQuickstart(mcpSettingsInfo{Enabled: true, ActiveURL: endpoint}, ""), nil
	})
	cmd.SetIn(clientToRelayR)
	cmd.SetOut(relayToClientW)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"serve"})

	relayDone := make(chan error, 1)
	go func() {
		defer func() { _ = relayToClientW.Close() }()
		relayDone <- cmd.ExecuteContext(t.Context())
	}()

	clientConn, err := (&mcp.IOTransport{Reader: relayToClientR, Writer: clientToRelayW}).Connect(t.Context())
	require.NoError(err)

	// 1. Prime cached target against srv1.
	id1, err := jsonrpc.MakeID("req-1")
	require.NoError(err)
	require.NoError(clientConn.Write(t.Context(), &jsonrpc.Request{ID: id1, Method: "ping"}))
	msg1, err := clientConn.Read(t.Context())
	require.NoError(err)
	resp1, ok := msg1.(*jsonrpc.Response)
	require.True(ok)
	require.NoError(resp1.Error)

	// Switch discovery to srv2 before the post-connect drop so any replay would
	// visibly hit srv2 or re-hit srv1.
	mu.Lock()
	activeURL = srv2.URL + "/mcp"
	mu.Unlock()

	// 2. Mutating call executes on srv1 and drops before headers: must NOT replay.
	id2, err := jsonrpc.MakeID("req-2")
	require.NoError(err)
	require.NoError(clientConn.Write(t.Context(), &jsonrpc.Request{
		ID:     id2,
		Method: "tools/call",
		Params: []byte(`{"name":"kenn_forge_spawn_workspace_with_agent"}`),
	}))
	msg2, err := clientConn.Read(t.Context())
	require.NoError(err)
	resp2, ok := msg2.(*jsonrpc.Response)
	require.True(ok)
	require.Error(resp2.Error)
	assert.Contains(resp2.Error.Error(), "outcome uncertain")
	assert.Equal(int32(1), srv1Executions.Load())
	assert.Equal(int32(0), srv2Hits.Load())

	// 3. Subsequent request re-discovers srv2 because the failed cached target was discarded.
	id3, err := jsonrpc.MakeID("req-3")
	require.NoError(err)
	require.NoError(clientConn.Write(t.Context(), &jsonrpc.Request{ID: id3, Method: "ping"}))
	msg3, err := clientConn.Read(t.Context())
	require.NoError(err)
	resp3, ok := msg3.(*jsonrpc.Response)
	require.True(ok)
	require.NoError(resp3.Error)
	assert.Contains(string(resp3.Result), `"v2"`)
	assert.Equal(int32(1), srv2Hits.Load())
	assert.Equal(int32(2), discoveries.Load())

	require.NoError(clientConn.Close())
	require.NoError(<-relayDone)
}

func TestMCPServeRecoversAfterSamePortBasePathChange(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	var mu sync.RWMutex
	activePath := "/mcp"
	discoveredPath := "/mcp"
	var oldPathHits atomic.Int32
	var newPathHits atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.RLock()
		wantPath := activePath
		mu.RUnlock()
		switch r.URL.Path {
		case "/mcp":
			oldPathHits.Add(1)
		case "/forge/mcp":
			newPathHits.Add(1)
		}
		if r.URL.Path != wantPath {
			http.NotFound(w, r)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if !assert.NoError(err) {
			http.Error(w, "read failed", http.StatusInternalServerError)
			return
		}
		msg, err := jsonrpc.DecodeMessage(raw)
		if !assert.NoError(err) {
			http.Error(w, "decode failed", http.StatusBadRequest)
			return
		}
		req, ok := msg.(*jsonrpc.Request)
		if !assert.True(ok) {
			http.Error(w, "not a request", http.StatusBadRequest)
			return
		}
		reply, err := jsonrpc.EncodeMessage(&jsonrpc.Response{
			ID:     req.ID,
			Result: fmt.Appendf(nil, `{"path":%q}`, r.URL.Path),
		})
		if !assert.NoError(err) {
			http.Error(w, "encode failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
	}))
	t.Cleanup(server.Close)

	var discoveries atomic.Int32
	clientToRelayR, clientToRelayW := io.Pipe()
	relayToClientR, relayToClientW := io.Pipe()

	cmd := newMCPCommand(io.Discard, func(_ context.Context, _ string, _ time.Duration) (mcpQuickstartInfo, error) {
		discoveries.Add(1)
		mu.RLock()
		path := discoveredPath
		mu.RUnlock()
		return daemonMCPQuickstart(mcpSettingsInfo{Enabled: true, ActiveURL: server.URL + path}, ""), nil
	})
	cmd.SetIn(clientToRelayR)
	cmd.SetOut(relayToClientW)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"serve"})

	relayDone := make(chan error, 1)
	go func() {
		defer func() { _ = relayToClientW.Close() }()
		relayDone <- cmd.ExecuteContext(t.Context())
	}()

	clientConn, err := (&mcp.IOTransport{Reader: relayToClientR, Writer: clientToRelayW}).Connect(t.Context())
	require.NoError(err)

	// 1. Initial call caches /mcp on the shared port.
	id1, err := jsonrpc.MakeID("req-1")
	require.NoError(err)
	require.NoError(clientConn.Write(t.Context(), &jsonrpc.Request{ID: id1, Method: "ping"}))
	msg1, err := clientConn.Read(t.Context())
	require.NoError(err)
	resp1, ok := msg1.(*jsonrpc.Response)
	require.True(ok)
	require.NoError(resp1.Error)
	assert.Contains(string(resp1.Result), `"/mcp"`)

	// 2. Daemon restarts on the same port with base_path = "/forge/": /mcp now returns 404.
	mu.Lock()
	activePath = "/forge/mcp"
	discoveredPath = "/forge/mcp"
	mu.Unlock()

	id2, err := jsonrpc.MakeID("req-2")
	require.NoError(err)
	require.NoError(clientConn.Write(t.Context(), &jsonrpc.Request{ID: id2, Method: "ping"}))
	msg2, err := clientConn.Read(t.Context())
	require.NoError(err)
	resp2, ok := msg2.(*jsonrpc.Response)
	require.True(ok)
	require.NoError(resp2.Error)
	assert.Contains(string(resp2.Result), `"/forge/mcp"`)
	assert.Equal(int32(2), oldPathHits.Load())
	assert.Equal(int32(1), newPathHits.Load())
	assert.Equal(int32(2), discoveries.Load())

	// 3. When a cached route returns 404 and discovery still advertises the same URL,
	// refresh runs once but the rejected request is not replayed.
	mu.Lock()
	activePath = "/elsewhere/mcp"
	mu.Unlock()

	id3, err := jsonrpc.MakeID("req-3")
	require.NoError(err)
	require.NoError(clientConn.Write(t.Context(), &jsonrpc.Request{ID: id3, Method: "ping"}))
	msg3, err := clientConn.Read(t.Context())
	require.NoError(err)
	resp3, ok := msg3.(*jsonrpc.Response)
	require.True(ok)
	require.Error(resp3.Error)
	assert.Contains(resp3.Error.Error(), "404")
	assert.Equal(int32(2), newPathHits.Load())
	assert.Equal(int32(3), discoveries.Load())

	require.NoError(clientConn.Close())
	require.NoError(<-relayDone)
}

// TestMCPServeRefusesUnsafeTokenFile pins that the relay does not use an
// exposed or oversized token, and that its error never names the file.
func TestMCPServeRefusesUnsafeTokenFile(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	tokenPath := filepath.Join(secrettest.Dir(t), "auth_token")
	require.NoError(os.WriteFile(tokenPath, bytes.Repeat([]byte("a"), 64<<10+1), 0o600))

	_, err := discoverMCPTarget(t.Context(), func(context.Context, string, time.Duration) (mcpQuickstartInfo, error) {
		return daemonMCPQuickstart(mcpSettingsInfo{
			Enabled:            true,
			ActiveURL:          "http://127.0.0.1:1/mcp",
			ActiveRequiresAuth: true,
		}, tokenPath), nil
	}, "", time.Second)

	require.Error(err)
	assert.NotContains(err.Error(), tokenPath)
}
