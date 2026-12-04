package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/cli/serve"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/fleet"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/server/syncevents"
	"go.kenn.io/forge/internal/stacks"
	"go.kenn.io/forge/internal/telemetry"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/federationtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	giteaclient "go.kenn.io/forge/platform/gitea"
)

type staticStartupTokenSource struct {
	key   tokenauth.Key
	token string
}

func (s staticStartupTokenSource) Token(context.Context) (string, error) { return s.token, nil }
func (s staticStartupTokenSource) Invalidate(string)                     {}
func (s staticStartupTokenSource) Descriptor() tokenauth.Descriptor {
	return tokenauth.Descriptor{Key: s.key}
}

func waitForServeHealthz(t *testing.T, port int, runErrCh <-chan error, timeout time.Duration) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	url := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)
	var exitedErr error
	exited := false
	ready := assert.Eventually(t, func() bool {
		select {
		case exitedErr = <-runErrCh:
			exited = true
			return true
		default:
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if err != nil {
			return false
		}
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, timeout, 25*time.Millisecond)
	if exited {
		require.NoError(t, exitedErr, "daemon exited before /healthz became ready")
		require.FailNow(t, "daemon exited before /healthz became ready")
	}
	require.True(t, ready, "timed out waiting for /healthz 200 OK")
}

func startInProcessServe(
	t *testing.T,
	cfgPath string,
	disableSync bool,
) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runWithTelemetry(
			ctx,
			serve.Options{ConfigPath: cfgPath, DisableSync: disableSync},
			func(telemetry.Options) telemetry.Client {
				return &fakeTelemetryClient{disabled: true}
			},
			nil,
		)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(15 * time.Second):
			assert.Fail(t, "in-process daemon did not shut down cleanly")
		}
	})
	return cancel, done
}

func TestServeHealthzReadyWhileProviderProbesBlock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake CLI helper")
	}
	require := require.New(t)

	versionStarted := make(chan struct{})
	var versionOnce sync.Once
	releaseVersion := make(chan struct{})
	var repoRequested atomic.Bool
	giteaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/version":
			versionOnce.Do(func() { close(versionStarted) })
			select {
			case <-releaseVersion:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"1.26.0"}`))
		default:
			repoRequested.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":77,"name":"service","full_name":"team/service","owner":{"login":"team"},"default_branch":"main","clone_url":"https://gitea.test/team/service.git","html_url":"https://gitea.test/team/service"}`))
		}
	}))
	t.Cleanup(giteaServer.Close)
	t.Cleanup(func() {
		select {
		case <-releaseVersion:
		default:
			close(releaseVersion)
		}
	})

	// Slow fake gh CLI for github.com: blocks until killed on shutdown.
	fakeBin := t.TempDir()
	ghStartedPath := filepath.Join(fakeBin, "gh.started")
	ghPath := filepath.Join(fakeBin, "gh")
	require.NoError(os.WriteFile(ghPath, []byte(
		"#!/bin/sh\n: > \"$FAKE_GH_STARTED\"\nexec sleep 60\n",
	), 0o755))
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_GH_STARTED", ghStartedPath)
	t.Setenv("KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_TEST", "")
	t.Setenv("GITEA_STARTUP_TEST_TOKEN", "synthetic-gitea-token")

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	require.NoError(dbtest.OpenAt(t, filepath.Join(dataDir, "forge.db")).Close())
	cfgPath := filepath.Join(root, "config.toml")
	port := reserveFreePort(t)
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, `
host = "127.0.0.1"
port = %d
data_dir = %q
base_path = "/"
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_TEST"

[tmux]
command = ["kenn-forge-no-such-tmux"]

[[platforms]]
type = "gitea"
host = "gitea.test"
base_url = %q
allow_insecure = true
token_env = "GITEA_STARTUP_TEST_TOKEN"

[[repos]]
platform = "gitea"
platform_host = "gitea.test"
owner = "team"
name = "service"

[[repos]]
platform = "github"
platform_host = "github.com"
owner = "acme"
name = "widget"
`, port, dataDir, giteaServer.URL), 0o600))

	_, done := startInProcessServe(t, cfgPath, false)

	// /healthz must answer 200 OK promptly while both Gitea version probe and
	// GitHub CLI token resolution are still blocked.
	waitForServeHealthz(t, port, done, 5*time.Second)

	select {
	case <-versionStarted:
	case <-time.After(5 * time.Second):
		require.FailNow("background Gitea version probe did not start after /healthz")
	}
	require.Eventually(func() bool {
		_, err := os.Stat(ghStartedPath)
		return err == nil
	}, 5*time.Second, 20*time.Millisecond, "background gh CLI probe did not start")

	// Unblocking the Gitea probe lets that host finish starting in the
	// background and resolve/sync its repository even while gh stays blocked.
	close(releaseVersion)
	require.Eventually(repoRequested.Load, 10*time.Second, 25*time.Millisecond,
		"Gitea host must come online and query repositories after its probe unblocks")
}

func TestServeHealthzReadyWhileDeclaredSpokeHubBlocks(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	hubHit := make(chan struct{})
	var hubHitOnce sync.Once
	releaseHub := make(chan struct{})
	hungHub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hubHitOnce.Do(func() { close(hubHit) })
		select {
		case <-releaseHub:
		case <-r.Context().Done():
		}
		http.Error(w, "hub unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(hungHub.Close)
	t.Cleanup(func() {
		select {
		case <-releaseHub:
		default:
			close(releaseHub)
		}
	})
	originalTransport := http.DefaultTransport
	http.DefaultTransport = hungHub.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	require.NoError(dbtest.OpenAt(t, filepath.Join(dataDir, "forge.db")).Close())
	cfgPath := filepath.Join(root, "config.toml")
	secretPath := newDeclaredSecretFile(t, declaredSecret)
	port := reserveFreePort(t)
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, `
host = "127.0.0.1"
port = %d
data_dir = %q
base_path = "/"
sync_interval = "5m"

[api]
require_auth = true

[tmux]
command = ["kenn-forge-no-such-tmux"]

[fleet]
enabled = true
role = "spoke"
base_url = "https://spoke.example.test"

[fleet.hub]
base_url = %q
enrollment_secret_file = %q
`, port, dataDir, hungHub.URL, secretPath), 0o600))

	_, done := startInProcessServe(t, cfgPath, false)

	// /healthz must return 200 OK while the spoke's hub enrollment request is
	// still hanging.
	waitForServeHealthz(t, port, done, 5*time.Second)

	select {
	case <-hubHit:
	case <-time.After(5 * time.Second):
		require.FailNow("background declared-spoke startup did not contact hub")
	}

	token, err := runtimelock.EnsureAuthToken(dataDir)
	require.NoError(err)
	client := &http.Client{Timeout: 5 * time.Second}

	workspacesReq, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/v1/workspaces", port), nil,
	)
	require.NoError(err)
	workspacesReq.Header.Set("Authorization", "Bearer "+token)
	workspacesResp, err := client.Do(workspacesReq)
	require.NoError(err)
	_ = workspacesResp.Body.Close()
	assert.Equal(http.StatusOK, workspacesResp.StatusCode, "local workspaces remain available while hub is unreachable")

	pullsReq, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/v1/pulls", port), nil,
	)
	require.NoError(err)
	pullsReq.Header.Set("Authorization", "Bearer "+token)
	pullsResp, err := client.Do(pullsReq)
	require.NoError(err)
	_ = pullsResp.Body.Close()
	assert.Equal(http.StatusServiceUnavailable, pullsResp.StatusCode, "provider routes report unavailable before spoke activation")
}

