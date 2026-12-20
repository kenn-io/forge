package mcpserver

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/platform"
)

func TestWorkspaceTargetUsesACPScopeOverHTTP(t *testing.T) {
	assert := assert.New(t)
	calls := 0
	var lookups atomic.Int32
	s := newMCPTestServer(t, &fakeBackend{lookupWorkspacesFn: func(context.Context, WorkspaceLookupQuery) (WorkspaceLookupResult, error) {
		lookups.Add(1)
		return WorkspaceLookupResult{}, nil
	}, addWorkspaceTargetFn: func(_ context.Context, id string, request WorkspaceTargetRequest) (WorkspaceTarget, error) {
		calls++
		assert.Equal("ws-chat", id)
		assert.Equal(42, request.Item.Number)
		assert.Equal("https://github.com/acme/widget/pull/42", request.URL)
		return WorkspaceTarget{ID: 1, Type: "pr", Number: 42, Repository: new(testRepository())}, nil
	}})
	handler := s.HTTPHandler()
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Kenn-Forge-Workspace-ID", "ws-chat")
		handler.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: endpoint.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	require.NoError(t, err)
	defer session.Close()
	response, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_add_workspace_target", Arguments: map[string]any{
		"item": itemRefInput{Type: "pr", Provider: "github", PlatformHost: "github.com", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 42}, "url": "https://github.com/acme/widget/pull/42",
	}})
	require.NoError(t, err)
	require.False(t, response.IsError)
	var result WorkspaceTarget
	require.NoError(t, json.Unmarshal([]byte(response.Content[0].(*mcp.TextContent).Text), &result))
	assert.Equal(int64(1), result.ID)
	assert.Equal(new(testRepository()), result.Repository)
	rejected, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_add_workspace_target", Arguments: map[string]any{
		"workspace_id": "ws-other", "item": itemRefInput{Type: "pr", Provider: "github", PlatformHost: "github.com", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 42}, "url": "https://github.com/acme/widget/pull/42",
	}})
	require.NoError(t, err)
	assert.True(rejected.IsError)
	assert.Equal(1, calls)
	reverse, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_workspace_targets", Arguments: map[string]any{
		"source": map[string]any{"type": "item", "item": spawnItemInput(testItemIdentity("pr", 42))},
	}})
	require.NoError(t, err)
	assert.True(reverse.IsError)
	assert.Zero(lookups.Load())
}

func TestWorkspaceTargetAcceptsTerminalWorkspaceID(t *testing.T) {
	repo := testRepository()
	repo.Provider = "bitbucket"
	repo.PlatformHost = "bitbucket.org"
	repo.Key = platform.RepositoryUUIDKey(uuid.MustParse("5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f"))
	called := false
	s := newMCPTestServer(t, &fakeBackend{addWorkspaceTargetFn: func(_ context.Context, id string, request WorkspaceTargetRequest) (WorkspaceTarget, error) {
		called = true
		assert.Equal(t, "ws-terminal", id)
		assert.Equal(t, repo.Key, request.Item.RepoKey)
		return WorkspaceTarget{ID: 1, Repository: &repo}, nil
	}})
	client := connectMCPTestSession(t, s)
	response, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_add_workspace_target", Arguments: map[string]any{
		"workspace_id": "ws-terminal", "item": itemRefInput{Type: "pr", Provider: "bitbucket", PlatformHost: "bitbucket.org", BitbucketRepositoryUUID: "5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f", Owner: "acme", Name: "widget", Number: 42}, "url": "https://bitbucket.org/acme/widget/pull-requests/42",
	}})
	require.NoError(t, err)
	require.False(t, response.IsError)
	assert.True(t, called)
	var result WorkspaceTarget
	require.NoError(t, json.Unmarshal([]byte(response.Content[0].(*mcp.TextContent).Text), &result))
	assert.Equal(t, &repo, result.Repository)
}

func TestWorkspaceTargetsListPreservesRepositoryKeys(t *testing.T) {
	cloudRepo := testRepository()
	cloudRepo.Provider = "bitbucket"
	cloudRepo.PlatformHost = "bitbucket.org"
	cloudRepo.Key = platform.RepositoryUUIDKey(uuid.MustParse("5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f"))
	targets := []WorkspaceTarget{
		{ID: 1, Type: "pr", Number: 42, Repository: new(testRepository())},
		{ID: 2, Type: "pr", Number: 43, Repository: &cloudRepo},
	}
	s := newMCPTestServer(t, &fakeBackend{listWorkspaceTargetsFn: func(_ context.Context, id string) (WorkspaceTargets, error) {
		assert.Equal(t, "ws-terminal", id)
		return WorkspaceTargets{Targets: targets}, nil
	}})
	client := connectMCPTestSession(t, s)
	response, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_workspace_targets", Arguments: map[string]any{"workspace_id": "ws-terminal"}})
	require.NoError(t, err)
	require.False(t, response.IsError)
	encoded, err := json.Marshal(response.StructuredContent)
	require.NoError(t, err)
	var result WorkspaceTargets
	require.NoError(t, json.Unmarshal(encoded, &result))
	assert.Equal(t, targets, result.Targets)
}

