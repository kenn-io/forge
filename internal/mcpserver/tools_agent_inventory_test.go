package mcpserver

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/workspace/agentinventory"
	"go.kenn.io/forge/platform"
)

func TestAgentInventoryTool(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	const tool = "kenn_forge_list_workspace_agent_sessions"
	reported, err := time.Parse(time.RFC3339, "2026-01-02T03:04:05+01:00")
	require.NoError(err)
	uuid, err := platform.ParseRepositoryUUID("619f6ed4-5b61-463a-b7f6-380cb38e988e")
	require.NoError(err)
	var localCalls, providerCalls, singleCalls atomic.Int32
	local := &fakeBackend{
		agentInventoryFn: func(context.Context) (agentinventory.Snapshot, error) {
			localCalls.Add(1)
			return agentinventory.Snapshot{
				ObservedAt: reported.Add(time.Hour),
				Workspaces: []agentinventory.Workspace{
					{WorkspaceID: "a", Associations: []agentinventory.Association{{
						Provider: "bitbucket", PlatformHost: "bitbucket.org", RepoKey: platform.RepositoryUUIDKey(uuid), Type: "pr", Number: 3,
					}}, Agents: []agentinventory.Agent{{
						RuntimeSessionKey: "a1", Origin: "forge", Status: "running", Kind: "agent", Agent: "codex", State: "approval", LastActivityAt: &reported,
					}}},
					{WorkspaceID: "b", Unknowns: []string{"reports_unavailable"}},
				},
			}, nil
		},
		getWorkspaceRuntimeFn: func(context.Context, string) (WorkspaceRuntime, error) {
			singleCalls.Add(1)
			return WorkspaceRuntime{}, nil
		},
		listWorkspaceAgentSessionsFn: func(context.Context, string) ([]WorkspaceAgentSession, error) { singleCalls.Add(1); return nil, nil },
	}
	provider := &fakeBackend{agentInventoryFn: func(context.Context) (agentinventory.Snapshot, error) {
		providerCalls.Add(1)
		return agentinventory.Snapshot{}, nil
	}}
	backend := NewFederatedBackend(provider, local)
	cs := connectMCPTestSession(t, newMCPTestServer(t, backend))
	call := func(args map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		require.NoError(err)
		return result
	}
	for _, args := range []map[string]any{{}, {"all_workspaces": false}, {"workspace_id": " "}, {"all_workspaces": true, "workspace_id": "a"}, {"all_workspaces": true, "workspace_id": " "}} {
		result := call(args)
		require.True(result.IsError)
		assert.Contains(result.Meta, "io.kenn.forge/error")
	}
	bulk := map[string]any{"all_workspaces": true}
	_, err = CallAppTool(t.Context(), backend, tool, bulk)
	require.Error(err)
	assert.Zero(localCalls.Load())
	result := call(bulk)
	require.False(result.IsError)
	assert.Equal(int32(1), localCalls.Load())
	assert.Zero(providerCalls.Load())
	assert.Zero(singleCalls.Load())
	data, err := json.Marshal(result.StructuredContent)
	require.NoError(err)
	assert.JSONEq(`{"runtimes":[],"sessions":[],"inventory":{"observed_at":"2026-01-02T03:04:05Z","unknowns":[],"workspaces":[
		{"workspace_id":"a","associations":[{"type":"pr","provider":"bitbucket","platform_host":"bitbucket.org","bitbucket_repository_uuid":"619f6ed4-5b61-463a-b7f6-380cb38e988e","number":3}],"unknowns":[],
		"agents":[{"runtime_session_key":"a1","protocol":"terminal","status":"running","origin":"forge","agent":"codex","state":"approval","last_activity_at":"2026-01-02T02:04:05Z","unknowns":[]}]},
		{"workspace_id":"b","associations":[],"agents":[],"unknowns":["reports_unavailable"]}]}}`, string(data))
	require.Len(result.Content, 1)
	assert.JSONEq(string(data), result.Content[0].(*mcp.TextContent).Text)
	single := call(map[string]any{"workspace_id": "a"})
	require.False(single.IsError)
	assert.NotContains(single.StructuredContent, "inventory")
	assert.Equal(int32(2), singleCalls.Load())
	assert.Equal(int32(1), localCalls.Load())
}

func TestAgentInventoryUnavailable(t *testing.T) {
	t.Parallel()
	server := newMCPTestServer(t, &fakeBackend{agentInventoryFn: func(context.Context) (agentinventory.Snapshot, error) {
		return agentinventory.Snapshot{}, &Error{Kind: "tool_error", Code: "serviceUnavailable", Message: "unavailable"}
	}})
	session := connectMCPTestSession(t, server)
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_workspace_agent_sessions", Arguments: map[string]any{"all_workspaces": true}})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, result.Meta, "io.kenn.forge/error")
}