func TestDeclaredSpokeActivatesLiveInBackgroundAfterHubRecovers(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	spokeListener, spokeHandler := startTLSListener(t)
	secretPath := newDeclaredSecretFile(t, declaredSecret)
	hubListener, hubHandler := startTLSListener(t)
	hubDir := t.TempDir()
	hubCfg := &config.Config{
		DataDir: hubDir, BasePath: "/", Host: "127.0.0.1", Port: 8091,
		Fleet: config.Fleet{
			Enabled: true, Role: config.FleetRoleHub, BaseURL: hubListener.URL,
			DeclaredSpokes: []config.FleetDeclaredSpoke{{
				Name: declaredSpokeName, BaseURL: spokeListener.URL, EnrollmentSecretFile: secretPath,
			}},
		},
	}
	hubCfg.API.RequireAuth = true
	hubCfg.Tmux.Command = []string{"kenn-forge-no-such-tmux"}
	hubCfgPath := filepath.Join(hubDir, "config.toml")
	require.NoError(hubCfg.Save(hubCfgPath))
	hubCfg, err := config.Load(hubCfgPath)
	require.NoError(err)
	hubEnrollments, err := federation.Open(federation.DefaultStorePath(hubDir), federation.StoreOptions{})
	require.NoError(err)
	hubCredentials, err := federationauth.Open(federationauth.DefaultStorePath(hubDir))
	require.NoError(err)
	hubDB := dbtest.OpenAt(t, hubCfg.DBPath())
	hubSyncer := ghclient.NewSyncer(nil, hubDB, nil, nil, time.Minute, nil, nil)
	t.Cleanup(hubSyncer.Stop)
	hub := &declaredHub{
		url: hubListener.URL, configPath: hubCfgPath, client: hubListener.Client(),
		credentials: hubCredentials, enrollments: hubEnrollments, handler: hubHandler,
	}
	hub.server = servertest.NewWithConfig(t, hubDB, hubSyncer, nil, nil, hubCfg, hubCfgPath, server.ServerOptions{
		DaemonAccess:                       authapi.DaemonAccessOptions{Token: "hub-local", RequireAPIAuth: true},
		FederationCredentials:              hubCredentials,
		FederationEnrollments:              hubEnrollments,
		FederationSpokeID:                  declaredHubID,
		FederationHTTPClient:               hubListener.Client(),
		WorktreeDir:                        t.TempDir(),
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
	})
	hubHandler.server.Store(hub.server)
	// Hub starts transiently failing enrollment calls.
	hub.handler.failRequests("/api/v1/federation/enrollments", http.StatusServiceUnavailable)

	spoke := newDeclaredSpokeNode(t, hub, declaredSpokeID, spokeListener.URL, spokeHandler, secretPath)
	startupConfig := declaredSpokeStartup{
		database: spoke.database, cfg: spoke.cfg, configPath: spoke.configPath,
		nodeID: spoke.nodeID, enrollments: spoke.enrollments,
		credentials: spoke.credentials, httpClient: spoke.client,
	}
	initial, needsBg, err := prepareFederationSpokeAtStartup(t.Context(), startupConfig)
	require.NoError(err)
	require.False(initial.Active())
	require.True(needsBg)

	srv := servertest.NewWithConfig(t, spoke.database, nil, nil, nil, spoke.cfg, spoke.configPath, server.ServerOptions{
		DaemonAccess:                       authapi.DaemonAccessOptions{Token: "spoke-local", RequireAPIAuth: true},
		FederationCredentials:              spoke.credentials,
		FederationEnrollments:              spoke.enrollments,
		FederationSpokeID:                  spoke.nodeID,
		FederationSpokeActive:              initial.Active(),
		FederationSpokeUnavailableReason:   initial.Reason,
		FederationHTTPClient:               hub.client,
		WorktreeDir:                        t.TempDir(),
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
	})
	spokeHandler.server.Store(srv)

	// Before hub recovery, provider routes return 503.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/pulls", nil)
	req.Host = "127.0.0.1:8091"
	req.Header.Set("Authorization", "Bearer spoke-local")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	require.Equal(http.StatusServiceUnavailable, rec.Code)

	var restartRequiredAfterPersist atomic.Bool
	var persistObserved atomic.Bool
	bgCtx, bgCancel := context.WithCancel(t.Context())
	bgDone := make(chan struct{})
	bgCfg := configreload.CloneReloadedConfig(spoke.cfg)
	bgStartup := startupConfig
	bgStartup.cfg = &bgCfg
	bgStartup.persistHubBinding = func(persistCtx context.Context, binding config.FleetHub) error {
		if err := srv.PersistFederationHubBinding(persistCtx, binding); err != nil {
			return err
		}
		// Check restart_required right after PersistFederationHubBinding saves
		// config.toml and BEFORE ActivateFederationSpoke runs, so removing
		// SetHub from PersistFederationHubBinding fails this test.
		settingsReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/settings", nil)
		settingsReq.Host = "127.0.0.1:8091"
		settingsReq.Header.Set("Authorization", "Bearer spoke-local")
		settingsRec := httptest.NewRecorder()
		srv.ServeHTTP(settingsRec, settingsReq)
		if settingsRec.Code == http.StatusOK {
			var settingsBody struct {
				Fleet struct {
					RestartRequired bool `json:"restart_required"`
				} `json:"fleet"`
			}
			if json.NewDecoder(settingsRec.Body).Decode(&settingsBody) == nil {
				restartRequiredAfterPersist.Store(settingsBody.Fleet.RestartRequired)
				persistObserved.Store(true)
			}
		}
		return nil
	}
	go func() {
		defer close(bgDone)
		runFederationSpokeStartup(bgCtx, bgStartup, srv.ActivateFederationSpoke, srv.SetFederationSpokeUnavailable)
	}()
	t.Cleanup(func() {
		bgCancel()
		<-bgDone
	})

	// Wait until at least one failed enrollment attempt runs and verify the
	// live fleet snapshot surfaces the failure reason rather than staying
	// stuck on "connecting to fleet hub".
	readHubError := func() string {
		snapReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/snapshot?include_peers=true", nil)
		snapReq.Host = "127.0.0.1:8091"
		snapReq.Header.Set("Authorization", "Bearer spoke-local")
		snapRec := httptest.NewRecorder()
		srv.ServeHTTP(snapRec, snapReq)
		if snapRec.Code != http.StatusOK {
			return ""
		}
		var snap fleet.Snapshot
		if err := json.NewDecoder(snapRec.Body).Decode(&snap); err != nil {
			return ""
		}
		for _, host := range snap.Hosts {
			if host.Error != nil && *host.Error != "" {
				return *host.Error
			}
		}
		return ""
	}
	require.Eventually(func() bool {
		msg := readHubError()
		return msg != "" && msg != "connecting to fleet hub" && strings.HasSuffix(msg, "Retrying.")
	}, 5*time.Second, 25*time.Millisecond, "background retry must surface the hub failure reason and indicate retries")

	// Save a live settings update while the hub is still failing; the delayed
	// declared-spoke join must preserve this setting when persisting Fleet.Hub.
	getSettingsReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/settings", nil)
	getSettingsReq.Host = "127.0.0.1:8091"
	getSettingsReq.Header.Set("Authorization", "Bearer spoke-local")
	getSettingsRec := httptest.NewRecorder()
	srv.ServeHTTP(getSettingsRec, getSettingsReq)
	require.Equal(http.StatusOK, getSettingsRec.Code, getSettingsRec.Body.String())
	var currentSettings struct {
		Terminal map[string]any `json:"terminal"`
	}
	require.NoError(json.NewDecoder(getSettingsRec.Body).Decode(&currentSettings))
	require.NotNil(currentSettings.Terminal)
	currentSettings.Terminal["hide_tmux_status"] = true
	putBody, err := json.Marshal(map[string]any{"terminal": currentSettings.Terminal})
	require.NoError(err)

	putReq := httptest.NewRequestWithContext(
		t.Context(), http.MethodPut, "/api/v1/settings",
		strings.NewReader(string(putBody)),
	)
	putReq.Host = "127.0.0.1:8091"
	putReq.Header.Set("Authorization", "Bearer spoke-local")
	putReq.Header.Set("Content-Type", "application/json")
	putRec := httptest.NewRecorder()
	srv.ServeHTTP(putRec, putReq)
	require.Equal(http.StatusOK, putRec.Code, putRec.Body.String())

	// Hub recovers; background spoke startup enrolls, prepares, activates, and
	// transitions srv to active live without restarting.
	hub.handler.fault.Store(nil)
	select {
	case <-bgDone:
	case <-time.After(15 * time.Second):
		require.FailNow("background declared spoke activation did not complete after hub recovered")
	}

	req2 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/pulls", nil)
	req2.Host = "127.0.0.1:8091"
	req2.Header.Set("Authorization", "Bearer spoke-local")
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	assert.Equal(http.StatusOK, rec2.Code, rec2.Body.String())

	savedCfg, err := config.Load(spoke.configPath)
	require.NoError(err)
	require.NotNil(savedCfg.Fleet.Hub)
	assert.Equal(declaredHubID, savedCfg.Fleet.Hub.NodeID)
	assert.True(savedCfg.Terminal.HideTmuxStatus, "delayed spoke hub persist must not overwrite later settings saves")
	require.True(persistObserved.Load(), "expected PersistFederationHubBinding to run during background join")
	assert.False(restartRequiredAfterPersist.Load(), "persisted hub binding must update boot snapshot before activation without flagging restart_required")
}

