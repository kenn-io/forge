package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/browserloginapi"
	"go.kenn.io/forge/internal/server/itemapi"
	"go.kenn.io/forge/internal/server/spokeapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
)

// TestDaemonServesMCPEndpointThroughLifecycleE2E covers the daemon-owned MCP
// boundary end to end: enabling [mcp] publishes the listener address through
// runtime discovery, the endpoint swaps from startup-unavailable to serving a
// real tool call, and daemon shutdown releases both listeners.
func TestDaemonServesMCPEndpointThroughLifecycleE2E(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	bin := forgeProgram(t, programSettings{})

	root := t.TempDir()
	env := programEnv(t, filepath.Join(root, "home"))
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	cfgPath := filepath.Join(root, "config.toml")
	appPort, mcpPort := reserveFreePort(t), reserveFreePort(t)
	writeMinimalConfig(t, cfgPath, dataDir, appPort)
	existing, err := os.ReadFile(cfgPath)
	require.NoError(err)
	require.NoError(os.WriteFile(
		cfgPath, fmt.Appendf(existing, "\n[mcp]\nenabled = true\nport = %d\n", mcpPort), 0o600,
	))

	serve := procutil.Command(bin, "serve", "--config", cfgPath)
	serve.Stdout = os.Stderr
	serve.Stderr = os.Stderr
	serve.Env = env
	require.NoError(serve.Start())
	stopped := false
	t.Cleanup(func() {
		if !stopped && serve.Process != nil {
			_ = serve.Process.Signal(syscall.SIGKILL)
			_ = serve.Wait()
		}
	})

	waitForFile(t, runtimelock.MetadataPath(dataDir), 10*time.Second)
	status, err := runtimelock.Read(dataDir)
	require.NoError(err)
	require.NotNil(status.Metadata)
	mcpAddr := status.Metadata.MCPListenAddr
	assert.Equal(net.JoinHostPort("127.0.0.1", strconv.Itoa(mcpPort)), mcpAddr)

	// The published endpoint returns 503 until the full server swaps in;
	// a session eventually initializes against the discovered address.
	client := mcp.NewClient(
		&mcp.Implementation{Name: "lifecycle-test", Version: "test"}, nil,
	)
	var session *mcp.ClientSession
	require.Eventually(func() bool {
		cs, connectErr := client.Connect(
			t.Context(),
			&mcp.StreamableClientTransport{Endpoint: "http://" + mcpAddr + "/mcp"},
			nil,
		)
		if connectErr != nil {
			return false
		}
		session = cs
		return true
	}, 30*time.Second, 100*time.Millisecond)

	result, err := session.CallTool(
		t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_repos"},
	)
	require.NoError(err)
	require.NotNil(result)
	assert.False(result.IsError)

	quickstart := procutil.Command(
		bin, "mcp", "quickstart", "--config", cfgPath, "--json",
	)
	quickstart.Env = env
	quickstartOutput, err := quickstart.Output()
	require.NoError(err)
	var connection mcpQuickstartInfo
	require.NoError(json.Unmarshal(quickstartOutput, &connection))
	assert.True(connection.Active)
	assert.Equal("http://"+mcpAddr+"/mcp", connection.Endpoint)
	require.NotNil(connection.ClientConfig)
	assert.Equal(
		connection.Endpoint,
		connection.ClientConfig.MCPServers["kenn-forge"].URL,
	)
	require.NoError(session.Close())

	// The stdio relay connects to the same running daemon over stdin/stdout
	// without spawning a second daemon or requiring a shell token variable.
	stdioCmd := procutil.Command(bin, "mcp", "serve", "--config", cfgPath)
	stdioCmd.Env = append(slices.Clip(env), mcpTokenEnvironment+"=")
	stdioClient := mcp.NewClient(&mcp.Implementation{Name: "lifecycle-stdio-test", Version: "test"}, nil)
	stdioSession, err := stdioClient.Connect(t.Context(), &mcp.CommandTransport{Command: stdioCmd}, nil)
	require.NoError(err)
	stdioResult, err := stdioSession.CallTool(
		t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_repos"},
	)
	require.NoError(err)
	require.NotNil(stdioResult)
	assert.False(stdioResult.IsError)
	require.NoError(stdioSession.Close())

	require.NoError(serve.Process.Signal(syscall.SIGTERM))
	require.NoError(serve.Wait())
	stopped = true

	for _, port := range []int{appPort, mcpPort} {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		assert.Eventually(func() bool {
			ln, listenErr := (&net.ListenConfig{}).Listen(t.Context(), "tcp", addr)
			if listenErr != nil {
				return false
			}
			return ln.Close() == nil
		}, 5*time.Second, 50*time.Millisecond, "listener %s not released", addr)
	}
}

