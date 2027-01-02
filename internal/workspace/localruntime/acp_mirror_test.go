package localruntime

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/ptyowner"
	ptyownerruntime "go.kenn.io/forge/internal/ptyowner/runtime"
)

const claudeTranscriptFixture = `{"type":"permission-mode","sessionId":"s1"}
{"type":"user","timestamp":"2026-01-02T03:04:05Z","message":{"role":"user","content":"Fix the login bug"}}
{"type":"user","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"Injected context"}]}}
{"type":"assistant","timestamp":"2026-01-02T03:04:06Z","message":{"id":"msg1","role":"assistant","content":[{"type":"thinking","thinking":"Look at auth"},{"type":"text","text":"Checking the handler."},{"type":"tool_use","id":"call1","name":"Bash","input":{"command":"go test ./auth\nsecond line"}}]}}
{"type":"assistant","isSidechain":true,"message":{"id":"sub","role":"assistant","content":[{"type":"text","text":"Subagent text"}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call1","is_error":true,"content":"FAIL auth"}]}}
{"type":"user","message":{"role":"user","content":"<command-name>/review</command-name>\n<command-message>review</command-message>\n<command-args>the diff</command-args>"}}
{"type":"user","message":{"role":"user","content":"<local-command-stdout>done</local-command-stdout>"}}
`

const codexTranscriptFixture = `{"timestamp":"2026-01-02T03:04:05Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>injected</environment_context>"}]}}
{"timestamp":"2026-01-02T03:04:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"Text","text":"Fix the login bug"}]}}}
{"timestamp":"2026-01-02T03:04:06Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"Reasoning","id":"r1","summary_text":["Look at auth"]}}}
{"timestamp":"2026-01-02T03:04:07Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c1","command":["bash","-lc","go test ./auth"],"aggregated_output":"FAIL auth","exit_code":1,"status":"failed"}}}
{"timestamp":"2026-01-02T03:04:08Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"m1","server":"forge","tool":"list_prs","arguments":{"state":"open"},"status":"completed","result":{"content":[]}}}}
{"timestamp":"2026-01-02T03:04:08Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"e1","changes":{"/auth/login_test.go":{"type":"update","move_path":"/auth/session_test.go"},"/auth/login.go":{"type":"update","unified_diff":"@@ -1 +1 @@","move_path":null}},"status":"completed"}}}
{"timestamp":"2026-01-02T03:04:08Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"e2","changes":{"/auth/old.go":{"type":"delete","content":"package auth"}},"stderr":"Permission denied","status":"failed"}}}
{"timestamp":"2026-01-02T03:04:08Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"e3","changes":{"/auth/session.go":{"type":"delete","content":"package auth"}},"status":"declined"}}}
{"timestamp":"2026-01-02T03:04:09Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a1","content":[{"type":"Text","text":"Fixed."}]}}}
`

type mirrorFixture struct {
	mu         sync.Mutex
	status     ACPMirrorStatus
	delivered  []ACPCommand
	deliverErr error
	starts     int
	live       *recordingChat
}

func (f *mirrorFixture) setStatus(status ACPMirrorStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
}

func newMirrorFixture(t *testing.T, agent, transcript string, status ACPMirrorStatus) (*Manager, *DormantACP, *mirrorFixture, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(transcript), 0o600))
	manager := newACPTestManager(t, Options{ACPSessionsDir: t.TempDir()})
	fixture := &mirrorFixture{status: status, live: &recordingChat{}}
	chat := manager.MirrorACP(ACPMirror{
		Key: "chat", Agent: agent, SessionID: "session-1", TranscriptPath: path,
		Status: func() ACPMirrorStatus {
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			return fixture.status
		},
		Deliver: func(command ACPCommand) error {
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			fixture.delivered = append(fixture.delivered, command)
			return fixture.deliverErr
		},
		Start: func() (ACPChat, error) {
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			fixture.starts++
			return fixture.live, nil
		},
	})
	return manager, chat, fixture, path
}

func TestMirrorShowsWhatAClaudeSessionShowsItsUser(t *testing.T) {
	_, chat, _, _ := newMirrorFixture(t, "claude", claudeTranscriptFixture, ACPMirrorStatus{Running: true})
	messages := dormantState(t, chat).Messages
	require.Len(t, messages, 5)
	assert := assert.New(t)

	assert.Equal("user", messages[0].Role)
	assert.Equal("Fix the login bug", messages[0].Text)
	assert.Equal(ACPSenderUser, messages[0].Sender.Kind)
	assert.Equal("2026-01-02T03:04:05Z", messages[0].CreatedAt)

	assert.Equal("thought", messages[1].Role)
	assert.Equal("Look at auth", messages[1].Text)
	assert.Equal("assistant", messages[2].Role)
	assert.Equal("Checking the handler.", messages[2].Text)
	assert.Equal("msg1", messages[2].MessageID)

	tool := messages[3]
	assert.Equal("tool", tool.Role)
	assert.Equal("Bash go test ./auth", tool.Text)
	assert.Equal("execute", tool.Kind)
	assert.Equal("failed", tool.Status, "the tool's result updates its entry")
	require.Len(t, tool.ToolContent, 1)
	assert.Equal("FAIL auth", tool.ToolContent[0].Content.Text)

	assert.Equal("/review the diff", messages[4].Text, "a slash command reads as typed")
}

func TestMirrorClaudeQueuedPrompt(t *testing.T) {
	const records = `{"type":"assistant","message":{"content":"working"}}
{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"human"},"prompt":[{"type":"text","text":"look here"},{"type":"image","source":{"media_type":"image/png","data":"AQ=="}}]}}
{"type":"attachment","isSidechain":true,"attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"human"},"prompt":"side"}}
{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"task-notification"},"prompt":"internal"}}
{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","prompt":"one more thing"}}
{"type":"attachment","attachment":{"type":"queued_command","commandMode":"prompt","isMeta":true,"prompt":"injected"}}
{"type":"attachment","attachment":{"type":"queued_command","commandMode":"task-notification","prompt":"background"}}
{"type":"assistant","message":{"content":"done"}}
`
	_, chat, _, _ := newMirrorFixture(t, "claude", records, ACPMirrorStatus{Running: true})
	messages := dormantState(t, chat).Messages
	require.Len(t, messages, 4)
	assert.Equal(t, "one more thing", messages[2].Text)
	assert.Equal(t, "user", messages[2].Role)
	assert.Equal(t, "look here", messages[1].Text)
	assert.Equal(t, "user", messages[1].Role)
	assert.Equal(t, []ACPContent{{Type: "image", MimeType: "image/png", Data: "AQ=="}}, messages[1].Images)
}