func TestServeHealthzReadyWhileHubRevokedSpokeNotificationBlocks(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	revocationHit := make(chan struct{})
	var revocationOnce sync.Once
	releaseRevocation := make(chan struct{})
	hungSpoke := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/api/v1/fleet/enrollments/") {
			revocationOnce.Do(func() { close(revocationHit) })
			select {
			case <-releaseRevocation:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(hungSpoke.Close)
	t.Cleanup(func() {
		select {
		case <-releaseRevocation:
		default:
			close(releaseRevocation)
		}
	})
	originalTransport := http.DefaultTransport
	http.DefaultTransport = hungSpoke.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	require.NoError(dbtest.OpenAt(t, filepath.Join(dataDir, "forge.db")).Close())
	cfgPath := filepath.Join(root, "config.toml")
	port := reserveFreePort(t)
	hubURL := "https://hub.example.test"
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, `
host = "127.0.0.1"
port = %d
data_dir = %q
base_path = "/"
sync_interval = "5m"

[api]
require_auth = true

[tmux]
command = ["kenn-forge-no-such-tmux"]

[fleet]
enabled = true
role = "hub"
base_url = %q

[[fleet.members]]
node_id = %q
name = "removed-spoke"
base_url = %q
state = "active"
`, port, dataDir, hubURL, declaredSpokeID, hungSpoke.URL), 0o600))

	enrollments, err := federation.Open(federation.DefaultStorePath(dataDir), federation.StoreOptions{})
	require.NoError(err)
	enrollmentID := "44444444444444444444444444444444"
	_, err = federationtest.SeedActiveHubEnrollment(
		t.Context(),
		enrollments,
		federation.Identity{NodeID: declaredHubID, BaseURL: hubURL},
		federation.Identity{NodeID: declaredSpokeID, Name: "removed-spoke", BaseURL: hungSpoke.URL},
		enrollmentID,
	)
	require.NoError(err)
	require.NoError(enrollments.MarkDeclared(t.Context(), enrollmentID))

	credentials, err := federationauth.Open(federationauth.DefaultStorePath(dataDir))
	require.NoError(err)
	require.NoError(credentials.StoreInbound(declaredSpokeID, "inbound-spoke-token", federationauth.SpokeToHubScopes()))
	require.NoError(credentials.StoreOutbound(declaredSpokeID, "outbound-spoke-token", federationauth.HubToSpokeScopes()))

	_, done := startInProcessServe(t, cfgPath, true)

	// /healthz must return 200 OK while the outbound DELETE notification to the
	// removed spoke is still blocked.
	waitForServeHealthz(t, port, done, 5*time.Second)

	// Local revocation must already be enforced before switcher.Swap (so the
	// very first request after /healthz returns 200 OK already sees 403 without
	// waiting on background outbound delivery).
	client := &http.Client{Timeout: 5 * time.Second}
	pullsReq, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/v1/pulls", port), nil,
	)
	require.NoError(err)
	pullsReq.Header.Set("Authorization", "Bearer inbound-spoke-token")
	pullsReq.Header.Set(federationauth.NodeIDHeader, declaredSpokeID)
	pullsResp, err := client.Do(pullsReq)
	require.NoError(err)
	_ = pullsResp.Body.Close()
	assert.Equal(http.StatusForbidden, pullsResp.StatusCode,
		"removed declared spoke must lose route access locally before switcher.Swap")

	select {
	case <-revocationHit:
	case <-time.After(5 * time.Second):
		require.FailNow("hub did not send background revocation DELETE to removed declared spoke")
	}

	// Once the spoke confirms revocation, the hub drops the narrowed notice
	// credential in memory and on disk, rejecting subsequent requests with 401.
	close(releaseRevocation)
	require.Eventually(func() bool {
		req, reqErr := http.NewRequestWithContext(
			t.Context(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/v1/pulls", port), nil,
		)
		if reqErr != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer inbound-spoke-token")
		req.Header.Set(federationauth.NodeIDHeader, declaredSpokeID)
		resp, doErr := client.Do(req)
		if doErr != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusUnauthorized
	}, 5*time.Second, 25*time.Millisecond, "confirmed revocation must reject the dropped credential with 401")

	reopened, err := federationauth.Open(federationauth.DefaultStorePath(dataDir))
	require.NoError(err)
	_, ok := reopened.Authenticate("inbound-spoke-token")
	assert.False(ok, "confirmed revocation must persist removal of the narrowed notice credential")
}

func TestServeHealthzReadyWhileTmuxStartupHangs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake tmux helper")
	}
	require := require.New(t)

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))

	tmuxStartedPath := filepath.Join(root, "tmux.started")
	fakeTmux := filepath.Join(root, "fake-tmux")
	require.NoError(os.WriteFile(fakeTmux, fmt.Appendf(nil,
		"#!/bin/sh\n: > %q\nexec sleep 60\n", tmuxStartedPath,
	), 0o755))

	database := dbtest.OpenAt(t, filepath.Join(dataDir, "forge.db"))
	now := time.Now().UTC()
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-hung-tmux", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("feat/one"),
		GitHeadRef: "feat/one", WorkspaceBranch: "feat/one",
		WorktreePath: filepath.Join(dataDir, "worktrees", "ws-hung-tmux"),
		TmuxSession:  "forge-ws-hung-tmux", Status: "ready",
		CreatedAt: now,
	}))
	require.NoError(database.Close())

	cfgPath := filepath.Join(root, "config.toml")
	port := reserveFreePort(t)
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, `
host = "127.0.0.1"
port = %d
data_dir = %q
base_path = "/"
sync_interval = "5m"

[tmux]
command = [%q]
`, port, dataDir, fakeTmux), 0o600))

	_, done := startInProcessServe(t, cfgPath, true)

	// /healthz must return 200 OK promptly even while tmux startup commands hang.
	waitForServeHealthz(t, port, done, 5*time.Second)

	require.Eventually(func() bool {
		_, err := os.Stat(tmuxStartedPath)
		return err == nil
	}, 5*time.Second, 20*time.Millisecond, "background tmux startup recovery must still run")
}