// TestDaemonServesMCPOnSharedBackendPortE2E covers the default companion
// on the backend port and discovery of that endpoint.
func TestDaemonServesMCPOnSharedBackendPortE2E(t *testing.T) {
	t.Parallel()
	bin := forgeProgram(t, programSettings{})
	require := require.New(t)
	assert := assert.New(t)

	root := t.TempDir()
	env := programEnv(t, filepath.Join(root, "home"))
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	cfgPath := filepath.Join(root, "config.toml")
	appPort := reserveFreePort(t)
	writeMinimalConfig(t, cfgPath, dataDir, appPort)
	publicHost := net.JoinHostPort("forge.example.test", strconv.Itoa(appPort))
	existing, err := os.ReadFile(cfgPath)
	require.NoError(err)
	existing = append(fmt.Appendf(nil, "allowed_hosts = [%q]\n", publicHost), existing...)
	require.NoError(os.WriteFile(cfgPath, existing, 0o600))

	serve := procutil.Command(bin, "serve", "--config", cfgPath)
	serve.Stdout = os.Stderr
	serve.Stderr = os.Stderr
	serve.Env = env
	require.NoError(serve.Start())
	t.Cleanup(func() {
		_ = serve.Process.Signal(syscall.SIGKILL)
		_ = serve.Wait()
	})

	waitForFile(t, runtimelock.MetadataPath(dataDir), 10*time.Second)
	status, err := runtimelock.Read(dataDir)
	require.NoError(err)
	require.NotNil(status.Metadata)
	appAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(appPort))
	assert.Equal(appAddr, status.Metadata.MCPListenAddr)

	client := mcp.NewClient(
		&mcp.Implementation{Name: "shared-port-test", Version: "test"}, nil,
	)
	var session *mcp.ClientSession
	require.Eventually(func() bool {
		cs, connectErr := client.Connect(
			t.Context(),
			&mcp.StreamableClientTransport{Endpoint: "http://" + appAddr + "/mcp"},
			nil,
		)
		if connectErr != nil {
			return false
		}
		session = cs
		return true
	}, 30*time.Second, 100*time.Millisecond)
	t.Cleanup(func() { _ = session.Close() })

	result, err := session.CallTool(
		t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_repos"},
	)
	require.NoError(err)
	assert.False(result.IsError)

	// The public authority uses the main-listener bearer policy even on loopback.
	token, err := os.ReadFile(runtimelock.AuthTokenPath(dataDir))
	require.NoError(err)
	bearerRequest, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+appAddr+"/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
	))
	require.NoError(err)
	bearerRequest.Host = publicHost
	bearerRequest.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	bearerRequest.Header.Set("Content-Type", "application/json")
	bearerRequest.Header.Set("Accept", "application/json, text/event-stream")
	bearerResponse, err := http.DefaultClient.Do(bearerRequest)
	require.NoError(err)
	defer bearerResponse.Body.Close()
	assert.Equal(http.StatusOK, bearerResponse.StatusCode)

	readToken, err := os.ReadFile(filepath.Join(dataDir, "mcp_read_token"))
	require.NoError(err)
	for _, host := range []string{appAddr, publicHost} {
		readRequest, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+appAddr+"/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`,
		))
		require.NoError(err)
		readRequest.Host = host
		readRequest.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(readToken)))
		readRequest.Header.Set("Content-Type", "application/json")
		readRequest.Header.Set("Accept", "application/json, text/event-stream")
		readResponse, err := http.DefaultClient.Do(readRequest)
		require.NoError(err)
		tools, err := io.ReadAll(readResponse.Body)
		require.NoError(err)
		require.NoError(readResponse.Body.Close())
		assert.Contains(string(tools), "kenn_forge_list_repos", host)
		assert.NotContains(string(tools), "kenn_forge_put_worklist", host)
	}

	quickstart := procutil.Command(
		bin, "mcp", "quickstart", "--config", cfgPath, "--json",
	)
	quickstart.Env = env
	quickstartOutput, err := quickstart.Output()
	require.NoError(err)
	var connection mcpQuickstartInfo
	require.NoError(json.Unmarshal(quickstartOutput, &connection))
	assert.True(connection.Active)
	assert.Equal("http://"+appAddr+"/mcp", connection.Endpoint)

	var ping struct {
		MCPURL string `json:"mcp_url"`
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+appAddr+"/api/ping", nil)
	require.NoError(err)
	response, err := http.DefaultClient.Do(req)
	require.NoError(err)
	defer response.Body.Close()
	require.NoError(json.NewDecoder(response.Body).Decode(&ping))
	assert.Equal("http://"+appAddr+"/mcp", ping.MCPURL)
}