func TestMirrorClaudeTaskNotification(t *testing.T) {
	const records = `{"type":"user","origin":{"kind":"task-notification"},"message":{"content":"<task-notification>done</task-notification>"}}
{"type":"user","message":{"content":"<task-notification>example</task-notification>"}}
{"type":"user","origin":{"kind":"human"},"message":{"content":"<command-name>/review</command-name><command-args>changes</command-args>"}}
`
	_, chat, _, _ := newMirrorFixture(t, "claude", records, ACPMirrorStatus{Running: true})
	messages := dormantState(t, chat).Messages
	require.Len(t, messages, 2)
	assert.Equal(t, "<task-notification>example</task-notification>", messages[0].Text)
	assert.Equal(t, "/review changes", messages[1].Text)
}

func TestMirrorClaudeShellCommands(t *testing.T) {
	const records = `{"type":"user","message":{"content":"<bash-input>echo hello</bash-input>"}}
{"type":"user","message":{"content":"<bash-stdout>hello</bash-stdout><bash-stderr></bash-stderr>"}}
{"type":"user","message":{"content":"<bash-stdout>old</bash-stdout> compare with <bash-stderr>new</bash-stderr>"}}
{"type":"user","message":{"content":"<bash-stderr>Command failed: working directory missing</bash-stderr>"}}
`
	_, chat, _, _ := newMirrorFixture(t, "claude", records, ACPMirrorStatus{Running: true})
	messages := dormantState(t, chat).Messages
	require.Len(t, messages, 3)
	assert.Equal(t, "Command failed: working directory missing", messages[2].Text)
	assert.Equal(t, "!echo hello", messages[0].Text)
	assert.Equal(t, "<bash-stdout>old</bash-stdout> compare with <bash-stderr>new</bash-stderr>", messages[1].Text)
}

func TestMirrorShowsACodexSessionsConversationWithoutInjectedContext(t *testing.T) {
	_, chat, _, _ := newMirrorFixture(t, "codex", codexTranscriptFixture, ACPMirrorStatus{Running: true})
	messages := dormantState(t, chat).Messages
	require.Len(t, messages, 8)
	assert := assert.New(t)
	assert.Equal("user", messages[0].Role)
	assert.Equal("Fix the login bug", messages[0].Text)
	assert.Equal("thought", messages[1].Role)
	assert.Equal("go test ./auth", messages[2].Text)
	assert.Equal("failed", messages[2].Status)
	assert.Equal("FAIL auth", messages[2].ToolContent[0].Content.Text)
	assert.Equal("forge list_prs", messages[3].Text)
	assert.Equal("completed", messages[3].Status)
	assert.Equal("tool", messages[4].Role)
	assert.Equal("edit", messages[4].Kind)
	assert.Equal("e1", messages[4].ToolCallID)
	assert.Equal("Edit /auth/login.go, /auth/login_test.go → /auth/session_test.go", messages[4].Text)
	assert.Equal("completed", messages[4].Status)
	assert.Equal("Edit /auth/old.go", messages[5].Text)
	assert.Equal("failed", messages[5].Status)
	assert.Equal("Permission denied", messages[5].ToolContent[0].Content.Text)
	assert.Equal("failed", messages[6].Status)
	assert.Equal("Fixed.", messages[7].Text)
}

func TestMirrorKeepsEntryIdentityAcrossReads(t *testing.T) {
	_, first, _, _ := newMirrorFixture(t, "claude", claudeTranscriptFixture, ACPMirrorStatus{Running: true})
	_, second, _, _ := newMirrorFixture(t, "claude", claudeTranscriptFixture, ACPMirrorStatus{Running: true})
	firstMessages, secondMessages := dormantState(t, first).Messages, dormantState(t, second).Messages
	require.Len(t, secondMessages, len(firstMessages))
	for i := range firstMessages {
		assert.Equal(t, firstMessages[i].ID, secondMessages[i].ID)
	}
}

// Agents append a record in more than one write, so a line is applied only once
// it is complete, and a watching client hears about it.
func TestMirrorAppliesAppendedLinesOnceTheyAreComplete(t *testing.T) {
	_, chat, _, path := newMirrorFixture(t, "claude", "", ACPMirrorStatus{Running: true})
	assert.Empty(t, dormantState(t, chat).Messages)
	changes, unsubscribe := chat.Subscribe()
	defer unsubscribe()
	<-changes

	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	defer file.Close()
	line := `{"type":"user","message":{"role":"user","content":"typed in the other terminal"}}`
	_, err = file.WriteString(line[:20])
	require.NoError(t, err)
	chat.pollMirror()
	assert.Empty(t, dormantState(t, chat).Messages, "half a record is not a message")

	_, err = file.WriteString(line[20:] + "\n")
	require.NoError(t, err)
	chat.pollMirror()
	select {
	case <-changes:
	default:
		assert.Fail(t, "a new message did not notify watchers")
	}
	messages := dormantState(t, chat).Messages
	require.Len(t, messages, 1)
	assert.Equal(t, "typed in the other terminal", messages[0].Text)
}

func TestMirrorReadsNothingForAnAgentWithoutAReader(t *testing.T) {
	_, chat, _, _ := newMirrorFixture(t, "gemini", claudeTranscriptFixture, ACPMirrorStatus{Running: true})
	assert.Empty(t, dormantState(t, chat).Messages)
}

