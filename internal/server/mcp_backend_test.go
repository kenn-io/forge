package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/spokeapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
)

func TestExecutionWorkerMCPOperationsReportUnavailable(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	cfg := &config.Config{}
	cfg.DataDir = t.TempDir()
	cfg.ExecutionWorker = config.ExecutionWorker{
		Enabled: true, UID: 1001, GitHubUserID: 1234, BrokerSocket: "/run/example/broker.sock",
	}
	worker := New(dbtest.Open(t), nil, nil, "/", cfg, ServerOptions{
		ExecutionWorker: true, FederationSpokeID: "0123456789abcdef0123456789abcdef",
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, worker) })
	backend := worker.MCPBackend()
	item := mcpserver.ItemIdentity{
		Type: "pr", Provider: "github", PlatformHost: "github.com",
		RepoKey: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget", Number: 42,
	}

	issue := item
	issue.Type = "issue"
	operations := map[string]func() error{
		"list repositories": func() error {
			_, err := backend.ListRepositories(t.Context())
			return err
		},
		"list pulls": func() error {
			_, err := backend.ListPulls(t.Context(), mcpserver.ItemListQuery{})
			return err
		},
		"list issues": func() error {
			_, err := backend.ListIssues(t.Context(), mcpserver.ItemListQuery{})
			return err
		},
		"get pull": func() error {
			_, err := backend.GetPull(t.Context(), item)
			return err
		},
		"get issue": func() error {
			_, err := backend.GetIssue(t.Context(), issue)
			return err
		},
		"get pull diff with patches": func() error {
			_, err := backend.GetPullDiff(t.Context(), item, true)
			return err
		},
		"get pull diff without patches": func() error {
			_, err := backend.GetPullDiff(t.Context(), item, false)
			return err
		},
		"get pull stack": func() error {
			_, err := backend.GetPullStack(t.Context(), item)
			return err
		},
		"put worklist": func() error {
			_, err := backend.PutWorklist(t.Context(), mcpserver.WorklistPut{
				Title: "Merge today", Items: []mcpserver.WorklistPutItem{{Item: item}},
			})
			return err
		},
		"get worklist": func() error {
			_, err := backend.GetWorklist(t.Context(), 1)
			return err
		},
		"list worklists": func() error {
			_, err := backend.ListWorklists(t.Context(), false)
			return err
		},
		"dismiss worklist": func() error {
			_, err := backend.DismissWorklist(t.Context(), 1)
			return err
		},
		"clear worklist marks": func() error {
			_, err := backend.ClearWorklistMarks(t.Context(), 1)
			return err
		},
		"import worklist": func() error {
			_, err := backend.ImportWorklist(t.Context(), "v1.AAAA")
			return err
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			var err error
			require.NotPanics(t, func() { err = operation() })
			var backendErr *mcpserver.Error
			require.ErrorAs(t, err, &backendErr)
			assert.Equal(t, string(httpapi.CodeServiceUnavailable), backendErr.Code)
			assert.Equal(t, "unavailable", backendErr.Kind)
		})
	}
}

func TestMCPBackendTranslatesInactivePasteModeToRetryableError(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	worktree := t.TempDir()
	workspaceID := "ws-mcp-initial-message"
	require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
		ID: workspaceID, Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widgets",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42,
		GitHeadRef: "feature/message", WorkspaceBranch: "feature/message",
		WorktreePath: worktree, TmuxSession: "forge-mcp-initial-message", Status: "ready",
	}))

	// The fake PTY owner never emits the bracketed-paste enable sequence, so
	// the real runtime manager rejects the write and the real workspace
	// service raises its input-mode-not-ready signal across this boundary.
	owner := &fakeRuntimeOwner{}
	runtime := localruntime.NewManager(localruntime.Options{
		Targets: []localruntime.LaunchTarget{{
			Key: "codex", Label: "Codex", Kind: localruntime.LaunchTargetAgent,
			Source: "test", Command: []string{"unused"}, Available: true,
		}},
		PtyOwnerRuntime: owner,
	})
	t.Cleanup(runtime.Shutdown)
	session, err := runtime.Launch(ctx, workspaceID, worktree, "codex")
	require.NoError(err)
	srv := wiredServer(&Server{workspaceAPI: workspaceapi.New(workspaceapi.Deps{
		DB: database, Workspaces: workspacetest.NewManager(t, database, t.TempDir()),
		Runtime: runtime,
	})})

	_, err = srv.MCPBackend().SubmitInitialMessage(ctx, mcpserver.InitialMessageRequest{
		WorkspaceID: workspaceID, RuntimeSessionKey: session.Key,
		TargetKey: "codex", Message: "first\nsecond",
	})

	var backendErr *mcpserver.Error
	require.ErrorAs(err, &backendErr)
	assert.Equal(mcpserver.ErrorCodeInitialMessageInputModeNotReady, backendErr.Code)
	assert.Equal("unavailable", backendErr.Kind)
	assert.True(backendErr.Retryable)
	assert.False(backendErr.Ambiguous)
}

