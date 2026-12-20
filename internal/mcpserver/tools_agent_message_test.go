package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestSendAgentMessageSubmitsToExistingRuntime(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	submittedAt := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	var got AgentMessageRequest
	backend := &fakeBackend{getWorkspaceRuntimeFn: func(context.Context, string) (WorkspaceRuntime, error) {
		return WorkspaceRuntime{Sessions: []RuntimeSession{{Key: "runtime-1", Kind: "agent", Status: "running"}}}, nil
	}, submitAgentMessageFn: func(
		_ context.Context, request AgentMessageRequest,
	) (AgentMessageResult, error) {
		got = request
		return AgentMessageResult{
			TargetKey: "codex", MessageBytes: 10, SubmittedAt: submittedAt,
		}, nil
	}}
	s := newMCPTestServer(t, backend)

	out, err := s.sendAgentMessage(t.Context(), sendAgentMessageInput{
		WorkspaceID: " ws-1 ", RuntimeSessionKey: " runtime-1 ", Message: "keep going",
	})

	require.NoError(err)
	assert.Equal(AgentMessageRequest{
		WorkspaceID: "ws-1", RuntimeSessionKey: "runtime-1", Message: "keep going",
	}, got)
	assert.Equal("ws-1", out.WorkspaceID)
	assert.Equal("runtime-1", out.RuntimeSessionKey)
	assert.Equal("codex", out.TargetKey)
	assert.Equal(10, out.MessageBytes)
	assert.Equal("2026-09-03T12:00:00Z", out.SubmittedAt)
}

func TestSendAgentMessageRevisionAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*PullDetail, *Workspace)
	}{
		{"matching", nil},
		{"other repository", func(_ *PullDetail, w *Workspace) { w.PrimaryPR.RepoKey = platform.RepositoryIDKey(2) }},
		{"same branch without PR", func(_ *PullDetail, w *Workspace) { w.PrimaryPR = nil }},
		{"head moved", func(d *PullDetail, _ *Workspace) { d.Pull.HeadSHA = strings.Repeat("d", 40) }},
		{"base moved", func(d *PullDetail, _ *Workspace) { d.PlatformBaseSHA = strings.Repeat("e", 40) }},
		{"missing", func(d *PullDetail, _ *Workspace) { d.Pull = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, in, d, w := reviewedPR()
			w.GitHeadRef = "feature"
			var launches, sends int
			launch := b.launchWorkspaceRuntimeFn
			b.launchWorkspaceRuntimeFn = func(ctx context.Context, ws, target, message string) (RuntimeSession, error) {
				launches++
				return launch(ctx, ws, target, message)
			}
			b.getPullDiffFn = func(context.Context, ItemIdentity, bool) (Diff, error) {
				return Diff{Revision: *in.ExpectedRevision}, nil
			}
			first := newMCPTestServer(t, b)
			diff, err := first.getItemDiff(t.Context(), getItemDiffInput{Item: *in.Source.Item})
			require.NoError(t, err)
			saved, err := json.Marshal(diff.Revision)
			require.NoError(t, err)
			// Lose the reply. The supervisor recovers the existing runtime key separately.
			_, err = first.spawnWorkspaceWithAgent(t.Context(), in)
			require.NoError(t, err)
			if tc.change != nil {
				tc.change(d, w)
			}
			b.submitAgentMessageFn = func(_ context.Context, req AgentMessageRequest) (AgentMessageResult, error) {
				sends++
				assert.Equal(t, "ws", req.WorkspaceID)
				assert.Equal(t, "rt", req.RuntimeSessionKey)
				assert.Contains(t, req.Message, diff.Revision.DiffHeadSHA)
				assert.True(t, strings.HasSuffix(req.Message, "\ncontinue"))
				return AgentMessageResult{TargetKey: "codex", MessageBytes: len(req.Message)}, nil
			}
			var restored DiffRevision
			require.NoError(t, json.Unmarshal(saved, &restored))
			out, err := newMCPTestServer(t, b).sendAgentMessage(t.Context(), sendAgentMessageInput{
				WorkspaceID: "ws", RuntimeSessionKey: "rt", Message: "continue", ExpectedRevision: &restored,
			})
			assert.Equal(t, 1, launches)
			if tc.change != nil {
				require.Error(t, err)
				assert.Zero(t, sends)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 1, sends)
			assert.Equal(t, &restored, out.Revision)
			assert.Equal(t, "ws", out.WorkspaceID)
			assert.Equal(t, "rt", out.RuntimeSessionKey)
		})
	}
}

func TestSendAgentMessageRevisionNoReplay(t *testing.T) {
	backend, in, _, _ := reviewedPR()
	var sends int
	backend.submitAgentMessageFn = func(context.Context, AgentMessageRequest) (AgentMessageResult, error) {
		sends++
		return AgentMessageResult{}, &Error{Kind: "unavailable", Code: "unknownDelivery", Message: "reply lost", Ambiguous: true}
	}
	client := connectMCPTestSession(t, newMCPTestServer(t, backend))
	args := map[string]any{"workspace_id": "ws", "runtime_session_key": "rt", "message": "continue", "expected_revision": nil}
	params := &mcp.CallToolParams{Name: "kenn_forge_send_agent_message", Arguments: args}
	result, err := client.CallTool(t.Context(), params)
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, toolResultText(result), "expected_revision")
	assert.Zero(t, sends)

	args["expected_revision"] = in.ExpectedRevision
	result, err = client.CallTool(t.Context(), params)
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Nil(t, result.StructuredContent)
	raw, err := json.Marshal(result.Meta[toolErrorMetaKey])
	require.NoError(t, err)
	var evidence toolErrorEvidence
	require.NoError(t, json.Unmarshal(raw, &evidence))
	assert.True(t, evidence.Ambiguous)
	assert.Equal(t, "unknownDelivery", evidence.Code)
	assert.Equal(t, 1, sends)
}
