package e2etest

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"go.kenn.io/forge/internal/config"
	dbpkg "go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/fleet"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
	"go.kenn.io/forge/platform"
)

const (
	e2eHubNodeID       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	e2eMemberNodeID    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	e2eDownNodeID      = "cccccccccccccccccccccccccccccccc"
	e2eFederationToken = "dddddddddddddddddddddddddddddddddddddddddddddddd"
)

func bootFleetServer(
	t *testing.T, cfg *config.Config, trusted ...*httptest.Server,
) (*httptest.Server, *dbpkg.DB) {
	t.Helper()
	return bootFleetServerWithNodeID(t, e2eHubNodeID, cfg, trusted...)
}

func bootFleetServerWithNodeID(
	t *testing.T,
	nodeID string,
	cfg *config.Config,
	trusted ...*httptest.Server,
) (*httptest.Server, *dbpkg.DB) {
	t.Helper()
	database := dbtest.Open(t)
	syncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	if cfg == nil {
		cfg = &config.Config{BasePath: "/"}
	}
	if cfg.Tmux.Command == nil {
		cfg.Tmux.Command = []string{"kenn-forge-no-such-tmux"}
	}
	enrollments := activeHubEnrollmentsForTest(
		t, nodeID, cfg.Fleet.BaseURL, cfg.Fleet.Members,
	)
	credentials, err := federationauth.Open(filepath.Join(
		t.TempDir(), "federation-credentials.json",
	))
	require.NoError(t, err)
	require.NoError(t, credentials.StoreInbound(
		e2eHubNodeID, e2eFederationToken,
		federationauth.HubToSpokeScopes(),
	))
	for _, member := range cfg.Fleet.Members {
		require.NoError(t, credentials.StoreOutbound(
			member.NodeID, e2eFederationToken,
			federationauth.HubToSpokeScopes(),
		))
	}
	roots := x509.NewCertPool()
	for _, peer := range trusted {
		require.NotNil(t, peer.Certificate())
		roots.AddCert(peer.Certificate())
	}
	federationClient := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}}
	srv := servertest.New(t, database, syncer, nil, "/", cfg, server.ServerOptions{
		FederationCredentials:              credentials,
		FederationEnrollments:              enrollments,
		FederationSpokeID:                  nodeID,
		FederationHTTPClient:               federationClient,
		WorktreeDir:                        t.TempDir(),
		DisableWorkspaceBackgroundMonitors: true,
		HostCheck: authapi.HostCheckOptions{
			Bind:                 config.HostKey{Host: "127.0.0.1", Port: "8091"},
			AllowLoopbackAnyPort: true,
		},
	})
	t.Cleanup(func() { gracefulShutdown(t, srv) })
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	return ts, database
}

const (
	fleetSnapshotEventuallyTimeout = 6 * time.Second
	fleetSnapshotEventuallyTick    = 25 * time.Millisecond
)

func getJSON(t *testing.T, ts *httptest.Server, path string, out any) {
	t.Helper()
	respReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+path, nil)
	require.NoError(t, err)
	httpClient := ts.Client()
	httpClient.Timeout = 5 * time.Second
	resp, err := httpClient.Do(respReq)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "GET %s", path)
	require.NoError(t, json.NewDecoder(resp.Body).Decode(out))
}