func TestMCPPullWorkspaceDuplicateUsesStableConflictCode(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	_, database, _, _, srv := setupTestServerWithWorkspacesServer(t, nil)
	ctx := t.Context()
	repo, err := database.GetRepoByIdentity(ctx, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	require.NotNil(repo)
	item := mcpserver.ItemIdentity{
		Type: "pr", Provider: "github", PlatformHost: "github.com",
		RepoKey: repo.Key,
		Owner:   "acme", Name: "widget", Number: 1,
	}

	_, err = srv.MCPBackend().CreatePullWorkspace(ctx, item, true)
	require.NoError(err)
	_, err = srv.MCPBackend().CreatePullWorkspace(ctx, item, true)

	var backendErr *mcpserver.Error
	require.ErrorAs(err, &backendErr)
	assert.Equal("conflict", backendErr.Kind)
	assert.Equal(mcpserver.ErrorCodeWorkspaceAlreadyExists, backendErr.Code)
}

type recordingMCPLaunchResolver struct {
	*Server
	requests []providerplane.WorkspaceLaunchRequest
}

func (r *recordingMCPLaunchResolver) ResolveWorkspaceLaunchSpec(
	ctx context.Context, request providerplane.WorkspaceLaunchRequest,
) (db.WorkspaceLaunchSpec, error) {
	r.requests = append(r.requests, request)
	return r.Server.ResolveWorkspaceLaunchSpec(ctx, request)
}

func TestMCPWorkspaceReusePreservesRepositoryIdentity(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	for _, itemType := range []string{db.WorkspaceItemTypePullRequest, db.WorkspaceItemTypeIssue} {
		t.Run(itemType, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			database := dbtest.Open(t)
			serverfake.SeedPR(t, database, "acme", "widget", 42)
			serverfake.SeedIssue(t, database, "acme", "widget", 42, "open")
			serverfake.SeedWorkspace(t, database, "ws-existing", "acme", "widget", itemType, 42)
			resolver := httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database})
			srv := &Server{db: database, repoResolver: resolver, now: time.Now}
			spec, err := srv.ResolveWorkspaceLaunchSpec(t.Context(), providerplane.WorkspaceLaunchRequest{
				Repository: providerplane.RepositoryRoute{
					Provider: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget",
				},
				RepoKey: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")), ItemType: itemType, ItemNumber: 42,
				GitHeadRef: "feature/ws-existing",
			})
			require.NoError(err)
			require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), "ws-existing", spec))
			launchResolver := &recordingMCPLaunchResolver{Server: srv}
			srv.workspaceAPI = workspaceapi.New(workspaceapi.Deps{
				DB: database, Resolver: resolver, Workspaces: workspacetest.NewManager(t, database, t.TempDir()),
				LaunchSpecResolver: launchResolver, EnrichmentDisabled: true,
			})
			t.Cleanup(func() {
				require.NoError(srv.workspaceAPI.Shutdown(context.WithoutCancel(t.Context())))
			})
			item := mcpserver.ItemIdentity{
				Provider: "github", PlatformHost: "github.com", RepoKey: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
				Owner: "acme", Name: "widget", Number: 42,
			}
			if itemType == db.WorkspaceItemTypePullRequest {
				_, err := srv.MCPBackend().CreatePullWorkspace(t.Context(), item, true)
				var backendErr *mcpserver.Error
				require.ErrorAs(err, &backendErr)
				assert.Equal(mcpserver.ErrorCodeWorkspaceAlreadyExists, backendErr.Code)
			} else {
				result, err := srv.MCPBackend().CreateIssueWorkspace(t.Context(), item, true)
				require.NoError(err)
				assert.Equal("ws-existing", result.ID)
			}
			// Reuse must pass through admission with the identity MCP validated,
			// even when an existing workspace means no new row is written.
			require.Len(launchResolver.requests, 1)
			assert.Equal(platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")), launchResolver.requests[0].RepoKey)
		})
	}
}

