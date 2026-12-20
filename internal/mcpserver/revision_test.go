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
	"go.kenn.io/forge/platform"
)

func reviewedPR() (*fakeBackend, spawnWorkspaceWithAgentInput, *PullDetail, *Workspace) {
	b := successfulSpawnBackend("ws", "rt", "session")
	in := prSpawnInput("review\r\nthis")
	r := DiffRevision{
		Provider: "github", PlatformHost: "github.com", PlatformRepoID: 1001, Number: 42,
		DiffHeadSHA: strings.Repeat("a", 40), DiffBaseSHA: strings.Repeat("b", 40), MergeBaseSHA: strings.Repeat("c", 40),
	}
	in.ExpectedRevision = &r
	detail := &PullDetail{
		Pull:            &Pull{Repository: testRepository(), Number: 42, HeadSHA: r.DiffHeadSHA},
		PlatformBaseSHA: r.DiffBaseSHA, DiffBaseSHA: r.DiffBaseSHA, DiffHeadSHA: r.DiffHeadSHA, MergeBaseSHA: r.MergeBaseSHA,
	}
	item := testItemIdentity("pr", 42)
	workspace := &Workspace{ID: "ws", Status: "ready", PrimaryPR: &item}
	b.getWorkspaceFn = func(context.Context, string) (Workspace, error) { return *workspace, nil }
	b.getPullFn = func(context.Context, ItemIdentity) (PullDetail, error) { return *detail, nil }
	return b, in, detail, workspace
}

func TestSpawnRevisionChanges(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		creates, launches, submits int
	}{
		{"before_create", 0, 0, 0},
		{"while_preparing", 1, 0, 0},
		{"at_launch", 1, 1, 0},
		{"after_input_not_ready", 1, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, in, detail, _ := reviewedPR()
			var creates, launches, submits int
			drift := func(when string) {
				if when == tc.name {
					detail.Pull.HeadSHA = strings.Repeat("d", 40)
				}
			}
			drift("before_create")
			b.createPullWorkspaceFn = func(context.Context, ItemIdentity, bool) (Workspace, error) {
				creates++
				drift("while_preparing")
				return Workspace{ID: "ws", Created: true}, nil
			}
			launch := b.launchWorkspaceRuntimeFn
			b.launchWorkspaceRuntimeFn = func(ctx context.Context, ws, target, message string) (RuntimeSession, error) {
				launches++
				drift("at_launch")
				return launch(ctx, ws, target, message)
			}
			b.submitInitialMessageFn = func(context.Context, InitialMessageRequest) (InitialMessageStatus, error) {
				submits++
				drift("after_input_not_ready")
				return InitialMessageStatus{}, &Error{Code: ErrorCodeInitialMessageInputModeNotReady, Retryable: true}
			}
			_, err := newMCPTestServer(t, b).spawnWorkspaceWithAgent(t.Context(), in)
			var failure *Error
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, "pullRevisionChanged", failure.Code)
			assert.Equal(t, tc.creates, creates)
			assert.Equal(t, tc.launches, launches)
			assert.Equal(t, tc.submits, submits)
		})
	}
}

func TestSpawnRevisionIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		change     func(*spawnWorkspaceWithAgentInput, *PullDetail)
	}{
		{"base", "conflict", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) { d.PlatformBaseSHA = strings.Repeat("d", 40) }},
		{"base reset before diff sync", "conflict", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) { d.DiffBaseSHA = strings.Repeat("d", 40) }},
		{"missing synced base", "unavailable", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) { d.DiffBaseSHA = "" }},
		{"merge", "conflict", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) { d.MergeBaseSHA = strings.Repeat("d", 40) }},
		{"synced head", "conflict", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) { d.DiffHeadSHA = strings.Repeat("d", 40) }},
		{"evicted", "unavailable", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) { d.Pull = nil }},
		{"missing", "unavailable", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) { d.PlatformBaseSHA = "" }},
		{"different host", "conflict", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) { d.Pull.Repository.PlatformHost = "forge.example" }},
		{"different key", "conflict", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) {
			d.Pull.Repository.Key = platform.RepositoryIDKey(2)
		}},
		{"source key", "conflict", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) { in.Source.Item.PlatformRepoID = 2 }},
		{"issue", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) { in.Source.Item.Type = "issue" }},
		{"wrong number", "conflict", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) { d.Pull.Number = 43 }},
		{"null head", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) {
			in.ExpectedRevision.DiffHeadSHA = strings.Repeat("0", 40)
		}},
		{"null base", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) {
			in.ExpectedRevision.DiffBaseSHA = strings.Repeat("0", 40)
		}},
		{"null merge base", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) {
			in.ExpectedRevision.MergeBaseSHA = strings.Repeat("0", 40)
		}},
		{"null observed head", "unavailable", func(_ *spawnWorkspaceWithAgentInput, d *PullDetail) { d.Pull.HeadSHA = strings.Repeat("0", 40) }},
		{"short SHA", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) { in.ExpectedRevision.DiffHeadSHA = "abc" }},
		{"no host", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) { in.ExpectedRevision.PlatformHost = "" }},
		{"userinfo", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) {
			in.ExpectedRevision.PlatformHost = "user@example.org"
		}},
		{"bad port", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) {
			in.ExpectedRevision.PlatformHost = "example.org:nan"
		}},
		{"adhoc", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) {
			in.Source = &workspaceSourceInput{Type: "adhoc", AdHoc: &adHocWorkspaceSource{}}
		}},
		{"no key", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) { in.ExpectedRevision.PlatformRepoID = 0 }},
		{"both keys", "invalid_request", func(in *spawnWorkspaceWithAgentInput, _ *PullDetail) {
			in.ExpectedRevision.BitbucketRepositoryUUID = "cba94010-33e1-4648-86b6-d546e2a17304"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, in, detail, _ := reviewedPR()
			tc.change(&in, detail)
			b.createPullWorkspaceFn = func(context.Context, ItemIdentity, bool) (Workspace, error) {
				assert.Fail(t, "unexpected creation")
				return Workspace{}, nil
			}
			_, err := newMCPTestServer(t, b).spawnWorkspaceWithAgent(t.Context(), in)
			assertBackendErrorKind(t, err, tc.kind)
		})
	}
}

func TestSpawnRevisionBoundMessage(t *testing.T) {
	b, in, detail, workspace := reviewedPR()
	detail.Pull.Repository.Name = "renamed"
	r := in.ExpectedRevision
	want := "Review github github.com 1001 PR 42 head=" + r.DiffHeadSHA + " base=" + r.DiffBaseSHA + " merge-base=" + r.MergeBaseSHA + ". Verify checkout before work.\nreview\nthis"
	launch := b.launchWorkspaceRuntimeFn
	var launches int
	b.launchWorkspaceRuntimeFn = func(ctx context.Context, ws, target, message string) (RuntimeSession, error) {
		launches++
		assert.Equal(t, want, message)
		return launch(ctx, ws, target, message)
	}
	var messages []string
	b.submitInitialMessageFn = func(_ context.Context, req InitialMessageRequest) (InitialMessageStatus, error) {
		messages = append(messages, req.Message)
		return InitialMessageStatus{State: "delivered"}, nil
	}
	s := newMCPTestServer(t, b)
	out, err := s.spawnWorkspaceWithAgent(t.Context(), in)
	require.NoError(t, err)
	assert.Equal(t, r, out.Revision)
	in.Source = nil
	in.Resume = &agentHandoffResume{WorkspaceID: workspace.ID, RuntimeSessionKey: "rt"}
	_, err = s.spawnWorkspaceWithAgent(t.Context(), in)
	require.NoError(t, err)
	assert.Equal(t, 1, launches)
	assert.Equal(t, []string{want, want}, messages)
}

