package localruntime

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
)

func TestDeliverableTextPrefix(t *testing.T) {
	for _, tc := range []struct {
		name, text, ready string
	}{
		{"holds an unfinished paragraph", "Still typing this", ""},
		{"releases through the last blank line", "One.\n\nTwo.\n\nThree", "One.\n\nTwo.\n\n"},
		{"keeps an open code fence together, including blank lines inside it", "Intro.\n\n```ts\nconst a = 1\n\nconst b = 2\n", "Intro.\n\n"},
		{"releases a closed code fence without waiting for a blank line", "```ts\nconst a = 1\n```\nAfter", "```ts\nconst a = 1\n```\n"},
		{"releases finished list items at the start of the next item", "- first\n- second\n- thi", "- first\n- second\n"},
		{"does not treat a fence closer of a shorter marker as closing", "````\n```\ninner\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.ready, tc.text[:deliverableTextPrefix(tc.text)])
		})
	}
}

// newDetachedACP is a chat whose agent never answers; tests drive its session
// updates directly.
func newDetachedACP(t *testing.T) *ACP {
	t.Helper()
	agent, _ := newScriptedACP(t)
	return agent
}

func acpUpdate(t *testing.T, agent *ACP, update acpsdk.SessionUpdate) {
	t.Helper()
	require.NoError(t, agent.SessionUpdate(t.Context(), acpsdk.SessionNotification{SessionId: "session", Update: update}))
}

func acpText(t *testing.T, agent *ACP, text string) {
	t.Helper()
	acpUpdate(t, agent, acpsdk.SessionUpdate{AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{Content: acpsdk.TextBlock(text)}})
}

func publishedACPState(t *testing.T, agent interface{ Snapshot() ([]byte, error) }) ACPState {
	t.Helper()
	data, err := agent.Snapshot()
	require.NoError(t, err)
	var state ACPState
	require.NoError(t, json.Unmarshal(data, &state))
	return state
}

func publishedTexts(t *testing.T, agent *ACP) []string {
	t.Helper()
	texts := []string{}
	for _, message := range publishedACPState(t, agent).Messages {
		texts = append(texts, message.Text)
	}
	return texts
}

func TestACPDismissErrorPreservesPausedConversation(t *testing.T) {
	agent := newDetachedACP(t)
	acpText(t, agent, "Earlier reply.\n\n")
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "queue", ID: "next", Text: "Queued work"}))
	completed := make(chan acpTurnResult, 1)
	completed <- acpTurnResult{err: &acpsdk.RequestError{Code: -32603, Message: "Tool call interrupted", Data: "details"}}
	agent.finishTurn(completed)
	before := publishedACPState(t, agent)
	require.Equal(t, "Tool call interrupted", before.Error)

	require.NoError(t, agent.Command(ACPCommand{Type: "dismiss_error"}))
	before.Error, before.ErrorCode, before.ErrorData = "", nil, ""
	after := publishedACPState(t, agent)
	assert.Equal(t, before, after)
}

func TestACPReleasedTextUpdatesAfterMetadataPublication(t *testing.T) {
	agent := newDetachedACP(t)
	// Streaming occurs during an active turn; queued work must wait for it.
	agent.mu.Lock()
	agent.state.Busy = true
	agent.mu.Unlock()
	acpText(t, agent, "Published.\n\n")
	acpText(t, agent, "Held tail")
	// Queue metadata publishes a snapshot while the unfinished tail is held.
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "queue", ID: "later", Text: "Next"}))
	before := publishedACPState(t, agent)
	require.Equal(t, "Published.\n\n", before.Messages[0].Text)
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: "large", Title: "Output", RawOutput: strings.Repeat("x", 300_000),
	}})
	after := publishedACPState(t, agent)
	require.Equal(t, 1, after.MessageOffset)
	changes, err := decodedACPUpdates(t, agent, before.MessageCursor)
	require.NoError(t, err)
	require.NotEmpty(t, changes.Messages)
	assert.Equal(t, "Published.\n\nHeld tail", changes.Messages[0].Text)
	data, err := agent.History(after.Messages[0].ID, 100)
	require.NoError(t, err)
	var frame map[string]ACPHistory
	require.NoError(t, json.Unmarshal(data, &frame))
	require.Len(t, frame["history"].Messages, 1)
	assert.Equal(t, "Published.\n\nHeld tail", frame["history"].Messages[0].Text)
}

func TestACPPromptReleasesHeldAutonomousText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent, peer := newScriptedACP(t)
		require.NoError(t, agent.Prompt("question", ACPSender{Kind: ACPSenderUser}))
		acpText(t, agent, "Reply.")
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()
		acpUpdate(t, agent, acpChunk("Held autonomous reply.", "held"))
		held, err := decodedACPUpdates(t, agent, 0)
		require.NoError(t, err)
		require.NoError(t, agent.Prompt("next", ACPSender{Kind: ACPSenderUser}))
		updates, err := decodedACPUpdates(t, agent, held.MessageCursor)
		require.NoError(t, err)
		require.Len(t, updates.Messages, 2)
		assert.Equal(t, "Held autonomous reply.", updates.Messages[0].Text)
	})
}