func TestServeHealthzReadyBeforeBackgroundMaintenanceCompletes(t *testing.T) {
	require := require.New(t)

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))

	// Seed a database with a stored native stack (while boot config disables
	// native stacks) and no sqlite_stat1 table yet.
	dbPath := filepath.Join(dataDir, "forge.db")
	database := dbtest.OpenAt(t, dbPath)
	serverfake.SeedStackedPR(t, database, "acme", "widget", 10, "feat/base", "main", db.MergeRequestStateOpen, "", "")
	serverfake.SeedStackedPR(t, database, "acme", "widget", 11, "feat/tip", "feat/base", db.MergeRequestStateOpen, "", "")
	repo, err := database.GetRepoByIdentity(t.Context(), serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	require.NotNil(repo)
	now := time.Now().UTC()
	require.NoError(database.ReplaceGitHubNativeStack(t.Context(), db.GitHubNativeStack{
		RepoID: repo.ID, GitHubID: 9001, Number: 42, Size: 2,
		BaseRef: "main", IsOpen: true, GitHubCreatedAt: now,
		ContentFingerprint: "native", LastObservedAt: now,
		Members: []db.GitHubNativeStackMember{
			{Position: 1, PullRequestNumber: 11, State: "open", HeadRef: "feat/tip", HeadSHA: "sha11"},
			{Position: 2, PullRequestNumber: 10, State: "open", HeadRef: "feat/base", HeadSHA: "sha10"},
		},
	}))
	require.NoError(stacks.RunDetectionWithNativeStacks(t.Context(), database, repo.ID, []int{42}))
	require.NoError(database.Close())

	oldCacheDir := filepath.Join(dataDir, "clones", "repo-browser-0123456789abcdef")
	require.NoError(os.MkdirAll(oldCacheDir, 0o755))

	cfgPath := filepath.Join(root, "config.toml")
	port := reserveFreePort(t)
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, `
host = "127.0.0.1"
port = %d
data_dir = %q
base_path = "/"
sync_interval = "5m"
airplane_mode = true

[tmux]
command = ["kenn-forge-no-such-tmux"]

[pull_requests]
prefer_github_native_stacks = false

[[repos]]
owner = "acme"
name = "widget"
`, port, dataDir), 0o600))

	release := make(chan struct{})
	var releaseOnce sync.Once
	unblockMaintenance := func() {
		releaseOnce.Do(func() { close(release) })
	}
	blockOn := func() (<-chan struct{}, func(context.Context)) {
		started := make(chan struct{})
		var startedOnce sync.Once
		return started, func(ctx context.Context) {
			startedOnce.Do(func() { close(started) })
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	cacheStarted, cacheHook := blockOn()
	stacksStarted, stacksHook := blockOn()
	optimizeStarted, optimizeHook := blockOn()
	t.Cleanup(gitclone.SetBeforeRemoveOldRepoBrowserCachesForTest(cacheHook))
	t.Cleanup(syncevents.SetBeforeRestoreBranchDerivedStacksForTest(stacksHook))
	t.Cleanup(db.SetBeforeOptimizeForTest(optimizeHook))

	_, done := startInProcessServe(t, cfgPath, true)
	t.Cleanup(unblockMaintenance)

	// /healthz must become ready while all three maintenance tasks remain blocked.
	waitForServeHealthz(t, port, done, 5*time.Second)

	for name, ch := range map[string]<-chan struct{}{
		"repo-browser cache cleanup":   cacheStarted,
		"branch-derived stack restore": stacksStarted,
		"background database optimize": optimizeStarted,
	} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			require.FailNowf("maintenance did not start in background", "%s did not start after /healthz", name)
		}
	}

	// While blocked, none of the maintenance side effects may have completed yet.
	_, statErr := os.Stat(oldCacheDir)
	require.NoError(statErr, "old repo-browser cache must remain blocked until released")
	checkBefore, err := db.OpenPreparedForTest(dbPath)
	require.NoError(err)
	var statTablesBefore int
	require.NoError(checkBefore.ReadDB().QueryRowContext(
		t.Context(),
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'sqlite_stat1'",
	).Scan(&statTablesBefore))
	require.NoError(checkBefore.Close())
	require.Zero(statTablesBefore, "database optimize must remain blocked until released")

	unblockMaintenance()

	// 1. Old repo-browser cache cleanup completes in the background.
	require.Eventually(func() bool {
		_, err := os.Stat(oldCacheDir)
		return errors.Is(err, os.ErrNotExist)
	}, 5*time.Second, 20*time.Millisecond, "old repo-browser cache should be removed in background")

	// 2. Branch-derived stack projection restore completes in the background.
	client := &http.Client{Timeout: 5 * time.Second}
	require.Eventually(func() bool {
		req, err := http.NewRequestWithContext(
			t.Context(), http.MethodGet,
			fmt.Sprintf("http://127.0.0.1:%d/api/v1/pulls/gh/acme/widget/10/stack", port), nil,
		)
		if err != nil {
			return false
		}
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		var body struct {
			Members []struct {
				Number int `json:"number"`
			} `json:"members"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			return false
		}
		return len(body.Members) == 2 && body.Members[0].Number == 10 && body.Members[1].Number == 11
	}, 5*time.Second, 25*time.Millisecond, "branch-derived stack projection should be restored in background")

	// 3. Database Optimize runs in the background after readiness and creates sqlite_stat1.
	require.Eventually(func() bool {
		checkDB, err := db.OpenPreparedForTest(dbPath)
		if err != nil {
			return false
		}
		defer checkDB.Close()
		var count int
		if err := checkDB.ReadDB().QueryRowContext(
			t.Context(),
			"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'sqlite_stat1'",
		).Scan(&count); err != nil {
			return false
		}
		return count == 1
	}, 5*time.Second, 25*time.Millisecond, "background database optimize should create sqlite_stat1")
}

func TestSetStartupReposDefersArchiveEnsureConfiguredUntilBackgroundSync(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)

	// Register a real Gitea provider and seed the repository row so
	// archive.Service.EnsureConfigured genuinely inserts into forge_archive_repos
	// when SetReposWithContext runs, proving the assertion cannot pass vacuously.
	giteaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":42,"name":"widget","full_name":"acme/widget","owner":{"login":"acme"},"default_branch":"main"}`))
	}))
	t.Cleanup(giteaServer.Close)
	tokenSrc := staticStartupTokenSource{
		key:   tokenauth.Key{Platform: string(platform.KindGitea), Host: "gitea.example.test"},
		token: "synthetic-token",
	}
	provider, err := giteaclient.NewClient(
		"gitea.example.test", tokenSrc,
		giteaclient.WithBaseURL(giteaServer.URL, true),
		giteaclient.WithTransport(giteaServer.Client().Transport),
	)
	require.NoError(err)
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)

	ref := ghclient.RepoRef{
		Platform: platform.KindGitea, PlatformHost: "gitea.example.test",
		Owner: "acme", Name: "widget", Key: platform.RepositoryIDKey(42),
	}
	_, err = reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform:     string(platform.KindGitea),
		PlatformHost: "gitea.example.test",
		Owner:        "acme",
		Name:         "widget",
		Key:          platform.RepositoryIDKey(42),
	})
	require.NoError(err)

	syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	archiveService, err := archive.NewService(database, registry, syncer, syncer, nil, nil)
	require.NoError(err)
	syncer.SetArchiveService(archiveService)

	syncer.SetStartupRepos([]ghclient.RepoRef{ref})

	// Startup repos are immediately visible to tracked-repo callers, while
	// archive discovery seeding has not run yet.
	assert.Len(syncer.TrackedRepos(), 1)
	var archiveRows int
	require.NoError(database.ReadDB().QueryRowContext(
		ctx, "SELECT COUNT(*) FROM forge_archive_repos",
	).Scan(&archiveRows))
	assert.Zero(archiveRows, "SetStartupRepos must not run archive seeding or lifecycle requeue synchronously")

	// Once background host resolution runs SetReposWithContext, archive seeding
	// populates forge_archive_repos for the same repository.
	require.NoError(syncer.SetReposWithContext(ctx, []ghclient.RepoRef{ref}, false))
	require.NoError(database.ReadDB().QueryRowContext(
		ctx, "SELECT COUNT(*) FROM forge_archive_repos",
	).Scan(&archiveRows))
	assert.Equal(1, archiveRows, "SetReposWithContext must seed forge_archive_repos during background startup")
}

func TestServeHealthzReadyWithDisableSyncWhileGiteaProbeBlocks(t *testing.T) {
	require := require.New(t)

	versionStarted := make(chan struct{})
	var versionOnce sync.Once
	releaseVersion := make(chan struct{})
	giteaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/version" {
			versionOnce.Do(func() { close(versionStarted) })
			select {
			case <-releaseVersion:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"1.26.0"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(giteaServer.Close)
	t.Cleanup(func() {
		select {
		case <-releaseVersion:
		default:
			close(releaseVersion)
		}
	})
	t.Setenv("GITEA_DISABLE_SYNC_TEST_TOKEN", "synthetic-gitea-token")

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	require.NoError(dbtest.OpenAt(t, filepath.Join(dataDir, "forge.db")).Close())
	cfgPath := filepath.Join(root, "config.toml")
	port := reserveFreePort(t)
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, `
host = "127.0.0.1"
port = %d
data_dir = %q
base_path = "/"
sync_interval = "5m"

[tmux]
command = ["kenn-forge-no-such-tmux"]

[[platforms]]
type = "gitea"
host = "gitea.test"
base_url = %q
allow_insecure = true
token_env = "GITEA_DISABLE_SYNC_TEST_TOKEN"

[[repos]]
platform = "gitea"
platform_host = "gitea.test"
owner = "team"
name = "service"
`, port, dataDir, giteaServer.URL), 0o600))

	_, done := startInProcessServe(t, cfgPath, true)
	waitForServeHealthz(t, port, done, 5*time.Second)

	select {
	case <-versionStarted:
	case <-time.After(5 * time.Second):
		require.FailNow("--disable-sync background Gitea version probe did not start after /healthz")
	}
}