func getRaw(t *testing.T, client *http.Client, url string) (int, string) {
	t.Helper()
	respReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	httpClient := client
	httpClient.Timeout = 5 * time.Second
	resp, err := httpClient.Do(respReq)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func deleteJSON(t *testing.T, client *http.Client, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, url, http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func patchJSON(
	t *testing.T,
	client *http.Client,
	url string,
	body any,
) (int, string) {
	t.Helper()
	require := require.New(t)

	var payload io.Reader = http.NoBody
	if body != nil {
		buf, err := json.Marshal(body)
		require.NoError(err)
		payload = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPatch, url, payload)
	require.NoError(err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	require.NoError(err)
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	require.NoError(err)
	return resp.StatusCode, string(respBody)
}

func TestFleetSnapshotLocalE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	ts, database := bootFleetServer(t, nil)
	ctx := t.Context()

	_, err := database.CreateProject(ctx, dbpkg.CreateProjectInput{
		DisplayName: "widget", LocalPath: t.TempDir() + "/widget", DefaultBranch: "main",
	})
	require.NoError(err)
	repoIdentity := dbpkg.GitHubRepoIdentity("github.com", "acme", "widget")
	repoIdentity.Key = platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget"))
	_, err = reposeed.Seed(ctx, database, repoIdentity)
	require.NoError(err)
	require.NoError(database.InsertWorkspace(ctx, &dbpkg.Workspace{
		ID: "ws-1", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: dbpkg.WorkspaceItemTypePullRequest, ItemNumber: 7,
		GitHeadRef: "feature", WorktreePath: t.TempDir() + "/ws", TmuxSession: "kenn-forge-ws-1",
		Status: "ready",
	}))

	// raw: scoped keys, exact protocolVersion, and NO enriched "hosts"/UUIDs.
	var rawMap map[string]any
	getJSON(t, ts, "/api/v1/snapshot/raw", &rawMap)
	require.EqualValues(federation.ProtocolVersion, rawMap["protocolVersion"])
	require.Equal(string(fleet.NodeID(e2eHubNodeID)), rawMap["nodeID"])
	_, hasHosts := rawMap["hosts"]
	require.False(hasHosts, "raw snapshot must not contain enriched hosts/UUIDs")
	var raw fleet.RawSnapshot
	getJSON(t, ts, "/api/v1/snapshot/raw", &raw)
	require.NotEmpty(raw.Projects)
	require.True(anyProjectScopedPrefix(raw.Projects, "repo:"), "raw projects use repo: scoped keys")
	require.True(anyWorktreeScopedPrefix(raw.Worktrees, "worktree:"), "raw worktrees use worktree: scoped keys")

	// enriched: UUID host id, kind self, seeded worktree present with a UUID id.
	var snap fleet.Snapshot
	getJSON(t, ts, "/api/v1/snapshot", &snap)
	require.NotEmpty(snap.Hosts)
	require.Equal("self", snap.Hosts[0].Kind)
	require.Len(snap.Hosts[0].ID, 36, "host id must be a 36-char UUID")
	require.NotEmpty(snap.Worktrees)
	for _, w := range snap.Worktrees {
		require.Len(w.ID, 36, "worktree id must be a 36-char UUID")
	}

	// The seeded PR workspace (ItemNumber 7) must surface its PR link
	// end-to-end through the enriched HTTP snapshot, not just the adapter
	// unit test: LinkedPRNumber is derived from ItemNumber for PR workspaces.
	var prWorktrees []fleet.WorktreeSummary
	for _, w := range snap.Worktrees {
		if w.LinkedPRNumber != nil {
			prWorktrees = append(prWorktrees, w)
		}
	}
	require.Len(prWorktrees, 1, "exactly one seeded PR workspace worktree")
	require.Equal(7, *prWorktrees[0].LinkedPRNumber, "PR workspace must surface linkedPRNumber=7")
}

func TestFleetSnapshotRetainsWorktreeWithoutRemovedPullMetadataE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	ts, database := bootFleetServer(t, nil)
	ctx := t.Context()
	repoID, err := reposeed.Seed(
		ctx, database, dbpkg.GitHubRepoIdentity("github.com", "acme", "widget"),
	)
	require.NoError(err)
	now := time.Now().UTC().Truncate(time.Second)
	mrID, err := database.UpsertMergeRequest(ctx, &dbpkg.MergeRequest{
		RepoID: repoID, PlatformID: 7001, Number: 7,
		URL: "https://github.com/acme/widget/pull/7", Title: "Removed pull",
		Author: "dev", State: "open", IsDraft: true,
		HeadBranch: "feature", BaseBranch: "main", CIStatus: "failure",
		ReviewDecision: "changes_requested", MergeableState: "dirty",
		Additions: 12, Deletions: 3, CommentCount: 5,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	project, err := database.CreateProject(ctx, dbpkg.CreateProjectInput{
		DisplayName: "widget", LocalPath: filepath.Join(t.TempDir(), "widget"),
		DefaultBranch: "main", RepoID: sql.NullInt64{Int64: repoID, Valid: true},
	})
	require.NoError(err)
	worktreePath := filepath.Join(t.TempDir(), "feature")
	_, err = database.CreateProjectWorktree(ctx, dbpkg.CreateProjectWorktreeInput{
		ProjectID: project.ID, Branch: "feature", Path: worktreePath,
	})
	require.NoError(err)
	worktreeKey := "worktree:" + filepath.Clean(worktreePath)
	require.NoError(database.SetWorktreeLinks(ctx, []dbpkg.WorktreeLink{{
		MergeRequestID: mrID, WorktreeKey: worktreeKey,
		WorktreePath: worktreePath, WorktreeBranch: "feature", LinkedAt: now,
	}}))
	_, err = database.WriteDB().ExecContext(ctx, `
		INSERT INTO forge_archive_items (
			repo_id, item_type, item_number, provider_item_id,
			provider_created_at, provider_updated_at, lifecycle_state
		) VALUES (?, 'merge_request', 7, 'pull-7', ?, ?, 'removed_upstream')`,
		repoID, now, now,
	)
	require.NoError(err)

	var snap fleet.Snapshot
	getJSON(t, ts, "/api/v1/snapshot", &snap)
	worktree := worktreeByScopedKey(snap.Worktrees, worktreeKey)
	require.NotNil(worktree, "local project worktree remains in the fleet snapshot")
	require.Equal("feature", worktree.Branch)
	require.Nil(worktree.LinkedPRNumber)
	require.Nil(worktree.PRTitle)
	require.Nil(worktree.PRState)
	require.Nil(worktree.ChecksStatus)
	require.Nil(worktree.PRReviewDecision)
	require.Nil(worktree.PRMergeable)
	require.Nil(worktree.PRAdditions)
	require.Nil(worktree.PRDeletions)
	require.Nil(worktree.PRCommentCount)
}

func TestFleetSnapshotIssueWorkspaceLinksIssueOnlyE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	ts, database := bootFleetServer(t, nil)
	ctx := t.Context()

	repoIdentity := dbpkg.GitHubRepoIdentity("github.com", "acme", "widget")
	repoIdentity.Key = platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget"))
	repoID, err := reposeed.Seed(ctx, database, repoIdentity)
	require.NoError(err)
	now := time.Now().UTC().Truncate(time.Second)
	_, err = database.UpsertIssue(ctx, &dbpkg.Issue{
		RepoID: repoID, PlatformID: 4200, Number: 42,
		URL: "https://github.com/acme/widget/issues/42", Title: "Investigate flaky test",
		Author: "dev", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	_, err = database.UpsertMergeRequest(ctx, &dbpkg.MergeRequest{
		RepoID: repoID, PlatformID: 9900, Number: 99,
		URL: "https://github.com/acme/widget/pull/99", Title: "Fix flaky test",
		Author: "dev", State: "open", HeadBranch: "fix-flake", BaseBranch: "main",
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)

	associatedPR := 99
	require.NoError(database.InsertWorkspace(ctx, &dbpkg.Workspace{
		ID: "ws-issue", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: dbpkg.WorkspaceItemTypeIssue, ItemNumber: 42,
		AssociatedPRNumber: &associatedPR,
		GitHeadRef:         "kenn-forge/issue-42", WorktreePath: t.TempDir() + "/ws-issue",
		TmuxSession: "kenn-forge-ws-issue", Status: "ready",
	}))

	var snap fleet.Snapshot
	getJSON(t, ts, "/api/v1/snapshot", &snap)

	issueWT := worktreeByLinkedIssue(snap.Worktrees, 42)
	require.NotNil(issueWT, "issue workspace worktree present")
	require.Equal([]int{42}, issueWT.LinkedIssueNumbers)
	require.NotNil(issueWT.LinkedPRNumber, "associated PR number is still linked")
	require.Equal(99, *issueWT.LinkedPRNumber)
	require.NotNil(issueWT.PRTitle)
	require.Equal("Fix flaky test", *issueWT.PRTitle,
		"the associated PR, not the issue, supplies worktree PR details")
	require.NotNil(issueWT.PRState)
	require.Equal("open", *issueWT.PRState)
}

func TestFleetSnapshotFanOutE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	ctx := t.Context()

	// PEER: real server with its own seeded project.
	peerTS, peerDB := bootFleetServerWithNodeID(t, e2eMemberNodeID, nil)
	_, err := peerDB.CreateProject(ctx, dbpkg.CreateProjectInput{
		DisplayName: "peerapp", LocalPath: t.TempDir() + "/peerapp", DefaultBranch: "main",
	})
	require.NoError(err)

	// HUB: real server pointing at the peer + one unreachable peer.
	hubCfg := &config.Config{
		BasePath: "/",
		Fleet: config.Fleet{
			Enabled:     true,
			PeerTimeout: "5s",
			Members: []config.FleetMember{
				{NodeID: e2eMemberNodeID, Name: "peer", BaseURL: peerTS.URL, State: federation.EnrollmentActive},
				{NodeID: e2eDownNodeID, Name: "down", BaseURL: "https://127.0.0.1:1", State: federation.EnrollmentActive}, // refused fast
			},
		},
	}
	hubTS, hubDB := bootFleetServer(t, hubCfg, peerTS)
	_, err = hubDB.CreateProject(ctx, dbpkg.CreateProjectInput{
		DisplayName: "hubapp", LocalPath: t.TempDir() + "/hubapp", DefaultBranch: "main",
	})
	require.NoError(err)

	var snap fleet.Snapshot
	getJSON(t, hubTS, "/api/v1/snapshot?include_peers=true", &snap)

	self := findHost(snap.Hosts, e2eHubNodeID)
	peer := findHost(snap.Hosts, e2eMemberNodeID)
	down := findHost(snap.Hosts, e2eDownNodeID)
	require.NotNil(self, "self host present")
	require.NotNil(peer, "peer host present")
	require.NotNil(down, "unreachable host present")
	require.Equal("self", self.Kind)
	require.True(self.Reachable)
	require.True(peer.Reachable, "reachable peer")
	require.False(down.Reachable, "unreachable peer")
	require.NotNil(down.Error, "unreachable peer must report an error")

	// Hub and peer worktrees coexist with distinct per-host UUIDs.
	var sawHub, sawPeer bool
	for _, w := range snap.Worktrees {
		require.Len(w.ID, 36)
		if w.HostID == fleet.HostID(e2eHubNodeID) {
			sawHub = true
		}
		if w.HostID == fleet.HostID(e2eMemberNodeID) {
			sawPeer = true
		}
	}
	require.True(sawHub, "hub worktree present")
	require.True(sawPeer, "peer worktree merged with distinct host id")
}

func TestFleetWorkspaceCreationRespectsHubPolicy(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	for _, tc := range []struct {
		name    string
		enabled bool
		status  int
	}{
		{"enabled", true, http.StatusAccepted},
		{"disabled", false, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var contacted atomic.Bool
			peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				contacted.Store(true)
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/api/v1/workspaces", r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				_, _ = io.WriteString(w, `{"id":"remote-workspace"}`)
			}))
			t.Cleanup(peer.Close)
			hub, _ := bootFleetServer(t, &config.Config{
				BasePath:   "/",
				Workspaces: config.Workspaces{Enabled: &tc.enabled},
				Fleet: config.Fleet{Enabled: true, Members: []config.FleetMember{
					{NodeID: e2eMemberNodeID, Name: "peer", BaseURL: peer.URL, State: federation.EnrollmentActive},
				}},
			}, peer)
			status, body := postJSON(t, hub.Client(), hub.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces", map[string]any{
				"provider": "github", "platform_host": "github.com", "owner": "acme", "name": "widget", "mr_number": 1,
			})
			assert.Equal(t, tc.status, status, body)
			assert.Equal(t, tc.enabled, contacted.Load())
		})
	}
}