func TestWorkspaceKataToolFollowsAvailabilityOverHTTP(t *testing.T) {
	var available atomic.Bool
	calls := 0
	s := newMCPTestServer(t, &fakeBackend{
		kataTargetsAvailableFn: available.Load,
		addWorkspaceTargetFn: func(_ context.Context, id string, in WorkspaceTargetRequest) (WorkspaceTarget, error) {
			calls++
			assert.Equal(t, "ws-task", id)
			require.NotNil(t, in.Kata)
			assert.Equal(t, "task-a", in.Kata.IssueUID)
			return WorkspaceTarget{ID: 1, Type: "kata", Kata: in.Kata}, nil
		},
	})
	endpoint := httptest.NewServer(s.HTTPHandler())
	defer endpoint.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: endpoint.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	require.NoError(t, err)
	defer session.Close()
	for _, enabled := range []bool{false, true, false} {
		available.Store(enabled)
		catalog, err := session.ListTools(t.Context(), nil)
		require.NoError(t, err)
		present := false
		for _, tool := range catalog.Tools {
			if tool.Name == "kenn_forge_add_workspace_kata_target" {
				present = true
			}
		}
		assert.Equal(t, enabled, present)
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_add_workspace_kata_target", Arguments: map[string]any{"workspace_id": "ws-task", "daemon_id": "primary", "project_uid": "project-a", "issue_uid": "task-a"}})
		if enabled {
			require.NoError(t, err)
			assert.False(t, result.IsError)
		} else {
			assert.True(t, err != nil || result.IsError)
		}
	}
	assert.Equal(t, 1, calls)
}

func TestWorkspaceLookupMCP(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	const tool = "kenn_forge_list_workspace_targets"
	const cloudID = "5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f"
	item := itemRefInput{Type: "pr", Provider: "bitbucket", PlatformHost: "bitbucket.org", BitbucketRepositoryUUID: cloudID, Owner: "acme", Name: "widget", Number: 42}
	source := map[string]any{"type": "item", "item": item}
	var lookups, writes atomic.Int32
	local := &fakeBackend{
		lookupWorkspacesFn: func(_ context.Context, query WorkspaceLookupQuery) (WorkspaceLookupResult, error) {
			lookups.Add(1)
			if assert.NotNil(query.Item) {
				assert.Equal(platform.RepositoryUUIDKey(uuid.MustParse(cloudID)), query.Item.RepoKey)
			}
			out := NewWorkspaceLookupResult(query)
			out.Matches = []WorkspaceMatch{
				{WorkspaceID: "owner", Status: "ready", Roles: []string{"owner"}, Unknowns: []string{}},
				{WorkspaceID: "tracker", Status: "creating", Roles: []string{"branch", "tracked"}, Unknowns: []string{}},
			}
			return out, nil
		},
		launchWorkspaceRuntimeFn: func(context.Context, string, string, string) (RuntimeSession, error) {
			writes.Add(1)
			return RuntimeSession{}, nil
		},
		getWorkspaceRuntimeFn: func(context.Context, string) (WorkspaceRuntime, error) { writes.Add(1); return WorkspaceRuntime{}, nil },
		submitAgentMessageFn: func(context.Context, AgentMessageRequest) (AgentMessageResult, error) {
			writes.Add(1)
			return AgentMessageResult{}, nil
		},
		submitInitialMessageFn: func(context.Context, InitialMessageRequest) (InitialMessageStatus, error) {
			writes.Add(1)
			return InitialMessageStatus{}, nil
		},
		addWorkspaceTargetFn: func(context.Context, string, WorkspaceTargetRequest) (WorkspaceTarget, error) {
			writes.Add(1)
			return WorkspaceTarget{}, nil
		},
		removeWorkspaceTargetFn: func(context.Context, string, string, int64) error { writes.Add(1); return nil },
	}
	s := newMCPTestServer(t, NewFederatedBackend(&fakeBackend{}, local))
	client := connectMCPTestSession(t, s)
	for _, args := range []map[string]any{
		{"workspace_id": "owner", "source": source},
		{"workspace_id": "", "source": source},
		{"source": map[string]any{"type": "issue", "item": item}},
		{"source": map[string]any{"type": "item", "item": item, "kata": map[string]any{"daemon_id": "primary", "project_uid": "p", "issue_uid": "i"}}},
		{"source": map[string]any{"type": "item", "item": map[string]any{"type": "issue", "number": 42}}},
	} {
		response, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		require.NoError(err)
		assert.True(response.IsError)
	}
	assert.Zero(lookups.Load())
	response, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"source": source}})
	require.NoError(err)
	require.False(response.IsError, toolResultText(response))
	structured, err := json.Marshal(response.StructuredContent)
	require.NoError(err)
	assert.JSONEq(toolResultText(response), string(structured))
	var out WorkspaceTargets
	require.NoError(json.Unmarshal(structured, &out))
	require.NotNil(out.Lookup)
	assert.Equal("local", out.Lookup.Scope)
	_, err = time.Parse(time.RFC3339, out.Lookup.ObservedAt)
	require.NoError(err)
	assert.JSONEq(`{"targets":[],"kata_available":false,"lookup":{
		"source":{"type":"item","item":{"type":"pr","provider":"bitbucket","platform_host":"bitbucket.org","bitbucket_repository_uuid":"`+cloudID+`","owner":"acme","name":"widget","number":42}},
		"scope":"local","evidence":"catalog","observed_at":"`+out.Lookup.ObservedAt+`","unknowns":[],
		"matches":[{"workspace_id":"owner","status":"ready","external_worktree":false,"roles":["owner"],"unknowns":[]},
			{"workspace_id":"tracker","status":"creating","external_worktree":false,"roles":["branch","tracked"],"unknowns":[]}]
	}}`, string(structured))
	assert.Equal(int32(1), lookups.Load())
	assert.Zero(writes.Load())
}