// While the agent runs, input goes to its terminal and nothing starts a second
// process on its session.
func TestRunningMirrorDeliversInputAndNeverStartsAnAgent(t *testing.T) {
	_, chat, fixture, _ := newMirrorFixture(t, "claude", "", ACPMirrorStatus{Running: true, Writable: true, Busy: true})
	state := dormantState(t, chat)
	assert.True(t, state.Busy)
	assert.False(t, state.ExternalReadOnly)

	require.NoError(t, chat.Command(ACPCommand{Type: "prompt", ID: "p1", Text: "also check logout"}))
	require.NoError(t, chat.Command(ACPCommand{Type: "cancel"}))

	assert.Zero(t, fixture.starts)
	require.Len(t, fixture.delivered, 2)
	assert.Equal(t, "also check logout", fixture.delivered[0].Text)
	assert.Equal(t, "cancel", fixture.delivered[1].Type)
}

func TestRunningMirrorRefusesWhatItCannotDeliver(t *testing.T) {
	refused := map[string]ACPCommand{
		"a setting":     {Type: "config", ID: "model", Value: "fast"},
		"an image":      {Type: "prompt", Text: "look", Images: []ACPContent{{Type: "image", Data: "x"}}},
		"a coordinator": {Type: "prompt", Text: "go", Generation: 3},
	}
	for name, command := range refused {
		t.Run(name, func(t *testing.T) {
			_, chat, fixture, _ := newMirrorFixture(t, "claude", "", ACPMirrorStatus{Running: true, Writable: true})
			require.Error(t, chat.Command(command))
			assert.Empty(t, fixture.delivered)
			assert.Zero(t, fixture.starts)
		})
	}
}

func TestDeliveryFailureReachesTheSender(t *testing.T) {
	_, chat, fixture, _ := newMirrorFixture(t, "claude", "", ACPMirrorStatus{Running: true, Writable: true})
	fixture.deliverErr = errors.New("agent_blocked")
	assert.ErrorContains(t, chat.Command(ACPCommand{Type: "prompt", Text: "hello"}), "agent_blocked")
}

// An agent in a terminal Forge cannot type into still streams, and takes no input.
func TestMirrorInAnUnreachableTerminalIsReadOnly(t *testing.T) {
	_, chat, fixture, _ := newMirrorFixture(t, "claude", claudeTranscriptFixture, ACPMirrorStatus{Running: true})
	state := dormantState(t, chat)
	assert.True(t, state.ExternalReadOnly)
	assert.NotEmpty(t, state.Messages)

	require.ErrorIs(t, chat.Command(ACPCommand{Type: "prompt", Text: "hello"}), ErrACPMirrorReadOnly)
	assert.Empty(t, fixture.delivered)
	assert.Zero(t, fixture.starts)
}

// Once the agent exits, the next prompt starts a Forge-run agent that loads the
// same session, and the chat keeps the transcript it showed.
func TestExitedMirrorHandsTheSessionToAForgeRunAgent(t *testing.T) {
	manager, chat, fixture, _ := newMirrorFixture(t, "claude", claudeTranscriptFixture, ACPMirrorStatus{Running: true, Writable: true})
	before := dormantState(t, chat).Messages
	fixture.setStatus(ACPMirrorStatus{})
	chat.pollMirror()
	state := dormantState(t, chat)
	assert.False(t, state.Busy)
	assert.False(t, state.ExternalReadOnly)
	assert.True(t, state.Dormant)

	require.NoError(t, chat.Command(ACPCommand{Type: "prompt", ID: "p1", Text: "continue here"}))

	assert.Equal(t, 1, fixture.starts)
	assert.Empty(t, fixture.delivered, "the exited agent's terminal gets nothing")
	require.Len(t, fixture.live.commands, 1)
	assert.Equal(t, "continue here", fixture.live.commands[0].Text)

	data, err := os.ReadFile(manager.acpSessionPath("chat"))
	require.NoError(t, err)
	var saved acpSavedSession
	require.NoError(t, json.Unmarshal(data, &saved))
	assert.Equal(t, "session-1", saved.SessionID)
	assert.True(t, saved.LoadSession)
	require.Len(t, saved.State.Messages, len(before))
	assert.Equal(t, before[0].ID, saved.State.Messages[0].ID)
}

// Reloading a chat whose outside agent exited hands its session off like a
// prompt does, and one still running there is left alone.
func TestReloadHandsOffOnlyAnExitedMirror(t *testing.T) {
	_, chat, fixture, _ := newMirrorFixture(t, "claude", claudeTranscriptFixture, ACPMirrorStatus{Running: true, Writable: true})
	require.ErrorContains(t, chat.Command(ACPCommand{Type: "reload"}), "runs outside Forge")
	assert.Zero(t, fixture.starts)

	fixture.setStatus(ACPMirrorStatus{})
	chat.pollMirror()
	require.NoError(t, chat.Command(ACPCommand{Type: "reload"}))
	assert.Equal(t, 1, fixture.starts)
	assert.Empty(t, fixture.live.commands, "the new agent needs no reload")
}

// A browser that lost the acknowledgment of a prompt resends it on reconnect.
// When the agent has the prompt but exited meanwhile, the resend is accepted
// and starts nothing, so the agent that continues the session never runs it again.
func TestExitedMirrorTakesADeliveredPromptWithoutStarting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(claudeTranscriptFixture), 0o600))
	manager := newACPTestManager(t, Options{ACPSessionsDir: t.TempDir()})
	starts := 0
	chat := manager.MirrorACP(ACPMirror{
		Key: "chat", Agent: "claude", SessionID: "session-1", TranscriptPath: path,
		Status:    func() ACPMirrorStatus { return ACPMirrorStatus{} },
		Start:     func() (ACPChat, error) { starts++; return &recordingChat{}, nil },
		Delivered: func(id string) (bool, error) { return id == "p1", nil },
	})

	require.NoError(t, chat.Command(ACPCommand{Type: "prompt", ID: "p1", Text: "typed into the pane"}))

	assert.Zero(t, starts)
	assert.Nil(t, chat.Live())
}

// startRealMirror returns a mirror of an exited agent whose handoff starts a
// real owner on the fixture agent, and the fixture's directory.
func startRealMirror(t *testing.T, agent, transcriptText string) (*DormantACP, string) {
	t.Helper()
	return startRealMirrorWithStatus(t, agent, transcriptText, ACPMirrorStatus{})
}