func TestFleetDisabledBlocksRemoteSnapshotAndProxyE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	var peerCalls int
	var peerCallsMu sync.Mutex
	peerTS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peerCallsMu.Lock()
		peerCalls++
		peerCallsMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(
			`{"protocolVersion":3,"nodeID":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","host":{"hostname":"peer","platform":"linux"}}`,
		))
	}))
	t.Cleanup(peerTS.Close)

	hubCfg := &config.Config{
		BasePath: "/",
		DataDir:  t.TempDir(),
		Fleet: config.Fleet{
			Enabled:     false,
			PeerTimeout: "10ms",
			Members: []config.FleetMember{
				{NodeID: e2eMemberNodeID, Name: "peer", BaseURL: peerTS.URL, State: federation.EnrollmentActive},
			},
		},
	}
	hubTS, hubDB := bootFleetServer(t, hubCfg, peerTS)
	_, err := hubDB.CreateProject(ctx, dbpkg.CreateProjectInput{
		DisplayName: "hubapp", LocalPath: t.TempDir() + "/hubapp", DefaultBranch: "main",
	})
	require.NoError(err)

	var snap fleet.Snapshot
	getJSON(t, hubTS, "/api/v1/snapshot?include_peers=true", &snap)
	require.NotNil(findHost(snap.Hosts, e2eHubNodeID), "self host remains visible")
	assert.Nil(findHost(snap.Hosts, e2eMemberNodeID), "disabled federation hides configured member")
	peerCallsMu.Lock()
	assert.Equal(0, peerCalls, "disabled federation must not fan out to peers")
	peerCallsMu.Unlock()

	status, body := getRaw(
		t, hubTS.Client(),
		hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces",
	)
	assert.Equal(http.StatusNotFound, status)
	assert.Contains(body, `"code":"notFound"`)
	assert.Contains(body, `"hostKey":"`+e2eMemberNodeID+`"`)
	peerCallsMu.Lock()
	assert.Equal(0, peerCalls, "disabled remote proxy must not call peers")
	peerCallsMu.Unlock()

	status, body = getRaw(
		t, hubTS.Client(),
		hubTS.URL+"/api/v1/fleet/hosts/self/workspaces",
	)
	assert.Equal(http.StatusOK, status)
	assert.NotContains(body, "fleet host not found")
}

func TestFleetSnapshotLiveTmuxEnrichmentE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	fakeTmux := writeFleetSnapshotFakeTmux(t)
	cfg := &config.Config{
		BasePath: "/",
		Tmux: config.Tmux{
			Command: []string{fakeTmux},
		},
	}
	ts, database := bootFleetServer(t, cfg)
	ctx := t.Context()
	createdAt := time.Date(2026, 5, 31, 9, 0, 0, 0, time.UTC)
	worktreePath := filepath.Join(t.TempDir(), "ws")

	require.NoError(database.InsertWorkspace(ctx, &dbpkg.Workspace{
		ID: "ws-live", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: dbpkg.WorkspaceItemTypePullRequest, ItemNumber: 7,
		GitHeadRef: "feature", WorktreePath: worktreePath,
		TmuxSession: "kenn-forge-main", Status: "ready",
		CreatedAt: createdAt,
	}))
	require.NoError(database.UpsertWorkspaceRuntimeSession(ctx, &dbpkg.WorkspaceRuntimeSession{
		WorkspaceID: "ws-live",
		SessionKey:  "ws-live_codex",
		TargetKey:   "codex",
		Label:       "codex",
		Kind:        "agent",
		Scope:       "session",
		TmuxSession: "kenn-forge-agent",
		CreatedAt:   createdAt,
	}))

	var raw fleet.RawSnapshot
	require.Eventually(func() bool {
		getJSON(t, ts, "/api/v1/snapshot/raw", &raw)
		return raw.Host.TmuxLastPolledAt != ""
	}, fleetSnapshotEventuallyTimeout, fleetSnapshotEventuallyTick)

	require.Len(raw.Host.TmuxSessions, 3)
	main := rawTmuxByName(raw.Host.TmuxSessions, "kenn-forge-main")
	require.NotNil(main)
	require.True(main.Managed)
	require.Equal("session:ws-live:main", main.SessionScopedKey)
	require.Equal(1, main.WindowCount)
	require.Len(main.Windows, 1)

	runtimeScopedKey := "session:ws-live_codex"
	agent := rawTmuxByName(raw.Host.TmuxSessions, "kenn-forge-agent")
	require.NotNil(agent)
	require.True(agent.Managed)
	require.Equal(runtimeScopedKey, agent.SessionScopedKey)
	require.NotNil(rawSessionByScopedKey(raw.Sessions, runtimeScopedKey))

	personal := rawTmuxByName(raw.Host.TmuxSessions, "personal")
	require.NotNil(personal)
	require.False(personal.Managed)
	require.Equal(2, personal.WindowCount)
	require.Empty(personal.Windows)

	var snap fleet.Snapshot
	getJSON(t, ts, "/api/v1/snapshot", &snap)
	require.NotEmpty(snap.Hosts)
	host := &snap.Hosts[0]
	require.Equal("self", host.Kind)
	require.NotNil(host.TmuxLastPolledAt)
	require.Len(host.TmuxSessions, 3)
	require.NotNil(summarySessionByScopedKey(snap.Sessions, runtimeScopedKey))
}

func TestFleetSnapshotProjectWorktreeRuntimeE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	fakeTmux := writeFleetSnapshotProjectRuntimeTmux(t)
	cfg := &config.Config{
		BasePath: "/",
		Tmux: config.Tmux{
			Command: []string{fakeTmux},
		},
	}
	ts, database := bootFleetServer(t, cfg)
	ctx := t.Context()
	projectPath := filepath.Join(t.TempDir(), "app")
	worktreePath := filepath.Join(t.TempDir(), "app-runtime")
	createdAt := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)

	project, err := database.CreateProject(ctx, dbpkg.CreateProjectInput{
		DisplayName: "app", LocalPath: projectPath, DefaultBranch: "main",
	})
	require.NoError(err)
	worktree, err := database.CreateProjectWorktree(ctx, dbpkg.CreateProjectWorktreeInput{
		ProjectID: project.ID,
		Branch:    "runtime",
		Path:      worktreePath,
	})
	require.NoError(err)
	require.NoError(database.UpsertProjectWorktreeTmuxSession(
		ctx,
		&dbpkg.ProjectWorktreeTmuxSession{
			WorktreeID:  worktree.ID,
			SessionKey:  "wt_codex",
			SessionName: "kenn-forge-project-worktree-agent",
			TargetKey:   "codex",
			CreatedAt:   createdAt,
		},
	))

	var raw fleet.RawSnapshot
	require.Eventually(func() bool {
		getJSON(t, ts, "/api/v1/snapshot/raw", &raw)
		return raw.Host.TmuxLastPolledAt != "" &&
			rawTmuxByName(raw.Host.TmuxSessions, "kenn-forge-project-worktree-agent") != nil
	}, fleetSnapshotEventuallyTimeout, fleetSnapshotEventuallyTick)

	worktreeAbs, err := filepath.Abs(worktreePath)
	require.NoError(err)
	wtKey := "worktree:" + filepath.Clean(worktreeAbs)
	sessionScopedKey := "session:wt_codex"
	session := rawSessionByScopedKey(raw.Sessions, sessionScopedKey)
	require.NotNil(session)
	require.Equal(wtKey, session.WorktreeKey)
	require.Equal("agent", session.RuntimeKind)

	tmuxInfo := rawTmuxByName(raw.Host.TmuxSessions, "kenn-forge-project-worktree-agent")
	require.NotNil(tmuxInfo)
	require.True(tmuxInfo.Managed)
	require.Equal(wtKey, tmuxInfo.WorktreeKey)
	require.Equal(sessionScopedKey, tmuxInfo.SessionScopedKey)

	var snap fleet.Snapshot
	getJSON(t, ts, "/api/v1/snapshot", &snap)
	require.NotNil(summarySessionByScopedKey(snap.Sessions, sessionScopedKey))
}