func TestMCPAdHocWorkspaceRejectsRouteReplacementBeforeReuse(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	identity := serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget")
	_, err := database.ObserveRepository(ctx, identity)
	require.NoError(err)
	resolver := httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database})
	srv := &Server{db: database, repoResolver: resolver}
	srv.workspaceAPI = workspaceapi.New(workspaceapi.Deps{
		DB: database, Resolver: resolver, Workspaces: workspacetest.NewManager(t, database, t.TempDir()),
		EnrichmentDisabled: true,
		ResolveRepository: func(requestCtx context.Context, route providerplane.RepositoryRoute, repoKey platform.RepositoryKey) (*db.Repo, error) {
			// Provider sync can reassign the route after MCP validates it.
			identity.Key = platform.RepositoryIDKey(1002)
			replacement, observeErr := database.ObserveRepository(ctx, identity)
			require.NoError(observeErr)
			require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
				ID: "ws-replacement", RepoID: replacement.Repository.ID,
				Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
				ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: "adhoc:feature/work",
				GitHeadRef: "feature/work", WorkspaceBranch: "feature/work",
				WorktreePath: t.TempDir(), Status: "ready",
			}))
			repo, lookupErr := resolver.LookupSelection(requestCtx, route.Provider, route.PlatformHost, route.Owner, route.Name, repoKey)
			if lookupErr != nil {
				return nil, httpapi.ProviderRouteLookupError(lookupErr)
			}
			return repo.Row(), nil
		},
	})
	t.Cleanup(func() {
		require.NoError(srv.workspaceAPI.Shutdown(context.WithoutCancel(ctx)))
	})

	result, err := srv.MCPBackend().CreateAdHocWorkspace(ctx, mcpserver.RepositoryIdentity{
		Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
		Owner: "acme", Name: "widget",
	}, "feature/work")

	var backendErr *mcpserver.Error
	require.ErrorAs(err, &backendErr)
	assert.Equal(string(httpapi.CodeRepoNotFound), backendErr.Code)
	assert.Empty(result.ID)
}

func TestMCPWorkspaceRepositoryRejectsHubDescriptorWithAnotherID(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	database := dbtest.Open(t)
	descriptor := providerplane.RepositoryDescriptor{
		ProtocolVersion: federation.ProtocolVersion,
		Provider:        "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002),
		Owner: "acme", Name: "widget", CloneURL: "https://github.com/acme/widget.git",
		DefaultBranch: "main", ObservedAt: time.Date(2026, time.August, 24, 12, 0, 0, 0, time.UTC),
	}
	encoded, err := json.Marshal(descriptor)
	require.NoError(err)
	client := providerPlaneClientFunc(func(
		_ context.Context, scope federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		require.Equal(federationauth.ScopeProviderRead, scope)
		require.Equal("/api/v1/federation/provider/repository-descriptor", request.URL.Path)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(encoded)),
			Request:    request,
		}, nil
	})
	srv := New(database, nil, nil, "/", nil, ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	srv.providerSource = &spokeapi.HubProviderSource{Client: client, Db: database}
	backend := mcpBackend{server: srv}

	_, err = backend.resolveWorkspaceRepository(t.Context(), mcpserver.RepositoryIdentity{
		Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001),
		Owner: "acme", Name: "widget",
	})

	var backendErr *mcpserver.Error
	require.ErrorAs(err, &backendErr)
	assert.Equal(t, "not_found", backendErr.Kind)
	assert.Equal(t, string(httpapi.CodeRepoNotFound), backendErr.Code)
}