func startRealMirrorWithStatus(t *testing.T, agent, transcriptText string, status ACPMirrorStatus) (*DormantACP, string) {
	t.Helper()
	dir := t.TempDir()
	executable, err := os.Executable()
	require.NoError(t, err)
	owner := &ptyowner.Client{Root: filepath.Join(t.TempDir(), "pty-owner"), InProcess: true}
	targetKey := agent + "-chat"
	manager := newACPTestManager(t, Options{
		ACPSessionsDir: filepath.Join(dir, "acp"), PtyOwnerRuntime: ptyownerruntime.New(owner, nil),
		Targets: ResolveLaunchTargets([]config.Agent{{Key: targetKey, Protocol: "acp", Env: acpFixtureEnv(dir, nil), Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil),
	})
	key, err := NewSessionKey("workspace")
	require.NoError(t, err)
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(transcript, []byte(transcriptText), 0o600))
	chat := manager.MirrorACP(ACPMirror{
		Key: key, Agent: agent, SessionID: "fixture-session", TranscriptPath: transcript,
		Status: func() ACPMirrorStatus { return status },
		Start: func() (ACPChat, error) {
			if err := manager.PrepareMirroredACP(t.Context(), targetKey, "workspace", key, dir); err != nil {
				return nil, err
			}
			err := manager.RestoreRuntimeSessions(t.Context(), []RestoredRuntimeSession{{
				WorkspaceID: "workspace", SessionKey: key, TargetKey: targetKey, Kind: LaunchTargetACP, CWD: dir, CreatedAt: time.Now().UTC(),
			}})
			if err != nil {
				return nil, err
			}
			return manager.ACP("workspace", key)
		},
	})
	t.Cleanup(func() { _ = manager.Stop(context.WithoutCancel(t.Context()), "workspace", key) })
	return chat, dir
}

// awaitIdleMessages waits for the started chat to finish its turn with count
// messages.
func awaitIdleMessages(t *testing.T, chat *DormantACP, count int) ACPState {
	t.Helper()
	live := chat.Live()
	require.NotNil(t, live)
	var state ACPState
	require.Eventually(t, func() bool {
		data, err := live.Snapshot()
		return err == nil && json.Unmarshal(data, &state) == nil && !state.Busy && len(state.Messages) == count
	}, 5*time.Second, 10*time.Millisecond)
	return state
}

// A mirrored chat never launched an agent, so the handoff runs on a real owner
// and agent: nothing else proves the owner finds what it needs to load the session.
func TestExitedMirrorLoadsItsSessionInARealAgent(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	chat, dir := startRealMirror(t, "claude", claudeTranscriptFixture)
	mirrored := dormantState(t, chat).Messages
	require.NotEmpty(t, mirrored)

	require.NoError(t, chat.Command(ACPCommand{Type: "prompt", ID: "p1", Text: "continue here"}))

	state := awaitIdleMessages(t, chat, len(mirrored)+2)
	log, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(t, err)
	assert.Equal("session/load\n", string(log), "the agent loads the session and opens no other")
	assert.Equal(mirrored[0].ID, state.Messages[0].ID)
	assert.Equal("continue here", state.Messages[len(mirrored)].Text)
	assert.NotContains(messageTexts(state), "restored answer", "the mirrored transcript already holds the history")
}

// When the chat read no transcript, the history the agent replays on load is the
// only record of the earlier conversation.
func TestExitedMirrorWithoutATranscriptShowsTheAgentsHistory(t *testing.T) {
	t.Parallel()
	for name, agent := range map[string]string{
		"an agent Forge reads no transcript of": "gemini",
		"a transcript with nothing in it":       "claude",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			chat, _ := startRealMirror(t, agent, "")
			require.Empty(t, dormantState(t, chat).Messages)

			require.NoError(t, chat.Command(ACPCommand{Type: "prompt", ID: "p1", Text: "continue here"}))

			state := awaitIdleMessages(t, chat, 4)
			assert.Equal(t, []string{"remember", "restored answer", "continue here"}, messageTexts(state)[:3])
			assert.Equal(t, []ACPContent{{Type: "image", MimeType: "image/png", Data: "iVBORw0KGgo="}}, state.Messages[0].Images,
				"the replayed prompt shows its image")
		})
	}
}

// The chat read no transcript, so it cannot tell whether the agent had a
// conversation. When the agent cannot find the session, a prompted agent's
// conversation would be lost, so the start fails; a never-prompted one has
// nothing to lose and starts a new session.
func TestExitedMirrorWithoutATranscriptStartsFreshOnlyIfNeverPrompted(t *testing.T) {
	t.Run("prompted", func(t *testing.T) {
		t.Setenv("KENN_FORGE_ACP_LOAD_NOT_FOUND", "1")
		chat, _ := startRealMirrorWithStatus(t, "gemini", "", ACPMirrorStatus{Prompted: true})
		require.ErrorContains(t, chat.Command(ACPCommand{Type: "prompt", ID: "p1", Text: "continue here"}), "Resource not found")
		assert.Nil(t, chat.Live())
	})
	t.Run("never prompted", func(t *testing.T) {
		t.Setenv("KENN_FORGE_ACP_LOAD_NOT_FOUND", "1")
		chat, _ := startRealMirrorWithStatus(t, "gemini", "", ACPMirrorStatus{})
		require.NoError(t, chat.Command(ACPCommand{Type: "prompt", ID: "p1", Text: "continue here"}))
		assert.NotNil(t, chat.Live())
	})
}

func messageTexts(state ACPState) []string {
	texts := make([]string, 0, len(state.Messages))
	for _, message := range state.Messages {
		texts = append(texts, message.Text)
	}
	return texts
}

func TestMirrorThatCannotStartKeepsShowingItsTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(claudeTranscriptFixture), 0o600))
	manager := newACPTestManager(t, Options{ACPSessionsDir: t.TempDir()})
	chat := manager.MirrorACP(ACPMirror{
		Key: "chat", Agent: "claude", SessionID: "session-1", TranscriptPath: path,
		Status: func() ACPMirrorStatus { return ACPMirrorStatus{} },
		Start:  func() (ACPChat, error) { return nil, errors.New("no chat agent") },
	})
	require.ErrorContains(t, chat.Command(ACPCommand{Type: "prompt", Text: "go"}), "no chat agent")
	assert.NotEmpty(t, dormantState(t, chat).Messages)
	assert.Nil(t, chat.Live())
}