func TestFleetSnapshotLocalWorkspaceProjectIdentityE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	ts, database := bootFleetServer(t, nil)
	ctx := t.Context()
	projectPath := filepath.Join(t.TempDir(), "site")
	project, err := database.CreateProject(ctx, dbpkg.CreateProjectInput{
		DisplayName: "site", LocalPath: projectPath, DefaultBranch: "main",
	})
	require.NoError(err)
	require.NoError(database.InsertWorkspace(ctx, &dbpkg.Workspace{
		ID: "local-site", ProjectID: project.ID, RepoName: "site", ItemType: dbpkg.WorkspaceItemTypeAdHoc,
		ItemKey: "feature", GitHeadRef: "feature", WorktreePath: filepath.Join(t.TempDir(), "worktree"), Status: "ready", CreatedAt: time.Now().UTC(),
	}))
	var snapshot fleet.Snapshot
	getJSON(t, ts, "/api/v1/snapshot", &snapshot)
	require.Len(snapshot.Workspaces, 1)
	require.Equal(project.ID, snapshot.Workspaces[0].ProjectID)
	require.Equal(projectPath, snapshot.Workspaces[0].ProjectPath)
	var response struct {
		ProjectID   string `json:"project_id"`
		ProjectPath string `json:"project_path"`
	}
	getJSON(t, ts, "/api/v1/workspaces/local-site", &response)
	require.Equal(project.ID, response.ProjectID)
	require.Equal(projectPath, response.ProjectPath)
}

func TestFleetSnapshotEmptyTmuxServerE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	fakeTmux := writeFleetSnapshotNoServerTmux(t)
	cfg := &config.Config{
		BasePath: "/",
		Tmux: config.Tmux{
			Command: []string{fakeTmux},
		},
	}
	ts, database := bootFleetServer(t, cfg)
	ctx := t.Context()
	require.NoError(database.InsertWorkspace(ctx, &dbpkg.Workspace{
		ID: "ws-empty", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: dbpkg.WorkspaceItemTypePullRequest, ItemNumber: 8,
		GitHeadRef: "feature", WorktreePath: filepath.Join(t.TempDir(), "ws"),
		TmuxSession: "missing-main", Status: "ready",
		CreatedAt: time.Date(2026, 5, 31, 9, 0, 0, 0, time.UTC),
	}))

	var raw fleet.RawSnapshot
	require.Eventually(func() bool {
		getJSON(t, ts, "/api/v1/snapshot/raw", &raw)
		return raw.Host.TmuxLastPolledAt != "" && raw.Host.TmuxProbeError == ""
	}, fleetSnapshotEventuallyTimeout, fleetSnapshotEventuallyTick)

	require.Empty(raw.Host.TmuxProbeError)
	require.Empty(raw.Host.TmuxSessions)
	main := rawSessionByScopedKey(raw.Sessions, "session:ws-empty:main")
	require.NotNil(main)
	require.Equal("running", main.Status)

	var snap fleet.Snapshot
	getJSON(t, ts, "/api/v1/snapshot", &snap)
	require.NotEmpty(snap.Hosts)
	host := snap.Hosts[0]
	require.NotNil(host.TmuxLastPolledAt)
	require.Empty(host.TmuxProbeError)
	require.Nil(diagnosticByCode(host.Diagnostics, "tmuxProbeFailed"))
}

func TestFleetSnapshotTmuxProbeFailureE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	fakeTmux := writeFleetSnapshotFailingTmux(t)
	cfg := &config.Config{
		BasePath: "/",
		Tmux: config.Tmux{
			Command: []string{fakeTmux},
		},
	}
	ts, database := bootFleetServer(t, cfg)
	ctx := t.Context()
	require.NoError(database.InsertWorkspace(ctx, &dbpkg.Workspace{
		ID: "ws-failed", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: dbpkg.WorkspaceItemTypePullRequest, ItemNumber: 9,
		GitHeadRef: "feature", WorktreePath: filepath.Join(t.TempDir(), "ws"),
		TmuxSession: "unprobed-main", Status: "ready",
		CreatedAt: time.Date(2026, 5, 31, 9, 0, 0, 0, time.UTC),
	}))

	var raw fleet.RawSnapshot
	require.Eventually(func() bool {
		getJSON(t, ts, "/api/v1/snapshot/raw", &raw)
		return raw.Host.TmuxProbeError != ""
	}, fleetSnapshotEventuallyTimeout, fleetSnapshotEventuallyTick)

	require.Empty(raw.Host.TmuxLastPolledAt)
	require.Empty(raw.Host.TmuxSessions)
	main := rawSessionByScopedKey(raw.Sessions, "session:ws-failed:main")
	require.NotNil(main)
	require.Equal("running", main.Status)

	var snap fleet.Snapshot
	getJSON(t, ts, "/api/v1/snapshot", &snap)
	require.NotEmpty(snap.Hosts)
	host := snap.Hosts[0]
	require.Empty(host.TmuxLastPolledAt)
	require.NotEmpty(host.TmuxProbeError)
	diag := diagnosticByCode(host.Diagnostics, "tmuxProbeFailed")
	require.NotNil(diag)
	require.Empty(diag.BlocksOperations)
}

