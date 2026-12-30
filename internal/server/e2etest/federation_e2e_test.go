package e2etest

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/fleet"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/itemapi"
	"go.kenn.io/forge/internal/server/pullapi"
	"go.kenn.io/forge/internal/server/syncevents"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/federationtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/platform"
)

const (
	federatedHubID   = "10101010101010101010101010101010"
	federatedNodeAID = "20202020202020202020202020202020"
	federatedNodeBID = "30303030303030303030303030303030"
)

type federationHandlerBox struct {
	handler http.Handler
}

// switchableFederationHandler lets the fixture model a hub outage
// without changing an origin or rebuilding either spoke's HTTP client.
type switchableFederationHandler struct {
	current atomic.Pointer[federationHandlerBox]
	offline atomic.Bool
	// siblingTicketRequests counts requests for a sibling's login ticket.
	siblingTicketRequests atomic.Int32
}

func newSwitchableFederationHandler() *switchableFederationHandler {
	handler := &switchableFederationHandler{}
	handler.Set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "federation daemon is starting", http.StatusServiceUnavailable)
	}))
	return handler
}

func (h *switchableFederationHandler) Set(handler http.Handler) {
	h.current.Store(&federationHandlerBox{handler: handler})
}

func (h *switchableFederationHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/v1/fleet/hosts/") &&
		strings.HasSuffix(r.URL.Path, "/federation/browser-login-tickets") {
		h.siblingTicketRequests.Add(1)
	}
	if h.offline.Load() {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusServiceUnavailable)
		if err := json.NewEncoder(w).Encode(map[string]any{
			"status": http.StatusServiceUnavailable,
			"code":   httpapi.CodeHubUnavailable,
			"detail": "the federation hub is unavailable",
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	h.current.Load().handler.ServeHTTP(w, r)
}

type federatedDaemonFixture struct {
	NodeID      string
	Name        string
	LocalToken  string
	Database    *db.DB
	Credentials *federationauth.Store
	Enrollments *federation.Store
	Server      *server.Server
	HTTP        *httptest.Server
	Switch      *switchableFederationHandler
}

type countingSyntheticProvider struct{}

func (p *countingSyntheticProvider) Seed(t *testing.T, database *db.DB) int64 {
	t.Helper()
	identity := verifiedRepoIdentity(db.GitHubRepoIdentity(
		"github.com", "acme", "widget",
	))
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(t, err)
	require.NoError(t, database.UpdateRepoProviderObservation(
		t.Context(), repoID, db.RepoProviderMetadata{
			WebURL:        "https://github.com/acme/widget",
			CloneURL:      "https://github.com/acme/widget.git",
			DefaultBranch: "main",
		}, nil, nil,
	))
	now := time.Now().UTC().Truncate(time.Second)
	for _, pull := range []db.MergeRequest{
		{
			RepoID: repoID, PlatformID: 1001, PlatformExternalID: "pull-1",
			Number: 1, URL: "https://github.com/acme/widget/pull/1",
			Title: "Draft federation", Author: "ada", State: db.MergeRequestStateOpen,
			IsDraft: true, HeadBranch: "draft-federation", BaseBranch: "main",
			SnapshotRevision: 1, CreatedAt: now.Add(-2 * time.Hour),
			UpdatedAt: now.Add(-2 * time.Hour), LastActivityAt: now.Add(-2 * time.Hour),
		},
		{
			RepoID: repoID, PlatformID: 1002, PlatformExternalID: "pull-2",
			Number: 2, URL: "https://github.com/acme/widget/pull/2",
			Title: "Newer federation", Author: "grace", State: db.MergeRequestStateOpen,
			HeadBranch: "newer-federation", BaseBranch: "main",
			SnapshotRevision: 1, CreatedAt: now.Add(-time.Hour),
			UpdatedAt: now.Add(-time.Hour), LastActivityAt: now.Add(-time.Hour),
		},
	} {
		_, err := database.UpsertMergeRequest(t.Context(), &pull)
		require.NoError(t, err)
	}
	return repoID
}

type federatedForgesFixture struct {
	Hub        *federatedDaemonFixture
	NodeA      *federatedDaemonFixture
	NodeB      *federatedDaemonFixture
	Provider   *countingSyntheticProvider
	HTTPClient *http.Client
	nodeAToken string
	nodeBToken string
}

func newFederatedForgesFixture(t *testing.T) *federatedForgesFixture {
	t.Helper()
	return newFederatedForgesWithHubWorkspaces(t, config.Workspaces{})
}

func newFederatedForgesWithHubWorkspaces(t *testing.T, workspaces config.Workspaces) *federatedForgesFixture {
	t.Helper()

	hub := newFederatedDaemonOrigin(t, federatedHubID, "hub")
	nodeA := newFederatedDaemonOrigin(t, federatedNodeAID, "spoke-a")
	nodeB := newFederatedDaemonOrigin(t, federatedNodeBID, "spoke-b")
	client := federationTLSClient(t, hub.HTTP, nodeA.HTTP, nodeB.HTTP)

	nodeAToken := connectFederationCredentials(
		t, hub, nodeA,
	)
	nodeBToken := connectFederationCredentials(
		t, hub, nodeB,
	)

	provider := &countingSyntheticProvider{}
	provider.Seed(t, hub.Database)
	seedFederatedNodeRepository(t, nodeA.Database)
	seedFederatedNodeRepository(t, nodeB.Database)
	seedFederatedWorkspace(t, nodeA.Database, "ws-spoke-a", 1, "draft-federation")
	seedFederatedWorkspace(t, nodeB.Database, "ws-spoke-b", 2, "newer-federation")

	hubConfig := &config.Config{
		Workspaces: workspaces,
		BasePath:   "/",
		Tmux:       config.Tmux{Command: []string{"kenn-forge-no-such-tmux"}},
		Repos: []config.Repo{{
			Platform: "github", PlatformHost: "github.com",
			Owner: "acme", Name: "widget",
		}},
		Fleet: config.Fleet{
			Enabled: true, Role: config.FleetRoleHub, PeerTimeout: "5s",
			Members: []config.FleetMember{
				{NodeID: nodeA.NodeID, Name: nodeA.Name, BaseURL: nodeA.HTTP.URL, State: federation.EnrollmentActive},
				{NodeID: nodeB.NodeID, Name: nodeB.Name, BaseURL: nodeB.HTTP.URL, State: federation.EnrollmentActive},
			},
		},
	}
	hub.Server = newFederatedDaemonServer(
		t, hub, hubConfig, client, false,
	)
	hub.Switch.Set(hub.Server)

	for _, spoke := range []*federatedDaemonFixture{nodeA, nodeB} {
		spoke.Server = newFederatedDaemonServer(t, spoke, federatedSpokeConfig(hub), client, true)
		spoke.Switch.Set(spoke.Server)
	}

	return &federatedForgesFixture{
		Hub: hub, NodeA: nodeA, NodeB: nodeB,
		Provider: provider, HTTPClient: client,
		nodeAToken: nodeAToken, nodeBToken: nodeBToken,
	}
}

func federatedSpokeConfig(hub *federatedDaemonFixture) *config.Config {
	return &config.Config{
		BasePath: "/",
		Tmux:     config.Tmux{Command: []string{"kenn-forge-no-such-tmux"}},
		Fleet: config.Fleet{
			Enabled: true, Role: config.FleetRoleSpoke, PeerTimeout: "5s",
			Hub: &config.FleetHub{
				NodeID: hub.NodeID, Name: hub.Name,
				BaseURL: hub.HTTP.URL,
			},
		},
	}
}

func newFederatedDaemonOrigin(
	t *testing.T, nodeID, name string,
) *federatedDaemonFixture {
	t.Helper()
	handler := newSwitchableFederationHandler()
	httpServer := httptest.NewUnstartedServer(handler)
	httpServer.StartTLS()
	t.Cleanup(httpServer.Close)
	credentials, err := federationauth.Open(filepath.Join(
		t.TempDir(), "federation-credentials.json",
	))
	require.NoError(t, err)
	enrollments, err := federation.Open(
		filepath.Join(t.TempDir(), "federation-enrollments.json"),
		federation.StoreOptions{},
	)
	require.NoError(t, err)
	return &federatedDaemonFixture{
		NodeID: nodeID, Name: name, LocalToken: name + "-local-secret",
		Database: dbtest.Open(t), Credentials: credentials, Enrollments: enrollments,
		HTTP: httpServer, Switch: handler,
	}
}

func federationTLSClient(t *testing.T, origins ...*httptest.Server) *http.Client {
	t.Helper()
	roots := x509.NewCertPool()
	for _, origin := range origins {
		require.NotNil(t, origin.Certificate())
		roots.AddCert(origin.Certificate())
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: roots, MinVersion: tls.VersionTLS12,
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

// connectFederationCredentials installs both directed credentials and returns
// the spoke-to-hub bearer so revocation can be asserted later.
func connectFederationCredentials(
	t *testing.T,
	hub, spoke *federatedDaemonFixture,
) string {
	t.Helper()
	enrollment, err := federationtest.SeedActiveHubEnrollment(
		t.Context(), hub.Enrollments,
		federation.Identity{
			NodeID: hub.NodeID, Name: hub.Name, BaseURL: hub.HTTP.URL,
		},
		federation.Identity{
			NodeID: spoke.NodeID, Name: spoke.Name, BaseURL: spoke.HTTP.URL,
		},
		spoke.NodeID,
	)
	require.NoError(t, err)
	require.NoError(t, federationtest.SeedActiveSpokeEnrollment(
		t.Context(), spoke.Enrollments, enrollment,
	))
	spokeToHub, err := hub.Credentials.MintInbound(
		spoke.NodeID, federationauth.SpokeToHubScopes(),
	)
	require.NoError(t, err)
	require.NoError(t, spoke.Credentials.StoreOutbound(
		hub.NodeID, spokeToHub,
		federationauth.SpokeToHubScopes(),
	))
	hubToSpoke, err := spoke.Credentials.MintInbound(
		hub.NodeID, federationauth.HubToSpokeScopes(),
	)
	require.NoError(t, err)
	require.NoError(t, hub.Credentials.StoreOutbound(
		spoke.NodeID, hubToSpoke,
		federationauth.HubToSpokeScopes(),
	))
	return spokeToHub
}

func newFederatedDaemonServer(
	t *testing.T,
	daemon *federatedDaemonFixture,
	cfg *config.Config,
	client *http.Client,
	activeSpoke bool,
) *server.Server {
	t.Helper()
	var syncer *ghclient.Syncer
	if !activeSpoke {
		syncer = ghclient.NewSyncer(
			nil, daemon.Database, nil, []ghclient.RepoRef{{
				Platform: platform.KindGitHub, PlatformHost: "github.com",
				Owner: "acme", Name: "widget", RepoPath: "acme/widget",
				Key: verifiedRepoIdentity(db.GitHubRepoIdentity(
					"github.com", "acme", "widget",
				)).Key,
			}}, time.Minute, nil, nil,
		)
		t.Cleanup(syncer.Stop)
	}
	srv := server.New(daemon.Database, syncer, nil, "/", cfg, server.ServerOptions{
		DaemonAccess: authapi.DaemonAccessOptions{
			Token: daemon.LocalToken, RequireAPIAuth: true,
		},
		FederationSpokeID: daemon.NodeID, FederationSpokeActive: activeSpoke,
		FederationCredentials:              daemon.Credentials,
		FederationEnrollments:              daemon.Enrollments,
		FederationHTTPClient:               client,
		WorktreeDir:                        filepath.Join(t.TempDir(), "worktrees"),
		DisableWorkspaceBackgroundMonitors: true,
		HostCheck: authapi.HostCheckOptions{
			Bind:                 config.HostKey{Host: "127.0.0.1", Port: "8091"},
			AllowLoopbackAnyPort: true,
		},
	})
	t.Cleanup(func() { gracefulShutdown(t, srv) })
	return srv
}

func seedFederatedNodeRepository(t *testing.T, database *db.DB) {
	t.Helper()
	identity := verifiedRepoIdentity(db.GitHubRepoIdentity(
		"github.com", "acme", "widget",
	))
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(t, err)
	require.NoError(t, database.UpdateRepoProviderObservation(
		t.Context(), repoID, db.RepoProviderMetadata{
			WebURL:        "https://github.com/acme/widget",
			CloneURL:      "https://github.com/acme/widget.git",
			DefaultBranch: "main",
		}, nil, nil,
	))
}

func seedFederatedWorkspace(
	t *testing.T, database *db.DB,
	id string, number int, branch string,
) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	workspace := &db.Workspace{
		ID: id, Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: number,
		ItemKey: strconv.Itoa(number), GitHeadRef: branch, WorkspaceBranch: branch,
		WorktreePath: filepath.Join(t.TempDir(), id), Status: "ready", CreatedAt: now,
	}
	require.NoError(t, database.CreateWorkspaceWithLaunchSpec(
		t.Context(), workspace, db.WorkspaceLaunchSpec{
			Version: db.WorkspaceLaunchSpecVersion,
			Repository: db.WorkspaceLaunchRepository{
				Provider: "github", PlatformHost: "github.com",
				Key: verifiedRepoIdentity(db.GitHubRepoIdentity(
					"github.com", "acme", "widget",
				)).Key,
				Owner: "acme", Name: "widget",
				CloneURL: "https://github.com/acme/widget.git", DefaultBranch: "main",
			},
			ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: number,
			ItemKey: strconv.Itoa(number), GitHeadRef: branch,
			Pull: &db.WorkspaceLaunchPull{
				HeadBranch: branch, HeadRepoKind: "same_repo", SnapshotRevision: 1,
			},
			SourceVisible: true, IssuedAt: now,
			SourceVisibleUntil: now.Add(db.WorkspaceLaunchSpecVisibilityLease),
		},
	))
}

func (f *federatedForgesFixture) request(
	t *testing.T,
	daemon *federatedDaemonFixture,
	method, path string,
	body io.Reader,
) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(
		t.Context(), method, daemon.HTTP.URL+path, body,
	)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+daemon.LocalToken)
	response, err := f.HTTPClient.Do(request)
	require.NoError(t, err)
	return response
}

func (f *federatedForgesFixture) pulls(
	t *testing.T, daemon *federatedDaemonFixture,
) []pullapi.MergeRequestResponse {
	t.Helper()
	response := f.request(t, daemon, http.MethodGet, "/api/v1/pulls?state=open", nil)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode, string(body))
	var pulls []pullapi.MergeRequestResponse
	require.NoError(t, json.Unmarshal(body, &pulls))
	return pulls
}

