package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	mcpserver "go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/platformdb"
	forgeserver "go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/mcpapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

func TestMCPToolsUseTheInProcessForgeBackend(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	repoID, pullID := seedPull(t, database, 1, "Cache review")
	_, basePullID := seedPull(t, database, 2, "Base dependency")
	issueID := seedIssue(t, database, 3, "Cache follow-up")
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(database.UpsertMREvents(ctx, []db.MREvent{{
		MergeRequestID: pullID, EventType: "issue_comment", Author: "reviewer",
		Body: "please inspect the cache change", CreatedAt: now.Add(-30 * time.Minute),
		DedupeKey: "mcp-e2e-pull-comment",
	}}))
	require.NoError(database.UpsertIssueEvents(ctx, []db.IssueEvent{{
		IssueID: issueID, EventType: "comment", Author: "triager",
		Body: "cache follow-up needs a look", CreatedAt: now.Add(-20 * time.Minute),
		DedupeKey: "mcp-e2e-issue-comment",
	}}))
	stackID, err := database.UpsertStack(ctx, repoID, 2, "cache-stack", false)
	require.NoError(err)
	require.NoError(database.ReplaceStackMembers(ctx, stackID, []db.StackMember{
		{StackID: stackID, MergeRequestID: basePullID, Position: 1},
		{StackID: stackID, MergeRequestID: pullID, Position: 2},
	}))

	diffRoot := t.TempDir()
	diffRepo, err := testutil.SetupDiffRepo(ctx, diffRoot, database)
	require.NoError(err)
	_, stderr, err := gitsafe.Runner().Run(
		ctx, filepath.Join(diffRoot, "workrepo"), nil,
		"update-ref", "refs/pull/1/head", diffRepo.HeadSHA,
	)
	require.NoError(err, string(stderr))

	dataDir := t.TempDir()
	tmuxPath := filepath.Join(dataDir, "fake-tmux")
	require.NoError(os.WriteFile(tmuxPath, []byte(`#!/bin/sh
if [ "${1:-}" = "-u" ]; then shift; fi
case "${1:-}" in
  has-session) exit 1 ;;
  *) exit 0 ;;
esac
`), 0o755))
	disableTmuxAgentSessions := false
	cfg := &config.Config{
		Repos: []config.Repo{{
			Owner: "acme", Name: "widgets", Platform: "github", PlatformHost: "github.com",
		}},
		Agents: []config.Agent{{
			Key: "codex", Label: "Codex",
			Command: []string{
				"/bin/sh", "-c",
				"printf '\033[?2004h'; while IFS= read -r _; do :; done",
			},
		}},
		PullRequests: config.PullRequests{PreferGitHubNativeStacks: new(true)},
		Workspaces:   config.Workspaces{AutoAssignOnCreate: true},
		Tmux: config.Tmux{
			Command: []string{tmuxPath}, AgentSessions: &disableTmuxAgentSessions,
		},
	}
	syncer := ghclient.NewSyncer(
		nil, database, diffRepo.Manager,
		[]ghclient.RepoRef{{
			Platform: "github", RepoID: repoID, PlatformHost: "github.com",
			Owner: "acme", Name: "widgets", RepoPath: "acme/widgets",
		}},
		time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)
	const token = "mcp-e2e-token"
	forge := forgeserver.New(database, syncer, nil, "/", cfg, forgeserver.ServerOptions{
		DaemonAccess: authapi.DaemonAccessOptions{Token: token, RequireAPIAuth: true},
		Clones:       diffRepo.Manager, WorktreeDir: t.TempDir(),
		DisableWorkspaceBackgroundMonitors: true,
		DisableWorkspaceEnrichment:         true,
		PtyOwnerInProcess:                  true,
		HostCheck: authapi.HostCheckOptions{
			Bind: config.HostKey{Host: "127.0.0.1", Port: "8080"},
		},
		HostCheckAllowLoopbackAnyPort: true,
	})
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(forge.Shutdown(shutdownCtx))
	})

	forgeHTTP := httptest.NewServer(forge)
	t.Cleanup(forgeHTTP.Close)
	companion, err := mcpserver.New(mcpserver.Options{Backend: forge.MCPBackend(), Version: "test"})
	require.NoError(err)
	t.Cleanup(func() { require.NoError(companion.Close()) })
	mcpHTTP := httptest.NewUnstartedServer(nil)
	bind, err := config.ParseHostKey(mcpHTTP.Listener.Addr().String())
	require.NoError(err)
	mcpHTTP.Config.Handler = mcpapi.NewMCPHTTPGuard(
		companion.HTTPHandler(),
		mcpapi.MCPHTTPGuardOptions{Bind: bind, Token: token, RequireAuth: true},
	)
	mcpHTTP.Start()
	t.Cleanup(mcpHTTP.Close)
	session := connectHTTPMCP(t, mcpHTTP.URL+"/mcp", token)
	t.Cleanup(func() {
		if err := session.Close(); err != nil && !strings.Contains(err.Error(), "EOF") {
			require.NoError(err)
		}
	})

	repos := callTool[struct {
		Repos []struct {
			Provider       string `json:"provider"`
			PlatformRepoID int64  `json:"platform_repo_id"`
			RepoPath       string `json:"repo_path"`
		} `json:"repos"`
	}](t, session, "kenn_forge_list_repos", map[string]any{})
	require.Len(repos.Repos, 1)
	assert.Equal("github", repos.Repos[0].Provider)
	assert.Equal(testutil.FixtureRepoID("acme", "widgets"), repos.Repos[0].PlatformRepoID)
	assert.Equal("acme/widgets", repos.Repos[0].RepoPath)

	candidates := callTool[struct {
		Candidates []struct {
			Item struct {
				Type   string `json:"type"`
				Number int    `json:"number"`
			} `json:"item"`
			Stack struct {
				Present bool `json:"present"`
			} `json:"stack"`
		} `json:"candidates"`
	}](t, session, "kenn_forge_find_review_candidates", map[string]any{
		"since": "2h", "item_types": []string{"pr", "issue"},
		"repo": map[string]any{
			"provider": "github", "platform_host": "github.com",
			"platform_repo_id": testutil.FixtureRepoID("acme", "widgets"), "repo_path": "acme/widgets",
		},
	})
	require.Len(candidates.Candidates, 3)
	var foundIssue, foundRequestedPull bool
	for _, candidate := range candidates.Candidates {
		if candidate.Item.Type == "issue" && candidate.Item.Number == 3 {
			foundIssue = true
		}
		if candidate.Item.Type == "pr" && candidate.Item.Number == 1 {
			foundRequestedPull = candidate.Stack.Present
		}
	}
	assert.True(foundIssue)
	assert.True(foundRequestedPull)

	item := map[string]any{
		"type": "pr", "provider": "github", "platform_host": "github.com",
		"platform_repo_id": testutil.FixtureRepoID("acme", "widgets"),
		"owner":            "acme", "name": "widgets", "number": 1,
	}
	contextResult := callTool[struct {
		Item struct {
			Title string `json:"title"`
		} `json:"item"`
		Events []struct {
			Author string `json:"author"`
		} `json:"events"`
	}](t, session, "kenn_forge_get_item_context", map[string]any{
		"item": item, "event_limit": 1,
	})
	assert.Equal("Cache review", contextResult.Item.Title)
	require.Len(contextResult.Events, 1)
	assert.Equal("reviewer", contextResult.Events[0].Author)

	seedPull(t, database, 4, "Locked search example")
	lockedPull, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 4)
	require.NoError(err)
	lockedPull.IsLocked = true
	_, err = database.UpsertMergeRequest(ctx, lockedPull)
	require.NoError(err)
	type searchOutput struct {
		Results []struct {
			Item struct {
				Number int `json:"number"`
			} `json:"item"`
		} `json:"results"`
		Hints []struct {
			Code      string         `json:"code"`
			RetryWith map[string]any `json:"retry_with"`
		} `json:"hints"`
	}
	searchArgs := map[string]any{"query": "Locked search example", "item_types": []string{"pr"}}
	search := callTool[searchOutput](t, session, "kenn_forge_search_items", searchArgs)
	assert.Empty(search.Results)
	require.Len(search.Hints, 1)
	assert.Equal("excluded_default_state", search.Hints[0].Code)
	maps.Copy(searchArgs, search.Hints[0].RetryWith)
	search = callTool[searchOutput](t, session, "kenn_forge_search_items", searchArgs)
	require.Len(search.Results, 1)
	assert.Equal(4, search.Results[0].Item.Number)

	existingWorkspace, err := database.GetWorkspaceByMRForProvider(
		ctx, "github", "github.com", "acme", "widgets", 1,
	)
	require.NoError(err)
	require.Nil(existingWorkspace)
	type toolCall struct {
		result *mcp.CallToolResult
		err    error
	}
	const dispatchID = "e1685351-ee01-4c45-b377-77afd3c772b4"
	spawnDone := make(chan toolCall, 1)
	go func() {
		result, callErr := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "kenn_forge_spawn_workspace_with_agent",
			Arguments: map[string]any{
				"dispatch_id":  dispatchID,
				"source":       map[string]any{"type": "item", "item": item},
				"agent_target": "codex", "initial_message": "review cache change", "timeout": "5s",
			},
		})
		spawnDone <- toolCall{result: result, err: callErr}
	}()

	var workspace *db.Workspace
	require.Eventually(func() bool {
		workspace, err = database.GetWorkspaceByMRForProvider(
			ctx, "github", "github.com", "acme", "widgets", 1,
		)
		return err == nil && workspace != nil && workspace.Status == "ready"
	}, 5*time.Second, 10*time.Millisecond)
	var runtimeSession db.WorkspaceRuntimeSession
	require.Eventually(func() bool {
		sessions, listErr := database.ListWorkspaceRuntimeSessions(ctx, workspace.ID)
		if listErr != nil || len(sessions) != 1 {
			return false
		}
		runtimeSession = sessions[0]
		return runtimeSession.TargetKey == "codex"
	}, 5*time.Second, 10*time.Millisecond)

	hookBody, err := json.Marshal(map[string]any{
		"session_id": "coding-e2e", "cwd": workspace.WorktreePath,
		"hook_event_name": "UserPromptSubmit",
	})
	require.NoError(err)
	hookRequest, err := http.NewRequestWithContext(
		ctx, http.MethodPost, forgeHTTP.URL+"/api/v1/agent-hooks/codex", bytes.NewReader(hookBody),
	)
	require.NoError(err)
	hookRequest.Header.Set("Authorization", "Bearer "+token)
	hookRequest.Header.Set("Content-Type", "application/json")
	hookRequest.Header.Set("X-Kenn-Forge-Runtime-Session-Key", runtimeSession.SessionKey)
	hookResponse, err := forgeHTTP.Client().Do(hookRequest)
	require.NoError(err)
	require.Equal(http.StatusOK, hookResponse.StatusCode)
	require.NoError(hookResponse.Body.Close())

	var completed toolCall
	select {
	case completed = <-spawnDone:
	case <-time.After(5 * time.Second):
		require.FailNow("MCP handoff did not complete after hook correlation")
	}
	require.NoError(completed.err)
	require.NotNil(completed.result)
	require.False(completed.result.IsError, "handoff returned error content: %#v", completed.result.Content)
	data, err := json.Marshal(completed.result.StructuredContent)
	require.NoError(err)
	var spawn struct {
		Stage     string `json:"stage"`
		Workspace struct {
			ID string `json:"id"`
		} `json:"workspace"`
		Runtime struct {
			SessionKey string `json:"session_key"`
		} `json:"runtime"`
		Initial *struct {
			State string `json:"state"`
		} `json:"initial_message"`
		LegacyClaim *bool `json:"message_delivered"`
	}
	require.NoError(json.Unmarshal(data, &spawn))
	assert.Equal("coding_session_observed", spawn.Stage)
	assert.Equal(workspace.ID, spawn.Workspace.ID)
	assert.Equal(runtimeSession.SessionKey, spawn.Runtime.SessionKey)
	require.NotNil(spawn.Initial)
	assert.Equal("delivered", spawn.Initial.State)
	assert.Nil(spawn.LegacyClaim)

	recovery := connectHTTPMCP(t, mcpHTTP.URL+"/mcp", token)
	t.Cleanup(func() {
		if err := recovery.Close(); err != nil && !strings.Contains(err.Error(), "EOF") {
			require.NoError(err)
		}
	})
	receipt := callTool[struct {
		Dispatch struct {
			Outcome string `json:"outcome"`
			Runtime struct {
				SessionKey string `json:"session_key"`
			} `json:"runtime"`
		} `json:"dispatch"`
	}](t, recovery, "kenn_forge_list_workspace_agent_sessions", map[string]any{"dispatch_id": dispatchID})
	assert.Equal("complete", receipt.Dispatch.Outcome)
	assert.Equal(runtimeSession.SessionKey, receipt.Dispatch.Runtime.SessionKey)
	live, err := database.ListWorkspaceRuntimeSessions(ctx, workspace.ID)
	require.NoError(err)
	assert.Len(live, 1)

	followUp := callTool[struct {
		WorkspaceID       string `json:"workspace_id"`
		RuntimeSessionKey string `json:"runtime_session_key"`
		TargetKey         string `json:"target_key"`
		MessageBytes      int    `json:"message_bytes"`
	}](t, session, "kenn_forge_send_agent_message", map[string]any{
		"workspace_id": workspace.ID, "runtime_session_key": runtimeSession.SessionKey,
		"message": "keep going",
	})
	assert.Equal(workspace.ID, followUp.WorkspaceID)
	assert.Equal(runtimeSession.SessionKey, followUp.RuntimeSessionKey)
	assert.Equal("codex", followUp.TargetKey)
	assert.Equal(10, followUp.MessageBytes)
}

