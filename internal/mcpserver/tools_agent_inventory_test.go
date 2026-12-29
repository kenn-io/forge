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
)

func TestAllWorkspaceAgentSessionsTool(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	const tool = "kenn_forge_list_workspace_agent_sessions"
	reported, err := time.Parse(time.RFC3339, "2026-01-02T03:04:05+01:00")
	require.NoError(err)
	var localCalls, providerCalls, singleCalls atomic.Int32
	local := &fakeBackend{
		allAgentSessionsFn: func(context.Context) ([]WorkspaceAgentReports, error) {
			localCalls.Add(1)
			return []WorkspaceAgentReports{
				{WorkspaceID: "a", Agents: []AgentReport{
					{Runtime: RuntimeSession{Key: "a1", TargetKey: "claude", Kind: "agent", Status: "running"}, Agent: "claude", State: "approval", UpdatedAt: reported},
					{Runtime: RuntimeSession{Key: "a2", TargetKey: "codex-acp", Kind: "acp", Status: "parked"}},
				}},
				{WorkspaceID: "b", Incomplete: true},
			}, nil
		},
		getWorkspaceRuntimeFn: func(context.Context, string) (WorkspaceRuntime, error) {
			singleCalls.Add(1)
			return WorkspaceRuntime{}, nil
		},
		listWorkspaceAgentSessionsFn: func(context.Context, string) ([]WorkspaceAgentSession, error) { singleCalls.Add(1); return nil, nil },
	}
	provider := &fakeBackend{allAgentSessionsFn: func(context.Context) ([]WorkspaceAgentReports, error) {
		providerCalls.Add(1)
		return nil, nil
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
	var out listWorkspaceAgentSessionsOutput
	require.NoError(json.Unmarshal(data, &out))
	_, err = time.Parse(time.RFC3339, out.ObservedAt)
	require.NoError(err)
	assert.JSONEq(`{"runtimes":[],"sessions":[],"observed_at":"`+out.ObservedAt+`","workspaces":[
		{"workspace_id":"a","agents":[
			{"runtime_session_key":"a1","target_key":"claude","protocol":"terminal","status":"running","agent":"claude","state":"approval","updated_at":"2026-01-02T02:04:05Z"},
			{"runtime_session_key":"a2","target_key":"codex-acp","protocol":"acp","status":"parked"}]},
		{"workspace_id":"b","agents":[],"incomplete":true}]}`, string(data))
	require.Len(result.Content, 1)
	assert.JSONEq(string(data), result.Content[0].(*mcp.TextContent).Text)
	single := call(map[string]any{"workspace_id": "a"})
	require.False(single.IsError)
	assert.NotContains(single.StructuredContent, "workspaces")
	assert.NotContains(single.StructuredContent, "observed_at")
	assert.Equal(int32(2), singleCalls.Load())
	assert.Equal(int32(1), localCalls.Load())
}

func TestAllWorkspaceAgentSessionsUnavailable(t *testing.T) {
	t.Parallel()
	server := newMCPTestServer(t, &fakeBackend{allAgentSessionsFn: func(context.Context) ([]WorkspaceAgentReports, error) {
		return nil, &Error{Kind: "tool_error", Code: "serviceUnavailable", Message: "unavailable"}
	}})
	session := connectMCPTestSession(t, server)
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_workspace_agent_sessions", Arguments: map[string]any{"all_workspaces": true}})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, result.Meta, "io.kenn.forge/error")
}