func writeFleetSnapshotFakeTmux(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tmux")
	script := `#!/bin/sh
cmd="$1"
shift
case "$cmd" in
  list-sessions)
    case "$*" in
      *session_created*)
        printf '1717150000\t1\tkenn-forge-main\n'
        printf '1717150000\t1\tkenn-forge-agent\n'
        printf '1717150000\t2\tpersonal\n'
        ;;
      *)
        printf 'kenn-forge-main\n'
        printf 'kenn-forge-agent\n'
        printf 'personal\n'
        ;;
    esac
    ;;
  list-windows)
    printf 'kenn-forge-main\t@1\t0\tmain\t1717150100\n'
    printf 'kenn-forge-agent\t@2\t0\tagent\t1717150200\n'
    printf 'personal\t@3\t0\tprivate\t1717150300\n'
    printf 'personal\t@4\t1\tlogs\t1717150400\n'
    ;;
  list-panes)
    printf 'kenn-forge-agent\t1717150200\t100\tcodex\n'
    ;;
  has-session|show-options|kill-session)
    exit 0
    ;;
  -V)
    printf 'tmux 3.4\n'
    ;;
esac
exit 0
`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

func writeFleetSnapshotProjectRuntimeTmux(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tmux")
	script := `#!/bin/sh
cmd="$1"
shift
case "$cmd" in
  list-sessions)
    case "$*" in
      *session_created*)
        printf '1717243200\t1\tkenn-forge-project-worktree-agent\n'
        ;;
      *)
        printf 'kenn-forge-project-worktree-agent\n'
        ;;
    esac
    ;;
  list-windows)
    printf 'kenn-forge-project-worktree-agent\t@1\t0\tagent\t1717243260\n'
    ;;
  list-panes)
    printf 'kenn-forge-project-worktree-agent\t1717243260\t100\tcodex\n'
    ;;
  has-session|show-options|kill-session)
    exit 0
    ;;
  -V)
    printf 'tmux 3.4\n'
    ;;
esac
exit 0
`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

func writeFleetSnapshotNoServerTmux(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tmux")
	script := `#!/bin/sh
cmd="$1"
case "$cmd" in
  list-sessions|list-windows)
    echo "no server running on /tmp/tmux-1000/default" >&2
    exit 1
    ;;
  list-panes)
    exit 0
    ;;
  has-session|show-options|kill-session)
    exit 0
    ;;
  -V|--version)
    printf 'tmux 3.4\n'
    ;;
esac
exit 0
`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

func writeFleetSnapshotFailingTmux(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tmux")
	script := `#!/bin/sh
cmd="$1"
case "$cmd" in
  list-sessions|list-windows|list-panes)
    echo "tmux permission denied" >&2
    exit 2
    ;;
  has-session|show-options|kill-session)
    exit 0
    ;;
  -V|--version)
    printf 'tmux 3.4\n'
    ;;
esac
exit 0
`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

func TestFleetOperationProxyRoutesMutationsToPeerE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)

	type observedRequest struct {
		Method string
		Path   string
		Query  string
		Body   string
	}
	var observedMu sync.Mutex
	var observed []observedRequest
	var handlerErrors []string
	recordHandlerError := func(msg string) {
		observedMu.Lock()
		defer observedMu.Unlock()
		handlerErrors = append(handlerErrors, msg)
	}

	peerMux := http.NewServeMux()
	peerMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			recordHandlerError("read body: " + err.Error())
			http.Error(w, "read body", http.StatusInternalServerError)
			return
		}
		observedMu.Lock()
		observed = append(observed, observedRequest{
			Method: r.Method,
			Path:   r.URL.Path,
			Query:  r.URL.RawQuery,
			Body:   string(body),
		})
		observedMu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/workspaces":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"workspaces":[{"id":"peer-ws","status":"ready"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/workspaces":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"peer-ws","status":"queued"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/workspaces/peer-ws":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"peer-ws","status":"ready"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/workspaces/peer-ws/retry":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"peer-ws","status":"creating"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/workspaces/peer-ws/refresh":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"peer-ws","status":"ready","refreshed":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/workspaces/peer-ws/runtime":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"launch_targets":[],"sessions":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/workspaces/peer-ws/runtime/sessions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"key":"peer-ws:helper","workspace_id":"peer-ws","target_key":"helper"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/workspaces/peer-ws/runtime/sessions/sess-1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"key":"sess-1","workspace_id":"peer-ws","label":"renamed"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/workspaces/peer-ws/runtime/sessions/sess-1":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/prj-peer/worktrees/wtr-peer/runtime":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"launch_targets":[],"sessions":[],"shell_session":null}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/prj-peer/worktrees/wtr-peer/runtime/shell":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"key":"shell-peer","project_id":"prj-peer","worktree_id":"wtr-peer","target_key":"plain_shell"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/prj-peer/worktrees/wtr-peer/runtime/sessions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"key":"agent-peer","project_id":"prj-peer","worktree_id":"wtr-peer","target_key":"helper"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/projects/prj-peer/worktrees/wtr-peer/runtime/sessions/agent-peer":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/workspaces/peer-ws":
			if r.URL.RawQuery != "force=true" {
				recordHandlerError("delete workspace query: " + r.URL.RawQuery)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	peerTS := httptest.NewTLSServer(peerMux)
	t.Cleanup(peerTS.Close)

	hubCfg := &config.Config{
		BasePath: "/",
		Fleet: config.Fleet{
			Enabled: true,
			// PeerTimeout is the read fan-out budget. Drive mutations
			// deliberately forward the caller's request context instead
			// of reusing this short read timeout.
			PeerTimeout: "1ns",
			Members: []config.FleetMember{
				{NodeID: e2eMemberNodeID, Name: "peer", BaseURL: peerTS.URL, State: federation.EnrollmentActive},
			},
		},
	}
	hubTS, _ := bootFleetServer(t, hubCfg, peerTS)

	status, body := getRaw(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces")
	assert.Equal(http.StatusOK, status)
	require.JSONEq(`{"workspaces":[{"id":"peer-ws","status":"ready"}]}`, body)

	status, body = getRaw(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces/peer-ws")
	assert.Equal(http.StatusOK, status)
	require.JSONEq(`{"id":"peer-ws","status":"ready"}`, body)

	status, body = postJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces/peer-ws/retry", nil)
	assert.Equal(http.StatusAccepted, status)
	require.JSONEq(`{"id":"peer-ws","status":"creating"}`, body)

	status, body = postJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces/peer-ws/refresh", nil)
	assert.Equal(http.StatusOK, status)
	require.JSONEq(`{"id":"peer-ws","status":"ready","refreshed":true}`, body)

	status, body = getRaw(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces/peer-ws/runtime")
	assert.Equal(http.StatusOK, status)
	require.JSONEq(`{"launch_targets":[],"sessions":[]}`, body)

	status, body = postJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces", map[string]any{
		"platform_host": "github.com",
		"owner":         "acme",
		"name":          "widget",
		"mr_number":     7,
	})
	assert.Equal(http.StatusAccepted, status)
	require.JSONEq(`{"id":"peer-ws","status":"queued"}`, body)

	status, body = postJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces/peer-ws/runtime/sessions", map[string]any{
		"target_key": "helper",
	})
	assert.Equal(http.StatusOK, status)
	require.JSONEq(`{"key":"peer-ws:helper","workspace_id":"peer-ws","target_key":"helper"}`, body)

	status, body = patchJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces/peer-ws/runtime/sessions/sess-1", map[string]any{
		"label": "renamed",
	})
	assert.Equal(http.StatusOK, status)
	require.JSONEq(`{"key":"sess-1","workspace_id":"peer-ws","label":"renamed"}`, body)

	status, body = deleteJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces/peer-ws/runtime/sessions/sess-1")
	assert.Equal(http.StatusNoContent, status)
	assert.Empty(body)

	status, body = getRaw(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/projects/prj-peer/worktrees/wtr-peer/runtime")
	assert.Equal(http.StatusOK, status)
	require.JSONEq(`{"launch_targets":[],"sessions":[],"shell_session":null}`, body)

	status, body = postJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/projects/prj-peer/worktrees/wtr-peer/runtime/shell", nil)
	assert.Equal(http.StatusOK, status)
	require.JSONEq(`{"key":"shell-peer","project_id":"prj-peer","worktree_id":"wtr-peer","target_key":"plain_shell"}`, body)

	status, body = postJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/projects/prj-peer/worktrees/wtr-peer/runtime/sessions", map[string]any{
		"target_key": "helper",
	})
	assert.Equal(http.StatusOK, status)
	require.JSONEq(`{"key":"agent-peer","project_id":"prj-peer","worktree_id":"wtr-peer","target_key":"helper"}`, body)

	status, body = deleteJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/projects/prj-peer/worktrees/wtr-peer/runtime/sessions/agent-peer")
	assert.Equal(http.StatusNoContent, status)
	assert.Empty(body)

	status, body = deleteJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces/peer-ws?force=true")
	assert.Equal(http.StatusNoContent, status)
	assert.Empty(body)

	observedMu.Lock()
	got := append([]observedRequest(nil), observed...)
	gotHandlerErrors := append([]string(nil), handlerErrors...)
	observedMu.Unlock()
	assert.Empty(gotHandlerErrors)
	require.Len(got, 14)
	assert.Equal(http.MethodGet, got[0].Method)
	assert.Equal("/api/v1/workspaces", got[0].Path)
	assert.Equal("/api/v1/workspaces/peer-ws", got[1].Path)
	assert.Equal("/api/v1/workspaces/peer-ws/retry", got[2].Path)
	assert.Equal("/api/v1/workspaces/peer-ws/refresh", got[3].Path)
	assert.Equal("/api/v1/workspaces/peer-ws/runtime", got[4].Path)
	assert.Equal(http.MethodPost, got[5].Method)
	assert.Equal("/api/v1/workspaces", got[5].Path)
	require.JSONEq(`{"platform_host":"github.com","owner":"acme","name":"widget","mr_number":7}`, got[5].Body)
	assert.Equal("/api/v1/workspaces/peer-ws/runtime/sessions", got[6].Path)
	require.JSONEq(`{"target_key":"helper"}`, got[6].Body)
	assert.Equal(http.MethodPatch, got[7].Method)
	assert.Equal("/api/v1/workspaces/peer-ws/runtime/sessions/sess-1", got[7].Path)
	require.JSONEq(`{"label":"renamed"}`, got[7].Body)
	assert.Equal("/api/v1/workspaces/peer-ws/runtime/sessions/sess-1", got[8].Path)
	assert.Equal(http.MethodGet, got[9].Method)
	assert.Equal("/api/v1/projects/prj-peer/worktrees/wtr-peer/runtime", got[9].Path)
	assert.Equal("/api/v1/projects/prj-peer/worktrees/wtr-peer/runtime/shell", got[10].Path)
	assert.Equal("/api/v1/projects/prj-peer/worktrees/wtr-peer/runtime/sessions", got[11].Path)
	require.JSONEq(`{"target_key":"helper"}`, got[11].Body)
	assert.Equal("/api/v1/projects/prj-peer/worktrees/wtr-peer/runtime/sessions/agent-peer", got[12].Path)
	assert.Equal("/api/v1/workspaces/peer-ws", got[13].Path)
	assert.Equal("force=true", got[13].Query)
}

