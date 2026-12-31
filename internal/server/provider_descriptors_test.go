package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ghclient "go.kenn.io/forge/internal/github"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/pullapi"
	"go.kenn.io/forge/internal/server/spokeapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

type descriptorCloneRoutes struct {
	source     tokenauth.Source
	readSource tokenauth.Source
}

func (r descriptorCloneRoutes) SourceForRepo(
	_, _, owner, name string,
) tokenauth.Source {
	if owner == "acme" && (name == "widget" || name == "widgets") {
		return r.source
	}
	return nil
}

func TestSpokeAdHocCreationFollowsCachedRepositoryRename(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert, require := assert.New(t), require.New(t)
	hubDB := dbtest.Open(t)
	serverfake.SeedPR(t, hubDB, "acme", "widget", 42)
	renamed, err := hubDB.ObserveRepository(t.Context(), db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
		Owner: "acme", Name: "widgets",
	})
	require.NoError(err)
	require.NoError(hubDB.UpdateRepoProviderObservation(t.Context(), renamed.Repository.ID, db.RepoProviderMetadata{
		CloneURL: "https://github.com/acme/widgets.git", DefaultBranch: "main",
	}, nil, nil))
	hubCredentials, err := federationauth.Open(filepath.Join(t.TempDir(), "hub-credentials.json"))
	require.NoError(err)
	token, err := hubCredentials.MintInbound(proxyTestNodeID, federationauth.SpokeToHubScopes())
	require.NoError(err)
	hubServer := New(hubDB, nil, nil, "/", nil, ServerOptions{
		FederationSpokeID: proxyTestHubID, FederationCredentials: hubCredentials,
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, hubServer) })
	hub := httptest.NewTLSServer(hubServer)
	t.Cleanup(hub.Close)
	credentials, err := federationauth.Open(filepath.Join(t.TempDir(), "spoke-credentials.json"))
	require.NoError(err)
	require.NoError(credentials.StoreOutbound(proxyTestHubID, token, federationauth.SpokeToHubScopes()))
	nodeDB := dbtest.Open(t)
	node := New(nodeDB, nil, nil, "/", &config.Config{
		Fleet: config.Fleet{Enabled: true, Role: config.FleetRoleSpoke, Hub: &config.FleetHub{NodeID: proxyTestHubID, BaseURL: hub.URL}},
		Tmux:  config.Tmux{Command: []string{"kenn-forge-no-such-tmux"}},
	}, ServerOptions{
		FederationSpokeID: proxyTestNodeID, FederationSpokeActive: true,
		FederationCredentials: credentials, FederationHTTPClient: hub.Client(),
		WorktreeDir: filepath.Join(t.TempDir(), "worktrees"), PtyOwnerInProcess: true,
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, node) })

	response := testutil.DoJSON(t, node, http.MethodPost, "/api/v1/fleet/hosts/self/repo/gh/acme/widget/workspaces", map[string]any{
		"branch": "work/cached-rename", "platform_repo_id": testutil.FixtureRepoID("acme", "widget"),
	})
	require.Equal(http.StatusAccepted, response.Code, response.Body.String())
	var created workspaceapi.WorkspaceResponse
	require.NoError(json.Unmarshal(response.Body.Bytes(), &created))
	stored, err := nodeDB.GetWorkspace(t.Context(), created.ID)
	require.NoError(err)
	require.NotNil(stored)
	identity, err := nodeDB.GetRepoByID(t.Context(), stored.RepoID)
	require.NoError(err)
	require.NotNil(identity)
	assert.Equal(platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")), identity.Key)
	assert.Equal("widgets", stored.RepoName)
	assert.Equal("https://github.com/acme/widgets.git", identity.CloneURL)

	// A new owner at the cached route must not redirect that same selection.
	_, err = hubDB.ObserveRepository(t.Context(), db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(2002),
		Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	response = testutil.DoJSON(t, node, http.MethodPost, "/api/v1/fleet/hosts/self/repo/gh/acme/widget/workspaces", map[string]any{
		"branch": "work/cached-rename", "platform_repo_id": testutil.FixtureRepoID("acme", "widget"),
	})
	assert.Equal(http.StatusNotFound, response.Code, response.Body.String())
}

func TestRepositorySelectionRejectsDifferentHubIdentity(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert, require := assert.New(t), require.New(t)
	descriptor, err := providerplane.BuildRepositoryDescriptor(providerplane.RepositorySnapshot{
		Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(2002),
		Owner: "acme", Name: "widget", CloneURL: "https://github.com/acme/widget.git", DefaultBranch: "main",
		ObservedAt: time.Now().UTC(),
	})
	require.NoError(err)
	raw, err := json.Marshal(descriptor)
	require.NoError(err)
	database := dbtest.Open(t)
	source := &spokeapi.HubProviderSource{Db: database, Client: providerPlaneClientFunc(func(
		_ context.Context, _ federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		body, err := io.ReadAll(request.Body)
		require.NoError(err)
		assert.JSONEq(`{"provider":"github","platform_host":"github.com","owner":"acme","name":"widget","platform_repo_id":1001}`, string(body))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})}
	_, err = source.ResolveRepositoryRoute(t.Context(), providerplane.RepositoryRoute{
		Provider: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget",
	}, platform.RepositoryIDKey(1001))
	require.Error(err)
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok)
	assert.Equal(httpapi.CodeUpstreamError, problem.Code)
	repositories, err := database.ListRepos(t.Context())
	require.NoError(err)
	assert.Empty(repositories, "reject the mismatched identity before observing it locally")
}

