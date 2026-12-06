package localruntime

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
)

func TestACPMCPRebindsAfterDaemonRestart(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	dir := t.TempDir()
	t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", dir)
	executable, err := os.Executable()
	require.NoError(t, err)
	firstUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "workspace", r.Header.Get("X-Kenn-Forge-Workspace-ID"))
		assert.Empty(t, r.Header.Get("Origin"), "proxy origin must not reach the daemon guard")
		if r.URL.Path != "/agent-mcp" || r.Header.Get("Authorization") != "Bearer first-token" {
			http.Error(w, "wrong binding", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, "first daemon")
	}))
	t.Cleanup(firstUpstream.Close)
	options := withTestPtyOwnerRuntime(t, Options{ACPSessionsDir: filepath.Join(dir, "acp"), AgentMCPURL: firstUpstream.URL + "/agent-mcp", AgentMCPToken: "first-token", Targets: ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)})
	first := newACPTestManager(t, options)
	info, err := first.Launch(t.Context(), "workspace", dir, "chat")
	require.NoError(t, err)
	// Read the actual session/new payload received by the agent. The request
	// below follows that supplied URL, not a reconstructed proxy address.
	data, err := os.ReadFile(filepath.Join(dir, "mcp.json"))
	require.NoError(t, err)
	var servers []struct {
		URL     string `json:"url"`
		Headers []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"headers"`
	}
	require.NoError(t, json.Unmarshal(data, &servers))
	require.Len(t, servers, 1)
	assert.NotEqual(t, firstUpstream.URL+"/agent-mcp", servers[0].URL)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, servers[0].URL, strings.NewReader(`{"jsonrpc":"2.0","method":"tools/list","id":1}`))
	require.NoError(t, err)
	request.Header.Set("X-Kenn-Forge-Workspace-ID", "wrong-workspace")
	request.Header.Set("Origin", request.URL.Scheme+"://"+request.URL.Host)
	for _, header := range servers[0].Headers {
		request.Header.Set(header.Name, header.Value)
	}
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	data, err = io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	assert.Equal(t, "first daemon", string(data))
	first.Shutdown()
	firstUpstream.Close()
	secondUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "workspace", r.Header.Get("X-Kenn-Forge-Workspace-ID"))
		assert.Empty(t, r.Header.Get("Origin"), "proxy origin must not reach the rebound daemon guard")
		if r.URL.Path != "/agent-mcp" || r.Header.Get("Authorization") != "Bearer second-token" {
			http.Error(w, "stale binding", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, "second daemon")
	}))
	defer secondUpstream.Close()
	options.AgentMCPURL, options.AgentMCPToken = secondUpstream.URL+"/agent-mcp", "second-token"
	second := newACPTestManager(t, options)
	require.NoError(t, second.RestoreRuntimeSessions(t.Context(), []RestoredRuntimeSession{{WorkspaceID: "workspace", SessionKey: info.Key, TargetKey: "chat", Kind: LaunchTargetACP, CWD: dir, CreatedAt: info.CreatedAt}}))
	request = request.Clone(t.Context())
	request.Body, err = request.GetBody()
	require.NoError(t, err)
	response, err = http.DefaultClient.Do(request)
	require.NoError(t, err)
	data, err = io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	assert.Equal(t, "second daemon", string(data))
	request.Header.Set("Authorization", "Bearer wrong-token")
	request.Body, err = request.GetBody()
	require.NoError(t, err)
	response, err = http.DefaultClient.Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	assert.Equal(t, http.StatusUnauthorized, response.StatusCode)
}

func TestACPWithoutForgeToolsDoesNotReceiveCredentials(t *testing.T) {
	require := require.New(t)
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	dir := t.TempDir()
	t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", dir)
	executable, err := os.Executable()
	require.NoError(err)
	options := withTestPtyOwnerRuntime(t, Options{ACPSessionsDir: filepath.Join(dir, "acp"), ParkedDir: filepath.Join(dir, "parked"), AgentMCPURL: "http://127.0.0.1:1/mcp", AgentMCPToken: "must-not-reach-agent", Targets: ResolveLaunchTargets([]config.Agent{{Key: "limited", Protocol: "acp", DisableForgeTools: true, Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)})
	first := newACPTestManager(t, options)
	info, err := first.Launch(t.Context(), "workspace", dir, "limited")
	require.NoError(err)
	raw, err := os.ReadFile(filepath.Join(dir, "mcp.json"))
	require.NoError(err)
	var servers []any
	require.NoError(json.Unmarshal(raw, &servers))
	require.Empty(servers, "a restricted target must receive no Forge tools or credentials")
	// Parking terminates the owner. The next attach must launch a replacement
	// and send a fresh session/load payload instead of reusing the old process.
	require.NoError(first.Park(t.Context(), "workspace", info.Key))
	require.NoError(os.Remove(filepath.Join(dir, "mcp.json")))
	first.Shutdown()
	second := newACPTestManager(t, options)
	require.NoError(second.RestoreRuntimeSessions(t.Context(), []RestoredRuntimeSession{{WorkspaceID: "workspace", SessionKey: info.Key, TargetKey: "limited", Kind: LaunchTargetACP, CWD: dir, CreatedAt: info.CreatedAt}}))
	chat, err := second.ACP("workspace", info.Key)
	require.NoError(err)
	require.NoError(chat.Command(ACPCommand{Type: "prompt", Text: "report tools", ID: "limited-tools"}))
	raw, err = os.ReadFile(filepath.Join(dir, "mcp.json"))
	require.NoError(err)
	require.NoError(json.Unmarshal(raw, &servers))
	require.Empty(servers, "the replacement must retain the Forge tools opt-out")
	log, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(err)
	require.Equal("session/new\nsession/load\n", string(log))
}

func TestACPMCPProxyExplainsUnreachableDaemon(t *testing.T) {
	// Keep the listener and abort the response; a closed port can be reused.
	aborting := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(aborting.Close)
	proxy, err := newACPMCPProxy(ACPMCPBinding{URL: aborting.URL + "/mcp", Token: "daemon-token"}, "workspace", false)
	require.NoError(t, err)
	t.Cleanup(proxy.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, proxy.URL(), strings.NewReader(`{"jsonrpc":"2.0","method":"tools/list","id":1}`))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+proxy.token)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	assert.Equal(t, http.StatusBadGateway, response.StatusCode)
	assert.Contains(t, string(body), "lost its connection to the Forge daemon (EOF)")
	assert.Contains(t, string(body), "check whether it already took effect")
}

func TestACPMCPProxyStreamsResponseWhileRequestBodyOpen(t *testing.T) {
	require := require.New(t)
	// Reproduce the HTTP/1.1 ReverseProxy race deterministically: upstream
	// begins an SSE response before the client finishes sending the request
	// body. Without EnableFullDuplex on the proxy, Go's HTTP/1.1 WriteHeader
	// closes/drains the incoming request body before writing headers, aborting
	// or stalling the response while Transport's writeLoop still reads it.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		if err := rc.EnableFullDuplex(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: message\n")
		if err := rc.Flush(); err != nil {
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		_, _ = io.WriteString(w, "data: "+string(body)+"\n\n")
	}))
	t.Cleanup(upstream.Close)
	proxy, err := newACPMCPProxy(ACPMCPBinding{URL: upstream.URL + "/mcp", Token: "daemon-token"}, "workspace", false)
	require.NoError(err)
	t.Cleanup(proxy.Close)

	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stopPipe := context.AfterFunc(ctx, func() { _ = pw.CloseWithError(ctx.Err()) })
	defer stopPipe()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, proxy.URL(), pr)
	require.NoError(err)
	request.Header.Set("Authorization", "Bearer "+proxy.token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")

	response, err := http.DefaultClient.Do(request)
	require.NoError(err)
	t.Cleanup(func() { _ = response.Body.Close() })
	require.Equal(http.StatusOK, response.StatusCode)

	_, err = io.WriteString(pw, `{"ok":true}`)
	require.NoError(err)
	require.NoError(pw.Close())

	body, err := io.ReadAll(response.Body)
	require.NoError(err)
	assert.Equal(t, "event: message\ndata: {\"ok\":true}\n\n", string(body))
}