func connectHTTPMCP(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "kenn-forge-http-test-client", Version: "test"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: endpoint,
		HTTPClient: &http.Client{Transport: bearerRoundTripper{
			token: token, base: http.DefaultTransport,
		}},
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	return session
}

type bearerRoundTripper struct {
	token string
	base  http.RoundTripper
}

func (r bearerRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	clone := request.Clone(request.Context())
	clone.Header = request.Header.Clone()
	clone.Header.Set("Authorization", "Bearer "+r.token)
	return r.base.RoundTrip(clone)
}

func callTool[T any](t *testing.T, session *mcp.ClientSession, name string, args any) T {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.False(t, result.IsError, "tool %s returned error content: %#v", name, result.Content)
	data, err := json.Marshal(result.StructuredContent)
	require.NoError(t, err)
	var output T
	require.NoError(t, json.Unmarshal(data, &output))
	return output
}

func seedPull(t *testing.T, database *db.DB, number int, title string) (int64, int64) {
	t.Helper()
	identity := db.GitHubRepoIdentity("github.com", "acme", "widgets")
	identity.Key = platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widgets"))
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Second)
	pullID, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: int64(number) * 1000, Number: number,
		URL:   fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		Title: title, Author: "testuser", State: db.MergeRequestStateOpen,
		Body: "cached pull body", HeadBranch: "feature/caching",
		HeadRepoCloneURL: "https://github.com/acme/widgets.git", BaseBranch: "main",
		Additions: 5, Deletions: 2, CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(t, err)
	return repoID, pullID
}