// A transcript path a hook reports after the chat opened is read from then on.
func TestMirrorReadsATranscriptReportedAfterItOpened(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(claudeTranscriptFixture), 0o600))
	manager := newACPTestManager(t, Options{ACPSessionsDir: t.TempDir()})
	var mu sync.Mutex
	reported := ""
	chat := manager.MirrorACP(ACPMirror{
		Key: "chat", Agent: "claude", SessionID: "session-1",
		Status: func() ACPMirrorStatus {
			mu.Lock()
			defer mu.Unlock()
			return ACPMirrorStatus{Running: true, TranscriptPath: reported}
		},
	})
	require.Empty(t, dormantState(t, chat).Messages)

	mu.Lock()
	reported = path
	mu.Unlock()
	chat.pollMirror()

	assert.Len(t, dormantState(t, chat).Messages, 5)
}

// Two views send their first prompt while the agent the first one starts is
// still launching. The second view uses that agent and leaves the session it
// records alone.
func TestMirrorViewsHandingOffTogetherShareOneAgent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(claudeTranscriptFixture), 0o600))
	manager := newACPTestManager(t, Options{ACPSessionsDir: t.TempDir()})
	live := &recordingChat{}
	const recorded = `{"recorded":"by the started agent"}`
	var running atomic.Bool
	var starts atomic.Int32
	launching, release := make(chan struct{}), make(chan struct{})
	view := func(checked func()) *DormantACP {
		return manager.MirrorACP(ACPMirror{
			Key: "chat", Agent: "claude", SessionID: "session-1", TranscriptPath: path,
			Status: func() ACPMirrorStatus { return ACPMirrorStatus{} },
			Start: func() (ACPChat, error) {
				if starts.Add(1) == 1 {
					close(launching)
					<-release
				}
				if err := os.WriteFile(manager.acpSessionPath("chat"), []byte(recorded), 0o600); err != nil {
					return nil, err
				}
				running.Store(true)
				return live, nil
			},
			Live: func() ACPChat {
				if running.Load() {
					return live
				}
				checked()
				return nil
			},
		})
	}
	first := view(func() {})
	var secondChecked sync.Once
	checked := make(chan struct{})
	second := view(func() { secondChecked.Do(func() { close(checked) }) })

	firstDone := make(chan error, 1)
	go func() { firstDone <- first.Command(ACPCommand{Type: "prompt", ID: "p1", Text: "first"}) }()
	<-launching
	secondDone := make(chan error, 1)
	go func() { secondDone <- second.Command(ACPCommand{Type: "prompt", ID: "p2", Text: "second"}) }()
	<-checked
	close(release)
	require.NoError(t, <-firstDone)
	require.NoError(t, <-secondDone)

	assert.Equal(t, int32(1), starts.Load(), "one agent runs the session")
	data, err := os.ReadFile(manager.acpSessionPath("chat"))
	require.NoError(t, err)
	assert.JSONEq(t, recorded, string(data), "the second view kept the started agent's session")
	live.mu.Lock()
	defer live.mu.Unlock()
	assert.Len(t, live.commands, 2)
}

// Every open view of a session gets its own chat. Once one view starts the
// Forge-run agent, the others follow that agent instead of the transcript.
func TestMirrorFollowsAnAgentAnotherViewStarted(t *testing.T) {
	manager := newACPTestManager(t, Options{ACPSessionsDir: t.TempDir()})
	live := &recordingChat{}
	var running atomic.Bool
	chat := manager.MirrorACP(ACPMirror{
		Key: "chat", Agent: "claude", SessionID: "session-1",
		Status: func() ACPMirrorStatus { return ACPMirrorStatus{} },
		Start:  func() (ACPChat, error) { return nil, errors.New("a second agent started on the session") },
		Live: func() ACPChat {
			if running.Load() {
				return live
			}
			return nil
		},
	})
	following := make(chan struct{})
	go func() {
		defer close(following)
		chat.Follow(t.Context())
	}()

	running.Store(true)
	select {
	case <-chat.Started():
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the view never followed the started agent")
	}
	<-following
	assert.Same(t, live, chat.Live())
	require.NoError(t, chat.Command(ACPCommand{Type: "prompt", ID: "p1", Text: "continue"}))
	live.mu.Lock()
	defer live.mu.Unlock()
	assert.Len(t, live.commands, 1)
}