func TestFleetOperationProxyUnknownHostE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	hubCfg := &config.Config{
		BasePath: "/",
		Fleet: config.Fleet{
			Enabled: true,
		},
	}
	hubTS, _ := bootFleetServer(t, hubCfg)

	status, body := postJSON(t, hubTS.Client(), hubTS.URL+"/api/v1/fleet/hosts/missing/workspaces", map[string]any{})
	require.Equal(t, http.StatusNotFound, status)
	require.Contains(t, body, `"code":"notFound"`)
	require.Contains(t, body, `"hostKey":"missing"`)
}

func TestFleetOperationProxyPeerDispatchFailureE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	// Keep the peer port reserved while forcing a transport failure. Closing
	// the listener first lets a later test server reuse its address.
	peerTS := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(peerTS.Close)
	peerURL := peerTS.URL

	hubCfg := &config.Config{
		BasePath: "/",
		Fleet: config.Fleet{
			Enabled: true,
			Members: []config.FleetMember{
				{NodeID: e2eMemberNodeID, Name: "peer", BaseURL: peerURL, State: federation.EnrollmentActive},
			},
		},
	}
	hubTS, _ := bootFleetServer(t, hubCfg, peerTS)

	status, body := postJSON(
		t,
		hubTS.Client(),
		hubTS.URL+"/api/v1/fleet/hosts/"+e2eMemberNodeID+"/workspaces",
		map[string]any{},
	)
	require.Equal(t, http.StatusBadGateway, status)
	problem := decodeFleetProblem(t, body)
	assert.Equal(http.StatusBadGateway, problem.Status)
	assert.Equal("upstreamError", problem.Code)
	assert.Contains(problem.Detail, "fleet peer request failed")
	assert.Equal(e2eMemberNodeID, problem.Details["hostKey"])
}

func TestFleetOperationProxyRoutesSelfNestedOwnerE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hubCfg := &config.Config{
		BasePath: "/",
		Fleet: config.Fleet{
			Enabled: true,
		},
	}
	hubTS, database := bootFleetServer(t, hubCfg)
	ctx := t.Context()

	repoID, err := reposeed.Seed(ctx, database, dbpkg.RepoIdentity{
		Platform:     "gitlab",
		PlatformHost: "gitlab.com",
		Key:          platform.RepositoryIDKey(7007),
		Owner:        "group/subgroup",
		Name:         "widget",
	})
	require.NoError(err)
	now := time.Now().UTC().Truncate(time.Second)
	_, err = database.UpsertIssue(ctx, &dbpkg.Issue{
		RepoID: repoID, PlatformID: 7007, Number: 7,
		URL: "https://gitlab.com/group/subgroup/widget/-/issues/7", Title: "Nested owner issue", Author: "dev",
		State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	require.NoError(database.InsertWorkspace(ctx, &dbpkg.Workspace{
		ID: "ws-nested-issue", Platform: "gitlab", PlatformHost: "gitlab.com",
		RepoOwner: "group/subgroup", RepoName: "widget",
		ItemType: dbpkg.WorkspaceItemTypeIssue, ItemNumber: 7,
		GitHeadRef: "kenn-forge/issue-7", WorktreePath: t.TempDir() + "/ws-nested",
		TmuxSession: "kenn-forge-ws-nested", Status: "ready",
	}))

	status, body := postJSON(
		t,
		hubTS.Client(),
		hubTS.URL+"/api/v1/fleet/hosts/self/host/gitlab.com/issues/gitlab/group%2Fsubgroup/widget/7/workspace",
		map[string]any{},
	)
	require.Equal(http.StatusAccepted, status, body)

	var got struct {
		ID        string `json:"id"`
		RepoOwner string `json:"repo_owner"`
		RepoName  string `json:"repo_name"`
		ItemType  string `json:"item_type"`
	}
	require.NoError(json.Unmarshal([]byte(body), &got))
	assert.Equal("ws-nested-issue", got.ID)
	assert.Equal("group/subgroup", got.RepoOwner)
	assert.Equal("widget", got.RepoName)
	assert.Equal(dbpkg.WorkspaceItemTypeIssue, got.ItemType)
}

func TestFleetTerminalWebSocketProxyE2E(t *testing.T) { //nolint:paralleltest // swaps the otel global tracer provider and propagator
	assert := assert.New(t)
	require := require.New(t)
	recorder := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{},
	))
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		otel.SetTextMapPropagator(prevProp)
	})

	var handlerMu sync.Mutex
	var handlerErrors []string
	recordHandlerError := func(msg string) {
		handlerMu.Lock()
		defer handlerMu.Unlock()
		handlerErrors = append(handlerErrors, msg)
	}

	// A session can replay its last 64 KiB in one message before live output.
	replay := bytes.Repeat([]byte("x"), 64<<10)
	peerMux := http.NewServeMux()
	peerMux.HandleFunc("/ws/v1/workspaces/ws-1/runtime/sessions/sess-1/terminal", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cols") != "80" || r.URL.Query().Get("rows") != "24" {
			recordHandlerError("terminal query: " + r.URL.RawQuery)
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			InsecureSkipVerify: true,
		})
		if err != nil {
			recordHandlerError("accept websocket: " + err.Error())
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "peer done")

		if err := conn.Write(r.Context(), websocket.MessageBinary, replay); err != nil {
			recordHandlerError("write replay: " + err.Error())
			return
		}
		typ, data, err := conn.Read(r.Context())
		if err != nil {
			recordHandlerError("read websocket: " + err.Error())
			return
		}
		if typ != websocket.MessageBinary {
			recordHandlerError("message type: " + typ.String())
		}
		if err := conn.Write(r.Context(), websocket.MessageBinary, append([]byte("peer:"), data...)); err != nil {
			recordHandlerError("write websocket: " + err.Error())
		}
	})
	peerTS := httptest.NewTLSServer(peerMux)
	t.Cleanup(peerTS.Close)

	hubCfg := &config.Config{
		BasePath: "/",
		Fleet: config.Fleet{
			Enabled: true,
			Members: []config.FleetMember{
				{NodeID: e2eMemberNodeID, Name: "peer", BaseURL: peerTS.URL, State: federation.EnrollmentActive},
			},
		},
	}
	hubTS, _ := bootFleetServer(t, hubCfg, peerTS)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(hubTS.URL, "http") +
		"/ws/v1/fleet/hosts/" + e2eMemberNodeID + "/workspaces/ws-1/runtime/sessions/sess-1/terminal" +
		"?cols=80&rows=24" +
		"&traceparent=00-11111111111111111111111111111111-2222222222222222-01" +
		"&baggage=interaction%3Dworkspace-switch%2Chost.key%3D" + e2eMemberNodeID
	conn, wsHTTPResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: hubTS.Client()})
	if wsHTTPResp != nil {
		t.Cleanup(func() {
			if wsHTTPResp != nil && wsHTTPResp.Body != nil {
				_ = wsHTTPResp.Body.Close()
			}
		})
	}
	require.NoError(err)
	defer conn.Close(websocket.StatusNormalClosure, "test done")

	conn.SetReadLimit(int64(len(replay)))
	typ, data, err := conn.Read(ctx)
	require.NoError(err)
	require.Equal(websocket.MessageBinary, typ)
	require.Equal(replay, data)

	require.NoError(conn.Write(ctx, websocket.MessageBinary, []byte("ping")))
	typ, data, err = conn.Read(ctx)
	require.NoError(err)
	require.Equal(websocket.MessageBinary, typ)
	require.Equal("peer:ping", string(data))

	var attachSpan sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		if span.Name() == "terminal.attach" {
			attachSpan = span
		}
	}
	require.NotNil(attachSpan, "bounded attach span must end before the websocket bridge")
	assert.Equal("11111111111111111111111111111111", attachSpan.SpanContext().TraceID().String())
	assert.Equal("2222222222222222", attachSpan.Parent().SpanID().String())
	attrs := map[string]string{}
	for _, kv := range attachSpan.Attributes() {
		attrs[string(kv.Key)] = kv.Value.AsString()
	}
	assert.Equal(e2eMemberNodeID, attrs["host.key"])

	handlerMu.Lock()
	gotHandlerErrors := append([]string(nil), handlerErrors...)
	handlerMu.Unlock()
	assert.Empty(gotHandlerErrors)
}