func TestActiveSpokeRevokedWhileOfflineDeactivatesAndReenrollsSameStart(t *testing.T) {
	for _, rotateSecret := range []bool{false, true} {
		name := "deactivates_when_secret_consumed"
		if rotateSecret {
			name = "reenrolls_live_with_rotated_secret"
		}
		t.Run(name, func(t *testing.T) {
			require := require.New(t)

			spokeListener, spokeHandler := startTLSListener(t)
			hubSecretPath := newDeclaredSecretFile(t, declaredSecret)
			hubListener, hubHandler := startTLSListener(t)
			hubDir := t.TempDir()
			hubCfg := &config.Config{
				DataDir: hubDir, BasePath: "/", Host: "127.0.0.1", Port: 8091,
				Fleet: config.Fleet{
					Enabled: true, Role: config.FleetRoleHub, BaseURL: hubListener.URL,
					DeclaredSpokes: []config.FleetDeclaredSpoke{{
						Name: declaredSpokeName, BaseURL: spokeListener.URL, EnrollmentSecretFile: hubSecretPath,
					}},
				},
			}
			hubCfg.API.RequireAuth = true
			hubCfg.Tmux.Command = []string{"kenn-forge-no-such-tmux"}
			hubCfgPath := filepath.Join(hubDir, "config.toml")
			require.NoError(hubCfg.Save(hubCfgPath))
			hubCfg, err := config.Load(hubCfgPath)
			require.NoError(err)
			hubEnrollments, err := federation.Open(federation.DefaultStorePath(hubDir), federation.StoreOptions{})
			require.NoError(err)
			hubCredentials, err := federationauth.Open(federationauth.DefaultStorePath(hubDir))
			require.NoError(err)
			hubDB := dbtest.OpenAt(t, hubCfg.DBPath())
			hubSyncer := ghclient.NewSyncer(nil, hubDB, nil, nil, time.Minute, nil, nil)
			t.Cleanup(hubSyncer.Stop)
			hub := &declaredHub{
				url: hubListener.URL, configPath: hubCfgPath, client: hubListener.Client(),
				credentials: hubCredentials, enrollments: hubEnrollments, handler: hubHandler,
			}
			hub.server = servertest.NewWithConfig(t, hubDB, hubSyncer, nil, nil, hubCfg, hubCfgPath, server.ServerOptions{
				DaemonAccess:                       authapi.DaemonAccessOptions{Token: "hub-local", RequireAPIAuth: true},
				FederationCredentials:              hubCredentials,
				FederationEnrollments:              hubEnrollments,
				FederationSpokeID:                  declaredHubID,
				FederationHTTPClient:               hubListener.Client(),
				WorktreeDir:                        t.TempDir(),
				DisableWorkspaceBackgroundMonitors: true,
				HostCheckAllowLoopbackAnyPort:      true,
			})
			hubHandler.server.Store(hub.server)

			spokeSecretPath := newDeclaredSecretFile(t, declaredSecret)
			spoke := newDeclaredSpokeNode(t, hub, declaredSpokeID, spokeListener.URL, spokeHandler, spokeSecretPath)
			// Initial enrollment and activation succeeds, leaving an unexpired local lease
			// while the spoke daemon itself stays offline.
			initialResult, err := startFederationSpoke(t.Context(), declaredSpokeStartup{
				database: spoke.database, cfg: spoke.cfg, configPath: spoke.configPath,
				nodeID: spoke.nodeID, enrollments: spoke.enrollments,
				credentials: spoke.credentials, httpClient: spoke.client,
			})
			require.NoError(err)
			require.True(initialResult.Active())

			// While the spoke is offline, the hub revokes its enrollment and removes
			// its fleet.members entry before we re-declare it with a rotated secret.
			undeclareAllSpokes(t, hub)
			require.Eventually(func() bool {
				if len(liveEnrollmentsAt(hub.enrollments, spoke.url)) != 0 {
					return false
				}
				var membersCount int
				err := hub.server.WithConfig(t.Context(), func(current *config.Config) error {
					membersCount = len(current.Fleet.Members)
					return nil
				})
				return err == nil && membersCount == 0
			}, 5*time.Second, 25*time.Millisecond)

			if rotateSecret {
				writeDeclaredSecret(t, hubSecretPath, rotatedSecret)
				writeDeclaredSecret(t, spokeSecretPath, rotatedSecret)
				hubConfig, loadErr := config.Load(hub.configPath)
				require.NoError(loadErr)
				hubConfig.Fleet.DeclaredSpokes = []config.FleetDeclaredSpoke{{
					Name: declaredSpokeName, BaseURL: spokeListener.URL, EnrollmentSecretFile: hubSecretPath,
				}}
				require.NoError(hubConfig.Save(hub.configPath))
				require.Eventually(func() bool {
					var declaredCount int
					_ = hub.server.WithConfig(t.Context(), func(current *config.Config) error {
						declaredCount = len(current.Fleet.DeclaredSpokes)
						return nil
					})
					return declaredCount == 1
				}, 5*time.Second, 25*time.Millisecond, "hub must reload rotated declared spoke before spoke restarts")
			}

			// Spoke restarts with its still-unexpired local lease: prepareFederationSpokeAtStartup
			// returns active fast-path, and immediate renewal detects revocation.
			startupCfg, err := config.Load(spoke.configPath)
			require.NoError(err)
			startupConfig := declaredSpokeStartup{
				database: spoke.database, cfg: startupCfg, configPath: spoke.configPath,
				nodeID: spoke.nodeID, enrollments: spoke.enrollments,
				credentials: spoke.credentials, httpClient: spoke.client,
			}
			initial, needsBg, err := prepareFederationSpokeAtStartup(t.Context(), startupConfig)
			require.NoError(err)
			require.True(initial.Active(), "expected active fast path, got state=%s reason=%s", initial.State, initial.Reason)
			require.False(needsBg)

			var srv *server.Server
			srvReady := make(chan struct{})
			var immediateRenewal atomic.Bool
			immediateRenewal.Store(true)
			bgSpokeCfg := configreload.CloneReloadedConfig(startupCfg)
			srv = servertest.NewWithConfig(t, spoke.database, nil, nil, nil, startupCfg, spoke.configPath, server.ServerOptions{
				DaemonAccess:                     authapi.DaemonAccessOptions{Token: "spoke-local", RequireAPIAuth: true},
				FederationCredentials:            spoke.credentials,
				FederationEnrollments:            spoke.enrollments,
				FederationSpokeID:                spoke.nodeID,
				FederationSpokeActive:            initial.Active(),
				FederationSpokeUnavailableReason: initial.Reason,
				FederationHTTPClient:             hub.client,
				MaintainFederationSpokeActivation: newSpokeActivationLeaseMaintainer(
					&srv, srvReady, spoke.database, spoke.enrollments, spoke.credentials,
					spoke.client, &immediateRenewal, startupConfig, &bgSpokeCfg,
				),
				WorktreeDir:                        t.TempDir(),
				DisableWorkspaceBackgroundMonitors: true,
				HostCheckAllowLoopbackAnyPort:      true,
			})
			spokeHandler.server.Store(srv)
			close(srvReady)

			callPulls := func() int {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/pulls", nil)
				req.Host = "127.0.0.1:8091"
				req.Header.Set("Authorization", "Bearer spoke-local")
				rec := httptest.NewRecorder()
				srv.ServeHTTP(rec, req)
				return rec.Code
			}

			if rotateSecret {
				require.Eventually(func() bool {
					return len(liveEnrollmentsAt(hub.enrollments, spoke.url)) == 1 && callPulls() == http.StatusOK
				}, 15*time.Second, 50*time.Millisecond, "revoked declared spoke with rotated secret must re-enroll and reactivate in the same run")
			} else {
				require.Eventually(func() bool {
					return callPulls() == http.StatusServiceUnavailable
				}, 10*time.Second, 25*time.Millisecond, "revoked spoke must deactivate and reject provider routes with 503")
				// Lease renewal drops the revoked credential, which already
				// fails provider routes, before deactivation records the
				// revocation reason the snapshot reports.
				snapshotHubError := func() string {
					snapReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/snapshot?include_peers=true", nil)
					snapReq.Host = "127.0.0.1:8091"
					snapReq.Header.Set("Authorization", "Bearer spoke-local")
					snapRec := httptest.NewRecorder()
					srv.ServeHTTP(snapRec, snapReq)
					if snapRec.Code != http.StatusOK {
						return ""
					}
					var snap fleet.Snapshot
					if err := json.NewDecoder(snapRec.Body).Decode(&snap); err != nil {
						return ""
					}
					var hubError string
					for _, host := range snap.Hosts {
						if host.Error != nil && *host.Error != "" {
							hubError = *host.Error
						}
					}
					return hubError
				}
				require.Eventually(func() bool {
					return strings.Contains(snapshotHubError(), "revoked")
				}, 10*time.Second, 25*time.Millisecond, "fleet snapshot must report revocation reason after deactivation")
			}
		})
	}
}

func TestServeHealthzReadyWhileRepoBrowserSeedBlocks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake git helper")
	}
	require := require.New(t)

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))

	database := dbtest.OpenAt(t, filepath.Join(dataDir, "forge.db"))
	identity := serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget")
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(err)
	require.NoError(database.UpdateRepoProviderObservation(t.Context(), repoID, db.RepoProviderMetadata{
		WebURL:        "https://github.com/acme/widget",
		CloneURL:      "https://github.com/acme/widget.git",
		DefaultBranch: "main",
	}, nil, nil))
	require.NoError(database.Close())

	// Create a marked existing browser clone directory so SeedRefreshRepos
	// runs git origin validation against it.
	clonesDir := filepath.Join(dataDir, "clones")
	clonePath, err := gitclone.New(clonesDir, nil).ClonePathForContext(
		gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{
			Provider:     "github",
			PlatformHost: "github.com",
			Key:          identity.Key,
		}),
		"github", "github.com", "acme", "widget",
	)
	require.NoError(err)
	require.NoError(os.MkdirAll(clonePath, 0o755))
	require.NoError(os.WriteFile(filepath.Join(clonePath, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644))
	require.NoError(os.WriteFile(filepath.Join(clonePath, ".kenn-forge-repo-browser"), []byte("1\n"), 0o644))

	fakeBin := t.TempDir()
	gitStartedPath := filepath.Join(fakeBin, "git.started")
	require.NoError(os.WriteFile(filepath.Join(fakeBin, "git"), []byte(
		"#!/bin/sh\n: > \"$FAKE_GIT_STARTED\"\nexec sleep 60\n",
	), 0o755))
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_GIT_STARTED", gitStartedPath)

	cfgPath := filepath.Join(root, "config.toml")
	port := reserveFreePort(t)
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, `
host = "127.0.0.1"
port = %d
data_dir = %q
base_path = "/"
sync_interval = "5m"

[tmux]
command = ["kenn-forge-no-such-tmux"]

[[repos]]
owner = "acme"
name = "widget"
`, port, dataDir), 0o600))

	_, done := startInProcessServe(t, cfgPath, true)

	// /healthz must return 200 OK promptly even while repo-browser git seeding hangs.
	waitForServeHealthz(t, port, done, 5*time.Second)

	require.Eventually(func() bool {
		_, err := os.Stat(gitStartedPath)
		return err == nil
	}, 5*time.Second, 20*time.Millisecond, "background repo-browser clone seeding must run")
}