func TestMCPBackendResolvesRepositoryByProviderIDAcrossRename(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, database, _ := setupTestServer(t)
	ctx := t.Context()
	serverfake.SeedPR(t, database, "acme", "widget", 42, serverfake.WithSeedPRTitle("renamed repository pull"))
	repo, err := database.GetRepoByIdentity(ctx, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	require.NotNil(repo)
	renamed := db.GitHubRepoIdentity("github.com", "acme", "gadget")
	renamed.Key = repo.Key
	_, err = database.ObserveRepository(ctx, renamed)
	require.NoError(err)
	backend := srv.MCPBackend()

	// The request still names the old route; the provider ID decides which
	// repository is read, and the read follows it to its current route.
	detail, err := backend.GetPull(ctx, mcpserver.ItemIdentity{
		Type: "pr", Provider: "github", PlatformHost: "github.com",
		RepoKey: repo.Key, Owner: "acme", Name: "widget", Number: 42,
	})
	require.NoError(err)
	require.NotNil(detail.Pull)
	assert.Equal("renamed repository pull", detail.Pull.Title)
	assert.Equal("gadget", detail.Pull.Repository.Name)
	assert.Equal(repo.Key, detail.Pull.Repository.Key)

	repoID, ok := repo.Key.ID()
	require.True(ok)
	_, err = backend.GetPull(ctx, mcpserver.ItemIdentity{
		Type: "pr", Provider: "github", PlatformHost: "github.com",
		RepoKey: platform.RepositoryIDKey(repoID + 1), Owner: "acme", Name: "gadget", Number: 42,
	})
	var backendErr *mcpserver.Error
	require.ErrorAs(err, &backendErr)
	assert.Equal("not_found", backendErr.Kind)
	assert.Equal(string(httpapi.CodeRepoNotFound), backendErr.Code)
}

func TestMCPBackendRejectsIDWhoseRouteWasReusedByAnotherRepository(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, database, _ := setupTestServer(t)
	ctx := t.Context()
	serverfake.SeedPR(t, database, "acme", "widget", 42)
	repo, err := database.GetRepoByIdentity(ctx, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	require.NotNil(repo)
	_, err = database.ObserveRepository(ctx, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002),
		Owner: "acme", Name: "widget", RepoPath: "acme/widget",
	})
	require.NoError(err)

	_, err = srv.MCPBackend().GetPull(ctx, mcpserver.ItemIdentity{
		Type: "pr", Provider: "github", PlatformHost: "github.com",
		RepoKey: repo.Key, Owner: "acme", Name: "widget", Number: 42,
	})

	var backendErr *mcpserver.Error
	require.ErrorAs(err, &backendErr)
	assert.Equal("not_found", backendErr.Kind)
	assert.Equal(string(httpapi.CodeRepoNotFound), backendErr.Code)
}

func TestWorkspaceLookupVisibility(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	serverfake.SeedPR(t, database, "acme", "widget", 42)
	serverfake.SeedIssue(t, database, "acme", "widget", 42, "open")
	serverfake.SeedWorkspace(t, database, "owner", "acme", "widget", db.WorkspaceItemTypePullRequest, 42)
	serverfake.SeedWorkspace(t, database, "issue", "acme", "widget", db.WorkspaceItemTypeIssue, 42)
	repo, err := database.GetRepoByIdentity(ctx, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	require.NotNil(repo)
	srv := New(database, nil, nil, "/", nil, ServerOptions{DisableWorkspaceBackgroundMonitors: true})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	backend := srv.MCPBackend()
	query := mcpserver.WorkspaceLookupQuery{Item: &mcpserver.ItemIdentity{
		Type: "pr", Provider: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget", Number: 42, RepoKey: repo.Key,
	}}
	renamed := db.GitHubRepoIdentity("github.com", "acme", "gadget")
	renamed.Key = repo.Key
	_, err = database.ObserveRepository(ctx, renamed)
	require.NoError(err)
	got, err := backend.LookupWorkspaces(ctx, query)
	require.NoError(err)
	require.Len(got.Matches, 1)
	assert.Equal("owner", got.Matches[0].WorkspaceID)
	require.NotNil(got.Source.Item)
	assert.Equal("gadget", got.Source.Item.Name)

	query.Item.Type = "issue"
	got, err = backend.LookupWorkspaces(ctx, query)
	require.NoError(err)
	require.Len(got.Matches, 1)
	assert.Equal("issue", got.Matches[0].WorkspaceID)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = backend.LookupWorkspaces(cancelled, query)
	require.Error(err)

	now := time.Now().UTC()
	_, err = database.WriteDB().ExecContext(ctx, `
		INSERT INTO forge_archive_items (repo_id,item_type,item_number,provider_item_id,
			provider_created_at,provider_updated_at,lifecycle_state)
		VALUES (?, 'issue', 42, 'issue-42', ?, ?, 'removed_upstream')`, repo.ID, now, now)
	require.NoError(err)
	_, err = backend.LookupWorkspaces(ctx, query)
	var lookupErr *mcpserver.Error
	require.ErrorAs(err, &lookupErr)
	assert.Equal(string(httpapi.CodeNotFound), lookupErr.Code)
	renamed.Key = platform.RepositoryIDKey(1002)
	_, err = database.ObserveRepository(ctx, renamed)
	require.NoError(err)
	query.Item.Type = "pr"
	query.Item.Name = "gadget"
	_, err = backend.LookupWorkspaces(ctx, query)
	require.ErrorAs(err, &lookupErr)
	assert.Equal(string(httpapi.CodeRepoNotFound), lookupErr.Code)
}

func TestWorkspaceLookupRejectsChangedHubIdentity(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	serverfake.SeedWorkspace(t, database, "owner", "acme", "widget", db.WorkspaceItemTypePullRequest, 42)
	item := mcpserver.ItemIdentity{
		Type: "pr", Provider: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget", Number: 42,
		RepoKey: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
	}
	key := platform.RepositoryIDKey(1002)
	reads := 0
	source := &spokeapi.HubProviderSource{Db: database, Client: providerPlaneClientFunc(func(
		_ context.Context, scope federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		reads++
		require.Equal(federationauth.ScopeProviderRead, scope)
		require.Equal(http.MethodGet, request.Method)
		require.Equal("/api/v1/host/github.com/pulls/github/acme/widget/42", request.URL.Path)
		encoded, err := json.Marshal(map[string]any{
			"merge_request": map[string]any{"number": 42},
			"repo":          httpapi.RepoRefResponse{Provider: "github", PlatformHost: "github.com", Key: key, Owner: "acme", Name: "widget"},
		})
		require.NoError(err)
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(bytes.NewReader(encoded)), Request: request,
		}, nil
	})}
	handler := workspaceapi.New(workspaceapi.Deps{DB: database, WorkspaceTargetSource: source, EnrichmentDisabled: true})
	t.Cleanup(func() { require.NoError(handler.Shutdown(context.WithoutCancel(t.Context()))) })
	srv := &Server{db: database, providerSource: source, workspaceAPI: handler}
	query := mcpserver.WorkspaceLookupQuery{Item: &item}
	got, err := srv.MCPBackend().LookupWorkspaces(t.Context(), query)
	var backendErr *mcpserver.Error
	require.ErrorAs(err, &backendErr)
	assert.Equal(string(httpapi.CodeUpstreamError), backendErr.Code)
	assert.Empty(got.Matches)
	key = item.RepoKey
	got, err = srv.MCPBackend().LookupWorkspaces(t.Context(), query)
	require.NoError(err)
	require.Len(got.Matches, 1)
	assert.Equal("owner", got.Matches[0].WorkspaceID)
	assert.Equal(2, reads)
}