func (f *federatedForgesFixture) snapshot(
	t *testing.T, daemon *federatedDaemonFixture,
) fleet.Snapshot {
	t.Helper()
	response := f.request(
		t, daemon, http.MethodGet, "/api/v1/snapshot?include_peers=true", nil,
	)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode, string(body))
	var snapshot fleet.Snapshot
	require.NoError(t, json.Unmarshal(body, &snapshot))
	return snapshot
}

func pullNumbers(rows []pullapi.MergeRequestResponse) []int {
	numbers := make([]int, len(rows))
	for index := range rows {
		numbers[index] = rows[index].Number
	}
	return numbers
}

func pullByNumber(
	rows []pullapi.MergeRequestResponse, number int,
) *pullapi.MergeRequestResponse {
	for index := range rows {
		if rows[index].Number == number {
			return &rows[index]
		}
	}
	return nil
}

func workspaceByID(rows []fleet.WorkspaceSummary, id string) *fleet.WorkspaceSummary {
	for index := range rows {
		if rows[index].ID == id {
			return &rows[index]
		}
	}
	return nil
}

// TestFederatedForgesE2E exercises the contracts that only emerge when three
// real daemons communicate: shared provider ownership, observer-local
// workspace overlays, fleet projection, outage behavior, event
// re-stamping, protocol enforcement, and synchronous credential revocation.
func TestFederatedForgesE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	fixture := newFederatedForgesFixture(t)

	hubPulls := fixture.pulls(t, fixture.Hub)
	nodeAPulls := fixture.pulls(t, fixture.NodeA)
	nodeBPulls := fixture.pulls(t, fixture.NodeB)
	for _, rows := range [][]pullapi.MergeRequestResponse{
		hubPulls, nodeAPulls, nodeBPulls,
	} {
		assert.Equal([]int{2, 1}, pullNumbers(rows),
			"every daemon preserves hub ordering")
	}
	assert.Nil(pullByNumber(hubPulls, 1).Workspace)
	assert.Nil(pullByNumber(hubPulls, 2).Workspace)
	require.NotNil(pullByNumber(nodeAPulls, 1).Workspace)
	assert.Equal("ws-spoke-a", pullByNumber(nodeAPulls, 1).Workspace.ID)
	assert.Nil(pullByNumber(nodeAPulls, 2).Workspace)
	require.NotNil(pullByNumber(nodeBPulls, 2).Workspace)
	assert.Equal("ws-spoke-b", pullByNumber(nodeBPulls, 2).Workspace.ID)
	assert.Nil(pullByNumber(nodeBPulls, 1).Workspace)
	assert.True(pullByNumber(nodeAPulls, 1).IsDraft)

	hubView := fixture.snapshot(t, fixture.Hub)
	assert.Equal(federation.ProtocolVersion, hubView.ProtocolVersion)
	require.Len(hubView.Hosts, 3)
	require.NotNil(workspaceByID(hubView.Workspaces, "ws-spoke-a"))
	require.NotNil(workspaceByID(hubView.Workspaces, "ws-spoke-b"))

	nodeAView := fixture.snapshot(t, fixture.NodeA)
	assert.Equal(federation.ProtocolVersion, nodeAView.ProtocolVersion)
	require.Len(nodeAView.Hosts, 3)
	nodeAWorkspace := workspaceByID(nodeAView.Workspaces, "ws-spoke-a")
	require.NotNil(nodeAWorkspace)
	assert.Empty(nodeAWorkspace.FleetHostKey,
		"the connected spoke projects its own workspace as local")
	siblingWorkspace := workspaceByID(nodeAView.Workspaces, "ws-spoke-b")
	require.NotNil(siblingWorkspace, "a spoke lists the fleet's workspaces")
	assert.Equal(federatedNodeBID, siblingWorkspace.FleetHostKey)

	nodeBView := fixture.snapshot(t, fixture.NodeB)
	assert.Equal(federation.ProtocolVersion, nodeBView.ProtocolVersion)
	require.Len(nodeBView.Hosts, 3)
	nodeBWorkspace := workspaceByID(nodeBView.Workspaces, "ws-spoke-b")
	require.NotNil(nodeBWorkspace)
	assert.Empty(nodeBWorkspace.FleetHostKey)
	require.NotNil(workspaceByID(nodeBView.Workspaces, "ws-spoke-a"))

	proxied := fixture.request(
		t, fixture.Hub, http.MethodGet,
		"/api/v1/fleet/hosts/"+federatedNodeAID+"/workspaces", nil,
	)
	proxiedBody, err := io.ReadAll(proxied.Body)
	proxied.Body.Close()
	require.NoError(err)
	require.Equal(http.StatusOK, proxied.StatusCode, string(proxiedBody))
	assert.Contains(string(proxiedBody), "ws-spoke-a")
	assert.NotContains(string(proxiedBody), "ws-spoke-b")

	for _, daemon := range []*federatedDaemonFixture{fixture.NodeA, fixture.NodeB} {
		pulls, err := daemon.Server.MCPBackend().ListPulls(
			t.Context(), mcpserver.ItemListQuery{State: "open"},
		)
		require.NoError(err)
		assert.Equal([]int{2, 1}, []int{pulls[0].Number, pulls[1].Number})
	}

	require.Eventually(func() bool {
		records, _ := fixture.NodeA.Server.Hub().RingSnapshotSince(0)
		return slices.ContainsFunc(records, func(record syncevents.RecordedEvent) bool {
			return record.Event.Type == "hub_connection_changed"
		})
	}, 3*time.Second, 10*time.Millisecond)
	fixture.Hub.Switch.offline.Store(true)
	fixture.Hub.HTTP.CloseClientConnections()
	outage := fixture.request(t, fixture.NodeA, http.MethodGet, "/api/v1/pulls?state=open", nil)
	outageBody, err := io.ReadAll(outage.Body)
	outage.Body.Close()
	require.NoError(err)
	assert.Equal(http.StatusServiceUnavailable, outage.StatusCode, string(outageBody))
	local := fixture.request(t, fixture.NodeA, http.MethodGet, "/api/v1/workspaces", nil)
	localBody, err := io.ReadAll(local.Body)
	local.Body.Close()
	require.NoError(err)
	assert.Equal(http.StatusOK, local.StatusCode, string(localBody))
	assert.Contains(string(localBody), "ws-spoke-a")

	fixture.Hub.Switch.offline.Store(false)
	localFloor := fixture.NodeA.Server.Hub().Generation()
	require.Eventually(func() bool {
		fixture.Hub.Server.Hub().Broadcast(syncevents.Event{
			Type: "data_changed", Data: map[string]string{"source": "hub"},
		})
		records, stale := fixture.NodeA.Server.Hub().RingSnapshotSince(localFloor)
		return !stale && slices.ContainsFunc(records, func(record syncevents.RecordedEvent) bool {
			return record.ID > localFloor && record.Event.Type == "data_changed"
		})
	}, 8*time.Second, 200*time.Millisecond)
	assert.Len(fixture.pulls(t, fixture.NodeA), 2, "provider reads recover after reconnect")

	protocolRequest, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet,
		fixture.Hub.HTTP.URL+"/api/v1/pulls", nil,
	)
	require.NoError(err)
	protocolRequest.Header.Set("Authorization", "Bearer "+fixture.nodeBToken)
	protocolRequest.Header.Set(federationauth.NodeIDHeader, federatedNodeBID)
	protocolRequest.Header.Set(providerplane.ProtocolVersionHeader, "999")
	protocolResponse, err := fixture.HTTPClient.Do(protocolRequest)
	require.NoError(err)
	protocolResponse.Body.Close()
	assert.Equal(http.StatusConflict, protocolResponse.StatusCode)

	require.NoError(fixture.Hub.Credentials.RevokeInbound(fixture.nodeAToken))
	revokedRequest, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet,
		fixture.Hub.HTTP.URL+"/api/v1/pulls", nil,
	)
	require.NoError(err)
	revokedRequest.Header.Set("Authorization", "Bearer "+fixture.nodeAToken)
	revokedRequest.Header.Set(federationauth.NodeIDHeader, federatedNodeAID)
	revokedRequest.Header.Set(
		providerplane.ProtocolVersionHeader,
		providerplane.ProtocolVersionHeaderValue(),
	)
	revokedResponse, err := fixture.HTTPClient.Do(revokedRequest)
	require.NoError(err)
	revokedResponse.Body.Close()
	assert.Equal(http.StatusUnauthorized, revokedResponse.StatusCode)
}