func TestRepositorySelectionReportsLocalCatalogFailureAsInternal(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert, require := assert.New(t), require.New(t)
	descriptor, err := providerplane.BuildRepositoryDescriptor(providerplane.RepositorySnapshot{
		Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001),
		Owner: "acme", Name: "widget", CloneURL: "https://github.com/acme/widget.git", DefaultBranch: "main",
		ObservedAt: time.Now().UTC(),
	})
	require.NoError(err)
	raw, err := json.Marshal(descriptor)
	require.NoError(err)
	database := dbtest.Open(t)
	// A GitHub row still awaiting integer-ID conversion makes every local
	// GitHub observation fail, standing in for any local write failure.
	pendingID, err := reposeed.Seed(t.Context(), database, db.GitHubRepoIdentity("github.com", "acme", "legacy"))
	require.NoError(err)
	_, err = database.WriteDB().ExecContext(t.Context(), `
		UPDATE forge_repos
		SET platform_repo_id = 0, github_node_id = 'R_legacy', lifecycle_state = 'inactive'
		WHERE id = ?`, pendingID)
	require.NoError(err)
	source := &spokeapi.HubProviderSource{Db: database, Client: providerPlaneClientFunc(func(
		context.Context, federationauth.Scope, *http.Request,
	) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})}

	_, err = source.ResolveRepositoryRoute(t.Context(), providerplane.RepositoryRoute{
		Provider: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget",
	}, platform.RepositoryIDKey(1001))

	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok, "error: %v", err)
	assert.Equal(http.StatusInternalServerError, problem.Status)
	assert.Equal(httpapi.CodeInternalError, problem.Code)
}

func TestWorkspaceLaunchRefreshFollowsStableRepositoryRename(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	serverfake.SeedPR(t, database, "acme", "widget", 42)
	server := New(database, nil, nil, "/", nil, ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, server) })

	current, err := server.ResolveWorkspaceLaunchSpec(
		t.Context(), providerplane.WorkspaceLaunchRequest{
			Repository: providerplane.RepositoryRoute{
				Provider: "github", PlatformHost: "github.com",
				Owner: "acme", Name: "widget",
			},
			ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42,
		},
	)
	require.NoError(err)

	renameTime := time.Now().UTC().Add(time.Minute)
	renamed, err := database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: "github", PlatformHost: "github.com",
			Key:   current.Repository.Key,
			Owner: "acme-renamed", Name: "widget-renamed",
		},
	)
	require.NoError(err)
	require.NoError(database.UpdateRepoProviderObservation(
		t.Context(), renamed.Repository.ID, db.RepoProviderMetadata{
			CloneURL:      "https://github.com/acme-renamed/widget-renamed.git",
			DefaultBranch: "main",
		}, nil, nil,
	))
	server.now = func() time.Time { return renameTime.Add(time.Minute) }
	_, err = database.ObserveRepository(t.Context(), db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(2002),
		Owner: "acme", Name: "widget",
	})
	require.NoError(err)

	refreshed, err := server.RefreshWorkspaceLaunchSpec(t.Context(), current)
	require.NoError(err)
	assert.Equal(current.Repository.Key, refreshed.Repository.Key)
	assert.Equal("acme-renamed", refreshed.Repository.Owner)
	assert.Equal("widget-renamed", refreshed.Repository.Name)
}