func TestMirroredTranscriptHasMessages(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.jsonl")
	empty := filepath.Join(dir, "empty.jsonl")
	require.NoError(t, os.WriteFile(empty, nil, 0o600))
	claudeMeta := filepath.Join(dir, "claude-meta.jsonl")
	require.NoError(t, os.WriteFile(claudeMeta, []byte(
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"init"}}`+"\n"+
			`{"type":"user","isSidechain":true,"message":{"role":"user","content":"subagent"}}`+"\n"+
			`{"type":"user","message":{"role":"user","content":"<local-command-stdout>ok</local-command-stdout>"}}`+"\n",
	), 0o600))
	claudeReal := filepath.Join(dir, "claude-real.jsonl")
	require.NoError(t, os.WriteFile(claudeReal, []byte(claudeTranscriptFixture), 0o600))
	codexMeta := filepath.Join(dir, "codex-meta.jsonl")
	require.NoError(t, os.WriteFile(codexMeta, []byte(`{"type":"session_meta","payload":{}}`+"\n"), 0o600))
	codexReal := filepath.Join(dir, "codex-real.jsonl")
	require.NoError(t, os.WriteFile(codexReal, []byte(codexTranscriptFixture), 0o600))

	assert.False(t, MirroredTranscriptHasMessages("claude", ""))
	assert.False(t, MirroredTranscriptHasMessages("claude", missing))
	assert.False(t, MirroredTranscriptHasMessages("claude", empty))
	assert.False(t, MirroredTranscriptHasMessages("claude", claudeMeta))
	assert.True(t, MirroredTranscriptHasMessages("claude", claudeReal))
	assert.False(t, MirroredTranscriptHasMessages("codex", codexMeta))
	assert.True(t, MirroredTranscriptHasMessages("codex", codexReal))
	assert.False(t, MirroredTranscriptHasMessages("gemini", empty))
	assert.True(t, MirroredTranscriptHasMessages("gemini", claudeMeta))
}

func TestMirroredTranscriptIsRoborev(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.jsonl")
	empty := filepath.Join(dir, "empty.jsonl")
	require.NoError(t, os.WriteFile(empty, nil, 0o600))

	claudeRoborev := filepath.Join(dir, "claude-roborev.jsonl")
	require.NoError(t, os.WriteFile(claudeRoborev, []byte(
		`{"type":"session-owner","sessionId":"r1"}`+"\n"+
			`{"type":"queue-operation","operation":"enqueue","content":"# Code review"}`+"\n"+
			`{"type":"attachment","entrypoint":"roborev","sessionId":"r1"}`+"\n"+
			`{"type":"user","entrypoint":"roborev","message":{"role":"user","content":"Review this diff"}}`+"\n",
	), 0o600))
	claudeCLI := filepath.Join(dir, "claude-cli.jsonl")
	require.NoError(t, os.WriteFile(claudeCLI, []byte(
		`{"type":"attachment","entrypoint":"cli","sessionId":"c1"}`+"\n"+
			`{"type":"user","entrypoint":"cli","message":{"role":"user","content":"Fix the bug"}}`+"\n",
	), 0o600))
	claudeUntagged := filepath.Join(dir, "claude-untagged.jsonl")
	require.NoError(t, os.WriteFile(claudeUntagged, []byte(claudeTranscriptFixture), 0o600))

	codexRoborev := filepath.Join(dir, "codex-roborev.jsonl")
	require.NoError(t, os.WriteFile(codexRoborev, []byte(
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"source":"exec","thread_source":"roborev"}}`+"\n"+
			codexTranscriptFixture,
	), 0o600))
	codexCLI := filepath.Join(dir, "codex-cli.jsonl")
	require.NoError(t, os.WriteFile(codexCLI, []byte(
		`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"source":"cli","thread_source":"cli"}}`+"\n"+
			codexTranscriptFixture,
	), 0o600))

	assert.False(t, MirroredTranscriptIsRoborev("claude", ""))
	assert.False(t, MirroredTranscriptIsRoborev("claude", missing))
	assert.False(t, MirroredTranscriptIsRoborev("claude", empty))
	assert.True(t, MirroredTranscriptIsRoborev("claude", claudeRoborev))
	assert.False(t, MirroredTranscriptIsRoborev("claude", claudeCLI))
	assert.False(t, MirroredTranscriptIsRoborev("claude", claudeUntagged))
	assert.True(t, MirroredTranscriptIsRoborev("codex", codexRoborev))
	assert.False(t, MirroredTranscriptIsRoborev("codex", codexCLI))
	assert.False(t, MirroredTranscriptIsRoborev("gemini", claudeRoborev))
}

// If an external agent resumes between the initial status read and acquiring
// the handoff lock, Forge refuses the handoff without writing a saved session
// or starting a second agent.
func TestMirrorRefusesHandoffWhenAgentResumesBeforeLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(claudeTranscriptFixture), 0o600))
	manager := newACPTestManager(t, Options{ACPSessionsDir: t.TempDir()})
	var statusCalls atomic.Int32
	var starts atomic.Int32
	chat := manager.MirrorACP(ACPMirror{
		Key: "chat", Agent: "claude", SessionID: "session-1", TranscriptPath: path,
		Status: func() ACPMirrorStatus {
			// Call 1: initial pollMirror in MirrorACP.
			// Call 2: Command's pre-check sees the agent exited.
			// Call 3+: under handoffLock, the external agent holds it again.
			return ACPMirrorStatus{Running: statusCalls.Add(1) >= 3}
		},
		Start: func() (ACPChat, error) {
			starts.Add(1)
			return &recordingChat{}, nil
		},
	})

	err := chat.Command(ACPCommand{Type: "prompt", ID: "p1", Text: "continue"})
	require.ErrorIs(t, err, ErrACPMirrorStillRunning)
	assert.Zero(t, starts.Load())
	assert.Nil(t, chat.Live())
	assert.NoFileExists(t, manager.acpSessionPath("chat"))
}

func TestMirrorCodexDeclinedCommandShowsAsFailed(t *testing.T) {
	const records = `{"timestamp":"2026-01-02T03:04:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c-declined","command":["bash","-lc","rm -rf build"],"status":"declined"}}}
{"timestamp":"2026-01-02T03:04:06Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c-failed","command":["bash","-lc","deploy"],"status":"failed"}}}
{"timestamp":"2026-01-02T03:04:07Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c-ok","command":["bash","-lc","go test ./..."],"exit_code":0,"status":"completed"}}}
`
	_, chat, _, _ := newMirrorFixture(t, "codex", records, ACPMirrorStatus{Running: true})
	messages := dormantState(t, chat).Messages
	require.Len(t, messages, 3)
	assert := assert.New(t)
	assert.Equal("rm -rf build", messages[0].Text)
	assert.Equal("failed", messages[0].Status)
	assert.Equal("deploy", messages[1].Text)
	assert.Equal("failed", messages[1].Status)
	assert.Equal("go test ./...", messages[2].Text)
	assert.Equal("completed", messages[2].Status)
}