// Streamed text is published in finished markdown blocks, not token by token.
func TestACPPublishesStreamedTextInBlocks(t *testing.T) {
	agent := newDetachedACP(t)

	acpText(t, agent, "Hello ")
	assert.Empty(t, publishedTexts(t, agent), "an unfinished paragraph stays held")
	acpText(t, agent, "world.\n\nNext")
	assert.Equal(t, []string{"Hello world.\n\n"}, publishedTexts(t, agent))
	acpText(t, agent, " paragraph.\n\nMore")
	assert.Equal(t, []string{"Hello world.\n\n"}, publishedTexts(t, agent), "blocks within the pacing window wait")

	// Tool activity follows the text the agent produced before it.
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{ToolCallId: "read", Title: "Read file"}})
	state := publishedACPState(t, agent)
	require.Len(t, state.Messages, 2)
	assert.Equal(t, "Hello world.\n\nNext paragraph.\n\nMore", state.Messages[0].Text)
	assert.Equal(t, "pending", state.Messages[1].Status, "a tool call without a status is pending")

	// An agent that goes quiet mid-block has that text shown.
	acpText(t, agent, "Quiet tail")
	assert.Len(t, publishedTexts(t, agent), 2)
	require.Eventually(t, func() bool {
		texts := publishedTexts(t, agent)
		return len(texts) == 3 && texts[2] == "Quiet tail"
	}, 2*time.Second, 10*time.Millisecond)
}

func TestACPUpdatesOnlyKnownToolCallsNewestFirst(t *testing.T) {
	agent := newDetachedACP(t)
	completed := acpsdk.ToolCallStatusCompleted
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{ToolCallId: "run", Title: "First run", Status: acpsdk.ToolCallStatusCompleted}})
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{ToolCallId: "run", Title: "Second run", Status: acpsdk.ToolCallStatusInProgress}})
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: "run", Status: &completed}})
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: "unknown", Status: &completed}})

	state := publishedACPState(t, agent)
	require.Len(t, state.Messages, 2, "an update for an unseen tool call adds nothing")
	assert.Equal(t, "completed", state.Messages[0].Status)
	assert.Equal(t, "Second run", state.Messages[1].Text)
	assert.Equal(t, "completed", state.Messages[1].Status)
}

// askPermissionFor asks to run call and returns the request's published form.
func askPermissionFor(t *testing.T, agent *ACP, call acpsdk.ToolCallUpdate) ACPPermission {
	t.Helper()
	go func() {
		_, _ = agent.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{ToolCall: call})
	}()
	synctest.Wait()
	permissions := publishedACPState(t, agent).Permissions
	require.Len(t, permissions, 1)
	return permissions[0]
}

// Codex sends an edit's diff only with the tool call, and asks by its ID.
func TestACPPermissionShowsTheDiffOfItsToolCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent, _ := newScriptedACP(t)
		oldText := "old"
		diff := acpsdk.ToolCallContent{Diff: &acpsdk.ToolCallContentDiff{Path: "/repo/app.go", OldText: &oldText, NewText: "new"}}
		acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: "edit", Title: "Edit files", Kind: acpsdk.ToolKindEdit,
			Content: []acpsdk.ToolCallContent{diff}, Locations: []acpsdk.ToolCallLocation{{Path: "/repo/app.go"}},
		}})

		permission := askPermissionFor(t, agent, acpsdk.ToolCallUpdate{ToolCallId: "edit"})

		assert.Equal(t, "Edit files", permission.Title)
		assert.Equal(t, "edit", permission.Kind)
		assert.Equal(t, []ACPToolContent{{Type: "diff", Path: "/repo/app.go", OldText: &oldText, NewText: "new"}}, permission.ToolContent)
		assert.Equal(t, []ACPToolLocation{{Path: "/repo/app.go"}}, permission.Locations)
	})
}