func TestNodeGitLabCloneReadsFetchMergeRequestHead(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	const mrNumber = 7

	work, remote, platformHost := setupHTTPWorktreeBaseForServerTest(t, "base-copy")
	baseSHA := gitfixture.SHA(t, work, "main")
	gitfixture.Run(t, work, "checkout", "-b", "contributor/fork", "main")
	require.NoError(os.WriteFile(
		filepath.Join(work, "gitlab-mr.txt"), []byte("merge request head\n"), 0o644,
	))
	gitfixture.Run(t, work, "add", ".")
	gitfixture.Run(t, work, "commit", "-m", "gitlab merge request head")
	headSHA := gitfixture.SHA(t, work, "HEAD")
	gitfixture.Run(t, work, "push", remote, "HEAD:refs/merge-requests/7/head")
	gitfixture.Run(t, remote, "update-server-info")
	cloneURL := "http://" + platformHost + "/acme/widget.git"

	hubDB := dbtest.Open(t)
	repoID, err := reposeed.Seed(t.Context(), hubDB, db.RepoIdentity{
		Platform: "gitlab", PlatformHost: platformHost,
		Key:   platform.RepositoryIDKey(7),
		Owner: "acme", Name: "widget", RepoPath: "acme/widget",
	})
	require.NoError(err)
	serverfake.SeedPRForRepo(
		t, hubDB, repoID, platformHost, "acme", "widget", mrNumber,
		serverfake.WithSeedPRHeadSHA(headSHA), serverfake.WithSeedPRBaseSHA(baseSHA),
		withSeedPRHeadRepoCloneURL(cloneURL),
	)
	require.NoError(hubDB.UpdateDiffSHAs(
		t.Context(), repoID, mrNumber, headSHA, baseSHA, baseSHA,
	))
	require.NoError(hubDB.UpdateRepoProviderObservation(
		t.Context(), repoID, db.RepoProviderMetadata{
			CloneURL: cloneURL, DefaultBranch: "main",
		}, nil, nil,
	))

	hubCredentials, err := federationauth.Open(
		filepath.Join(t.TempDir(), "hub-credentials.json"),
	)
	require.NoError(err)
	token, err := hubCredentials.MintInbound(
		proxyTestNodeID, federationauth.SpokeToHubScopes(),
	)
	require.NoError(err)
	hubServer := New(
		hubDB, nil, nil, "/", nil,
		ServerOptions{
			DaemonAccess: authapi.DaemonAccessOptions{
				Token: "hub-local-secret", RequireAPIAuth: true,
			},
			FederationSpokeID:                  proxyTestHubID,
			FederationCredentials:              hubCredentials,
			DisableWorkspaceBackgroundMonitors: true,
		},
	)
	t.Cleanup(func() { serverfake.GracefulShutdown(t, hubServer) })
	hub := httptest.NewTLSServer(hubServer)
	t.Cleanup(hub.Close)

	spokeCredentials, err := federationauth.Open(filepath.Join(t.TempDir(), "spoke-credentials.json"))
	require.NoError(err)
	require.NoError(spokeCredentials.StoreOutbound(
		proxyTestHubID, token, federationauth.SpokeToHubScopes(),
	))
	nodeConfig := &config.Config{Fleet: config.Fleet{
		Enabled: true, Role: config.FleetRoleSpoke,
		Hub: &config.FleetHub{
			NodeID: proxyTestHubID, BaseURL: hub.URL,
		},
	}}
	nodeServer := New(dbtest.Open(t), nil, nil, "/", nodeConfig, ServerOptions{
		FederationSpokeID: proxyTestNodeID, FederationSpokeActive: true,
		FederationCredentials: spokeCredentials,
		FederationHTTPClient:  hub.Client(),
		Clones: gitclone.New(t.TempDir(), descriptorCloneRoutes{
			source: serverfake.TestTokenSource("spoke-git-token"),
		}),
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, nodeServer) })

	response := testutil.DoJSON(
		t, nodeServer, http.MethodGet,
		"/api/v1/host/"+platformHost+"/pulls/gitlab/acme/widget/7/commits", nil)

	require.Equal(http.StatusOK, response.Code, response.Body.String())
	assert.Contains(response.Body.String(), headSHA)
}

func (r descriptorCloneRoutes) ReadSourceForRepo(
	platformName, host, owner, name string,
) tokenauth.Source {
	if r.readSource != nil && owner == "acme" && (name == "widget" || name == "widgets") {
		return r.readSource
	}
	return r.SourceForRepo(platformName, host, owner, name)
}