func TestFleetTerminalWebSocketProxyPeerDialFailureE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	peerTS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "websocket unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(peerTS.Close)

	hubCfg := &config.Config{
		BasePath: "/",
		Fleet: config.Fleet{
			Enabled: true,
			Members: []config.FleetMember{
				{NodeID: e2eMemberNodeID, Name: "peer", BaseURL: peerTS.URL, State: federation.EnrollmentActive},
			},
		},
	}
	hubTS, _ := bootFleetServer(t, hubCfg, peerTS)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(hubTS.URL, "http") +
		"/ws/v1/fleet/hosts/" + e2eMemberNodeID + "/workspaces/ws-1/runtime/sessions/sess-1/terminal"
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: hubTS.Client()})
	require.Error(err)
	require.Nil(conn)
	require.NotNil(resp)
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	require.NoError(readErr)

	require.Equal(http.StatusBadGateway, resp.StatusCode)
	problem := decodeFleetProblem(t, string(body))
	assert.Equal(http.StatusBadGateway, problem.Status)
	assert.Equal("upstreamError", problem.Code)
	assert.Contains(problem.Detail, "fleet peer websocket failed")
	assert.Equal(e2eMemberNodeID, problem.Details["hostKey"])
}

type fleetProblemBody struct {
	Status  int            `json:"status"`
	Code    string         `json:"code"`
	Detail  string         `json:"detail"`
	Details map[string]any `json:"details"`
}

func decodeFleetProblem(t *testing.T, body string) fleetProblemBody {
	t.Helper()
	var problem fleetProblemBody
	require.NoError(t, json.Unmarshal([]byte(body), &problem), body)
	return problem
}