func TestMirrorCodexShowsPlansReviewsMediaAndUnknownItems(t *testing.T) {
	const records = `{"timestamp":"2026-01-02T03:04:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"Text","text":"Plan the fix"}]}}}
{"timestamp":"2026-01-02T03:04:06Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"Plan","id":"p1","text":"# Plan\n\n1. Update parser\n2. Add tests"}}}
{"timestamp":"2026-01-02T03:04:07Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"WebSearch","id":"w1","query":"go json v2 utf8"}}}
{"timestamp":"2026-01-02T03:04:08Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"ImageView","id":"iv1","path":"/tmp/screen.png"}}}
{"timestamp":"2026-01-02T03:04:09Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"ImageGeneration","id":"ig1","status":"completed","saved_path":"/tmp/out.png"}}}
{"timestamp":"2026-01-02T03:04:10Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"ExitedReviewMode","id":"rev1","review_output":{"overall_correctness":"patch is incorrect","overall_explanation":"One issue found.","findings":[{"title":"Nil check","body":"Guard before deref.","code_location":{"absolute_file_path":"auth.go","line_range":{"start":12,"end":15}}}]}}}}
{"timestamp":"2026-01-02T03:04:11Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"ContextCompaction","id":"cc1"}}}
{"timestamp":"2026-01-02T03:04:12Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"HookPrompt","id":"hp1"}}}
{"timestamp":"2026-01-02T03:04:13Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FutureWidget","id":"fw1","content":"plain string","command":{"argv":["run"]},"detail":"hello"}}}
{"timestamp":"2026-01-02T03:04:14Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FutureWidget","id":"fw2","status":"failed","content":"boom"}}}
`
	_, chat, _, _ := newMirrorFixture(t, "codex", records, ACPMirrorStatus{Running: true})
	messages := dormantState(t, chat).Messages
	require.Len(t, messages, 8)
	assert := assert.New(t)

	assert.Equal("assistant", messages[1].Role)
	assert.Equal("# Plan\n\n1. Update parser\n2. Add tests", messages[1].Text)
	assert.Equal("p1", messages[1].MessageID)

	assert.Equal("tool", messages[2].Role)
	assert.Equal("fetch", messages[2].Kind)
	assert.Equal("Web search go json v2 utf8", messages[2].Text)

	assert.Equal("tool", messages[3].Role)
	assert.Equal("read", messages[3].Kind)
	assert.Equal("View image /tmp/screen.png", messages[3].Text)

	assert.Equal("tool", messages[4].Role)
	assert.Equal("Generate image /tmp/out.png", messages[4].Text)
	assert.Equal("completed", messages[4].Status)

	assert.Equal("assistant", messages[5].Role)
	assert.Contains(messages[5].Text, "patch is incorrect")
	assert.Contains(messages[5].Text, "One issue found.")
	assert.Contains(messages[5].Text, "**Nil check** (`auth.go:12-15`)")
	assert.Contains(messages[5].Text, "Guard before deref.")

	assert.Equal("tool", messages[6].Role)
	assert.Equal("FutureWidget", messages[6].Text)
	assert.Equal("completed", messages[6].Status)
	assert.Contains(messages[6].RawOutput, `"detail":"hello"`)

	assert.Equal("tool", messages[7].Role)
	assert.Equal("FutureWidget", messages[7].Text)
	assert.Equal("failed", messages[7].Status)
	assert.Contains(messages[7].RawOutput, `"content":"boom"`)
}

func TestMirrorKeepsRecordsWithHalfEmoji(t *testing.T) {
	claudeRecords := "{\"type\":\"assistant\",\"timestamp\":\"2026-01-02T03:04:05Z\",\"message\":{\"id\":\"m1\",\"content\":[{\"type\":\"tool_use\",\"id\":\"call1\",\"name\":\"Bash\",\"input\":{\"command\":\"echo \xf0\x9f\"}}]}}\n" +
		`{"type":"user","timestamp":"2026-01-02T03:04:06Z","message":{"content":[{"type":"tool_result","tool_use_id":"call1","content":"done \ud83d"}]}}` + "\n"
	_, claudeChat, _, _ := newMirrorFixture(t, "claude", claudeRecords, ACPMirrorStatus{Running: true})
	claudeMsgs := dormantState(t, claudeChat).Messages
	require.Len(t, claudeMsgs, 1)
	assert.Equal(t, "completed", claudeMsgs[0].Status)
	require.Len(t, claudeMsgs[0].ToolContent, 1)
	assert.Equal(t, "done \uFFFD", claudeMsgs[0].ToolContent[0].Content.Text)

	codexRecords := `{"timestamp":"2026-01-02T03:04:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c1","command":["bash","-lc","echo hi"],"aggregated_output":"half \ud83d","exit_code":0,"status":"completed"}}}` + "\n"
	_, codexChat, _, _ := newMirrorFixture(t, "codex", codexRecords, ACPMirrorStatus{Running: true})
	codexMsgs := dormantState(t, codexChat).Messages
	require.Len(t, codexMsgs, 1)
	require.Len(t, codexMsgs[0].ToolContent, 1)
	assert.Equal(t, "half \uFFFD", codexMsgs[0].ToolContent[0].Content.Text)
}