func (descriptorCloneRoutes) FallbackSource(string) tokenauth.Source { return nil }

func TestDiffDescriptorRoundTripSeedsNodeRepositoryCatalog(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hubDB := dbtest.Open(t)
	acquireRootWorkspaceGitSlot(t)
	remote, head := gitfixture.ForkPullRemote(t, "feature", 42)
	base := gitfixture.SHA(t, remote, "main")
	serverfake.SeedPR(t, hubDB, "acme", "widget", 42)
	repo, err := hubDB.GetRepoByIdentity(t.Context(), db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Owner: "acme", Name: "widget", RepoPath: "acme/widget",
	})
	require.NoError(err)
	require.NotNil(repo)
	id := testutil.FixtureRepoID("acme", "widget")
	var attempts atomic.Int32
	mock := &serverfake.MockGH{
		GetRepositoryFn: func(context.Context, string, string) (*gh.Repository, error) {
			return &gh.Repository{ID: &id, Name: new("widget"), Owner: &gh.User{Login: new("acme")}, CloneURL: &remote, DefaultBranch: new("main")}, nil
		},
		GetPullRequestFn: func(context.Context, string, string, int) (*gh.PullRequest, error) {
			if attempts.Add(1) == 1 {
				return nil, errors.New("provider offline")
			}
			when := gh.Timestamp{Time: time.Now().UTC().Add(time.Minute)}
			return &gh.PullRequest{ID: new(int64(42000)), Number: new(42), Title: new("Change"), State: new("open"), CreatedAt: &when, UpdatedAt: &when, Head: &gh.PullRequestBranch{SHA: &head, Ref: new("feature")}, Base: &gh.PullRequestBranch{SHA: &base, Ref: new("main")}}, nil
		},
	}
	mock.KnowRoute(id, "acme", "widget")
	clones := gitclone.New(t.TempDir(), nil)
	t.Cleanup(clones.Wait)
	ref := ghclient.RepoRef{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget", RepoPath: "acme/widget", Key: repo.Key, CloneURL: remote}
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": mock}, hubDB, clones, []ghclient.RepoRef{ref}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	hubCredentials, err := federationauth.Open(
		t.TempDir() + "/hub-credentials.json",
	)
	require.NoError(err)
	token, err := hubCredentials.MintInbound(
		proxyTestNodeID, federationauth.SpokeToHubScopes(),
	)
	require.NoError(err)
	hubServer := New(
		hubDB, syncer, nil, "/", nil,
		ServerOptions{
			Clones: clones,
			DaemonAccess: authapi.DaemonAccessOptions{
				Token: "hub-local-secret", RequireAPIAuth: true,
			},
			FederationSpokeID:                  proxyTestHubID,
			FederationCredentials:              hubCredentials,
			DisableWorkspaceBackgroundMonitors: true,
		},
	)
	observedAt := time.Date(2026, time.August, 22, 14, 0, 0, 0, time.UTC)
	hubServer.now = func() time.Time { return observedAt }
	t.Cleanup(func() { serverfake.GracefulShutdown(t, hubServer) })
	hub := httptest.NewTLSServer(hubServer)
	t.Cleanup(hub.Close)

	spokeCredentials, err := federationauth.Open(t.TempDir() + "/spoke-credentials.json")
	require.NoError(err)
	require.NoError(spokeCredentials.StoreOutbound(
		proxyTestHubID, token, federationauth.SpokeToHubScopes(),
	))
	nodeDB := dbtest.Open(t)
	nodeConfig := &config.Config{Fleet: config.Fleet{
		Enabled: true, Role: config.FleetRoleSpoke,
		Hub: &config.FleetHub{
			NodeID: proxyTestHubID, BaseURL: hub.URL,
		},
	}}
	_, err = reposeed.Seed(t.Context(), nodeDB, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	nodeClones := gitclone.New(t.TempDir(), nil)
	t.Cleanup(nodeClones.Wait)
	nodeServer := New(nodeDB, nil, nil, "/", nodeConfig, ServerOptions{
		Clones:                             nodeClones,
		FederationSpokeID:                  proxyTestNodeID,
		FederationSpokeActive:              true,
		FederationCredentials:              spokeCredentials,
		FederationHTTPClient:               hub.Client(),
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, nodeServer) })

	item := mcpserver.ItemIdentity{Type: "pr", Provider: "github", PlatformHost: "github.com", RepoKey: repo.Key, Owner: "acme", Name: "widget", Number: 42}
	for _, patches := range []bool{false, true} {
		_, err = nodeServer.MCPBackend().GetPullDiff(t.Context(), item, patches)
		var problem *mcpserver.Error
		require.ErrorAs(err, &problem)
		assert.True(problem.Retryable, problem.Kind)
		assert.Equal("repositoryDownloading", problem.Details["reason"])
		hubServer.bg.Wait()
	}
	require.EqualValues(2, attempts.Load())
	// Descriptors require a network URL, while the hub cloned a local test remote.
	require.NoError(hubDB.UpdateRepoProviderObservation(
		t.Context(), repo.ID, db.RepoProviderMetadata{
			CloneURL:      "https://github.com/acme/widget.git",
			DefaultBranch: "main",
			Private:       new(true),
		}, nil, nil,
	))

	descriptor, err := nodeServer.providerSource.GetDiffDescriptor(
		t.Context(), pullapi.ItemIdentity{
			Provider: "github", PlatformHost: "github.com",
			Owner: "acme", Name: "widget", Number: 42,
		},
	)
	require.NoError(err)
	assert.Equal(head, descriptor.DiffHeadSHA)
	assert.Equal(base, descriptor.DiffBaseSHA)
	assert.Equal(base, descriptor.MergeBaseSHA)
	assert.Equal(observedAt, descriptor.Repository.ObservedAt)

	observed, err := nodeDB.GetRepositoryByProviderID(
		t.Context(), platform.RepositoryIdentity{
			Provider: "github", PlatformHost: "github.com", Key: repo.Key,
		},
	)
	require.NoError(err)
	require.NotNil(observed)
	assert.Equal("https://github.com/acme/widget.git", observed.Repository.CloneURL)
	assert.Equal("main", observed.Repository.DefaultBranch)
	assert.Equal(new(true), observed.Repository.Private)
	nodePull, err := nodeDB.GetMergeRequestByRepoIDAndNumber(
		t.Context(), observed.Repository.ID, 42,
	)
	require.NoError(err)
	assert.Nil(nodePull, "descriptors must not become a spoke-side provider item cache")
}