func TestSpawnRevisionResumeAfterLaunch(t *testing.T) {
	for _, state := range []string{"delivered", "pending", "uncertain", ""} {
		t.Run("status_"+state, func(t *testing.T) {
			b, in, d, _ := reviewedPR()
			var launches, submits, reads int
			launch := b.launchWorkspaceRuntimeFn
			b.launchWorkspaceRuntimeFn = func(ctx context.Context, ws, target, message string) (RuntimeSession, error) {
				launches++
				d.Pull.HeadSHA = strings.Repeat("d", 40)
				return launch(ctx, ws, target, message)
			}
			b.submitInitialMessageFn = func(context.Context, InitialMessageRequest) (InitialMessageStatus, error) {
				submits++
				return InitialMessageStatus{}, errors.New("unexpected submit")
			}
			b.getInitialMessageFn = func(_ context.Context, ws, rt string) (InitialMessageStatus, error) {
				reads++
				assert.Equal(t, "ws", ws)
				assert.Equal(t, "rt", rt)
				if state == "" {
					return InitialMessageStatus{}, errors.New("unavailable")
				}
				return InitialMessageStatus{State: state}, nil
			}
			for attempt := range 2 {
				client := connectMCPTestSession(t, newMCPTestServer(t, b))
				result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_spawn_workspace_with_agent", Arguments: in})
				require.NoError(t, err)
				require.True(t, result.IsError)
				assert.Nil(t, result.StructuredContent)
				raw, err := json.Marshal(result.Meta[toolErrorMetaKey])
				require.NoError(t, err)
				var evidence toolErrorEvidence
				require.NoError(t, json.Unmarshal(raw, &evidence))
				assert.Equal(t, "pullRevisionChanged", evidence.Code)
				assert.Equal(t, "conflict", evidence.Kind)
				assert.False(t, evidence.Retryable)
				assert.NotContains(t, string(raw), "review\\nthis")
				assert.Equal(t, "rt", evidence.Details["runtime_session_key"])
				assert.Equal(t, "ws", evidence.Details["workspace_id"])
				assert.Equal(t, "runtime_launched", evidence.Details["last_completed_stage"])
				if state == "delivered" && attempt == 0 {
					assert.False(t, evidence.Ambiguous)
				} else {
					assert.True(t, evidence.Ambiguous)
				}
				if state != "" {
					assert.Equal(t, state, evidence.Details["initial_message_state"])
				}
				assert.Equal(t, attempt+1, reads)
				// A resumed runtime's status can refer to a different prompt.
				in.InitialMessage = "another prompt"
				in.Source = nil
				in.Resume = &agentHandoffResume{WorkspaceID: "ws", RuntimeSessionKey: "rt"}
			}
			assert.Equal(t, 1, launches)
			assert.Zero(t, submits)
		})
	}
}

func TestSpawnRevisionRejectsInvalidWireInput(t *testing.T) {
	b, in, _, _ := reviewedPR()
	var creates int
	b.createPullWorkspaceFn = func(context.Context, ItemIdentity, bool) (Workspace, error) {
		creates++
		return Workspace{}, errors.New("unexpected creation")
	}
	client := connectMCPTestSession(t, newMCPTestServer(t, b))
	for _, rev := range []any{nil, map[string]any{"number": 42}} {
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_spawn_workspace_with_agent", Arguments: map[string]any{
			"source": in.Source, "agent_target": "codex", "initial_message": "review", "expected_revision": rev,
		}})
		require.NoError(t, err)
		require.True(t, result.IsError)
		assert.Contains(t, toolResultText(result), "expected_revision")
	}
	assert.Zero(t, creates)
}

func TestSpawnRevisionUnavailableHub(t *testing.T) {
	b, in, _, _ := reviewedPR()
	b.getPullFn = func(context.Context, ItemIdentity) (PullDetail, error) {
		return PullDetail{}, &Error{Kind: "unavailable", Code: "serviceUnavailable", Message: "hub offline"}
	}
	_, err := newMCPTestServer(t, b).spawnWorkspaceWithAgent(t.Context(), in)
	var failure *Error
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, "serviceUnavailable", failure.Code)
}

func TestSpawnRevisionTerminalLimit(t *testing.T) {
	b, in, _, _ := reviewedPR()
	in.InitialMessage = strings.Repeat("x", maxTerminalInitialMessage)
	b.createPullWorkspaceFn = func(context.Context, ItemIdentity, bool) (Workspace, error) {
		assert.Fail(t, "unexpected creation")
		return Workspace{}, nil
	}
	_, err := newMCPTestServer(t, b).spawnWorkspaceWithAgent(t.Context(), in)
	require.ErrorContains(t, err, "64 KiB")
}

func TestSpawnRevisionBitbucket(t *testing.T) {
	b, in, detail, workspace := reviewedPR()
	const uuid = "cba94010-33e1-4648-86b6-d546e2a17304"
	key, err := repositoryKeyFromInput("", 0, uuid)
	require.NoError(t, err)
	item := workspace.PrimaryPR
	require.NotNil(t, item)
	item.Provider, item.PlatformHost, item.RepoKey = "bitbucket", "bitbucket.org", key
	detail.Pull.Repository = item.Repository()
	source := spawnItemInput(*item)
	in.Source.Item = &source
	r := in.ExpectedRevision
	r.Provider, r.PlatformHost, r.PlatformRepoID, r.BitbucketRepositoryUUID = "bitbucket", "bitbucket.org", 0, uuid
	out, err := newMCPTestServer(t, b).spawnWorkspaceWithAgent(t.Context(), in)
	require.NoError(t, err)
	assert.Equal(t, r, out.Revision)
}