func anyProjectScopedPrefix(ps []fleet.RawProject, prefix string) bool {
	for _, p := range ps {
		if len(p.ScopedKey) >= len(prefix) && p.ScopedKey[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

func anyWorktreeScopedPrefix(ws []fleet.RawWorktree, prefix string) bool {
	for _, w := range ws {
		if len(w.ScopedKey) >= len(prefix) && w.ScopedKey[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

func findHost(hosts []fleet.HostSummary, configKey string) *fleet.HostSummary {
	for i := range hosts {
		if hosts[i].ConfigKey == configKey {
			return &hosts[i]
		}
	}
	return nil
}

func rawTmuxByName(
	sessions []fleet.TmuxSessionInfo,
	name string,
) *fleet.TmuxSessionInfo {
	for i := range sessions {
		if sessions[i].Name == name {
			return &sessions[i]
		}
	}
	return nil
}

func rawSessionByScopedKey(
	sessions []fleet.RawSession,
	scopedKey string,
) *fleet.RawSession {
	for i := range sessions {
		if sessions[i].ScopedKey == scopedKey {
			return &sessions[i]
		}
	}
	return nil
}

func summarySessionByScopedKey(
	sessions []fleet.SessionSummary,
	scopedKey string,
) *fleet.SessionSummary {
	for i := range sessions {
		if sessions[i].ScopedKey == scopedKey {
			return &sessions[i]
		}
	}
	return nil
}

func diagnosticByCode(
	diagnostics []fleet.HostDiagnostic,
	code string,
) *fleet.HostDiagnostic {
	for i := range diagnostics {
		if diagnostics[i].Code == code {
			return &diagnostics[i]
		}
	}
	return nil
}

func worktreeByLinkedPR(ws []fleet.WorktreeSummary, pr int) *fleet.WorktreeSummary {
	for i := range ws {
		if ws[i].LinkedPRNumber != nil && *ws[i].LinkedPRNumber == pr {
			return &ws[i]
		}
	}
	return nil
}

func worktreeByLinkedIssue(ws []fleet.WorktreeSummary, issue int) *fleet.WorktreeSummary {
	for i := range ws {
		if slices.Contains(ws[i].LinkedIssueNumbers, issue) {
			return &ws[i]
		}
	}
	return nil
}

func worktreeByScopedKey(ws []fleet.WorktreeSummary, key string) *fleet.WorktreeSummary {
	for i := range ws {
		if ws[i].ScopedKey == key {
			return &ws[i]
		}
	}
	return nil
}

// TestFleetSnapshotDraftFoldE2E drives the draft-fold adapter rule through
// the real HTTP snapshot: an OPEN draft PR folds into prState "draft", but a
// CLOSED draft PR must keep its terminal state ("closed") rather than report
// "draft". Both come from the same worktreeFromWorkspace path, so this guards
// the conditional end-to-end, not just at the adapter unit boundary.
func TestFleetSnapshotDraftFoldE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	ts, database := bootFleetServer(t, nil)
	ctx := t.Context()

	repoID, err := reposeed.Seed(ctx, database, verifiedRepoIdentity(
		dbpkg.GitHubRepoIdentity("github.com", "acme", "widget"),
	))
	require.NoError(err)

	now := time.Now().UTC().Truncate(time.Second)
	openDraft := true
	closedDraft := true
	_, err = database.UpsertMergeRequest(ctx, &dbpkg.MergeRequest{
		RepoID: repoID, PlatformID: 2001, Number: 1,
		URL: "https://github.com/acme/widget/pull/1", Title: "Open draft", Author: "dev",
		State: "open", IsDraft: openDraft, HeadBranch: "feat-open", BaseBranch: "main",
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	_, err = database.UpsertMergeRequest(ctx, &dbpkg.MergeRequest{
		RepoID: repoID, PlatformID: 2002, Number: 2,
		URL: "https://github.com/acme/widget/pull/2", Title: "Closed draft", Author: "dev",
		State: "closed", IsDraft: closedDraft, HeadBranch: "feat-closed", BaseBranch: "main",
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)

	require.NoError(database.InsertWorkspace(ctx, &dbpkg.Workspace{
		ID: "ws-open-draft", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: dbpkg.WorkspaceItemTypePullRequest, ItemNumber: 1,
		GitHeadRef: "feat-open", WorktreePath: t.TempDir() + "/ws-open", TmuxSession: "kenn-forge-ws-open",
		Status: "ready",
	}))
	require.NoError(database.InsertWorkspace(ctx, &dbpkg.Workspace{
		ID: "ws-closed-draft", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: dbpkg.WorkspaceItemTypePullRequest, ItemNumber: 2,
		GitHeadRef: "feat-closed", WorktreePath: t.TempDir() + "/ws-closed", TmuxSession: "kenn-forge-ws-closed",
		Status: "ready",
	}))

	var snap fleet.Snapshot
	getJSON(t, ts, "/api/v1/snapshot", &snap)

	openWT := worktreeByLinkedPR(snap.Worktrees, 1)
	require.NotNil(openWT, "open-draft workspace worktree present")
	require.NotNil(openWT.PRState)
	require.Equal("draft", *openWT.PRState, "an open draft PR must fold to prState=draft")

	closedWT := worktreeByLinkedPR(snap.Worktrees, 2)
	require.NotNil(closedWT, "closed-draft workspace worktree present")
	require.NotNil(closedWT.PRState)
	require.Equal("closed", *closedWT.PRState, "a closed draft PR must keep its terminal state, not draft")
}

// TestFleetSnapshotPeerRichFieldsE2E exercises the full hub fan-out for a
// reachable peer that serves a rich raw snapshot over HTTP: the hub fetches
// /api/v1/snapshot/raw, validates protocolVersion, merges, enriches, and
// serializes. It asserts the peer's host version + tmux inventory, degraded
// platform coverage, hub-owned PR enrichment, session runtimeKind,
// and operation availability through the routed hub
// contract (routed capable peer mutations available, unrouted mutations
// suppressed, offline peer reports "Host is offline.").
func TestFleetSnapshotPeerRichFieldsE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	prState := "OPEN"
	prUpdated := "2026-05-30T10:00:00Z"
	lastPolled := "2026-05-30T09:00:00Z"
	backendNotReady := false
	platformAuth := true
	peerRaw := fleet.RawSnapshot{
		ProtocolVersion:       federation.ProtocolVersion,
		NodeID:                fleet.NodeID(e2eMemberNodeID),
		PlatformAuthenticated: &platformAuth,
		Capabilities: &fleet.Capabilities{
			Dependencies: fleet.DependencyCapabilities{Git: true, Tmux: true, Gh: true},
			Commands: fleet.CommandCapabilities{
				WorktreeCreate: true, WorktreeDelete: true, SessionEnsure: true,
				SessionKill: true, WorktreeImportPR: true, RepositoryClone: true,
				ProjectAdd: true, ProjectRemove: true,
			},
		},
		Host: fleet.RawHost{
			Hostname:         "studio",
			Platform:         "linux",
			Version:          "7.7.7",
			TmuxLastPolledAt: "2026-05-31T10:00:00Z",
			TmuxProbeError:   "inventory failed after last sample",
			TmuxMetricsError: "ps failed",
			TmuxSessions:     []fleet.TmuxSessionInfo{{Name: "w-1", Managed: true, WorktreeKey: "worktree:/peer/a"}},
		},
		Projects: []fleet.RawProject{{
			ScopedKey: "repo:/peer/a", Name: "peer/app", RootPath: "/peer/a",
			PlatformHost: "github.com", PlatformRepo: "peer/app",
			RepositoryKind: "git", BackendReady: &backendNotReady,
		}},
		Worktrees: []fleet.RawWorktree{{
			ScopedKey: "worktree:/peer/a", ProjectKey: "repo:/peer/a", Name: "a", Path: "/peer/a", IsPrimary: true,
			PRState: &prState, PRUpdatedAt: &prUpdated, LastPolledAt: &lastPolled,
		}},
		Sessions: []fleet.RawSession{{
			ScopedKey: "session:s1", WorktreeKey: "worktree:/peer/a", Status: "running",
			RuntimeKind: "agent", SessionKind: "preset", Role: "driver",
			ExecutableName: "claude", AgentKind: "claude",
		}},
	}

	peerMux := http.NewServeMux()
	peerMux.HandleFunc("/api/v1/snapshot/raw", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(peerRaw); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	peerTS := httptest.NewTLSServer(peerMux)
	t.Cleanup(peerTS.Close)

	hubCfg := &config.Config{
		BasePath: "/",
		Fleet: config.Fleet{
			Enabled:     true,
			PeerTimeout: "5s",
			Members: []config.FleetMember{
				{NodeID: e2eMemberNodeID, Name: "peer", BaseURL: peerTS.URL, State: federation.EnrollmentActive},
				{NodeID: e2eDownNodeID, Name: "down", BaseURL: "https://127.0.0.1:1", State: federation.EnrollmentActive},
			},
		},
	}
	hubTS, _ := bootFleetServer(t, hubCfg, peerTS)

	var snap fleet.Snapshot
	getJSON(t, hubTS, "/api/v1/snapshot?include_peers=true", &snap)

	// Peer host: version + tmux inventory folded from its raw host record.
	peer := findHost(snap.Hosts, e2eMemberNodeID)
	require.NotNil(peer, "reachable peer host present")
	require.True(peer.Reachable)
	require.Equal("linux", peer.Platform)
	require.NotNil(peer.Version)
	require.Equal("7.7.7", *peer.Version, "peer host version must surface through fan-out")
	require.NotNil(peer.TmuxLastPolledAt)
	require.Equal("2026-05-31T10:00:00.000Z", *peer.TmuxLastPolledAt, "peer tmux freshness must surface through fan-out")
	require.Equal("inventory failed after last sample", peer.TmuxProbeError, "peer tmux probe error must surface through fan-out")
	require.Equal("ps failed", peer.TmuxMetricsError, "peer tmux metrics error must surface through fan-out")
	require.Len(peer.TmuxSessions, 1, "peer tmux inventory must surface through fan-out")
	require.Equal("w-1", peer.TmuxSessions[0].Name)

	// Routed hub policy: a capable peer's mutation ops are available through
	// host-key proxying.
	wc := peer.OperationAvailability["worktreeCreate"]
	require.True(wc.Available, "hub exposes capable peer mutation ops")
	require.Nil(wc.UnavailableReason)
	clone := peer.OperationAvailability["repositoryClone"]
	require.True(clone.Available,
		"clone is hub-routed via /fleet/hosts/{key}/projects/clone")
	require.Nil(clone.UnavailableReason)

	// Offline peer: every op unavailable with the offline reason.
	down := findHost(snap.Hosts, e2eDownNodeID)
	require.NotNil(down)
	require.False(down.Reachable)
	require.NotEmpty(down.OperationAvailability)
	for op, a := range down.OperationAvailability {
		require.False(a.Available, "offline op %s", op)
		require.NotNil(a.UnavailableReason)
		require.Equal("Host is offline.", *a.UnavailableReason, "offline op %s", op)
	}

	// Peer project: backendReady=false yields degraded platform coverage.
	var peerProj *fleet.ProjectSummary
	for i := range snap.Projects {
		if snap.Projects[i].ScopedKey == "repo:/peer/a" {
			peerProj = &snap.Projects[i]
		}
	}
	require.NotNil(peerProj, "peer project merged")
	require.NotNil(peerProj.PlatformCoverage)
	require.Equal("degraded", *peerProj.PlatformCoverage, "backendReady=false must degrade coverage")

	// Peer worktree: provider fields supplied by a spoke are discarded. Only the
	// hub may enrich them, including provider-detail polling freshness.
	peerWT := worktreeByScopedKey(snap.Worktrees, "worktree:/peer/a")
	require.NotNil(peerWT, "peer worktree merged")
	require.Nil(peerWT.PRState, "spoke-supplied provider state must not enter the aggregate")
	require.Nil(peerWT.PRUpdatedAt, "spoke-supplied provider timestamps must not enter the aggregate")
	require.Nil(peerWT.LastPolledAt, "spoke-supplied provider freshness must not enter the aggregate")

	// Peer session: runtimeKind and role carried through fan-out.
	var peerSess *fleet.SessionSummary
	for i := range snap.Sessions {
		if snap.Sessions[i].ScopedKey == "session:s1" {
			peerSess = &snap.Sessions[i]
		}
	}
	require.NotNil(peerSess, "peer session merged")
	require.Equal("agent", peerSess.RuntimeKind, "session runtimeKind carried through fan-out")
	require.Equal("driver", peerSess.Role)
}