func TestRemoteAdHocWorkspaceCreationSeedsSpokeRepositoryCatalog(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hubDB := dbtest.Open(t)
	repoID, err := reposeed.Seed(t.Context(), hubDB, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	require.NoError(hubDB.UpdateRepoProviderObservation(
		t.Context(), repoID, db.RepoProviderMetadata{
			CloneURL:      "https://github.com/acme/widget.git",
			DefaultBranch: "main",
		}, nil, nil,
	))

	hubCredentials, err := federationauth.Open(
		filepath.Join(t.TempDir(), "hub-credentials.json"),
	)
	require.NoError(err)
	token, err := hubCredentials.MintInbound(
		proxyTestNodeID, federationauth.SpokeToHubScopes(),
	)
	require.NoError(err)
	hubServer := New(hubDB, nil, nil, "/", nil, ServerOptions{
		DaemonAccess: authapi.DaemonAccessOptions{
			Token: "hub-local-secret", RequireAPIAuth: true,
		},
		FederationSpokeID:                  proxyTestHubID,
		FederationCredentials:              hubCredentials,
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, hubServer) })
	hub := httptest.NewTLSServer(hubServer)
	t.Cleanup(hub.Close)

	spokeCredentials, err := federationauth.Open(
		filepath.Join(t.TempDir(), "spoke-credentials.json"),
	)
	require.NoError(err)
	require.NoError(spokeCredentials.StoreOutbound(
		proxyTestHubID, token, federationauth.SpokeToHubScopes(),
	))
	spokeDB := dbtest.Open(t)
	spokeConfig := &config.Config{Fleet: config.Fleet{
		Enabled: true, Role: config.FleetRoleSpoke,
		Hub: &config.FleetHub{NodeID: proxyTestHubID, BaseURL: hub.URL},
	}}
	spokeServer := New(spokeDB, nil, nil, "/", spokeConfig, ServerOptions{
		FederationSpokeID:                  proxyTestNodeID,
		FederationSpokeActive:              true,
		FederationCredentials:              spokeCredentials,
		FederationHTTPClient:               hub.Client(),
		WorktreeDir:                        t.TempDir(),
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, spokeServer) })

	response := testutil.DoJSON(
		t, spokeServer, http.MethodPost,
		"/api/v1/host/github.com/repo/github/acme/widget/workspaces",
		map[string]any{"branch": "work/remote-create"})

	require.Equal(http.StatusAccepted, response.Code, response.Body.String())
	observed, err := spokeDB.GetRepositoryByProviderID(
		t.Context(), platform.RepositoryIdentity{
			Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001),
		},
	)
	require.NoError(err)
	require.NotNil(observed)
	assert.Equal("acme", observed.Repository.Owner)
	assert.Equal("widget", observed.Repository.Name)
}