func TestSpokeActivityWithHubWorkspacesDisabled(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	f := newFederatedForgesWithHubWorkspaces(t, config.Workspaces{Enabled: new(false)})
	status, body := f.requestJSON(t, f.NodeA, http.MethodGet, "/api/v1/activity?projection=collapsed", nil)
	require.Equal(t, http.StatusOK, status, string(body))
	var activity itemapi.ActivityResponse
	require.NoError(t, json.Unmarshal(body, &activity))
	for _, row := range activity.ItemActivity {
		if row.ItemNumber == 1 {
			require.NotNil(t, row.Workspace)
			assert.Equal(t, "ws-spoke-a", row.Workspace.ID)
			assert.Equal(t, "Draft federation", row.ItemTitle)
			return
		}
	}
	require.FailNow(t, "missing pull request with a workspace on the spoke")
}

func TestFederatedActivityWorkspaceIndicators(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	fixture := newFederatedForgesFixture(t)
	for _, tc := range []struct {
		daemon *federatedDaemonFixture
		want   map[int]string
	}{
		{fixture.Hub, map[int]string{1: "ws-spoke-a", 2: "ws-spoke-b"}},
		{fixture.NodeA, map[int]string{1: "ws-spoke-a", 2: ""}},
	} {
		t.Run(tc.daemon.Name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tc.daemon.HTTP.URL+"/api/v1/activity?projection=collapsed", nil)
			require.NoError(t, err)
			request.Header.Set("Authorization", "Bearer "+tc.daemon.LocalToken)
			// A cold hub read can return before the background member fetch finishes.
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				response, err := fixture.HTTPClient.Do(request)
				require.NoError(collect, err)
				defer response.Body.Close()
				require.Equal(collect, http.StatusOK, response.StatusCode)
				var body struct {
					Subjects []struct {
						Number    int `json:"item_number"`
						Workspace *struct {
							ID string `json:"id"`
						} `json:"workspace"`
					} `json:"item_activity"`
				}
				require.NoError(collect, json.NewDecoder(response.Body).Decode(&body))
				got := map[int]string{}
				for _, subject := range body.Subjects {
					got[subject.Number] = ""
					if subject.Workspace != nil {
						got[subject.Number] = subject.Workspace.ID
					}
				}
				assert.Equal(collect, tc.want, got)
			}, 10*time.Second, 100*time.Millisecond)
		})
	}
}

