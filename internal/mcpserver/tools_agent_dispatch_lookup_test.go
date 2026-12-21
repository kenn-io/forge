package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
)

func TestAgentDispatchLookup(t *testing.T) {
	require := require.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
		ID: "ws", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42, GitHeadRef: "feature", Status: "ready", WorktreePath: t.TempDir(),
	}))
	b := successfulSpawnBackend("ws", "runtime", "session")
	b.dispatchStore = database
	s := newMCPTestServer(t, b)
	_, err := s.spawnWorkspaceWithAgent(ctx, dispatchInput())
	require.NoError(err)
	failed := dispatchInput()
	failed.DispatchID = "dd470b66-379f-409e-bf3e-17cba4768015"
	b.listWorkspaceAgentSessionsFn = func(context.Context, string) ([]WorkspaceAgentSession, error) { return nil, context.DeadlineExceeded }
	_, err = s.spawnWorkspaceWithAgent(ctx, failed)
	require.Error(err)
	partial := dispatchInput()
	partial.DispatchID = "51094457-ed68-4680-b949-0bf67a7a01dd"
	b.dispatchStore = &failingDispatchStore{DispatchStore: database, failAt: 3}
	_, err = s.spawnWorkspaceWithAgent(ctx, partial)
	require.Error(err)
	require.NoError(database.DeleteWorkspace(ctx, "ws"))
	removed, err := database.GetWorkspace(ctx, "ws")
	require.NoError(err)
	require.Nil(removed)
	// The recovery client has neither a hub nor any runtime services.
	reader := &fakeBackend{dispatchStore: database}
	reader.getWorkspaceRuntimeFn = func(context.Context, string) (WorkspaceRuntime, error) {
		assert.Fail(t, "receipt lookup queried the runtime")
		return WorkspaceRuntime{}, errors.New("runtime gone")
	}
	client := connectMCPTestSession(t, newMCPTestServer(t, NewFederatedBackend(&fakeBackend{}, reader)))
	const name = "kenn_forge_list_workspace_agent_sessions"
	for _, tc := range []struct{ id, outcome, stage string }{
		{testDispatchID, "complete", "coding_session_observed"},
		{failed.DispatchID, "failed", "message_delivered"},
		{partial.DispatchID, "unconfirmed", "workspace_ready"},
	} {
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]string{"dispatch_id": tc.id}})
		require.NoError(err)
		require.False(result.IsError)
		raw, err := json.Marshal(result.StructuredContent)
		require.NoError(err)
		require.NotContains(string(raw), "private fixture prompt")
		require.NotContains(string(raw), "request_hash")
		var out listWorkspaceAgentSessionsOutput
		require.NoError(json.Unmarshal(raw, &out))
		require.NotNil(out.Dispatch)
		require.Equal(tc.outcome, out.Dispatch.Outcome)
		require.Equal(tc.stage, out.Dispatch.Stage)
		require.Equal(tc.id, out.Dispatch.DispatchID)
		require.NotEmpty(out.Dispatch.UpdatedAt)
		require.Equal(int64(1001), out.Dispatch.Source.RepoID)
		require.Equal("pr", out.Dispatch.Source.ItemType)
		require.Equal(42, out.Dispatch.Source.Number)
		if tc.outcome == "complete" {
			require.NotNil(out.Dispatch.CodingSession)
			require.Equal("session", out.Dispatch.CodingSession.SessionID)
		}
		require.Equal("ws", out.Dispatch.Workspace.ID)
		if tc.outcome == "failed" {
			require.NotNil(out.Dispatch.Failure)
			require.Equal("agent_handoff_timeout", out.Dispatch.Failure.Kind)
			require.Equal("coding_session_observed", out.Dispatch.Failure.Stage)
		}
		require.NotNil(out.LiveObserved)
		require.False(*out.LiveObserved)
		require.Equal([]workspaceAgentSessionRow{}, out.Sessions)
		require.Equal([]workspaceAgentRuntimeRow{}, out.Runtimes)
	}
	for _, args := range []map[string]any{{}, {"workspace_id": "ws", "dispatch_id": testDispatchID}, {"workspace_id": "", "dispatch_id": testDispatchID}, {"dispatch_id": "malformed"}} {
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		require.True(err != nil || result.IsError)
	}
	empty := dbtest.Open(t)
	client = connectMCPTestSession(t, newMCPTestServer(t, &fakeBackend{dispatchStore: empty}))
	for _, code := range []string{"dispatchNotFound", "dispatchUnavailable"} {
		if code == "dispatchUnavailable" {
			require.NoError(empty.Close())
		}
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]string{"dispatch_id": testDispatchID}})
		require.NoError(err)
		require.True(result.IsError)
		require.Nil(result.StructuredContent)
		metadata, err := json.Marshal(result.Meta[toolErrorMetaKey])
		require.NoError(err)
		var payload toolErrorOutput
		require.NoError(json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &payload))
		require.Equal(code, payload.Error.Code)
		var got toolErrorEvidence
		require.NoError(json.Unmarshal(metadata, &got))
		require.Equal(payload.Error, got)
	}
}

func TestAgentDispatchCorruptCompletion(t *testing.T) {
	ctx := t.Context()
	b := successfulSpawnBackend("ws", "runtime", "session")
	b.dispatchStore = dbtest.Open(t)
	s := newMCPTestServer(t, b)
	_, err := s.spawnWorkspaceWithAgent(ctx, dispatchInput())
	require.NoError(t, err)
	row, err := b.dispatchStore.GetAgentDispatch(ctx, testDispatchID)
	require.NoError(t, err)
	for _, path := range [][]string{
		{"source"}, {"source", "item", "platform_repo_id"}, {"coding_session", "agent"}, {"coding_session", "session_id"}, {"runtime", "status"},
	} {
		t.Run(strings.Join(path, "."), func(t *testing.T) {
			var body map[string]any
			require.NoError(t, json.Unmarshal(row.Evidence, &body))
			field := body["output"].(map[string]any)
			for _, name := range path[:len(path)-1] {
				field = field[name].(map[string]any)
			}
			key := path[len(path)-1]
			require.Contains(t, field, key)
			if key == "source" {
				field[key] = map[string]any{}
			} else {
				delete(field, key)
			}
			corrupt := row
			corrupt.Evidence, err = json.Marshal(body)
			require.NoError(t, err)
			require.NoError(t, b.dispatchStore.SaveAgentDispatch(t.Context(), corrupt))
			_, readErr := s.lookupAgentDispatch(t.Context(), testDispatchID)
			_, retryErr := s.spawnWorkspaceWithAgent(t.Context(), dispatchInput())
			for _, failure := range []error{readErr, retryErr} {
				var unavailable *Error
				require.ErrorAs(t, failure, &unavailable)
				require.Equal(t, "dispatchUnavailable", unavailable.Code)
			}
		})
	}
}