func TestWorkspaceLaunchSpecRoundTripSeedsNodeRepositoryCatalog(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	hubDB := dbtest.Open(t)
	serverfake.SeedPR(t, hubDB, "acme", "widgets", 42)

	hubCredentials, err := federationauth.Open(
		filepath.Join(t.TempDir(), "hub-credentials.json"),
	)
	require.NoError(err)
	token, err := hubCredentials.MintInbound(
		proxyTestNodeID, federationauth.SpokeToHubScopes(),
	)
	require.NoError(err)
	hubServer := New(
		hubDB, nil, nil, "/", nil,
		ServerOptions{
			DaemonAccess: authapi.DaemonAccessOptions{
				Token: "hub-local-secret", RequireAPIAuth: true,
			},
			FederationSpokeID:                  proxyTestHubID,
			FederationCredentials:              hubCredentials,
			DisableWorkspaceBackgroundMonitors: true,
		},
	)
	issuedAt := time.Date(2026, time.August, 22, 16, 30, 0, 0, time.UTC)
	hubServer.now = func() time.Time { return issuedAt }
	t.Cleanup(func() { serverfake.GracefulShutdown(t, hubServer) })
	hub := httptest.NewTLSServer(hubServer)
	t.Cleanup(hub.Close)

	spokeCredentials, err := federationauth.Open(
		filepath.Join(t.TempDir(), "spoke-credentials.json"),
	)
	require.NoError(err)
	require.NoError(spokeCredentials.StoreOutbound(
		proxyTestHubID, token, federationauth.SpokeToHubScopes(),
	))
	nodeDB := dbtest.Open(t)
	nodeConfig := &config.Config{Fleet: config.Fleet{
		Enabled: true, Role: config.FleetRoleSpoke,
		Hub: &config.FleetHub{
			NodeID: proxyTestHubID, BaseURL: hub.URL,
		},
	}}
	nodeServer := New(nodeDB, nil, nil, "/", nodeConfig, ServerOptions{
		FederationSpokeID:     proxyTestNodeID,
		FederationSpokeActive: true,
		FederationCredentials: spokeCredentials,
		FederationHTTPClient:  hub.Client(),
		Clones: gitclone.New(t.TempDir(), descriptorCloneRoutes{
			source: serverfake.TestTokenSource("spoke-git-token"),
		}),
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, nodeServer) })

	spec, err := nodeServer.providerSource.ResolveWorkspaceLaunchSpec(
		t.Context(), providerplane.WorkspaceLaunchRequest{
			Repository: providerplane.RepositoryRoute{
				Provider: "github", PlatformHost: "github.com",
				Owner: "acme", Name: "widgets",
			},
			ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42,
		},
	)
	require.NoError(err)
	assert.Equal(platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widgets")), spec.Repository.Key)
	assert.Equal(issuedAt, spec.IssuedAt)

	observed, err := nodeDB.GetRepositoryByProviderID(
		t.Context(), platform.RepositoryIdentity{
			Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widgets")),
		},
	)
	require.NoError(err)
	require.NotNil(observed)
	assert.Equal("https://github.com/acme/widgets.git", observed.Repository.CloneURL)
	assert.Equal("main", observed.Repository.DefaultBranch)
	nodePull, err := nodeDB.GetMergeRequestByRepoIDAndNumber(
		t.Context(), observed.Repository.ID, 42,
	)
	require.NoError(err)
	assert.Nil(nodePull, "launch facts must not become a spoke-side provider item cache")

	readOnly := &spokeapi.HubProviderSource{
		Client: nodeServer.providerSource.Client,
		Db:     dbtest.Open(t),
		Clones: gitclone.New(t.TempDir(), descriptorCloneRoutes{
			readSource: serverfake.TestTokenSource("spoke-read-token"),
		}),
	}
	_, err = readOnly.ResolveWorkspaceLaunchSpec(
		t.Context(), providerplane.WorkspaceLaunchRequest{
			Repository: providerplane.RepositoryRoute{
				Provider: "github", PlatformHost: "github.com",
				Owner: "acme", Name: "widgets",
			},
			ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42,
		},
	)
	require.Error(err)
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok)
	assert.Equal(httpapi.CodeGitCredentialUnavailable, problem.Code)
}