func TestWorkspaceLookupCatalogOnly(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	database := dbtest.Open(t)
	ctx := t.Context()
	require := require.New(t)
	assert := assert.New(t)
	serverfake.SeedPR(t, database, "acme", "widget", 42)
	require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
		ID: "local", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("fix/A"), WorkspaceBranch: "fix/A",
		WorktreePath: t.TempDir(), Status: "ready",
	}))
	_, err := database.CreateKataIssueLink(ctx, db.KataIssueLink{
		Subject:  db.KataLinkSubject{Kind: db.KataLinkSubjectWorkspace, WorkspaceID: "local"},
		DaemonID: "offline", ProjectUID: "old", IssueUID: "task",
	})
	require.NoError(err)
	// No workspace manager, Git enrichment, runtime or Kata daemon is available.
	srv := &Server{db: database}
	backend := srv.MCPBackend()
	kata, err := backend.LookupWorkspaces(ctx, mcpserver.WorkspaceLookupQuery{Kata: &mcpserver.WorkspaceKataTarget{
		DaemonID: "offline", IssueUID: "task", ProjectUID: "different",
	}})
	require.NoError(err)
	require.Len(kata.Matches, 1)
	assert.Equal([]string{"tracked"}, kata.Matches[0].Roles)
	assert.Equal([]string{"task_unverified"}, kata.Unknowns)
	repo := mcpserver.RepositoryIdentity{
		Provider: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget",
		Key: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
	}
	renamed := db.GitHubRepoIdentity("github.com", "acme", "gadget")
	renamed.Key = repo.Key
	_, err = database.ObserveRepository(ctx, renamed)
	require.NoError(err)
	query := mcpserver.WorkspaceLookupQuery{Repo: &repo, Branch: "fix/A"}
	branch, err := backend.LookupWorkspaces(ctx, query)
	require.NoError(err)
	require.Len(branch.Matches, 1)
	assert.Equal("local", branch.Matches[0].WorkspaceID)
	require.NotNil(branch.Source.AdHoc)
	assert.Equal("gadget", branch.Source.AdHoc.Repo.Name)
	renamed.Key = platform.RepositoryIDKey(1002)
	_, err = database.ObserveRepository(ctx, renamed)
	require.NoError(err)
	_, err = backend.LookupWorkspaces(ctx, query)
	var lookupErr *mcpserver.Error
	require.ErrorAs(err, &lookupErr)
	assert.Equal(string(httpapi.CodeRepoNotFound), lookupErr.Code)
}