func TestMirrorClaudeRewindDropsAbandonedTurns(t *testing.T) {
	const initial = `{"type":"user","uuid":"u1","parentUuid":null,"timestamp":"2026-01-02T03:04:01Z","message":{"role":"user","content":"first question"}}
{"type":"assistant","uuid":"a1-1","parentUuid":"u1","timestamp":"2026-01-02T03:04:02Z","message":{"id":"msg1","role":"assistant","content":[{"type":"tool_use","id":"call1","name":"Read","input":{"file_path":"a.go"}}]}}
{"type":"assistant","uuid":"a1-2","parentUuid":"a1-1","timestamp":"2026-01-02T03:04:02Z","message":{"id":"msg1","role":"assistant","content":[{"type":"tool_use","id":"call2","name":"Read","input":{"file_path":"b.go"}}]}}
{"type":"user","uuid":"tr1","parentUuid":"a1-1","timestamp":"2026-01-02T03:04:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call1","content":"contents a"}]}}
{"type":"user","uuid":"tr2","parentUuid":"a1-2","timestamp":"2026-01-02T03:04:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call2","content":"contents b"}]}}
{"type":"assistant","uuid":"a1-done","parentUuid":"tr2","timestamp":"2026-01-02T03:04:04Z","message":{"id":"msg2","role":"assistant","content":[{"type":"text","text":"first answer"}]}}
{"type":"user","uuid":"u2","parentUuid":"a1-done","timestamp":"2026-01-02T03:04:05Z","message":{"role":"user","content":"wrong turn"}}
{"type":"assistant","uuid":"a2","parentUuid":"u2","timestamp":"2026-01-02T03:04:06Z","message":{"id":"msg3","role":"assistant","content":[{"type":"text","text":"wrong answer"}]}}
`
	_, chat, _, path := newMirrorFixture(t, "claude", initial, ACPMirrorStatus{Running: true})
	before := dormantState(t, chat)
	require.Equal(t, []string{"first question", "Read a.go", "Read b.go", "first answer", "wrong turn", "wrong answer"}, messageTexts(before))

	// Rewind to a1-done and ask a new question.
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	defer file.Close()
	_, err = file.WriteString(
		`{"type":"user","uuid":"u3","parentUuid":"a1-done","timestamp":"2026-01-02T03:04:07Z","message":{"role":"user","content":"better question"}}` + "\n" +
			`{"type":"assistant","uuid":"a3","parentUuid":"u3","timestamp":"2026-01-02T03:04:08Z","message":{"id":"msg4","role":"assistant","content":[{"type":"text","text":"better answer"}]}}` + "\n",
	)
	require.NoError(t, err)
	chat.pollMirror()

	after := dormantState(t, chat)
	assert := assert.New(t)
	assert.Equal([]string{"first question", "Read a.go", "Read b.go", "first answer", "better question", "better answer"}, messageTexts(after))
	// Parallel tool results on the surviving turn stay completed.
	assert.Equal("completed", after.Messages[1].Status)
	assert.Equal("completed", after.Messages[2].Status)

	// Incremental readers watching from before the rewind receive a full
	// snapshot frame so dropped entries disappear cleanly.
	batch, err := chat.Updates(before.MessageCursor)
	require.NoError(t, err)
	var resetState ACPState
	require.NoError(t, json.Unmarshal(batch.Data, &resetState))
	assert.Equal(messageTexts(after), messageTexts(resetState))

	// Appends after the rewind resume incremental update frames.
	_, err = file.WriteString(
		`{"type":"system","uuid":"cb1","parentUuid":null,"logicalParentUuid":"a3","timestamp":"2026-01-02T03:04:09Z"}` + "\n" +
			`{"type":"user","uuid":"sum1","parentUuid":"cb1","isCompactSummary":true,"timestamp":"2026-01-02T03:04:09Z","message":{"role":"user","content":"summary"}}` + "\n" +
			`{"type":"user","uuid":"u4","parentUuid":"sum1","timestamp":"2026-01-02T03:04:10Z","message":{"role":"user","content":"after compaction"}}` + "\n",
	)
	require.NoError(t, err)
	chat.pollMirror()
	nextBatch, err := chat.Updates(batch.MessageCursor)
	require.NoError(t, err)
	var envelope struct {
		Updates ACPChanges `json:"updates"`
	}
	require.NoError(t, json.Unmarshal(nextBatch.Data, &envelope))
	require.Len(t, envelope.Updates.Messages, 1)
	assert.Equal("after compaction", envelope.Updates.Messages[0].Text)
	assert.Equal(
		[]string{"first question", "Read a.go", "Read b.go", "first answer", "better question", "better answer", "after compaction"},
		messageTexts(dormantState(t, chat)),
		"compaction links via logicalParentUuid keep earlier history",
	)

	// Rewinding past an unanswered queued prompt drops it when its
	// replacement shares the same assistant parent.
	_, err = file.WriteString(
		`{"type":"attachment","uuid":"q1","parentUuid":"a3","timestamp":"2026-01-02T03:04:10Z","attachment":{"type":"queued_command","commandMode":"prompt","prompt":"abandoned queued prompt"}}` + "\n" +
			`{"type":"user","uuid":"u5","parentUuid":"a3","timestamp":"2026-01-02T03:04:10Z","message":{"role":"user","content":"replacement prompt"}}` + "\n",
	)
	require.NoError(t, err)
	chat.pollMirror()
	assert.Equal(
		[]string{"first question", "Read a.go", "Read b.go", "first answer", "better question", "better answer", "replacement prompt"},
		messageTexts(dormantState(t, chat)),
		"rewinding past an unanswered queued prompt drops it",
	)

	// Rewinding all the way to root drops everything before the new root.
	_, err = file.WriteString(
		`{"type":"user","uuid":"u-root","parentUuid":null,"timestamp":"2026-01-02T03:04:11Z","message":{"role":"user","content":"fresh start"}}` + "\n",
	)
	require.NoError(t, err)
	chat.pollMirror()
	assert.Equal([]string{"fresh start"}, messageTexts(dormantState(t, chat)))
}

func TestACPResetSnapshotClonesMutableStateForConcurrentUpdates(t *testing.T) {
	view := &ACP{}
	view.mu.Lock()
	view.replaceMessagesLocked([]ACPMessage{
		{ID: "m1", Role: "tool", Text: "run", ToolCallID: "c1", Status: "in_progress", ToolContent: []ACPToolContent{{Type: "content", Content: &ACPContent{Type: "text", Text: "a"}}}},
		{ID: "m2", Role: "assistant", Text: "old"},
	})
	cursorBefore := view.messageCursor
	view.replaceMessagesLocked([]ACPMessage{
		{ID: "m1", Role: "tool", Text: "run", ToolCallID: "c1", Status: "completed", ToolContent: []ACPToolContent{{Type: "content", Content: &ACPContent{Type: "text", Text: "a"}}}},
	})
	view.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 50 {
			view.mu.Lock()
			view.state.Messages[0].ToolContent = append(view.state.Messages[0].ToolContent, ACPToolContent{Type: "content", Content: &ACPContent{Type: "text", Text: "x"}})
			view.replaceMessagesLocked([]ACPMessage{
				{ID: "m1", Role: "tool", Text: "run", ToolCallID: "c1", Status: "completed", ToolContent: []ACPToolContent{{Type: "content", Content: &ACPContent{Type: "text", Text: "a"}}}},
			})
			view.mu.Unlock()
		}
	}()
	for range 50 {
		batch, err := view.Updates(cursorBefore)
		require.NoError(t, err)
		var state ACPState
		require.NoError(t, json.Unmarshal(batch.Data, &state))
		require.Len(t, state.Messages, 1)
	}
	<-done
}