func TestNodeCloneReadsRequireFreshDescriptorAndComputeLocally(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hubDB := dbtest.Open(t)
	serverfake.SeedPR(t, hubDB, "acme", "widgets", 1)
	diffRepo, err := testutil.SetupDiffRepo(t.Context(), t.TempDir(), hubDB)
	require.NoError(err)
	const hostedCloneURL = "https://github.com/acme/widgets.git"
	sourceClone, err := diffRepo.Manager.ClonePathForContext(
		gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: diffRepo.Key}),
		"github", "github.com", "acme", "widgets",
	)
	require.NoError(err)
	repository, err := hubDB.GetRepositoryByProviderID(
		t.Context(), platform.RepositoryIdentity{
			Provider: "github", PlatformHost: "github.com", Key: diffRepo.Key,
		},
	)
	require.NoError(err)
	require.NotNil(repository)
	require.NoError(hubDB.UpdateRepoProviderObservation(
		t.Context(), repository.Repository.ID, db.RepoProviderMetadata{
			WebURL: "https://github.com/acme/widgets", CloneURL: hostedCloneURL,
			DefaultBranch: "main",
		}, nil, nil,
	))

	hubCredentials, err := federationauth.Open(
		t.TempDir() + "/hub-credentials.json",
	)
	require.NoError(err)
	token, err := hubCredentials.MintInbound(
		proxyTestNodeID, federationauth.SpokeToHubScopes(),
	)
	require.NoError(err)
	hubServer := New(
		hubDB, nil, nil, "/", nil,
		ServerOptions{
			DaemonAccess: authapi.DaemonAccessOptions{
				Token: "hub-local-secret", RequireAPIAuth: true,
			},
			FederationSpokeID:                  proxyTestHubID,
			FederationCredentials:              hubCredentials,
			DisableWorkspaceBackgroundMonitors: true,
		},
	)
	observedAt := time.Date(2026, time.August, 22, 15, 0, 0, 0, time.UTC)
	hubServer.now = func() time.Time { return observedAt }
	t.Cleanup(func() { serverfake.GracefulShutdown(t, hubServer) })
	hub := httptest.NewTLSServer(hubServer)

	spokeCredentials, err := federationauth.Open(t.TempDir() + "/spoke-credentials.json")
	require.NoError(err)
	require.NoError(spokeCredentials.StoreOutbound(
		proxyTestHubID, token, federationauth.SpokeToHubScopes(),
	))
	nodeConfig := &config.Config{Fleet: config.Fleet{
		Enabled: true, Role: config.FleetRoleSpoke,
		Hub: &config.FleetHub{
			NodeID: proxyTestHubID, BaseURL: hub.URL,
		},
	}}
	nodeDB := dbtest.Open(t)
	nodeClones := gitclone.New(
		filepath.Join(t.TempDir(), "spoke-clones"),
		descriptorCloneRoutes{readSource: serverfake.TestTokenSource("spoke-read-token")},
	)
	nodeClone, err := nodeClones.ClonePathForContext(
		gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: diffRepo.Key}),
		"github", "github.com", "acme", "widgets",
	)
	require.NoError(err)
	seedNodeClone := func(target string) {
		require.NoError(os.MkdirAll(filepath.Dir(target), 0o755))
		_, stderr, runErr := gitsafe.Runner().Run(
			t.Context(), "", nil, "clone", "--bare", sourceClone, target,
		)
		require.NoError(runErr, string(stderr))
		_, stderr, runErr = gitsafe.Runner().Run(
			t.Context(), target, nil, "config", "remote.origin.url", hostedCloneURL,
		)
		require.NoError(runErr, string(stderr))
		_, stderr, runErr = gitsafe.Runner().Run(
			t.Context(), target, nil, "config", "--add",
			"url."+sourceClone+".insteadOf", hostedCloneURL,
		)
		require.NoError(runErr, string(stderr))
		_, stderr, runErr = gitsafe.Runner().Run(
			t.Context(), target, nil, "update-ref",
			"refs/remotes/origin/main", "refs/heads/main",
		)
		require.NoError(runErr, string(stderr))
		_, stderr, runErr = gitsafe.Runner().Run(
			t.Context(), target, nil, "symbolic-ref",
			"refs/remotes/origin/HEAD", "refs/remotes/origin/main",
		)
		require.NoError(runErr, string(stderr))
	}
	seedNodeClone(nodeClone)
	nodeServer := New(nodeDB, nil, nil, "/", nodeConfig, ServerOptions{
		FederationSpokeID:                  proxyTestNodeID,
		FederationSpokeActive:              true,
		FederationCredentials:              spokeCredentials,
		FederationHTTPClient:               hub.Client(),
		Clones:                             nodeClones,
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, nodeServer) })

	for _, path := range []string{
		"/api/v1/pulls/github/acme/widgets/1/diff",
		"/api/v1/pulls/github/acme/widgets/1/commits",
		"/api/v1/pulls/github/acme/widgets/1/files",
		"/api/v1/pulls/github/acme/widgets/1/file-preview?path=internal/cache.go",
		"/api/v1/repo/github/acme/widgets/browser/refs",
	} {
		response := testutil.DoJSON(t, nodeServer, http.MethodGet, path, nil)
		assert.Equal(http.StatusOK, response.Code, "%s: %s", path, response.Body.String())
	}

	observed, err := nodeDB.GetRepositoryByProviderID(
		t.Context(), platform.RepositoryIdentity{
			Provider: "github", PlatformHost: "github.com", Key: diffRepo.Key,
		},
	)
	require.NoError(err)
	require.NotNil(observed)
	nodePull, err := nodeDB.GetMergeRequestByRepoIDAndNumber(
		t.Context(), observed.Repository.ID, 1,
	)
	require.NoError(err)
	assert.Nil(nodePull)

	credentiallessDB := dbtest.Open(t)
	credentiallessNode := New(
		credentiallessDB, nil, nil, "/", nodeConfig,
		ServerOptions{
			FederationSpokeID:                  proxyTestNodeID,
			FederationSpokeActive:              true,
			FederationCredentials:              spokeCredentials,
			FederationHTTPClient:               hub.Client(),
			Clones:                             gitclone.New(t.TempDir(), nil),
			DisableWorkspaceBackgroundMonitors: true,
		},
	)
	t.Cleanup(func() { serverfake.GracefulShutdown(t, credentiallessNode) })
	credentialProblem := testutil.DoJSON(
		t, credentiallessNode, http.MethodGet,
		"/api/v1/pulls/github/acme/widgets/1/diff", nil)

	require.Equal(http.StatusServiceUnavailable, credentialProblem.Code)
	var problem httpapi.ProblemError
	require.NoError(json.NewDecoder(credentialProblem.Body).Decode(&problem))
	assert.Equal(httpapi.CodeGitCredentialUnavailable, problem.Code)
	credentialBrowserProblem := testutil.DoJSON(
		t, credentiallessNode, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/refs", nil)

	require.Equal(http.StatusServiceUnavailable, credentialBrowserProblem.Code)
	require.NoError(json.NewDecoder(credentialBrowserProblem.Body).Decode(&problem))
	assert.Equal(httpapi.CodeGitCredentialUnavailable, problem.Code)

	// Graceful hub shutdown closes long-lived federation streams
	// before the listener drains; mirror that ordering here before simulating
	// the outage with httptest.Server.Close.
	hubServer.Hub().Close()
	hub.Close()
	outage := testutil.DoJSON(
		t, nodeServer, http.MethodGet,
		"/api/v1/pulls/github/acme/widgets/1/diff", nil)

	require.Equal(http.StatusServiceUnavailable, outage.Code, outage.Body.String())
	require.NoError(json.NewDecoder(outage.Body).Decode(&problem))
	assert.Equal(httpapi.CodeHubUnavailable, problem.Code)
	browserOutage := testutil.DoJSON(
		t, nodeServer, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/refs", nil)

	require.Equal(http.StatusServiceUnavailable, browserOutage.Code)
	require.NoError(json.NewDecoder(browserOutage.Body).Decode(&problem))
	assert.Equal(httpapi.CodeHubUnavailable, problem.Code)

	localCtx := gitclone.WithRepositoryIdentity(
		t.Context(), platform.RepositoryIdentity{Key: diffRepo.Key},
	)
	localDiff, err := nodeClones.Diff(
		localCtx, "github", "github.com", "acme", "widgets",
		diffRepo.BaseSHA, diffRepo.HeadSHA, false,
	)
	require.NoError(err)
	assert.NotEmpty(localDiff.Files,
		"workspace-local Git reads remain available without the hub")
}