// TestHubReachesSpokeThroughTunnelWhenDirectAccessFails models a spoke that
// can reach its hub while the hub cannot reach the spoke's origin.
func TestHubReachesSpokeThroughTunnelWhenDirectAccessFails(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	fixture := newFederatedForgesFixture(t)
	fixture.NodeA.Switch.offline.Store(true)
	fixture.NodeA.HTTP.CloseClientConnections()

	direct := fixture.request(t, fixture.NodeA, http.MethodGet, "/api/v1/workspaces", nil)
	require.NoError(t, direct.Body.Close())
	require.Equal(t, http.StatusServiceUnavailable, direct.StatusCode,
		"spoke A's origin is unreachable")

	require.Eventually(t, func() bool {
		view := fixture.snapshot(t, fixture.Hub)
		return workspaceByID(view.Workspaces, "ws-spoke-a") != nil
	}, 5*time.Second, 20*time.Millisecond, "the hub sees spoke A's workspace through its tunnel")

	proxied := fixture.request(
		t, fixture.Hub, http.MethodGet,
		"/api/v1/fleet/hosts/"+federatedNodeAID+"/workspaces", nil,
	)
	body, err := io.ReadAll(proxied.Body)
	require.NoError(t, proxied.Body.Close())
	require.NoError(t, err)
	assert.Equal(http.StatusOK, proxied.StatusCode, string(body))
	assert.Contains(string(body), "ws-spoke-a")
}