func TestRenewAlreadyRevokedLocalEnrollmentPreservesRevocationReason(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()

	dir := t.TempDir()
	database := dbtest.Open(t)
	enrollments, err := federation.Open(filepath.Join(dir, "enrollments.json"), federation.StoreOptions{})
	require.NoError(err)
	credentials, err := federationauth.Open(filepath.Join(dir, "credentials.json"))
	require.NoError(err)

	const enrollmentID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	err = enrollments.SaveLocal(ctx, federation.LocalEnrollment{
		EnrollmentID:    enrollmentID,
		NodeID:          "fedcba9876543210fedcba9876543210",
		HubID:           "0123456789abcdef0123456789abcdef",
		HubURL:          "https://hub.example.test",
		SpokeBaseURL:    "https://spoke.example.test",
		ProtocolVersion: federation.ProtocolVersion,
		State:           federation.EnrollmentActive,
		ExpiresAt:       time.Now().UTC().Add(time.Hour),
	})
	require.NoError(err)
	require.NoError(enrollments.RevokeLocal(ctx, enrollmentID))

	err = renewFederationSpokeActivation(ctx, database, enrollments, credentials, http.DefaultClient)
	require.ErrorIs(err, errSpokeActivationInactive)
	require.ErrorIs(err, errHubRevokedEnrollment)

	reason, revoked := spokeActivationLossReason(err)
	assert.True(revoked)
	assert.Contains(reason, "kenn-forge fleet leave")
	assert.NotContains(reason, "\n")

	suspReason, suspRevoked := spokeActivationLossReason(errors.Join(errSpokeActivationSuspended, errHubProtocolMismatch))
	assert.False(suspRevoked)
	assert.Contains(suspReason, "restart kenn-forge")
	assert.NotContains(suspReason, "\n")
}

