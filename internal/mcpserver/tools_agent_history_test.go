package mcpserver

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceAgentHistory(t *testing.T) {
	t.Parallel()
	const private = "PRIVATE_FIXTURE"
	var requested [][2]string
	var otherCalls int
	backend := &fakeBackend{
		workspaceAgentHistoryFn: func(_ context.Context, id, key string) (AgentHistory, error) {
			requested = append(requested, [2]string{id, key})
			if key == "missing" {
				return AgentHistory{Status: "unavailable"}, nil
			}
			return AgentHistory{Status: "observed", Measurements: &AgentMeasurements{ObservedAt: "2026-01-01T00:00:00Z", Queued: 2, QueuePaused: true}}, nil
		},
		getWorkspaceRuntimeFn: func(context.Context, string) (WorkspaceRuntime, error) {
			otherCalls++
			return WorkspaceRuntime{Sessions: []RuntimeSession{{Key: private, Kind: "acp", Status: "running"}}}, nil
		},
		listWorkspaceAgentSessionsFn: func(context.Context, string) ([]WorkspaceAgentSession, error) {
			otherCalls++
			return []WorkspaceAgentSession{{SessionID: private}}, nil
		},
		launchWorkspaceRuntimeFn: func(context.Context, string, string, string) (RuntimeSession, error) {
			otherCalls++
			return RuntimeSession{}, nil
		},
		submitAgentMessageFn: func(context.Context, AgentMessageRequest) (AgentMessageResult, error) {
			otherCalls++
			return AgentMessageResult{}, nil
		},
	}
	client := connectMCPTestSession(t, newMCPTestServer(t, backend))
	call := func(id string, key any) *mcp.CallToolResult {
		t.Helper()
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_workspace_agent_sessions", Arguments: map[string]any{"workspace_id": id, "history_runtime_key": key}})
		require.NoError(t, err)
		return result
	}
	assert := assert.New(t)
	for _, key := range []string{"chat", "missing"} {
		result := call("ws", key)
		require.False(t, result.IsError)
		encoded, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		require.Len(t, result.Content, 1)
		text := result.Content[0].(*mcp.TextContent).Text
		assert.JSONEq(string(encoded), text)
		assert.NotContains(text, private)
		if key == "missing" {
			assert.JSONEq(`{"runtimes":[],"sessions":[],"history":{"status":"unavailable"}}`, text)
		} else {
			assert.JSONEq(`{"runtimes":[],"sessions":[],"history":{"status":"observed","measurements":{
                "observed_at":"2026-01-01T00:00:00Z","busy":false,"blocked":false,"background":false,"queued":2,"queue_paused":true,
                "sample":0,"possibly_truncated":false,"open":0,"normal":0,"errored":0,"other":0,"unknown":0,"timed":0,"elapsed_seconds":0
            }}}`, text)
		}
	}
	assert.True(call("ws", nil).IsError)
	assert.True(call("ws", "").IsError)
	assert.True(call("ws", "  ").IsError)
	assert.True(call("  ", "chat").IsError)
	assert.Equal([][2]string{{"ws", "chat"}, {"ws", "missing"}}, requested)
	assert.Zero(otherCalls)
}

func TestWorkspaceAgentHistoryCost(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	backend := &fakeBackend{workspaceAgentHistoryFn: func(context.Context, string, string) (AgentHistory, error) {
		return AgentHistory{Status: "observed", Measurements: &AgentMeasurements{
			SessionCost: &AgentSessionCost{Currency: "USD", Amount: 0, ReportedAt: "2026-01-01T00:00:00Z"},
		}}, nil
	}}
	client := connectMCPTestSession(t, newMCPTestServer(t, backend))
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "kenn_forge_list_workspace_agent_sessions",
		Arguments: map[string]any{"workspace_id": "ws", "history_runtime_key": "chat"},
	})
	require.NoError(err)
	require.False(result.IsError)
	var out struct {
		History struct {
			Measurements struct {
				SessionCost json.RawMessage `json:"session_cost"`
			}
		}
	}
	encoded, err := json.Marshal(result.StructuredContent)
	require.NoError(err)
	require.NoError(json.Unmarshal(encoded, &out))
	assert.JSONEq(t, `{"currency":"USD","amount":0,"reported_at":"2026-01-01T00:00:00Z"}`, string(out.History.Measurements.SessionCost))
}