func TestSettingsRestartAppliesSavedMCPPortE2E(t *testing.T) {
	t.Parallel()
	const hubID = "0123456789abcdef0123456789abcdef"
	const spokeID = "fedcba9876543210fedcba9876543210"
	const enrollmentID = "11111111111111111111111111111111"
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	env := programEnv(t, filepath.Join(root, "home"))
	dataDir := filepath.Join(root, "data")
	require.NoError(t, os.MkdirAll(dataDir, 0o700))
	cfgPath := filepath.Join(root, "config.toml")
	appPort, mcpPort := reserveFreePort(t), reserveFreePort(t)
	writeMinimalConfig(t, cfgPath, dataDir, appPort)
	cfg, err := config.Load(cfgPath)
	require.NoError(t, err)
	cfg.API.RequireAuth = true
	cfg.Fleet = config.Fleet{Enabled: true, Role: config.FleetRoleHub, BaseURL: "https://hub.example", Members: []config.FleetMember{{NodeID: spokeID, BaseURL: "https://127.0.0.1:1", State: federation.EnrollmentActive}}}
	require.NoError(t, cfg.Save(cfgPath))
	database := dbtest.OpenAt(t, cfg.DBPath())
	require.NoError(t, database.Close())
	enrollments, err := federation.Open(federation.DefaultStorePath(dataDir), federation.StoreOptions{})
	require.NoError(t, err)
	joinToken, err := enrollments.CreateOneTimeToken(federation.Identity{NodeID: hubID, BaseURL: cfg.Fleet.BaseURL}, time.Now().Add(time.Minute))
	require.NoError(t, err)
	_, err = enrollments.Begin(t.Context(), joinToken.Token, federation.JoinRequest{EnrollmentID: enrollmentID, NodeID: spokeID, BaseURL: "https://127.0.0.1:1", Platform: "linux", ProtocolVersion: federation.ProtocolVersion, HubCredential: "test-hub-credential"})
	require.NoError(t, err)
	require.NoError(t, enrollments.Activate(t.Context(), enrollmentID, time.Now().Add(time.Hour)))
	credentials, err := federationauth.Open(federationauth.DefaultStorePath(dataDir))
	require.NoError(t, err)
	peerToken, err := credentials.MintInbound(spokeID, federationauth.SpokeToHubScopes())
	require.NoError(t, err)
	serve := procutil.CommandContext(context.WithoutCancel(t.Context()), bin, "serve", "--config", cfgPath)
	serve.Stdout, serve.Stderr = os.Stderr, os.Stderr
	serve.Env = env
	require.NoError(t, serve.Start())
	t.Cleanup(func() {
		assert.NoError(t, serve.Process.Kill())
		_ = serve.Wait()
	})
	waitForFile(t, runtimelock.AuthTokenPath(dataDir), 10*time.Second)
	token, err := os.ReadFile(runtimelock.AuthTokenPath(dataDir))
	require.NoError(t, err)
	bearer := "Bearer " + strings.TrimSpace(string(token))
	base := fmt.Sprintf("http://127.0.0.1:%d", appPort)
	client := &http.Client{Timeout: time.Second}
	// A fresh database can take longer to migrate on disk-backed test storage.
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/api/v1/settings/local", nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", bearer)
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 2*time.Minute, 100*time.Millisecond)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/api/v1/federation/browser-login-tickets", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+peerToken)
	resp, err := client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var ticket browserloginapi.BrowserLoginTicketBody
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&ticket))
	require.NoError(t, resp.Body.Close())
	loginClient := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/?login_ticket="+ticket.Ticket, nil)
	require.NoError(t, err)
	resp, err = loginClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	var sessionCookie *http.Cookie
	for _, cookie := range resp.Cookies() {
		if cookie.Name == authapi.BrowserSessionCookieName {
			sessionCookie = cookie
		}
	}
	require.NotNil(t, sessionCookie)
	require.NoError(t, resp.Body.Close())
	req, err = http.NewRequestWithContext(t.Context(), http.MethodPut, base+"/api/v1/settings", strings.NewReader(fmt.Sprintf(`{"mcp":{"enabled":true,"port":%d},"sync":{"interval":"15m"},"notifications":{"mode":"off"}}`, mcpPort)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(sessionCookie)
	resp, err = client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NoError(t, resp.Body.Close())
	req, err = http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/api/v1/settings/restart", nil)
	require.NoError(t, err)
	req.AddCookie(sessionCookie)
	resp, err = client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	require.NoError(t, resp.Body.Close())
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(mcpPort))
	require.Eventually(t, func() bool {
		status, err := runtimelock.Read(dataDir)
		return err == nil && status.Metadata != nil && status.Metadata.MCPListenAddr == addr
	}, 30*time.Second, 100*time.Millisecond)
	status, err := runtimelock.Read(dataDir)
	require.NoError(t, err)
	require.Equal(t, serve.Process.Pid, status.Metadata.PID)
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/api/v1/settings/local", nil)
		if err != nil {
			return false
		}
		req.AddCookie(sessionCookie)
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 2*time.Minute, 100*time.Millisecond)
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/api/v1/settings", nil)
	require.NoError(t, err)
	req.AddCookie(sessionCookie)
	resp, err = client.Do(req)
	require.NoError(t, err)
	var settings spokeapi.SettingsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&settings))
	require.NoError(t, resp.Body.Close())
	require.Equal(t, "15m", settings.Sync.Interval)
	require.False(t, settings.Sync.RestartRequired)
	require.Equal(t, "off", settings.Notifications.Mode)
	require.False(t, settings.Notifications.RestartRequired)
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/api/v1/notifications?state=all", nil)
	require.NoError(t, err)
	req.AddCookie(sessionCookie)
	resp, err = client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var notifications itemapi.NotificationsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&notifications))
	require.NoError(t, resp.Body.Close())
	require.Empty(t, notifications.Sync.LastStartedAt)
	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "restart-test", Version: "test"}, nil)
	var session *mcp.ClientSession
	require.Eventually(t, func() bool {
		var err error
		session, err = mcpClient.Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: "http://" + addr + "/mcp",
			HTTPClient: &http.Client{Transport: &oauth2.Transport{
				Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: strings.TrimSpace(string(token))}),
			}},
		}, nil)
		return err == nil
	}, 30*time.Second, 100*time.Millisecond)
	defer session.Close()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_repos"})
	require.NoError(t, err)
	require.False(t, result.IsError)
}