func seedIssue(t *testing.T, database *db.DB, number int, title string) int64 {
	t.Helper()
	identity := db.GitHubRepoIdentity("github.com", "acme", "widgets")
	identity.Key = platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widgets"))
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Second)
	issueID, err := database.UpsertIssue(t.Context(), &db.Issue{
		RepoID: repoID, PlatformID: int64(number) * 1000, Number: number,
		URL:   fmt.Sprintf("https://github.com/acme/widgets/issues/%d", number),
		Title: title, Author: "reporter", State: "open", Body: "cached issue body",
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(t, err)
	return issueID
}

func TestMCPPullContextsReportMergeQueuesAndFilterRoborev(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	repoID, pullID := seedPull(t, database, 1, "Queued change")
	seedPull(t, database, 2, "Removed change")
	seedPull(t, database, 3, "Unqueued change")
	now := time.Now().UTC().Truncate(time.Second)
	eta := 90 * time.Second
	for _, state := range []db.MergeQueueState{
		{
			Number: 1, BaseBranch: "main", Enabled: true, MergeMethod: "squash", Queued: true, Position: 2,
			State: "AWAITING_CHECKS", EnqueuedAt: new(now.Add(-time.Minute)), EstimatedTimeToMerge: &eta, ObservedAt: now,
		},
		// Removed from the release queue, then retargeted to main before sync
		// re-read it: the removal keeps the branch sync observed.
		{
			Number: 2, BaseBranch: "release", Enabled: true, RemovedAt: new(now), RemovalReason: "FAILED_CHECKS",
			RemovalFailedChecks: []db.MergeQueueFailedCheck{{Name: "unit", URL: "https://ci.example.test/unit"}},
			ObservedAt:          now,
		},
		// A pull request whose base branch has a queue it is not in.
		{Number: 3, BaseBranch: "main", Enabled: true, MergeMethod: "squash", ObservedAt: now},
	} {
		_, err := database.UpsertMergeQueueState(ctx, repoID, state)
		require.NoError(err)
	}

	cfg := &config.Config{Repos: []config.Repo{{
		Owner: "acme", Name: "widgets", Platform: "github", PlatformHost: "github.com",
	}}}
	// A real GitHub client reports merge queue support. The tools read only
	// cached state, so its API is never reached.
	var providerCalls atomic.Int32
	githubAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		providerCalls.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(githubAPI.Close)
	client, err := ghclient.NewClient(
		staticTokenSource("token"), "github.com", nil, nil, ghclient.WithBaseURLForTesting(githubAPI.URL),
	)
	require.NoError(err)
	clients := map[string]ghclient.Client{"github.com": client}
	syncer := ghclient.NewSyncer(clients, database, nil, []ghclient.RepoRef{{
		Platform: "github", RepoID: repoID, PlatformHost: "github.com",
		Owner: "acme", Name: "widgets", RepoPath: "acme/widgets",
	}}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	// No WorktreeDir: without a workspace manager, the server never reaches
	// the host's tmux server.
	forge := forgeserver.New(database, syncer, nil, "/", cfg, forgeserver.ServerOptions{
		HostCheck: authapi.HostCheckOptions{Bind: config.HostKey{Host: "127.0.0.1", Port: "8080"}},
	})
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(forge.Shutdown(shutdownCtx))
	})
	companion, err := mcpserver.New(mcpserver.Options{Backend: forge.MCPBackend(), Version: "test"})
	require.NoError(err)
	t.Cleanup(func() { require.NoError(companion.Close()) })
	const token = "mcp-merge-queue-token"
	mcpHTTP := httptest.NewUnstartedServer(nil)
	bind, err := config.ParseHostKey(mcpHTTP.Listener.Addr().String())
	require.NoError(err)
	mcpHTTP.Config.Handler = mcpapi.NewMCPHTTPGuard(
		companion.HTTPHandler(),
		mcpapi.MCPHTTPGuardOptions{Bind: bind, Token: token, RequireAuth: true},
	)
	mcpHTTP.Start()
	t.Cleanup(mcpHTTP.Close)
	session := connectHTTPMCP(t, mcpHTTP.URL+"/mcp", token)
	t.Cleanup(func() {
		if err := session.Close(); err != nil && !strings.Contains(err.Error(), "EOF") {
			require.NoError(err)
		}
	})

	type pullStatus struct {
		MergeQueue        *mcpserver.MergeQueueEntry   `json:"merge_queue"`
		MergeQueueRemoval *mcpserver.MergeQueueRemoval `json:"merge_queue_removal"`
		MergeQueueTarget  *mcpserver.MergeQueueTarget  `json:"merge_queue_target"`
	}
	type pullContext struct {
		Item struct {
			Number int `json:"number"`
		} `json:"item"`
		PullStatus     pullStatus      `json:"pull_status"`
		ReviewEvidence json.RawMessage `json:"review_evidence"`
	}
	wantEntry := &mcpserver.MergeQueueEntry{
		Branch: "main", Position: 2, State: "awaiting_checks",
		EnqueuedAt: now.Add(-time.Minute).Format(time.RFC3339), EstimatedTimeToMergeSeconds: new(int64(90)),
		ObservedAt: now.Format(time.RFC3339),
	}
	wantRemoval := &mcpserver.MergeQueueRemoval{
		Branch: "release", RemovedAt: now.Format(time.RFC3339), Reason: "FAILED_CHECKS",
		FailedChecks: []mcpserver.MergeQueueFailedCheck{{Name: "unit", URL: "https://ci.example.test/unit"}},
	}

	// Read before any other tool can warm the provider's viewer cache.
	testCachedReviewEvidence(t, session, database, pullID)
	assert.Zero(providerCalls.Load())

	// Without a repository filter, merge_queue lists every repository's queues.
	queues := callTool[struct {
		Items []pullContext `json:"items"`
	}](t, session, "kenn_forge_list_pull_contexts", map[string]any{"merge_queue": true})
	byNumber := map[int]pullStatus{}
	for _, item := range queues.Items {
		byNumber[item.Item.Number] = item.PullStatus
	}
	require.Len(byNumber, 2)
	assert.Equal(wantEntry, byNumber[1].MergeQueue)
	assert.Nil(byNumber[1].MergeQueueRemoval)
	assert.Nil(byNumber[2].MergeQueue)
	assert.Equal(wantRemoval, byNumber[2].MergeQueueRemoval)

	repoPulls := callTool[struct {
		Items []pullContext `json:"items"`
	}](t, session, "kenn_forge_list_pull_contexts", map[string]any{
		"repo": map[string]any{"provider": "github", "owner": "acme", "name": "widgets"},
	})
	assert.Len(repoPulls.Items, 3)
	for _, item := range repoPulls.Items {
		assert.Nil(item.ReviewEvidence)
	}

	detail := callTool[pullContext](t, session, "kenn_forge_get_item_context", map[string]any{
		"item": map[string]any{"type": "pr", "provider": "github", "owner": "acme", "name": "widgets", "number": 1},
	})
	assert.Nil(detail.ReviewEvidence)
	assert.Zero(providerCalls.Load())
	assert.Equal(wantEntry, detail.PullStatus.MergeQueue)
	assert.Equal(&mcpserver.MergeQueueTarget{Branch: "main", MergeMethod: "squash"}, detail.PullStatus.MergeQueueTarget)

	unqueued := callTool[pullContext](t, session, "kenn_forge_get_item_context", map[string]any{
		"item": map[string]any{"type": "pr", "provider": "github", "owner": "acme", "name": "widgets", "number": 3},
	})
	assert.Equal(pullStatus{MergeQueueTarget: &mcpserver.MergeQueueTarget{Branch: "main", MergeMethod: "squash"}}, unqueued.PullStatus)

	// roborev filters on the verdict of the review comment for each PR's head.
	for number, verdict := range map[int]string{
		1: "**Verdict:** Changes require fixes for 1 finding.",
		2: "**Verdict:** No findings at or above medium severity.",
		3: "**Verdict:** Changes require fixes for 3 findings.",
	} {
		head := fmt.Sprintf("%07d", number) + "0123456789abcdef0123456789abcdef0"
		var pullID int64
		require.NoError(database.WriteDB().QueryRowContext(ctx,
			"UPDATE forge_merge_requests SET platform_head_sha = ? WHERE repo_id = ? AND number = ? RETURNING id",
			head, repoID, number).Scan(&pullID))
		platformID := int64(number)
		require.NoError(database.UpsertMREvents(ctx, []db.MREvent{{
			MergeRequestID: pullID, PlatformID: &platformID, EventType: "issue_comment", Author: "roborev-ci[bot]",
			Body:      "<!-- roborev-pr-comment -->\n## roborev: Combined Review (`" + head[:7] + "`)\n\n" + verdict + "\n",
			CreatedAt: now, DedupeKey: fmt.Sprintf("roborev-%d", number),
		}}))
	}
	numbers := func(items []pullContext) []int {
		out := make([]int, 0, len(items))
		for _, item := range items {
			out = append(out, item.Item.Number)
		}
		return out
	}
	findings := callTool[struct {
		Items []pullContext `json:"items"`
	}](t, session, "kenn_forge_list_pull_contexts", map[string]any{
		"repo":    map[string]any{"provider": "github", "owner": "acme", "name": "widgets"},
		"roborev": "findings",
	})
	assert.ElementsMatch([]int{1, 3}, numbers(findings.Items))
	queuedClean := callTool[struct {
		Items []pullContext `json:"items"`
	}](t, session, "kenn_forge_list_pull_contexts", map[string]any{"merge_queue": true, "roborev": "clean"})
	assert.Equal([]int{2}, numbers(queuedClean.Items))
}