func TestDisablingFederationStopsBackgroundSpokeStartupRetries(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	const (
		declaredSpokeID = "44444444444444444444444444444444"
		declaredSecret  = "synthetic-disable-federation-secret-123456"
	)
	var joinAttempts atomic.Int32
	hubServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		joinAttempts.Add(1)
		http.Error(w, "hub temporarily unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(hubServer.Close)

	dir := t.TempDir()
	secretPath := newDeclaredSecretFile(t, declaredSecret)
	database := dbtest.Open(t)
	enrollments, err := federation.Open(filepath.Join(dir, "enrollments.json"), federation.StoreOptions{})
	require.NoError(err)
	credentials, err := federationauth.Open(filepath.Join(dir, "credentials.json"))
	require.NoError(err)
	cfgPath := filepath.Join(dir, "config.toml")
	cfg := &config.Config{
		DataDir:      dir,
		Host:         "127.0.0.1",
		Port:         8091,
		BasePath:     "/",
		SyncInterval: "5m",
		Tmux:         config.Tmux{Command: []string{"kenn-forge-no-such-tmux"}},
		Fleet: config.Fleet{
			Enabled: true,
			Role:    config.FleetRoleSpoke,
			BaseURL: "https://127.0.0.1:8091",
			Hub: &config.FleetHub{
				BaseURL:              hubServer.URL,
				EnrollmentSecretFile: secretPath,
			},
		},
	}
	cfg.API.RequireAuth = true
	require.NoError(cfg.Save(cfgPath))
	cfg, err = config.Load(cfgPath)
	require.NoError(err)

	startupConfig := declaredSpokeStartup{
		database: database, cfg: cfg, configPath: cfgPath,
		nodeID: declaredSpokeID, enrollments: enrollments,
		credentials: credentials, httpClient: hubServer.Client(),
	}
	initial, needsBg, err := prepareFederationSpokeAtStartup(t.Context(), startupConfig)
	require.NoError(err)
	require.True(needsBg)

	bgSpokeCfg := configreload.CloneReloadedConfig(cfg)
	srv := servertest.NewWithConfig(t, database, nil, nil, nil, cfg, cfgPath, server.ServerOptions{
		DaemonAccess:                       authapi.DaemonAccessOptions{Token: "spoke-local", RequireAPIAuth: true},
		FederationCredentials:              credentials,
		FederationEnrollments:              enrollments,
		FederationSpokeID:                  declaredSpokeID,
		FederationSpokeActive:              initial.Active(),
		FederationSpokeUnavailableReason:   initial.Reason,
		FederationHTTPClient:               hubServer.Client(),
		WorktreeDir:                        t.TempDir(),
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
	})
	bgStartup := startupConfig
	bgStartup.cfg = &bgSpokeCfg
	bgStartup.persistHubBinding = srv.PersistFederationHubBinding
	srv.StartFederationSpokeStartup(func(runCtx context.Context) {
		runFederationSpokeStartup(runCtx, bgStartup, srv.ActivateFederationSpoke, srv.SetFederationSpokeUnavailable)
	})

	require.Eventually(func() bool {
		return joinAttempts.Load() >= 1
	}, 5*time.Second, 20*time.Millisecond, "background spoke startup must attempt hub join while federation is enabled")

	// Disable federation via live settings update; background spoke startup
	// must stop contacting the hub immediately.
	putReq := httptest.NewRequestWithContext(
		t.Context(), http.MethodPut, "/api/v1/settings/fleet",
		strings.NewReader(`{"enabled":false,"sessions":{"include_unmanaged_details":false}}`),
	)
	putReq.Host = "127.0.0.1:8091"
	putReq.Header.Set("Authorization", "Bearer spoke-local")
	putReq.Header.Set("Content-Type", "application/json")
	putRec := httptest.NewRecorder()
	srv.ServeHTTP(putRec, putReq)
	require.Equal(http.StatusOK, putRec.Code, putRec.Body.String())

	attemptsAfterDisable := joinAttempts.Load()
	assert.Never(func() bool {
		return joinAttempts.Load() > attemptsAfterDisable
	}, 1500*time.Millisecond, 50*time.Millisecond, "disabled federation must not keep contacting the hub for background enrollment")
}

func TestServeDiscoversUncachedWildcardAndPinnedReposOnPendingHost(t *testing.T) {
	require := require.New(t)

	const (
		alphaJSON  = `{"id":77,"name":"alpha","full_name":"team/alpha","owner":{"login":"team"},"default_branch":"main","clone_url":"https://gitea.test/team/alpha.git","html_url":"https://gitea.test/team/alpha"}`
		pinnedJSON = `{"id":88,"name":"pinned","full_name":"team/pinned","owner":{"login":"team"},"default_branch":"main","clone_url":"https://gitea.test/team/pinned.git","html_url":"https://gitea.test/team/pinned"}`
	)
	giteaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/version":
			_, _ = w.Write([]byte(`{"version":"1.26.0"}`))
		case "/api/v1/users/team/repos":
			_, _ = w.Write([]byte("[" + alphaJSON + "]"))
		case "/api/v1/repositories/77", "/api/v1/repos/team/alpha":
			_, _ = w.Write([]byte(alphaJSON))
		case "/api/v1/repositories/88", "/api/v1/repos/team/pinned":
			_, _ = w.Write([]byte(pinnedJSON))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(giteaServer.Close)
	t.Setenv("KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_TEST", "")
	t.Setenv("GITEA_DISCOVERY_TEST_TOKEN", "synthetic-gitea-discovery-token")

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	require.NoError(dbtest.OpenAt(t, filepath.Join(dataDir, "forge.db")).Close())
	cfgPath := filepath.Join(root, "config.toml")
	port := reserveFreePort(t)
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, `
host = "127.0.0.1"
port = %d
data_dir = %q
base_path = "/"
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_TEST"

[tmux]
command = ["kenn-forge-no-such-tmux"]

[[platforms]]
type = "gitea"
host = "gitea.test"
base_url = %q
allow_insecure = true
token_env = "GITEA_DISCOVERY_TEST_TOKEN"

[[repos]]
platform = "gitea"
platform_host = "gitea.test"
owner = "team"
name = "*"

[[repos]]
platform = "gitea"
platform_host = "gitea.test"
owner = "team"
name = "pinned"
key = "id:88"
`, port, dataDir, giteaServer.URL), 0o600))

	_, done := startInProcessServe(t, cfgPath, false)
	waitForServeHealthz(t, port, done, 5*time.Second)

	httpClient := &http.Client{Timeout: 2 * time.Second}
	var discoveredNames []string
	require.Eventually(func() bool {
		req, err := http.NewRequestWithContext(
			t.Context(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/v1/repos", port), nil,
		)
		if err != nil {
			return false
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		var payload []struct {
			Owner string `json:"owner"`
			Name  string `json:"name"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			return false
		}
		discoveredNames = discoveredNames[:0]
		for _, repo := range payload {
			discoveredNames = append(discoveredNames, repo.Owner+"/"+repo.Name)
		}
		return slices.Contains(discoveredNames, "team/alpha") && slices.Contains(discoveredNames, "team/pinned")
	}, 10*time.Second, 25*time.Millisecond, "uncached wildcard and pinned-ID repos on a pending host must be discovered on startup")
}

func TestServeNotifiesClientsWhenProviderOutageClearsWithSyncDisabled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake CLI helper")
	}
	require := require.New(t)
	assert := assert.New(t)

	// Keep optional default github.com probe blocked so only gitea.test clears
	// its startup outage during this test.
	fakeBin := t.TempDir()
	require.NoError(os.WriteFile(filepath.Join(fakeBin, "gh"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755))
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	versionStarted := make(chan struct{})
	var versionOnce sync.Once
	releaseVersion := make(chan struct{})
	var releaseOnce sync.Once
	unblockVersion := func() {
		releaseOnce.Do(func() { close(releaseVersion) })
	}
	giteaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/version":
			versionOnce.Do(func() { close(versionStarted) })
			select {
			case <-releaseVersion:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte(`{"version":"1.26.0"}`))
		default:
			_, _ = w.Write([]byte(`{"id":77,"name":"service","full_name":"team/service","owner":{"login":"team"},"default_branch":"main"}`))
		}
	}))
	t.Cleanup(giteaServer.Close)
	t.Cleanup(unblockVersion)
	t.Setenv("KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_TEST", "")
	t.Setenv("GITEA_OUTAGE_NOTIFY_TOKEN", "synthetic-gitea-outage-token")

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	dbPath := filepath.Join(dataDir, "forge.db")
	database := dbtest.OpenAt(t, dbPath)
	repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform:     string(platform.KindGitea),
		PlatformHost: "gitea.test",
		Owner:        "team",
		Name:         "service",
		Key:          platform.RepositoryIDKey(77),
	})
	require.NoError(err)
	now := time.Now().UTC()
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID:         repoID,
		PlatformID:     10,
		Number:         10,
		Title:          "Open PR",
		Author:         "alice",
		State:          db.MergeRequestStateOpen,
		CreatedAt:      now,
		UpdatedAt:      now,
		LastActivityAt: now,
	})
	require.NoError(err)
	require.NoError(database.Close())

	cfgPath := filepath.Join(root, "config.toml")
	port := reserveFreePort(t)
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, `
host = "127.0.0.1"
port = %d
data_dir = %q
base_path = "/"
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_TEST"

[tmux]
command = ["kenn-forge-no-such-tmux"]

[[platforms]]
type = "gitea"
host = "gitea.test"
base_url = %q
allow_insecure = true
token_env = "GITEA_OUTAGE_NOTIFY_TOKEN"

[[repos]]
platform = "gitea"
platform_host = "gitea.test"
owner = "team"
name = "service"
key = "id:77"
`, port, dataDir, giteaServer.URL), 0o600))

	_, done := startInProcessServe(t, cfgPath, true)
	t.Cleanup(unblockVersion)
	waitForServeHealthz(t, port, done, 5*time.Second)

	select {
	case <-versionStarted:
	case <-time.After(5 * time.Second):
		require.FailNow("background Gitea version probe did not start")
	}

	httpClient := &http.Client{Timeout: 5 * time.Second}
	type operationState struct {
		Available bool   `json:"available"`
		Code      string `json:"code"`
	}
	fetchAddCommentOperation := func() operationState {
		req, reqErr := http.NewRequestWithContext(
			t.Context(), http.MethodGet,
			fmt.Sprintf("http://127.0.0.1:%d/api/v1/host/gitea.test/pulls/gitea/team/service/10", port), nil,
		)
		require.NoError(reqErr)
		resp, doErr := httpClient.Do(req)
		require.NoError(doErr)
		defer resp.Body.Close()
		require.Equal(http.StatusOK, resp.StatusCode)
		var detail struct {
			Repo struct {
				Operations map[string]operationState `json:"operations"`
			} `json:"repo"`
		}
		require.NoError(json.NewDecoder(resp.Body).Decode(&detail))
		op, ok := detail.Repo.Operations["add_comment"]
		require.True(ok, "pull detail response must include repo.operations.add_comment")
		return op
	}

	// While the provider probe is blocked, actions report provider_unavailable.
	beforeOp := fetchAddCommentOperation()
	require.False(beforeOp.Available, "actions must report unavailable while startup provider probe is blocked")
	require.Equal("provider_unavailable", beforeOp.Code)

	// Subscribe to SSE before unblocking the probe so we observe the refresh hint.
	sseCtx, cancelSSE := context.WithCancel(t.Context())
	t.Cleanup(cancelSSE)
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/v1/events", port), nil)
	require.NoError(err)
	sseReq.Header.Set("Accept", "text/event-stream")
	sseClient := &http.Client{}
	sseResp, err := sseClient.Do(sseReq)
	require.NoError(err)
	t.Cleanup(func() { _ = sseResp.Body.Close() })
	require.Equal(http.StatusOK, sseResp.StatusCode)

	dataChanged := make(chan struct{}, 1)
	go func() {
		scanner := bufio.NewScanner(sseResp.Body)
		for scanner.Scan() {
			if strings.TrimSpace(scanner.Text()) == "event: data_changed" {
				select {
				case dataChanged <- struct{}{}:
				default:
				}
				return
			}
		}
	}()

	unblockVersion()

	select {
	case <-dataChanged:
	case <-time.After(5 * time.Second):
		require.FailNow("clearing startup provider outage under --disable-sync must broadcast data_changed to SSE clients")
	}

	afterOp := fetchAddCommentOperation()
	assert.True(afterOp.Available, "actions must become available once startup provider outage clears")
	assert.Empty(afterOp.Code)
}

func TestMultiHostStartupKeepsFirstHostPacedDuringOverlappingSync(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()

	database := dbtest.Open(t)
	recentID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform:     string(platform.KindGitea),
		PlatformHost: "gitea-first.example.test",
		Owner:        "acme",
		Name:         "recent",
		Key:          platform.RepositoryIDKey(601),
	})
	require.NoError(err)
	require.NoError(database.UpdateRepoSyncCompleted(ctx, recentID, time.Now().UTC().Add(-time.Minute), ""))

	releaseHostAVersion := make(chan struct{})
	var releaseHostAVersionOnce sync.Once
	unblockHostAVersion := func() {
		releaseHostAVersionOnce.Do(func() { close(releaseHostAVersion) })
	}
	hostADiscoveryStarted := make(chan struct{})
	var hostADiscoveryOnce sync.Once
	releaseHostADiscovery := make(chan struct{})
	var releaseHostADiscoveryOnce sync.Once
	unblockHostADiscovery := func() {
		releaseHostADiscoveryOnce.Do(func() { close(releaseHostADiscovery) })
	}
	t.Cleanup(unblockHostAVersion)
	t.Cleanup(unblockHostADiscovery)

	const (
		recentRepoJSON = `{"id":601,"name":"recent","full_name":"acme/recent","owner":{"login":"acme"},"default_branch":"main"}`
		dueRepoJSON    = `{"id":602,"name":"due","full_name":"acme/due","owner":{"login":"acme"},"default_branch":"main"}`
	)
	var hostARecentCalls, hostADueCalls, hostBDueCalls atomic.Int32
	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/version":
			select {
			case <-releaseHostAVersion:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, `{"version":"1.26.0"}`)
		case r.URL.Path == "/api/v1/users/acme/repos":
			hostADiscoveryOnce.Do(func() { close(hostADiscoveryStarted) })
			select {
			case <-releaseHostADiscovery:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, "["+recentRepoJSON+","+dueRepoJSON+"]")
		case strings.Contains(r.URL.Path, "/acme/recent") || strings.Contains(r.URL.Path, "/repositories/601"):
			hostARecentCalls.Add(1)
			_, _ = io.WriteString(w, recentRepoJSON)
		case strings.Contains(r.URL.Path, "/acme/due") || strings.Contains(r.URL.Path, "/repositories/602"):
			hostADueCalls.Add(1)
			if strings.HasSuffix(r.URL.Path, "/acme/due") || strings.HasSuffix(r.URL.Path, "/repositories/602") {
				_, _ = io.WriteString(w, dueRepoJSON)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	t.Cleanup(serverA.Close)

	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/version":
			_, _ = io.WriteString(w, `{"version":"1.26.0"}`)
		case strings.Contains(r.URL.Path, "/acme/fresh") || strings.Contains(r.URL.Path, "/repositories/603"):
			hostBDueCalls.Add(1)
			if strings.HasSuffix(r.URL.Path, "/acme/fresh") || strings.HasSuffix(r.URL.Path, "/repositories/603") {
				_, _ = io.WriteString(w, `{"id":603,"name":"fresh","full_name":"acme/fresh","owner":{"login":"acme"},"default_branch":"main"}`)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	t.Cleanup(serverB.Close)

	t.Setenv("KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_TEST", "")
	t.Setenv("GITEA_MULTIHOST_A_TOKEN", "synthetic-token-a")
	t.Setenv("GITEA_MULTIHOST_B_TOKEN", "synthetic-token-b")

	root := t.TempDir()
	cfgPath := filepath.Join(root, "config.toml")
	require.NoError(os.WriteFile(cfgPath, fmt.Appendf(nil, `
host = "127.0.0.1"
port = 8099
data_dir = %q
base_path = "/"
sync_interval = "10m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_TEST"

[tmux]
command = ["kenn-forge-no-such-tmux"]

[[platforms]]
type = "gitea"
host = "gitea-first.example.test"
base_url = %q
allow_insecure = true
token_env = "GITEA_MULTIHOST_A_TOKEN"

[[platforms]]
type = "gitea"
host = "gitea-second.example.test"
base_url = %q
allow_insecure = true
token_env = "GITEA_MULTIHOST_B_TOKEN"

[[repos]]
platform = "gitea"
platform_host = "gitea-first.example.test"
owner = "acme"
name = "*"

[[repos]]
platform = "gitea"
platform_host = "gitea-second.example.test"
owner = "acme"
name = "fresh"
key = "id:603"
`, root, serverA.URL, serverB.URL), 0o600))

	cfg, err := config.Load(cfgPath)
	require.NoError(err)

	tokenSources := tokenauth.NewSourceSet(tokenauth.Options{
		GitHubCLI: func(context.Context, string) (string, error) {
			return "", tokenauth.ErrMissingToken
		},
	})
	controlPlanes, err := prepareServeControlPlanes(ctx, database, cfg, tokenSources, defaultProviderFactories())
	require.NoError(err)
	require.NotNil(controlPlanes.Provider)
	require.Contains(controlPlanes.PendingHosts, providerHostKey("gitea", "gitea-first.example.test"))
	require.Contains(controlPlanes.PendingHosts, providerHostKey("gitea", "gitea-second.example.test"))

	cp := controlPlanes.Provider
	syncer := ghclient.NewSyncerWithRegistry(
		cp.registry, database, nil, nil,
		cfg.SyncDuration(), cp.rateTrackers, cp.budgets,
	)
	t.Cleanup(syncer.Stop)
	repos := resolveStartupRepos(ctx, cfg, database, cp.githubRouters)
	syncer.SetStartupRepos(repos)

	hostRecovery := &providerHostRecovery{
		database: database, set: tokenSources,
		factories: defaultProviderFactories(), resolver: ghclient.HTTPIdentityResolver{},
		syncer: syncer, quota: cp.quotaRegistry,
		git: controlPlanes.GitRoutes, now: time.Now, wait: waitUntil,
	}
	for _, key := range controlPlanes.PendingHosts {
		hostRecovery.markStarting(key)
	}

	srv := servertest.NewWithConfig(t, database, syncer, nil, nil, cfg, cfgPath, server.ServerOptions{
		TokenSources:                       tokenSources,
		WorktreeDir:                        t.TempDir(),
		DisableWorkspaceBackgroundMonitors: true,
	})

	bgLoops := newBackgroundLoopHandle(ctx)
	t.Cleanup(func() {
		unblockHostAVersion()
		unblockHostADiscovery()
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = bgLoops.Stop(stopCtx)
	})

	// Run the production background startup handoff with controlled host
	// completion order: host B finishes and starts syncing first while host A
	// is still blocked.
	startProviderPlaneBackground(bgLoops, srv, syncer, database, hostRecovery, controlPlanes.PendingHosts, true)

	require.Eventually(func() bool {
		return hostBDueCalls.Load() > 0 && !syncer.IsProviderHostStarting(platform.KindGitea, "gitea-second.example.test") && !syncer.Status().Running
	}, 5*time.Second, 20*time.Millisecond, "second host must finish startup and sync its due repository first")
	assert.Zero(hostARecentCalls.Load(), "second host startup pass must not touch still-starting first host")

	// Let host A publish its provider client (AddProviderHost) and enter
	// hostRecovery.onStarted, then pause right before OnStartupHostReady.
	unblockHostAVersion()
	select {
	case <-hostADiscoveryStarted:
	case <-time.After(5 * time.Second):
		require.FailNow("first host did not reach repository discovery after publishing provider")
	}

	// Host A is now registered in the syncer registry, while OnStartupHostReady
	// has not staged its saved completion times yet. An overlapping sync pass
	// must still skip host A so its recently synced repository gets zero calls.
	_, err = syncer.Registry().Provider(platform.KindGitea, "gitea-first.example.test")
	require.NoError(err, "first host must already be registered before discovery pauses")
	assert.True(syncer.IsProviderHostStarting(platform.KindGitea, "gitea-first.example.test"),
		"first host must keep its Starting gate until OnStartupHostReady stages pacing")
	syncer.RunOnce(ctx)
	assert.Zero(hostARecentCalls.Load(), "overlapping sync before OnStartupHostReady must not sync recently synced repo on first host")

	// Release host A so production startProviderPlaneBackground finishes
	// OnStartupHostReady: its due repo syncs while its recently synced repo
	// remains cadence-paced with zero requests.
	unblockHostADiscovery()
	require.Eventually(func() bool {
		return hostADueCalls.Load() > 0 && !syncer.IsProviderHostStarting(platform.KindGitea, "gitea-first.example.test") && !syncer.Status().Running
	}, 5*time.Second, 20*time.Millisecond, "first host due repository must sync once OnStartupHostReady completes")
	assert.Zero(hostARecentCalls.Load(), "recently synced repository on first host must not sync again")
	assert.False(syncer.IsProviderHostStarting(platform.KindGitea, "gitea-first.example.test"))
	assert.False(syncer.IsProviderHostStarting(platform.KindGitea, "gitea-second.example.test"))
}

// Each started host resolves only its own configured repositories; hosts
// that started earlier keep the repositories their own pass resolved.
func TestStartedProviderHostsResolveOnlyTheirOwnRepositories(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()

	hostNames := []string{"gitea-one.example.test", "gitea-two.example.test", "gitea-three.example.test"}
	resolutions := make([]*atomic.Int32, len(hostNames))
	servers := make([]*httptest.Server, len(hostNames))
	for i := range hostNames {
		resolutions[i] = &atomic.Int32{}
		repoJSON := fmt.Sprintf(`{"id":%d,"name":"widget","full_name":"acme/widget","owner":{"login":"acme"},"default_branch":"main"}`, 700+i)
		servers[i] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/version":
				_, _ = io.WriteString(w, `{"version":"1.26.0"}`)
			case "/api/v1/repos/acme/widget":
				resolutions[i].Add(1)
				_, _ = io.WriteString(w, repoJSON)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(servers[i].Close)
	}

	t.Setenv("KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_TEST", "")
	t.Setenv("GITEA_PER_HOST_TOKEN", "synthetic-token")
	root := t.TempDir()
	var toml strings.Builder
	fmt.Fprintf(&toml, `
host = "127.0.0.1"
port = 8099
data_dir = %q
base_path = "/"
sync_interval = "10m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN_UNSET_FOR_TEST"

[tmux]
command = ["kenn-forge-no-such-tmux"]
`, root)
	for i, host := range hostNames {
		fmt.Fprintf(&toml, `
[[platforms]]
type = "gitea"
host = %q
base_url = %q
allow_insecure = true
token_env = "GITEA_PER_HOST_TOKEN"

[[repos]]
platform = "gitea"
platform_host = %q
owner = "acme"
name = "widget"
`, host, servers[i].URL, host)
	}
	cfgPath := filepath.Join(root, "config.toml")
	require.NoError(os.WriteFile(cfgPath, []byte(toml.String()), 0o600))
	cfg, err := config.Load(cfgPath)
	require.NoError(err)

	database := dbtest.Open(t)
	tokenSources := tokenauth.NewSourceSet(tokenauth.Options{
		GitHubCLI: func(context.Context, string) (string, error) {
			return "", tokenauth.ErrMissingToken
		},
	})
	controlPlanes, err := prepareServeControlPlanes(ctx, database, cfg, tokenSources, defaultProviderFactories())
	require.NoError(err)
	cp := controlPlanes.Provider
	syncer := ghclient.NewSyncerWithRegistry(
		cp.registry, database, nil, nil, cfg.SyncDuration(), cp.rateTrackers, cp.budgets,
	)
	t.Cleanup(syncer.Stop)
	syncer.SetStartupRepos(resolveStartupRepos(ctx, cfg, database, cp.githubRouters))
	hostRecovery := &providerHostRecovery{
		database: database, set: tokenSources, factories: defaultProviderFactories(),
		syncer: syncer, quota: cp.quotaRegistry, git: controlPlanes.GitRoutes,
		now: time.Now, wait: waitUntil,
	}
	for _, key := range controlPlanes.PendingHosts {
		hostRecovery.markStarting(key)
	}
	srv := servertest.NewWithConfig(t, database, syncer, nil, nil, cfg, cfgPath, server.ServerOptions{
		TokenSources:                       tokenSources,
		WorktreeDir:                        t.TempDir(),
		DisableWorkspaceBackgroundMonitors: true,
	})
	bgLoops := newBackgroundLoopHandle(ctx)

	startProviderPlaneBackground(bgLoops, srv, syncer, database, hostRecovery, controlPlanes.PendingHosts, false)

	// Without a running syncer, a started host lifts its startup gate after
	// its repository pass.
	require.Eventually(func() bool {
		for _, host := range hostNames {
			if syncer.IsProviderHostStarting(platform.KindGitea, host) {
				return false
			}
		}
		return true
	}, 10*time.Second, 10*time.Millisecond, "every host must finish its startup repository pass")
	require.NoError(bgLoops.Stop(context.WithoutCancel(ctx)))

	for i, host := range hostNames {
		assert.Equal(int32(1), resolutions[i].Load(), "repositories of %s resolved more than once", host)
	}
	tracked := syncer.TrackedRepos()
	require.Len(tracked, len(hostNames))
	for _, repo := range tracked {
		assert.False(repo.Key.IsZero(), "repository on %s keeps its resolved identity", repo.PlatformHost)
	}
}
