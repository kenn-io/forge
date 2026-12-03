package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/stacks"
	"go.kenn.io/forge/internal/telemetry"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/federationtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
	"go.kenn.io/forge/platform"
)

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
	assert := assert.New(t)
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
	assert.True(repoRequested.Load())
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

	bgCtx, bgCancel := context.WithCancel(t.Context())
	bgDone := make(chan struct{})
	bgCfg := *spoke.cfg
	bgStartup := startupConfig
	bgStartup.cfg = &bgCfg
	go func() {
		defer close(bgDone)
		runFederationSpokeStartup(bgCtx, bgStartup, srv.ActivateFederationSpoke, srv.SetFederationSpokeUnavailable)
	}()
	t.Cleanup(func() {
		bgCancel()
		<-bgDone
	})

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

	select {
	case <-revocationHit:
	case <-time.After(5 * time.Second):
		require.FailNow("hub did not send background revocation DELETE to removed declared spoke")
	}

	// Local revocation must already be enforced before the outbound notification
	// finishes: the narrowed notice credential cannot access normal routes.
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
		"removed declared spoke must lose route access locally before outbound revocation confirms")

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

	_, done := startInProcessServe(t, cfgPath, true)
	waitForServeHealthz(t, port, done, 5*time.Second)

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
	database := dbtest.Open(t)
	registry, err := platform.NewRegistry()
	require.NoError(err)

	syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	archiveService, err := archive.NewService(database, registry, syncer, syncer, nil, nil)
	require.NoError(err)
	syncer.SetArchiveService(archiveService)

	ref := ghclient.RepoRef{
		Platform: platform.KindGitHub, PlatformHost: "github.com",
		Owner: "acme", Name: "widget", Key: platform.RepositoryIDKey(42),
	}
	syncer.SetStartupRepos([]ghclient.RepoRef{ref})

	// Startup repos are immediately visible to tracked-repo callers, while
	// archive discovery seeding has not run yet.
	assert.Len(syncer.TrackedRepos(), 1)
	var archiveRows int
	require.NoError(database.ReadDB().QueryRowContext(
		t.Context(), "SELECT COUNT(*) FROM forge_archive_repos",
	).Scan(&archiveRows))
	assert.Zero(archiveRows, "SetStartupRepos must not run archive seeding or lifecycle requeue synchronously")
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