func testCachedReviewEvidence(t *testing.T, session *mcp.ClientSession, database *db.DB, pullID int64) {
	t.Helper()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	const fetched = "2026-12-19T01:02:03Z"
	oldHead := strings.Repeat("a", 40)
	head := oldHead[:7] + strings.Repeat("b", 33)
	_, err := database.WriteDB().ExecContext(ctx,
		"UPDATE forge_merge_requests SET platform_head_sha = ?, detail_fetched_at = ? WHERE id = ?", head, fetched, pullID)
	require.NoError(err)
	thread := platform.MergeRequestReviewThread{
		ProviderThreadID: "private-marker-thread", ProviderCommentID: "private-marker-comment",
		Body: "private-marker", AuthorLogin: "private-marker", MetadataJSON: `{"key":"private-marker"}`,
		Range: platform.DiffReviewLineRange{DiffHeadSHA: oldHead, Path: "private-marker", Side: "right", Line: 2, LineType: "add"},
	}
	reply := thread
	reply.ProviderCommentID = "private-marker-reply"
	events, threads := platformdb.DBReviewThreads([]platform.MergeRequestReviewThread{thread, reply})
	for i := range events {
		events[i].MergeRequestID = pullID
	}
	require.NoError(database.UpsertMRReviewThreads(ctx, pullID, threads))
	require.NoError(database.UpsertMREvents(ctx, events))
	before, err := database.ListMRReviewThreads(ctx, pullID)
	require.NoError(err)
	require.Len(before, 1)

	repoID := testutil.FixtureRepoID("acme", "widgets")
	type reviewContext struct {
		Item struct {
			Name           string `json:"name"`
			PlatformRepoID int64  `json:"platform_repo_id"`
		} `json:"item"`
		PullStatus struct {
			HeadSHA string `json:"head_sha"`
		} `json:"pull_status"`
		Cache          json.RawMessage `json:"cache"`
		ReviewEvidence json.RawMessage `json:"review_evidence"`
		Events         json.RawMessage `json:"events"`
	}
	args := map[string]any{
		"item": map[string]any{
			"type": "pr", "provider": "github", "owner": "acme", "name": "renamed",
			"platform_repo_id": repoID, "number": 1,
		},
		"include_events": false, "include_review_evidence": true,
	}
	const want = `{"read_supported":true,"incomplete":false,"threads":[
		{"id":"%d","diff_head_sha":"%s","resolved":%t,"revision":"stale"}]}`
	got := callTool[reviewContext](t, session, "kenn_forge_get_item_context", args)
	assert.Equal(repoID, got.Item.PlatformRepoID)
	assert.Equal("widgets", got.Item.Name)
	assert.Nil(got.Events)
	assert.Equal(head, got.PullStatus.HeadSHA)
	assert.JSONEq(`{"detail_loaded":true,"detail_fetched_at":"2026-12-19T01:02:03Z"}`, string(got.Cache))
	assert.JSONEq(fmt.Sprintf(want, before[0].ID, oldHead, false), string(got.ReviewEvidence))
	assert.NotContains(string(got.ReviewEvidence), "private-marker")
	after, err := database.ListMRReviewThreads(ctx, pullID)
	require.NoError(err)
	assert.Equal(before, after)

	// A later sync resolves the conversation on its original revision.
	require.NoError(database.SetMRReviewThreadResolved(ctx, pullID, before[0].ID, true, new(time.Now().UTC())))
	resolved := callTool[reviewContext](t, session, "kenn_forge_get_item_context", args)
	assert.JSONEq(fmt.Sprintf(want, before[0].ID, oldHead, true), string(resolved.ReviewEvidence))
}

type staticTokenSource string

func (s staticTokenSource) Token(context.Context) (string, error) { return string(s), nil }
func (s staticTokenSource) Invalidate(string)                     {}
func (s staticTokenSource) Descriptor() tokenauth.Descriptor      { return tokenauth.Descriptor{} }
