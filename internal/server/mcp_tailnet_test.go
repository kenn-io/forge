package server

import (
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/mcpapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
)

func tailnetMCPInitialize(
	t *testing.T, url string, decorate func(*http.Request),
) int {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{`+
			`"protocolVersion":"2025-06-18","capabilities":{},`+
			`"clientInfo":{"name":"test","version":"1"}}}`,
	))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if decorate != nil {
		decorate(request)
	}
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	return response.StatusCode
}

// newTailnetMCPTestServer serves the main listener on loopback with a public
// allowed host, matching how Tailscale Serve reaches Forge.
func newTailnetMCPTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	return newMainMCPTestServer(t, authapi.DaemonAccessOptions{
		Token: "local-secret", MCPReadToken: "read-secret", RequireAPIAuth: true,
		TailscaleServeEnabled: true,
		TailscaleServeUsers:   []string{"user@example.com"},
	}, true)
}

// newMainMCPTestServer serves the main listener with the given daemon access
// policy, optionally installing the MCP handler.
func newMainMCPTestServer(
	t *testing.T, access authapi.DaemonAccessOptions, withMCP bool,
) (*httptest.Server, string) {
	t.Helper()
	ts := httptest.NewUnstartedServer(nil)
	bind, err := config.ParseHostKey(ts.Listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(bind.Port)
	require.NoError(t, err)
	publicHost := "forge.example.ts.net:" + bind.Port
	srv := New(dbtest.Open(t), nil, nil, "/", &config.Config{
		Host: "127.0.0.1", Port: port, AllowedHosts: []string{publicHost},
	}, ServerOptions{DaemonAccess: access, MCPURL: "http://127.0.0.1:" + bind.Port + "/mcp"})
	if withMCP {
		mcp, err := mcpserver.New(mcpserver.Options{Backend: srv.MCPBackend(), Version: "test"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = mcp.Close() })
		srv.SetTailnetMCPHandler(mcp.TailnetHTTPHandler())
	}
	ts.Config.Handler = srv
	ts.Start()
	t.Cleanup(ts.Close)
	return ts, publicHost
}

func TestTailnetMCPAcceptsAllowedTailscaleServeUserWithoutBearer(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	ts, publicHost := newTailnetMCPTestServer(t)
	sameOrigin := "https://" + publicHost

	tests := []struct {
		name     string
		login    string
		bearer   string
		origin   string
		expected int
	}{
		{name: "allowed user", login: "user@example.com", expected: http.StatusOK},
		{name: "allowed user from same origin", login: "user@example.com", origin: sameOrigin, expected: http.StatusOK},
		{name: "missing identity", expected: http.StatusUnauthorized},
		{name: "other user", login: "other@example.com", expected: http.StatusUnauthorized},
		{name: "cross-origin page", login: "user@example.com", origin: "https://attacker.example", expected: http.StatusForbidden},
		{name: "allowed user with wrong bearer", login: "user@example.com", bearer: "wrong", expected: http.StatusOK},
		{name: "daemon bearer without identity", bearer: "local-secret", expected: http.StatusOK},
		{name: "daemon bearer with other user", login: "other@example.com", bearer: "local-secret", expected: http.StatusOK},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status := tailnetMCPInitialize(t, ts.URL, func(request *http.Request) {
				request.Host = publicHost
				if test.login != "" {
					request.Header.Set("Tailscale-User-Login", test.login)
				}
				if test.bearer != "" {
					request.Header.Set("Authorization", "Bearer "+test.bearer)
				}
				if test.origin != "" {
					request.Header.Set("Origin", test.origin)
				}
			})
			assert.Equal(t, test.expected, status)
		})
	}
}

func TestTailnetMCPRequiresTailscaleIdentityMode(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	ts := newAuthTestServer(t, "secret-token")
	srv := ts.Config.Handler.(*Server)
	mcp, err := mcpserver.New(mcpserver.Options{Backend: srv.MCPBackend(), Version: "test"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = mcp.Close() })
	srv.SetTailnetMCPHandler(mcp.TailnetHTTPHandler())

	status := tailnetMCPInitialize(t, ts.URL, func(request *http.Request) {
		request.Header.Set("Tailscale-User-Login", "user@example.com")
	})

	assert.Equal(t, http.StatusUnauthorized, status)
}

func TestMainListenerMCPAcceptsDaemonBearer(t *testing.T) {
	for _, requireAuth := range []bool{true, false} {
		t.Run("require_auth="+strconv.FormatBool(requireAuth), func(t *testing.T) {
			ts, publicHost := newMainMCPTestServer(t, authapi.DaemonAccessOptions{
				Token: "local-secret", RequireAPIAuth: requireAuth,
			}, true)

			tests := []struct {
				name     string
				header   string
				origin   string
				expected int
			}{
				{name: "valid bearer", header: "Bearer local-secret", expected: http.StatusOK},
				{name: "same-origin bearer", header: "Bearer local-secret", origin: "https://" + publicHost, expected: http.StatusOK},
				{name: "missing bearer", expected: http.StatusUnauthorized},
				{name: "wrong bearer", header: "Bearer other-secret", expected: http.StatusUnauthorized},
				{name: "basic auth", header: "Basic local-secret", expected: http.StatusUnauthorized},
				{name: "cross-origin bearer", header: "Bearer local-secret", origin: "https://attacker.example", expected: http.StatusForbidden},
				{name: "plain-http origin bearer", header: "Bearer local-secret", origin: "http://" + publicHost, expected: http.StatusForbidden},
			}
			for _, test := range tests {
				t.Run(test.name, func(t *testing.T) {
					status := tailnetMCPInitialize(t, ts.URL, func(request *http.Request) {
						request.Host = publicHost
						if test.header != "" {
							request.Header.Set("Authorization", test.header)
						}
						if test.origin != "" {
							request.Header.Set("Origin", test.origin)
						}
					})
					assert.Equal(t, test.expected, status)
				})
			}
		})
	}
}

func TestMainListenerMCPRejectsBearerWhenDaemonTokenEmpty(t *testing.T) {
	ts, publicHost := newMainMCPTestServer(t, authapi.DaemonAccessOptions{}, true)

	status := tailnetMCPInitialize(t, ts.URL, func(request *http.Request) {
		request.Host = publicHost
		request.Header.Set("Authorization", "Bearer ")
	})

	assert.Equal(t, http.StatusUnauthorized, status)
}

func TestMainListenerMCPRejectsDisallowedHostBeforeBearer(t *testing.T) {
	ts, _ := newMainMCPTestServer(t, authapi.DaemonAccessOptions{Token: "local-secret"}, true)

	status := tailnetMCPInitialize(t, ts.URL, func(request *http.Request) {
		request.Host = "rebound.example:80"
		request.Header.Set("Authorization", "Bearer local-secret")
	})

	assert.Equal(t, http.StatusForbidden, status)
}

func TestMainListenerMCPAcceptsDaemonBearerUnderBasePath(t *testing.T) {
	ts := httptest.NewUnstartedServer(nil)
	bind, err := config.ParseHostKey(ts.Listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(bind.Port)
	require.NoError(t, err)
	srv := New(dbtest.Open(t), nil, nil, "/forge/", &config.Config{
		Host: "127.0.0.1", Port: port,
	}, ServerOptions{DaemonAccess: authapi.DaemonAccessOptions{Token: "local-secret"}})
	mcp, err := mcpserver.New(mcpserver.Options{Backend: srv.MCPBackend(), Version: "test"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = mcp.Close() })
	srv.SetTailnetMCPHandler(mcp.TailnetHTTPHandler())
	ts.Config.Handler = srv
	ts.Start()
	t.Cleanup(ts.Close)

	accepted := tailnetMCPInitialize(t, ts.URL+"/forge", func(request *http.Request) {
		request.Header.Set("Authorization", "Bearer local-secret")
	})
	rejected := tailnetMCPInitialize(t, ts.URL+"/forge", nil)

	assert.Equal(t, http.StatusOK, accepted)
	assert.Equal(t, http.StatusUnauthorized, rejected)
}

func TestMainListenerMCPWithoutHandlerReturnsNotFound(t *testing.T) {
	ts, publicHost := newMainMCPTestServer(t, authapi.DaemonAccessOptions{Token: "local-secret"}, false)

	status := tailnetMCPInitialize(t, ts.URL, func(request *http.Request) {
		request.Host = publicHost
		request.Header.Set("Authorization", "Bearer local-secret")
	})

	assert.Equal(t, http.StatusNotFound, status)
}

func newSharedPortMCPTestServer(
	t *testing.T, trustReverseProxy bool,
) (*httptest.Server, config.HostKey, string) {
	t.Helper()
	return newSharedPortMCPAuthTestServer(t, trustReverseProxy, false)
}

func newSharedPortMCPAuthTestServer(
	t *testing.T, trustReverseProxy, requireAuth bool,
) (*httptest.Server, config.HostKey, string) {
	t.Helper()
	ts := httptest.NewUnstartedServer(nil)
	bind, err := config.ParseHostKey(ts.Listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(bind.Port)
	require.NoError(t, err)
	publicHost := "forge.example.ts.net:" + bind.Port
	srv := New(dbtest.Open(t), nil, nil, "/forge/", &config.Config{
		Host: "127.0.0.1", Port: port, AllowedHosts: []string{publicHost},
		TrustReverseProxy: trustReverseProxy,
	}, ServerOptions{DaemonAccess: authapi.DaemonAccessOptions{
		Token: "local-secret", MCPReadToken: "read-secret", RequireAPIAuth: requireAuth,
	}})
	mcp, err := mcpserver.New(mcpserver.Options{Backend: srv.MCPBackend(), Version: "test"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = mcp.Close() })
	srv.SetTailnetMCPHandler(mcp.TailnetHTTPHandler())
	srv.SetLocalMCPHandler(mcp.HTTPHandler(), mcpapi.MCPHTTPGuardOptions{
		Bind: bind, Token: "local-secret", ReadToken: "read-secret", RequireAuth: requireAuth,
	})
	ts.Config.Handler = srv
	ts.Start()
	t.Cleanup(ts.Close)
	return ts, bind, publicHost
}

// mcpCall sends one stateless MCP request and returns the response body.
func mcpCall(t *testing.T, url, body string, headers map[string]string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	for name, value := range headers {
		if name == "Host" {
			request.Host = value
			continue
		}
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode, string(data))
	return string(data)
}

func TestMCPReadTokenOnlyReadsPullRequestsAndIssues(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	open, _, _ := newSharedPortMCPAuthTestServer(t, false, false)
	locked, _, lockedHost := newSharedPortMCPAuthTestServer(t, false, true)
	tailnet, tailnetHost := newTailnetMCPTestServer(t)
	toolName := regexp.MustCompile(`"name":"(kenn_forge_\w+)"`)

	tests := []struct {
		name    string
		url     string
		headers map[string]string
	}{
		{name: "companion that needs no token", url: open.URL + "/forge/mcp"},
		{name: "companion that needs a token", url: locked.URL + "/forge/mcp"},
		{name: "main listener", url: locked.URL + "/forge/mcp", headers: map[string]string{"Host": lockedHost}},
		{name: "allowed Tailscale Serve user", url: tailnet.URL + "/mcp", headers: map[string]string{
			"Host": tailnetHost, "Tailscale-User-Login": "user@example.com",
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			headers := map[string]string{"Authorization": "Bearer read-secret"}
			maps.Copy(headers, test.headers)

			listed := mcpCall(t, test.url, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`, headers)
			var names []string
			for _, match := range toolName.FindAllStringSubmatch(listed, -1) {
				names = append(names, match[1])
			}
			assert.ElementsMatch(t, []string{
				"kenn_forge_find_review_candidates",
				"kenn_forge_get_item_context",
				"kenn_forge_get_item_diff",
				"kenn_forge_get_stack_context",
				"kenn_forge_list_activity",
				"kenn_forge_list_pull_contexts",
				"kenn_forge_list_repos",
				"kenn_forge_search_items",
			}, names)

			read := mcpCall(t, test.url, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kenn_forge_list_activity","arguments":{}}}`, headers)
			assert.Contains(t, read, `"structuredContent"`)
			write := mcpCall(t, test.url, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kenn_forge_dismiss_worklist","arguments":{"worklist_id":"1"}}}`, headers)
			assert.Contains(t, write, "unknown tool")
			file := mcpCall(t, test.url, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"kenn_forge_get_item_diff","arguments":{`+
				`"item":{"type":"pr","owner":"acme","name":"widget","number":1},"emit_diff_file":true}}}`, headers)
			assert.Contains(t, file, "emit_diff_file")
		})
	}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tailnet.URL+"/api/v1/settings", nil)
	require.NoError(t, err)
	request.Host = tailnetHost
	request.Header.Set("Authorization", "Bearer read-secret")
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, response.StatusCode, "the token opens nothing but MCP")
}

func TestMainListenerMCPAppliesCompanionPolicyWhenSharingPort(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	ts, bind, publicHost := newSharedPortMCPTestServer(t, false)

	tests := []struct {
		name     string
		host     string
		headers  map[string]string
		expected int
	}{
		{name: "loopback without bearer", expected: http.StatusOK},
		{name: "loopback origin", headers: map[string]string{"Origin": "http://" + bind.String()}, expected: http.StatusOK},
		{name: "loopback bearer with loopback origin", headers: map[string]string{
			"Authorization": "Bearer local-secret", "Origin": "http://" + bind.String(),
		}, expected: http.StatusOK},
		{name: "loopback cross-origin page", headers: map[string]string{"Origin": "http://attacker.example"}, expected: http.StatusForbidden},
		{name: "public host without bearer", host: publicHost, expected: http.StatusUnauthorized},
		{name: "forwarded without bearer", headers: map[string]string{"X-Forwarded-For": "192.0.2.1"}, expected: http.StatusUnauthorized},
		{name: "public host with bearer", host: publicHost, headers: map[string]string{"Authorization": "Bearer local-secret"}, expected: http.StatusOK},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status := tailnetMCPInitialize(t, ts.URL+"/forge", func(request *http.Request) {
				if test.host != "" {
					request.Host = test.host
				}
				for name, value := range test.headers {
					request.Header.Set(name, value)
				}
			})
			assert.Equal(t, test.expected, status)
		})
	}
}

// Reverse-proxy mode requires forwarding headers on the main listener, which
// the companion forbids; direct loopback MCP must not need them.
func TestMainListenerSharedMCPWorksWithTrustedReverseProxy(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	ts, _, _ := newSharedPortMCPTestServer(t, true)

	status := tailnetMCPInitialize(t, ts.URL+"/forge", nil)

	assert.Equal(t, http.StatusOK, status)
}

func TestDaemonPingAdvertisesMCPOnTheCallersOrigin(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	withMCP, publicHost := newTailnetMCPTestServer(t)
	withoutMCP, withoutMCPHost := newMainMCPTestServer(t, authapi.DaemonAccessOptions{
		Token: "local-secret", RequireAPIAuth: true,
		TailscaleServeEnabled: true,
		TailscaleServeUsers:   []string{"user@example.com"},
	}, false)
	_, loopbackPort, err := net.SplitHostPort(withMCP.Listener.Addr().String())
	require.NoError(t, err)

	tests := []struct {
		name     string
		server   *httptest.Server
		host     string
		proto    string
		expected string
	}{
		{
			name: "Tailscale Serve", server: withMCP, host: publicHost, proto: "https",
			expected: "https://" + publicHost + "/mcp",
		},
		{
			name: "plain HTTP tailnet host", server: withMCP, host: publicHost,
			expected: "http://" + publicHost + "/mcp",
		},
		{
			name: "loopback caller", server: withMCP, host: "127.0.0.1:" + loopbackPort,
			expected: "http://127.0.0.1:" + loopbackPort + "/mcp",
		},
		{
			name: "main listener without MCP", server: withoutMCP, host: withoutMCPHost, proto: "https",
			expected: "http://127.0.0.1:" + strings.TrimPrefix(withoutMCPHost, "forge.example.ts.net:") + "/mcp",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, test.server.URL+"/api/ping", nil)
			require.NoError(t, err)
			request.Host = test.host
			request.Header.Set("Authorization", "Bearer local-secret")
			if test.proto != "" {
				request.Header.Set("X-Forwarded-Proto", test.proto)
			}
			response, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			defer response.Body.Close()
			require.Equal(t, http.StatusOK, response.StatusCode)
			var ping struct {
				MCPURL string `json:"mcp_url"`
			}
			require.NoError(t, json.NewDecoder(response.Body).Decode(&ping))
			assert.Equal(t, test.expected, ping.MCPURL)
		})
	}
}