func TestACPPermissionToolCallDetails(t *testing.T) {
	terminal := acpsdk.ToolCallContent{Terminal: &acpsdk.ToolCallContentTerminal{TerminalId: "run"}}
	text := acpsdk.ToolCallContent{Content: &acpsdk.ToolCallContentContent{Content: acpsdk.TextBlock("Lists files")}}

	t.Run("shows a request whose call never arrived", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			agent, _ := newScriptedACP(t)
			kind := acpsdk.ToolKindExecute
			permission := askPermissionFor(t, agent, acpsdk.ToolCallUpdate{
				ToolCallId: "run", Kind: &kind, RawInput: map[string]any{"command": "ls"},
				Content: []acpsdk.ToolCallContent{terminal},
			})

			assert.Equal(t, "execute", permission.Kind)
			assert.JSONEq(t, `{"command": "ls"}`, permission.RawInput)
			assert.Empty(t, permission.ToolContent, "terminals hold output")
		})
	})

	t.Run("fills from a call that arrives after its request", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			agent, _ := newScriptedACP(t)
			askPermissionFor(t, agent, acpsdk.ToolCallUpdate{ToolCallId: "run", Content: []acpsdk.ToolCallContent{terminal}})

			acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "run", Title: "ls", RawInput: map[string]any{"command": "ls"},
				Content: []acpsdk.ToolCallContent{terminal, text},
			}})

			updates, err := decodedACPUpdates(t, agent, 0)
			require.NoError(t, err)
			require.Len(t, updates.Permissions, 1)
			permission := updates.Permissions[0]
			assert.Equal(t, "ls", permission.Title)
			assert.JSONEq(t, `{"command": "ls"}`, permission.RawInput)
			require.Len(t, permission.ToolContent, 1)
			assert.Equal(t, "content", permission.ToolContent[0].Type)
		})
	})

	t.Run("keeps what the request says over the call", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			agent, _ := newScriptedACP(t)
			acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "run", Title: "ls", RawInput: map[string]any{"command": "ls"},
			}})
			title := "ls -a"

			permission := askPermissionFor(t, agent, acpsdk.ToolCallUpdate{
				ToolCallId: "run", Title: &title, RawInput: map[string]any{"command": "ls -a"},
			})

			assert.Equal(t, "ls -a", permission.Title)
			assert.JSONEq(t, `{"command": "ls -a"}`, permission.RawInput)
		})
	})
}

func TestACPTurnEndCancelsOpenPermissions(t *testing.T) {
	agent := newDetachedACP(t)
	agent.state.Busy = true
	outcome := make(chan acpsdk.RequestPermissionResponse, 1)
	go func() {
		response, _ := agent.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
			ToolCall: acpsdk.ToolCallUpdate{ToolCallId: "edit"},
			Options:  []acpsdk.PermissionOption{{OptionId: "allow", Name: "Allow", Kind: acpsdk.PermissionOptionKindAllowOnce}},
		})
		outcome <- response
	}()
	require.Eventually(t, func() bool { return len(publishedACPState(t, agent).Permissions) == 1 }, 2*time.Second, 10*time.Millisecond)

	completed := make(chan acpTurnResult, 1)
	completed <- acpTurnResult{stopReason: acpsdk.StopReasonEndTurn}
	agent.finishTurn(completed)

	select {
	case response := <-outcome:
		assert.NotNil(t, response.Outcome.Cancelled)
	case <-time.After(2 * time.Second):
		require.FailNow(t, "the finished turn left its permission request open")
	}
	state := publishedACPState(t, agent)
	assert.Empty(t, state.Permissions)
	assert.False(t, state.Busy)
}

func TestACPStopDoesNotWaitForOtherControls(t *testing.T) {
	agent := newDetachedACP(t)
	agent.state.Busy = true
	// A steering request or settings change holds the turn lock.
	agent.turnMu.Lock()
	defer agent.turnMu.Unlock()
	stopped := make(chan error, 1)
	go func() { stopped <- agent.Command(ACPCommand{Type: "cancel"}) }()
	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		require.FailNow(t, "stop waited for another control")
	}
	state := publishedACPState(t, agent)
	assert.True(t, state.Stopping)
	assert.True(t, state.QueuePaused)
}

// An owner that crashed leaves its report behind; the replacement owner, maybe
// under a new ACP session ID, must be the only report for the runtime.
func TestACPActivityReplacesReportsLeftByAnEarlierOwner(t *testing.T) {
	store := agentactivity.NewStore(t.TempDir())
	cwd := t.TempDir()
	require.NoError(t, store.Record(ACPActivityAgent, "crashed-session", "runtime", cwd, agentactivity.StateApproval))
	agent := newDetachedACP(t)
	reported := make(chan struct{})
	go func() {
		defer close(reported)
		reportACPActivity(store, agent, "runtime", cwd)
	}()

	require.Eventually(t, func() bool {
		reports := store.LiveReportsForWorkspace(cwd, []string{"runtime"})
		return len(reports) == 1 && reports[0].SessionID == "session" && reports[0].State == agentactivity.StateIdle
	}, 2*time.Second, 10*time.Millisecond)
	close(agent.done)
	<-reported
	assert.Empty(t, store.LiveReportsForWorkspace(cwd, []string{"runtime"}))
}

// The chat UI requires every state list to be an array, so a fresh chat and a
// chat whose questions were just cleared must never send null.
func TestACPSnapshotsListStateAsArrays(t *testing.T) {
	agent := newDetachedACP(t)
	agent.mu.Lock()
	agent.state.Messages, agent.state.Permissions, agent.state.Elicitations = nil, nil, nil
	agent.state.Queue, agent.state.Commands, agent.state.Plan = nil, nil, nil
	agent.clearPendingLocked()
	agent.mu.Unlock()
	data, err := agent.Snapshot()
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	for _, field := range []string{"messages", "permissions", "elicitations", "queue", "commands", "plan"} {
		assert.Equal(t, []any{}, raw[field], field)
	}
}