func TestWorkspaceLookupCatalogSources(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	const tool = "kenn_forge_list_workspace_targets"
	var calls atomic.Int32
	s := newMCPTestServer(t, &fakeBackend{
		lookupWorkspacesFn: func(_ context.Context, query WorkspaceLookupQuery) (WorkspaceLookupResult, error) {
			calls.Add(1)
			return NewWorkspaceLookupResult(query), nil
		},
	})
	client := connectMCPTestSession(t, s)
	for _, source := range []map[string]any{
		{"type": "adhoc", "adhoc": map[string]any{"repo": spawnRepoInput(testRepository()), "branch": " "}},
		{"type": "adhoc", "adhoc": map[string]any{"repo": map[string]any{}, "branch": "fix/A"}},
		{"type": "kata", "kata": map[string]any{"daemon_id": "primary", "issue_uid": " "}},
		{"type": "kata", "kata": map[string]any{"daemon_id": " ", "issue_uid": "task"}},
	} {
		response, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"source": source}})
		require.NoError(err)
		assert.True(response.IsError)
	}
	assert.Zero(calls.Load())
	for _, source := range []map[string]any{
		{"type": "adhoc", "adhoc": map[string]any{"repo": spawnRepoInput(testRepository()), "branch": "fix/A"}},
		{"type": "kata", "kata": map[string]any{"daemon_id": "primary", "issue_uid": "task", "project_uid": "obsolete"}},
		{"type": "kata", "kata": map[string]any{"daemon_id": "primary", "issue_uid": "task"}},
	} {
		response, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"source": source}})
		require.NoError(err)
		require.False(response.IsError, toolResultText(response))
		data, err := json.Marshal(response.StructuredContent)
		require.NoError(err)
		assert.JSONEq(toolResultText(response), string(data))
		var result WorkspaceTargets
		require.NoError(json.Unmarshal(data, &result))
		require.NotNil(result.Lookup)
		assert.Equal("catalog", result.Lookup.Evidence)
		assert.Equal([]WorkspaceMatch{}, result.Lookup.Matches)
		assert.NotContains(string(data), "obsolete")
		if source["type"] == "kata" {
			assert.Contains(result.Lookup.Unknowns, "task_unverified")
			require.NotNil(result.Lookup.Source.Kata)
			assert.Equal("task", result.Lookup.Source.Kata.IssueUID)
		} else {
			require.NotNil(result.Lookup.Source.AdHoc)
			assert.Equal("fix/A", result.Lookup.Source.AdHoc.Branch)
			assert.Equal(int64(1001), result.Lookup.Source.AdHoc.Repo.PlatformRepoID)
		}
	}
	assert.Equal(int32(3), calls.Load())
}
