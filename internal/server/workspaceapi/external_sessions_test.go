package workspaceapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/agentprocess"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/projects"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
)

type externalSessionFixture struct {
	database   *db.DB
	handler    *Handler
	mux        *http.ServeMux
	repoID     int64
	worktree   string
	head       string
	transcript string
	// activityRoot holds the agent activity reports.
	activityRoot string
	// acpSessionsDir holds the chats' saved ACP sessions.
	acpSessionsDir string
}

const externalClaudeTranscript = `{"type":"user","timestamp":"2026-01-02T03:04:05Z","message":{"role":"user","content":"Open a pull request"}}
{"type":"assistant","timestamp":"2026-01-02T03:04:06Z","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"Opened it."}]}}
`

func newExternalSessionFixture(t *testing.T) *externalSessionFixture {
	t.Helper()
	require := require.New(t)
	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget",
	})
	require.NoError(err)

	repository := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, repository.Dir, "checkout", "-b", "feature/login")
	repository.Write(t, "login.txt", "login\n")
	repository.Stage(t, "login.txt")
	gitfixture.Run(t, repository.Dir, "commit", "-m", "login")
	gitfixture.Run(t, repository.Dir, "remote", "add", "origin", "git@github.com:acme/widget.git")
	worktree, err := filepath.EvalSymlinks(repository.Dir)
	require.NoError(err)
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(os.WriteFile(transcript, []byte(externalClaudeTranscript), 0o600))

	resolver := stubLaunchSpecResolver{}
	manager := workspacetest.NewManager(t, database, t.TempDir())
	manager.SetLaunchSpecResolver(resolver)
	tmux := filepath.Join(t.TempDir(), "tmux")
	require.NoError(os.WriteFile(tmux, []byte("#!/bin/sh\nexit 0\n"), 0o755))
	manager.SetTmuxCommand([]string{tmux})
	activityRoot := t.TempDir()
	acpSessionsDir := t.TempDir()
	handler := New(Deps{
		DB: database, Workspaces: manager, LaunchSpecResolver: resolver,
		Runtime:            localruntime.NewManager(localruntime.Options{ACPSessionsDir: acpSessionsDir}),
		AgentActivity:      agentactivity.NewStore(activityRoot),
		EnrichmentDisabled: true,
	})
	handler.ApplyConfig(ConfigSnapshot{
		KnownPlatformHosts:  []projects.KnownPlatformHost{{Platform: "github", Host: "github.com"}},
		AdoptExternalAgents: true,
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(handler.Shutdown(ctx))
	})
	mux := http.NewServeMux()
	handler.Register(humago.NewWithPrefix(mux, "/api/v1", huma.DefaultConfig("workspace test", "1")))
	return &externalSessionFixture{
		database: database, handler: handler, mux: mux, repoID: repoID, worktree: worktree,
		head:       strings.TrimSpace(string(gitfixture.Run(t, repository.Dir, "rev-parse", "HEAD"))),
		transcript: transcript, activityRoot: activityRoot, acpSessionsDir: acpSessionsDir,
	}
}

func (f *externalSessionFixture) hook(t *testing.T, agent, session, event string, headers map[string]string) {
	t.Helper()
	f.hookWith(t, agent, session, event, nil, headers)
}

// hookWith posts a hook event whose body also carries fields; the hook ignores
// fields its event does not use.
func (f *externalSessionFixture) hookWith(t *testing.T, agent, session, event string, fields map[string]any, headers map[string]string) {
	t.Helper()
	recorder := f.postHook(t, agent, session, event, fields, headers)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
}

func (f *externalSessionFixture) postHook(
	t *testing.T, agent, session, event string, fields map[string]any, headers map[string]string,
) *httptest.ResponseRecorder {
	t.Helper()
	payload := map[string]any{
		"session_id": session, "cwd": f.worktree, "hook_event_name": event, "transcript_path": f.transcript,
	}
	maps.Copy(payload, fields)
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/agent-hooks/"+agent, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	f.mux.ServeHTTP(recorder, req)
	return recorder
}

func (f *externalSessionFixture) openPull(t *testing.T, branch, head string) {
	t.Helper()
	now := time.Now().UTC()
	_, err := f.database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: f.repoID, PlatformID: 4200, Number: 42, URL: "https://github.com/acme/widget/pull/42",
		Title: "Fix login", Author: "alice", State: "open", HeadBranch: branch, BaseBranch: "main",
		HeadRepoCloneURL: "https://github.com/acme/widget.git", PlatformHeadSHA: head,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(t, err)
}

// pass runs one adoption pass, as though the session's recheck were due.
func (f *externalSessionFixture) pass(t *testing.T) {
	t.Helper()
	f.handler.runExternalAgentSessionPass(t.Context())
}

func (f *externalSessionFixture) adopted(t *testing.T) (*db.Workspace, []db.WorkspaceRuntimeSession) {
	t.Helper()
	workspaces, err := f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, workspaces, 1)
	// Setup writes the ready status before it lets a chat start, so wait for both.
	require.Eventually(t, func() bool {
		ws, err := f.database.GetWorkspace(t.Context(), workspaces[0].ID)
		if err != nil || ws == nil || ws.Status != "ready" {
			return false
		}
		f.handler.workspaceSetupMu.Lock()
		defer f.handler.workspaceSetupMu.Unlock()
		_, settingUp := f.handler.workspaceSetupDone[ws.ID]
		return !settingUp
	}, 5*time.Second, 10*time.Millisecond, "setup never finished")
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), workspaces[0].ID)
	require.NoError(t, err)
	return &workspaces[0], rows
}

func runningAgentHeaders() map[string]string {
	agent := agentprocess.Current()
	return map[string]string{
		"X-Kenn-Forge-Agent-Pid":   strconv.Itoa(agent.PID),
		"X-Kenn-Forge-Agent-Start": agent.Start,
	}
}

func herdrHeaders(socket string) map[string]string {
	headers := runningAgentHeaders()
	headers["X-Kenn-Forge-Herdr-Pane"] = "w1:p1"
	headers["X-Kenn-Forge-Herdr-Socket"] = socket
	return headers
}

func chatState(t *testing.T, chat workspaceChat) localruntime.ACPState {
	t.Helper()
	data, err := chat.Snapshot()
	require.NoError(t, err)
	var state localruntime.ACPState
	require.NoError(t, json.Unmarshal(data, &state))
	return state
}

func TestExternalAgentGetsAWorkspaceOnceItsWorktreeHoldsAPullRequest(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)

	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	workspaces, err := f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	assert.Empty(workspaces, "no pull request, so no workspace yet")

	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "PostToolUse", runningAgentHeaders())
	f.pass(t)

	ws, rows := f.adopted(t)
	assert.True(ws.ExternalWorktree)
	assert.Equal(f.worktree, ws.WorktreePath)
	assert.Equal(42, ws.ItemNumber)
	assert.Equal("feature/login", ws.WorkspaceBranch)
	require.Len(t, rows, 1)
	assert.Equal(string(localruntime.LaunchTargetACP), rows[0].Kind)

	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, rows[0].SessionKey)
	require.NoError(t, err)
	state := chatState(t, chat)
	require.Len(t, state.Messages, 2)
	assert.Equal("Open a pull request", state.Messages[0].Text)
	assert.Equal("Opened it.", state.Messages[1].Text)
}

// An agent can open its pull request and exit before Forge syncs it. The session
// is still adopted when the pull request arrives within an hour, and forgotten
// after that.
func TestAgentThatExitsBeforeItsPullRequestSyncsStillGetsAWorkspace(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.hook(t, "claude", "session-1", "SessionEnd", nil)
	f.hook(t, "claude", "session-2", "UserPromptSubmit", runningAgentHeaders())
	require.NoError(t, f.database.MarkExternalAgentSessionEnded(t.Context(), "claude", "session-2", time.Now().Add(-2*time.Hour)))

	f.openPull(t, "feature/login", f.head)
	f.pass(t)

	ws, rows := f.adopted(t)
	require.Len(t, rows, 1)
	adopted, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-1")
	require.NoError(t, err)
	require.NotNil(t, adopted)
	assert.Equal(ws.ID, adopted.WorkspaceID)
	stale, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-2")
	require.NoError(t, err)
	assert.Nil(stale, "a session that ended over an hour ago is forgotten")
}

// Forge can miss hooks, as while its daemon restarts, so an agent whose first
// hook Forge sees is its exit still gets a workspace.
func TestAgentFirstSeenAtItsExitStillGetsAWorkspace(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.hook(t, "claude", "session-1", "SessionEnd", nil)
	f.openPull(t, "feature/login", f.head)
	f.pass(t)

	_, rows := f.adopted(t)
	assert.Len(t, rows, 1)
}

// The hook that made the session due for adoption may be the last one for a
// while, so the new chat starts from it. An idle notice that followed an
// approval request does not hide the request.
func TestAdoptedChatShowsTheAgentWorkingBeforeItsNextHook(t *testing.T) {
	for name, test := range map[string]struct {
		events   []string
		awaiting bool
	}{
		"working":                          {events: []string{"PostToolUse"}},
		"approval followed by idle notice": {events: []string{"PermissionRequest", "Notification"}, awaiting: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newExternalSessionFixture(t)
			f.openPull(t, "feature/login", f.head)
			for _, event := range test.events {
				f.hookWith(t, "claude", "session-1", event, map[string]any{"notification_type": "idle_prompt"}, runningAgentHeaders())
			}
			f.pass(t)
			ws, rows := f.adopted(t)

			chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, rows[0].SessionKey)
			require.NoError(t, err)

			state := chatState(t, chat)
			assert.True(t, state.Busy)
			assert.Equal(t, test.awaiting, state.ExternalAwaitingInput, "the chat says the agent waits for an answer where it runs")
		})
	}
}

// An idle notice after a turn whose Stop Forge missed means the turn is over.
func TestAdoptedChatShowsAnAgentIdleAfterAnIdleNotice(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "PostToolUse", runningAgentHeaders())
	f.hookWith(t, "claude", "session-1", "Notification", map[string]any{"notification_type": "idle_prompt"}, runningAgentHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)

	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, rows[0].SessionKey)
	require.NoError(t, err)

	assert.False(t, chatState(t, chat).Busy)
}

// A hook that shows a turn happened marks the agent prompted even when Forge
// missed its prompt hook; startup and idle notices can come from an agent never
// prompted.
func TestHooksThatShowTheAgentWasPrompted(t *testing.T) {
	for event, want := range map[string]bool{
		"UserPromptSubmit": true, "PostToolUse": true, "Stop": true, "PermissionRequest": true,
		"SessionStart": false, "Notification": false,
	} {
		t.Run(event, func(t *testing.T) {
			f := newExternalSessionFixture(t)
			f.hookWith(t, "claude", "session-1", event, map[string]any{"notification_type": "idle_prompt"}, runningAgentHeaders())
			session, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-1")
			require.NoError(t, err)
			require.NotNil(t, session)
			assert.Equal(t, want, session.Prompted)
		})
	}
}

func TestAWorktreeChatFollowsOneRunningAgentAtATime(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "first", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	f.adopted(t)

	f.hook(t, "claude", "nested", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	_, rows := f.adopted(t)
	assert.Len(t, rows, 1, "a second agent in the worktree got its own chat")

	f.hook(t, "claude", "first", "SessionEnd", nil)
	f.hook(t, "claude", "nested", "PostToolUse", runningAgentHeaders())
	f.pass(t)
	_, rows = f.adopted(t)
	assert.Len(t, rows, 2, "the next agent's chat appears once the first ends")
}

func TestTwoAgentsReportedBeforeOnePassShareOneChat(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.hook(t, "claude", "session-2", "UserPromptSubmit", runningAgentHeaders())

	f.pass(t)

	_, rows := f.adopted(t)
	assert.Len(t, rows, 1, "a worktree's chat follows one running agent")
}

// A worktree can move to another pull request's branch after its first agent
// exits. The next agent's conversation never appears under the first pull request.
func TestAgentOnAnotherPullRequestIsNotAddedToTheOldWorkspace(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	f.adopted(t)
	f.hook(t, "claude", "session-1", "SessionEnd", nil)

	gitfixture.Run(t, f.worktree, "checkout", "-b", "feature/logout")
	require.NoError(t, os.WriteFile(filepath.Join(f.worktree, "logout.txt"), []byte("logout\n"), 0o600))
	gitfixture.Run(t, f.worktree, "add", "logout.txt")
	gitfixture.Run(t, f.worktree, "commit", "-m", "logout")
	head := strings.TrimSpace(string(gitfixture.Run(t, f.worktree, "rev-parse", "HEAD")))
	now := time.Now().UTC()
	_, err := f.database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: f.repoID, PlatformID: 4300, Number: 43, URL: "https://github.com/acme/widget/pull/43",
		Title: "Fix logout", Author: "alice", State: "open", HeadBranch: "feature/logout", BaseBranch: "main",
		HeadRepoCloneURL: "https://github.com/acme/widget.git", PlatformHeadSHA: head,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(t, err)
	f.hook(t, "claude", "session-2", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)

	_, rows := f.adopted(t)
	assert.Len(t, rows, 1, "the pull request 43 session joined pull request 42's workspace")
}

func TestExternalSessionsThatAreNotAdopted(t *testing.T) {
	t.Run("an agent Forge launched", func(t *testing.T) {
		f := newExternalSessionFixture(t)
		f.openPull(t, "feature/login", f.head)
		f.hook(t, "claude", "launched", "UserPromptSubmit", map[string]string{"X-Kenn-Forge-Runtime-Session-Key": "runtime-1"})
		f.pass(t)
		saved, err := f.database.GetExternalAgentSession(t.Context(), "claude", "launched")
		require.NoError(t, err)
		assert.Nil(t, saved)
	})
	t.Run("any session while adoption is off", func(t *testing.T) {
		f := newExternalSessionFixture(t)
		// Recorded while adoption was on, then adoption is turned off.
		f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
		snapshot := f.handler.configSnapshot()
		snapshot.AdoptExternalAgents = false
		f.handler.ApplyConfig(snapshot)
		f.hook(t, "claude", "session-2", "UserPromptSubmit", runningAgentHeaders())
		f.openPull(t, "feature/login", f.head)
		f.pass(t)
		workspaces, err := f.database.ListWorkspaces(t.Context())
		require.NoError(t, err)
		assert.Empty(t, workspaces)
		saved, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-2")
		require.NoError(t, err)
		assert.Nil(t, saved, "a session first seen while adoption is off is not tracked")
	})
	t.Run("a worktree that already belongs to a Forge workspace", func(t *testing.T) {
		f := newExternalSessionFixture(t)
		f.openPull(t, "feature/login", f.head)
		require.NoError(t, f.database.InsertWorkspace(t.Context(), &db.Workspace{
			ID: "ws-forge", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
			RepoID: f.repoID, ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 7, GitHeadRef: "feature/login",
			WorkspaceBranch: "feature/login", WorktreePath: f.worktree, TmuxSession: "forge-ws-forge", Status: "ready",
		}))
		f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
		f.pass(t)
		rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), "ws-forge")
		require.NoError(t, err)
		assert.Empty(t, rows)
		workspaces, err := f.database.ListWorkspaces(t.Context())
		require.NoError(t, err)
		assert.Len(t, workspaces, 1)
	})
	t.Run("a roborev Claude session", func(t *testing.T) {
		f := newExternalSessionFixture(t)
		require.NoError(t, os.WriteFile(f.transcript, []byte(
			`{"type":"session-owner","sessionId":"review-claude"}`+"\n"+
				`{"type":"attachment","entrypoint":"roborev","sessionId":"review-claude"}`+"\n"+
				`{"type":"user","entrypoint":"roborev","message":{"role":"user","content":"Review this diff"}}`+"\n",
		), 0o600))
		f.openPull(t, "feature/login", f.head)
		f.hook(t, "claude", "review-claude", "UserPromptSubmit", runningAgentHeaders())
		f.pass(t)
		workspaces, err := f.database.ListWorkspaces(t.Context())
		require.NoError(t, err)
		assert.Empty(t, workspaces)
	})
	t.Run("a roborev Codex session", func(t *testing.T) {
		f := newExternalSessionFixture(t)
		require.NoError(t, os.WriteFile(f.transcript, []byte(
			`{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"source":"exec","thread_source":"roborev"}}`+"\n"+
				`{"timestamp":"2026-01-02T03:04:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"Text","text":"Review this diff"}]}}}`+"\n",
		), 0o600))
		f.openPull(t, "feature/login", f.head)
		f.hook(t, "codex", "review-codex", "UserPromptSubmit", runningAgentHeaders())
		f.pass(t)
		workspaces, err := f.database.ListWorkspaces(t.Context())
		require.NoError(t, err)
		assert.Empty(t, workspaces)
	})
}

func TestAgentThatDiedWithoutSessionEndIsSeenAsGone(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.hook(t, "claude", "killed", "UserPromptSubmit", map[string]string{
		"X-Kenn-Forge-Agent-Pid": strconv.Itoa(1 << 30), "X-Kenn-Forge-Agent-Start": "1",
	})
	f.hook(t, "claude", "unknown-process", "UserPromptSubmit", nil)
	f.pass(t)

	killed, err := f.database.GetExternalAgentSession(t.Context(), "claude", "killed")
	require.NoError(t, err)
	require.NotNil(t, killed)
	assert.NotNil(killed.EndedAt)
	running, err := f.database.GetExternalAgentSession(t.Context(), "claude", "unknown-process")
	require.NoError(t, err)
	require.NotNil(t, running)
	assert.Nil(running.EndedAt, "without proof of exit the session may still run")
}

// A prompt sent from the chat reaches the agent's Herdr pane, addressed through
// the socket of the Herdr server that pane belongs to.
func TestChatPromptGoesToTheAgentsHerdrPane(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	bin := t.TempDir()
	record := filepath.Join(bin, "record")
	script := "#!/bin/sh\n{ printf 'socket=%s\\n' \"$HERDR_SOCKET_PATH\"; for arg; do printf '%s\\n' \"$arg\"; done; } >> " + record + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "herdr"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", herdrHeaders("/run/test/herdr.sock"))
	f.pass(t)
	ws, rows := f.adopted(t)
	f.hook(t, "claude", "session-1", "PostToolUse", herdrHeaders("/run/test/herdr.sock"))
	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, rows[0].SessionKey)
	require.NoError(t, err)

	state := chatState(t, chat)
	assert.True(state.Dormant)
	assert.False(state.ExternalReadOnly)
	assert.True(state.Busy, "the hook said the agent is working")

	require.NoError(t, chat.Command(localruntime.ACPCommand{Type: "prompt", ID: "p1", Text: "--also check logout"}))
	require.NoError(t, chat.Command(localruntime.ACPCommand{Type: "cancel"}))

	recorded, err := os.ReadFile(record)
	require.NoError(t, err)
	assert.Equal(strings.Join([]string{
		"socket=/run/test/herdr.sock", "agent", "prompt", "w1:p1", "--also check logout",
		"socket=/run/test/herdr.sock", "agent", "send-keys", "w1:p1", "esc", "",
	}, "\n"), string(recorded))
}

// A browser that reconnects resends the prompts it has no acknowledgment for,
// under their submission IDs, through a new chat. Each reaches the pane once.
func TestAResentPromptReachesTheAgentOnce(t *testing.T) {
	f := newExternalSessionFixture(t)
	bin := t.TempDir()
	record := filepath.Join(bin, "record")
	script := "#!/bin/sh\nfor arg; do printf '%s\\n' \"$arg\"; done >> " + record + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "herdr"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", herdrHeaders("/run/test/herdr.sock"))
	f.pass(t)
	ws, rows := f.adopted(t)

	for _, id := range []string{"p1", "p1", "p2"} {
		chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, rows[0].SessionKey)
		require.NoError(t, err)
		require.NoError(t, chat.Command(localruntime.ACPCommand{Type: "prompt", ID: id, Text: "prompt " + id}))
	}

	recorded, err := os.ReadFile(record)
	require.NoError(t, err)
	assert.Equal(t, strings.Join([]string{
		"agent", "prompt", "w1:p1", "prompt p1",
		"agent", "prompt", "w1:p1", "prompt p2", "",
	}, "\n"), string(recorded))

	// After the agent exits, a resend reaches no agent that continues the session.
	f.hook(t, "claude", "session-1", "SessionEnd", nil)
	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, rows[0].SessionKey)
	require.NoError(t, err)
	require.NoError(t, chat.Command(localruntime.ACPCommand{Type: "prompt", ID: "p1", Text: "prompt p1"}))
	_, err = f.handler.runtime.ACP(ws.ID, rows[0].SessionKey)
	require.Error(t, err, "the resend started an agent to run the prompt again")
	session, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-1")
	require.NoError(t, err)
	assert.True(t, session.Prompted, "UserPromptSubmit records that the agent was prompted")
}

func t3CodeHeaders() map[string]string {
	headers := runningAgentHeaders()
	headers["X-Kenn-Forge-T3code-Thread"] = "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90"
	return headers
}

// A prompt sent from the chat becomes the T3 Code thread's next turn. T3 Code
// ends an idle thread's agent and resumes the session for its next turn, so the
// chat keeps sending to the thread after the agent exits and never starts a
// Forge-run agent on the session.
func TestChatPromptGoesToTheAgentsT3CodeThreadEvenAfterItsProcessEnds(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	settledFile := filepath.Join(t.TempDir(), "settled")
	record := filepath.Join(t.TempDir(), "record")
	require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
	t.Setenv("PATH", writeFakeT3CLI(t, settledFile, record)+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	key := rows[0].SessionKey

	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, key)
	require.NoError(t, err)
	state := chatState(t, chat)
	assert.False(state.ExternalReadOnly)
	assert.True(state.StopElsewhere, "the chat offers no stop for a T3 Code thread")
	require.NoError(t, chat.Command(localruntime.ACPCommand{Type: "prompt", ID: "p1", Text: "--also check logout"}))
	require.ErrorIs(t, chat.Command(localruntime.ACPCommand{Type: "cancel"}), errT3CodeStop)

	f.hook(t, "claude", "session-1", "SessionEnd", t3CodeHeaders())
	chat, err = f.handler.openWorkspaceChat(t.Context(), ws.ID, key)
	require.NoError(t, err)
	assert.False(chatState(t, chat).ExternalReadOnly)
	require.NoError(t, chat.Command(localruntime.ACPCommand{Type: "prompt", ID: "p2", Text: "and signup"}))

	recorded, err := os.ReadFile(record)
	require.NoError(t, err)
	assert.Equal(strings.Join([]string{
		"thread", "send", "--", "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90", "-", "stdin=--also check logout",
		"thread", "send", "--", "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90", "-", "stdin=and signup", "",
	}, "\n"), string(recorded))
	_, err = f.handler.runtime.ACP(ws.ID, key)
	require.Error(t, err, "no Forge-run agent started on a session T3 Code runs")
	session, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-1")
	require.NoError(t, err)
	assert.Nil(session.HandedOffAt)
}

// T3 Code ends an idle thread's agent process and resumes the session for the
// next turn, so its chat still holds the workspace against other sessions in
// the worktree until the chat is stopped.
func TestT3CodeSessionStillHoldsWorkspaceAfterItsIdleProcessExits(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "primary", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	require.Len(t, rows, 1)

	// A nested agent that ran while the T3 Code agent was active stays in the
	// ended adoption window after T3 Code ends its idle agent process.
	f.hook(t, "claude", "nested", "UserPromptSubmit", runningAgentHeaders())
	f.hook(t, "claude", "nested", "SessionEnd", nil)
	f.hook(t, "claude", "primary", "SessionEnd", t3CodeHeaders())
	f.pass(t)

	_, rows = f.adopted(t)
	assert.Len(t, rows, 1, "an idle T3 Code exit must not let a waiting session add a second chat")

	// Another session started after the idle exit also does not add a second chat.
	f.hook(t, "claude", "later", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)
	_, rows = f.adopted(t)
	assert.Len(t, rows, 1, "a later session in the worktree must not add a second chat while the T3 Code chat stays open")

	// Closing the T3 Code chat releases the workspace for the next session.
	require.NoError(t, f.database.DeleteWorkspaceRuntimeSession(t.Context(), ws.ID, rows[0].SessionKey))
	f.hook(t, "claude", "later", "PostToolUse", t3CodeHeaders())
	f.pass(t)
	_, rows = f.adopted(t)
	assert.Len(t, rows, 1)
	later, err := f.database.GetExternalAgentSession(t.Context(), "claude", "later")
	require.NoError(t, err)
	require.NotNil(t, later)
	assert.Equal(t, ws.ID, later.WorkspaceID)
}

// A session that started and exited without a prompt or transcript messages
// must not create an empty chat before or beside the real conversation.
func TestUnpromptedEmptySessionDoesNotGetAChat(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	missingTranscript := filepath.Join(t.TempDir(), "missing.jsonl")
	metaOnly := filepath.Join(t.TempDir(), "meta.jsonl")
	require.NoError(t, os.WriteFile(metaOnly, []byte(`{"type":"user","isMeta":true,"message":{"role":"user","content":"init"}}`+"\n"), 0o600))

	f.hookWith(t, "claude", "startup-only", "SessionStart", map[string]any{"source": "startup", "transcript_path": missingTranscript}, t3CodeHeaders())
	f.pass(t)
	f.hookWith(t, "claude", "startup-only", "SessionEnd", map[string]any{"transcript_path": missingTranscript}, t3CodeHeaders())
	f.pass(t)
	f.hookWith(t, "claude", "meta-only", "SessionStart", map[string]any{"source": "startup", "transcript_path": metaOnly}, t3CodeHeaders())
	f.hookWith(t, "claude", "meta-only", "SessionEnd", map[string]any{"transcript_path": metaOnly}, t3CodeHeaders())
	f.pass(t)

	workspaces, err := f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	assert.Empty(t, workspaces, "unprompted empty sessions must not create a workspace or empty chat")

	// Once a session actually receives a prompt, it gets the workspace's single chat.
	f.hookWith(t, "claude", "real", "SessionStart", map[string]any{"source": "startup", "transcript_path": missingTranscript}, t3CodeHeaders())
	f.pass(t)
	workspaces, err = f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	assert.Empty(t, workspaces, "a session waits for its first prompt before adoption")

	f.hookWith(t, "claude", "real", "UserPromptSubmit", map[string]any{"transcript_path": missingTranscript}, t3CodeHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	require.Len(t, rows, 1)
	realSession, err := f.database.GetExternalAgentSession(t.Context(), "claude", "real")
	require.NoError(t, err)
	require.NotNil(t, realSession)
	assert.Equal(t, ws.ID, realSession.WorkspaceID)
}

// A SessionEnd without the T3 Code header never proves the session left
// T3 Code, so Forge keeps routing prompts to the T3 Code thread and never
// starts a second Forge-run agent on the same session.
func TestBareSessionEndKeepsT3CodeOwnership(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	settledFile := filepath.Join(t.TempDir(), "settled")
	record := filepath.Join(t.TempDir(), "record")
	require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
	t.Setenv("PATH", writeFakeT3CLI(t, settledFile, record)+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	key := rows[0].SessionKey

	f.hook(t, "claude", "session-1", "SessionEnd", nil)

	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, key)
	require.NoError(t, err)
	require.NoError(t, chat.Command(localruntime.ACPCommand{Type: "prompt", ID: "p1", Text: "still in t3"}))

	recorded, err := os.ReadFile(record)
	require.NoError(t, err)
	assert.Equal("thread\nsend\n--\nmcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90\n-\nstdin=still in t3\n", string(recorded))
	_, err = f.handler.runtime.ACP(ws.ID, key)
	require.Error(t, err, "no Forge-run agent started after a bare SessionEnd")
	session, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-1")
	require.NoError(t, err)
	assert.Equal("mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90", session.T3CodeThreadID)
	assert.Nil(session.HandedOffAt)
}

// A T3 Code session cannot be resumed into a Forge-run agent even if the user
// closed its mirrored chat tab or T3 Code runs inside an existing workspace
// without adoption.
func TestT3CodeSessionStaysHeldAgainstResume(t *testing.T) {
	t.Run("after closing its mirrored chat tab", func(t *testing.T) {
		f := newExternalSessionFixture(t)
		f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
			Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
		}})
		f.openPull(t, "feature/login", f.head)
		f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
		f.pass(t)
		ws, rows := f.adopted(t)
		f.hook(t, "claude", "session-1", "SessionEnd", t3CodeHeaders())

		// While the mirrored chat tab is still open, resume reports the open chat.
		_, err := f.handler.launchWorkspaceRuntimeService(t.Context(), ws.ID, "claude-chat", "", "", nil, "session-1")
		problem, ok := errors.AsType[*httpapi.ProblemError](err)
		require.True(t, ok, "expected conflict problem, got %v", err)
		assert.Equal(t, http.StatusConflict, problem.Status)
		assert.Contains(t, problem.Detail, localruntime.ErrACPSessionInUse.Error())

		// After closing the mirrored chat tab, resume reports T3 Code ownership.
		require.NoError(t, f.database.DeleteWorkspaceRuntimeSession(t.Context(), ws.ID, rows[0].SessionKey))
		_, err = f.handler.launchWorkspaceRuntimeService(t.Context(), ws.ID, "claude-chat", "", "", nil, "session-1")
		problem, ok = errors.AsType[*httpapi.ProblemError](err)
		require.True(t, ok, "expected conflict problem, got %v", err)
		assert.Equal(t, http.StatusConflict, problem.Status)
		assert.Equal(t, "this session belongs to T3 Code; continue it there", problem.Detail)
	})

	t.Run("when unadopted in an existing workspace subdirectory", func(t *testing.T) {
		f := newExternalSessionFixture(t)
		f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
			Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
		}})
		require.NoError(t, f.database.InsertWorkspace(t.Context(), &db.Workspace{
			ID: "ws-forge", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
			RepoID: f.repoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42, GitHeadRef: "feature/login",
			WorkspaceBranch: "feature/login", WorktreePath: f.worktree, TmuxSession: "forge-ws-forge", Status: "ready",
		}))
		sub := filepath.Join(f.worktree, "nested")
		require.NoError(t, os.Mkdir(sub, 0o755))
		f.hookWith(t, "claude", "session-2", "UserPromptSubmit", map[string]any{"cwd": sub}, t3CodeHeaders())
		f.hookWith(t, "claude", "session-2", "SessionEnd", map[string]any{"cwd": sub}, t3CodeHeaders())

		_, err := f.handler.launchWorkspaceRuntimeService(t.Context(), "ws-forge", "claude-chat", "", "", nil, "session-2")
		problem, ok := errors.AsType[*httpapi.ProblemError](err)
		require.True(t, ok, "expected conflict problem, got %v", err)
		assert.Equal(t, http.StatusConflict, problem.Status)
		assert.Equal(t, "this session belongs to T3 Code; continue it there", problem.Detail)
	})

	t.Run("non-T3 external session does not name T3 Code", func(t *testing.T) {
		f := newExternalSessionFixture(t)
		f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
			Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
		}})
		require.NoError(t, f.database.InsertWorkspace(t.Context(), &db.Workspace{
			ID: "ws-forge", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
			RepoID: f.repoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42, GitHeadRef: "feature/login",
			WorkspaceBranch: "feature/login", WorktreePath: f.worktree, TmuxSession: "forge-ws-forge", Status: "ready",
		}))
		f.hook(t, "claude", "session-3", "UserPromptSubmit", nil)

		_, err := f.handler.launchWorkspaceRuntimeService(t.Context(), "ws-forge", "claude-chat", "", "", nil, "session-3")
		problem, ok := errors.AsType[*httpapi.ProblemError](err)
		require.True(t, ok, "expected conflict problem, got %v", err)
		assert.Equal(t, http.StatusConflict, problem.Status)
		assert.Equal(t, localruntime.ErrACPSessionHeldExternally.Error(), problem.Detail)
		assert.NotContains(t, problem.Detail, "T3 Code")
	})
}

func TestStartMirroredChatRefusesSessionsHeldOutsideForge(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	f.hook(t, "claude", "session-1", "SessionEnd", t3CodeHeaders())

	session, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-1")
	require.NoError(t, err)
	_, err = f.handler.startMirroredChat(t.Context(), ws, rows[0], *session)
	require.ErrorIs(t, err, localruntime.ErrACPMirrorStillRunning)
	_, err = f.handler.runtime.ACP(ws.ID, rows[0].SessionKey)
	require.Error(t, err)
}

func TestSubmitAgentMessageRefusesMirroredT3CodeChat(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)

	_, err := f.handler.SubmitAgentMessageService(t.Context(), ws.ID, rows[0].SessionKey, "run again")
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(t, ok, "expected conflict problem, got %v", err)
	assert.Equal(t, http.StatusConflict, problem.Status)
	assert.Contains(t, problem.Detail, "outside Forge")
	_, err = f.handler.runtime.ACP(ws.ID, rows[0].SessionKey)
	require.Error(t, err, "SubmitAgentMessageService must not start a Forge agent on a mirrored chat")
}

// A reconnecting browser resends an unacknowledged prompt while the original
// delivery is still in flight. If that delivery fails (such as a timeout where
// T3 Code may still have queued it), the waiting resend receives that failure
// and never invokes t3 thread send a second time. A later explicit retry runs
// fresh.
func TestConcurrentResendDuringFailedDeliveryDoesNotRunTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var deliveries mirrorDeliveries
		var calls atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})
		boom := errors.New("timed out")

		var wg sync.WaitGroup
		firstErr := make(chan error, 1)
		wg.Go(func() {
			firstErr <- deliveries.deliver("chat-1", "p1", func() error {
				calls.Add(1)
				close(started)
				<-release
				return boom
			})
		})
		<-started

		secondErr := make(chan error, 1)
		wg.Go(func() {
			if handled, err := deliveries.delivered("chat-1", "p1"); handled {
				secondErr <- err
				return
			}
			secondErr <- deliveries.deliver("chat-1", "p1", func() error {
				calls.Add(1)
				return nil
			})
		})
		synctest.Wait()

		close(release)
		wg.Wait()

		require.ErrorIs(t, <-firstErr, boom)
		require.ErrorIs(t, <-secondErr, boom)
		assert.Equal(t, int32(1), calls.Load(), "the concurrent resend must not invoke send a second time")

		// A subsequent explicit retry runs again and records delivery on success.
		require.NoError(t, deliveries.deliver("chat-1", "p1", func() error {
			calls.Add(1)
			return nil
		}))
		assert.Equal(t, int32(2), calls.Load())
		handled, err := deliveries.delivered("chat-1", "p1")
		assert.True(t, handled)
		assert.NoError(t, err)
	})
}

// Cancel commands pass an empty submission ID and bypass prompt serialization
// so stopping a mirrored agent never blocks behind a stalled prompt delivery.
func TestMirrorCancelDoesNotBlockBehindStalledPrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var deliveries mirrorDeliveries
		started := make(chan struct{})
		release := make(chan struct{})

		var wg sync.WaitGroup
		wg.Go(func() {
			_ = deliveries.deliver("chat-1", "p1", func() error {
				close(started)
				<-release
				return nil
			})
		})
		<-started

		cancelDone := make(chan error, 1)
		wg.Go(func() {
			cancelDone <- deliveries.deliver("chat-1", "", func() error { return nil })
		})
		synctest.Wait()

		select {
		case err := <-cancelDone:
			require.NoError(t, err)
		default:
			require.FailNow(t, "cancel blocked behind stalled prompt delivery")
		}

		close(release)
		wg.Wait()
	})
}

func TestT3CodeDeliveryFailuresSayWhatToFix(t *testing.T) {
	session := db.ExternalAgentSession{Agent: "claude", SessionID: "session-1", CWD: "/work", T3CodeThreadID: "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90"}
	prompt := localruntime.ACPCommand{Type: "prompt", Text: "hello"}
	f := newExternalSessionFixture(t)
	require.NoError(t, f.database.RecordExternalAgentSession(t.Context(), session))

	t.Run("t3 is not installed", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		assert.ErrorContains(t, f.handler.deliverToExternalAgent(t.Context(), session, prompt), "t3 isn't on the Forge daemon's PATH")
	})
	t.Run("T3 Code refuses the message", func(t *testing.T) {
		bin := t.TempDir()
		script := `#!/bin/sh
if [ "$1" = "thread" ] && [ "$2" = "show" ]; then
  printf '{"thread":{"settled":false}}\n'
  exit 0
fi
echo 'Thread is archived and cannot receive messages.' >&2
exit 1
`
		require.NoError(t, os.WriteFile(filepath.Join(bin, "t3"), []byte(script), 0o755))
		t.Setenv("PATH", bin)
		assert.EqualError(t, f.handler.deliverToExternalAgent(t.Context(), session, prompt),
			"T3 Code: Thread is archived and cannot receive messages.")
	})
	t.Run("settled check fails with non-zero exit", func(t *testing.T) {
		bin := t.TempDir()
		sendRecord := filepath.Join(bin, "sends")
		script := `#!/bin/sh
if [ "$1" = "thread" ] && [ "$2" = "show" ]; then
  echo 'daemon unreachable' >&2
  exit 1
fi
printf 'sent\n' >> ` + sendRecord + "\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "t3"), []byte(script), 0o755))
		t.Setenv("PATH", bin)
		err := f.handler.deliverToExternalAgent(t.Context(), session, prompt)
		require.EqualError(t, err, "T3 Code didn't confirm thread status, so Forge didn't send this prompt: daemon unreachable")
		assert.NoFileExists(t, sendRecord, "t3 thread send must not run when settled check fails")
	})
	t.Run("settled check returns invalid JSON", func(t *testing.T) {
		bin := t.TempDir()
		sendRecord := filepath.Join(bin, "sends")
		script := `#!/bin/sh
if [ "$1" = "thread" ] && [ "$2" = "show" ]; then
  printf 'not-json\n'
  exit 0
fi
printf 'sent\n' >> ` + sendRecord + "\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "t3"), []byte(script), 0o755))
		t.Setenv("PATH", bin)
		err := f.handler.deliverToExternalAgent(t.Context(), session, prompt)
		require.EqualError(t, err, "T3 Code sent an answer Forge couldn't read, so Forge didn't send this prompt. Try again")
		assert.NoFileExists(t, sendRecord, "t3 thread send must not run when settled check returns invalid JSON")
	})
	t.Run("settled check times out before sending", func(t *testing.T) {
		bin := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(bin, "t3"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
		t.Setenv("PATH", bin)
		ctx, cancel := context.WithDeadline(t.Context(), time.Now())
		defer cancel()
		err := f.handler.deliverToT3CodeThread(ctx, session.T3CodeThreadID, prompt)
		require.EqualError(t, err, "T3 Code didn't answer in time, so Forge didn't send this prompt. Try again")
	})
	t.Run("T3 Code does not answer", func(t *testing.T) {
		bin := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(bin, "t3"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
		t.Setenv("PATH", bin)
		// With the deadline already past, t3 never starts: this checks only how an
		// expired deadline maps to the message. A t3 killed mid-run needs a
		// deadline that expires while it runs, which would race the wall clock.
		ctx, cancel := context.WithDeadline(t.Context(), time.Now())
		defer cancel()
		assert.EqualError(t, sendToT3CodeThread(ctx, "t3", session.T3CodeThreadID, prompt.Text),
			"T3 Code didn't confirm it got this prompt in time. Check the T3 Code thread, including its queued messages, before you send it again")
	})
}

func TestT3CodeSubagentThreadsAreNeverAdoptedButStayHeldAgainstResume(t *testing.T) {
	for _, tc := range []struct {
		name     string
		threadID string
	}{
		{
			name:     "delegated task",
			threadID: "thread:delegated-task:command%3Amcp%3A5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90%3Adelegate-task%3Areview-42",
		},
		{
			name:     "provider subagent",
			threadID: "thread:subagent:a1b2c3d4e5f60718",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			f := newExternalSessionFixture(t)
			f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
				Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
			}})
			f.openPull(t, "feature/login", f.head)

			headers := runningAgentHeaders()
			headers["X-Kenn-Forge-T3code-Thread"] = tc.threadID
			f.hook(t, "claude", "subagent-1", "UserPromptSubmit", headers)
			f.pass(t)

			workspaces, err := f.database.ListWorkspaces(t.Context())
			require.NoError(t, err)
			assert.Empty(workspaces, "a T3 Code subagent thread must not be adopted into a workspace chat")

			// A bare SessionEnd keeps the subagent's T3 Code thread ID and stays unadopted.
			f.hook(t, "claude", "subagent-1", "SessionEnd", nil)
			f.pass(t)
			workspaces, err = f.database.ListWorkspaces(t.Context())
			require.NoError(t, err)
			assert.Empty(workspaces, "a finished T3 Code subagent thread must stay unadopted")

			// A top-level T3 Code thread in the same worktree still adopts normally.
			f.hook(t, "claude", "primary-1", "UserPromptSubmit", t3CodeHeaders())
			f.pass(t)
			ws, rows := f.adopted(t)
			require.Len(t, rows, 1)
			primary, err := f.database.GetExternalAgentSession(t.Context(), "claude", "primary-1")
			require.NoError(t, err)
			require.NotNil(t, primary)
			assert.Equal(ws.ID, primary.WorkspaceID)

			// The subagent's native session stays held by T3 Code so Forge never resumes it.
			_, err = f.handler.launchWorkspaceRuntimeService(t.Context(), ws.ID, "claude-chat", "", "", nil, "subagent-1")
			problem, ok := errors.AsType[*httpapi.ProblemError](err)
			require.True(t, ok, "expected conflict problem, got %v", err)
			assert.Equal(http.StatusConflict, problem.Status)
			assert.Equal("this session belongs to T3 Code; continue it there", problem.Detail)
		})
	}
}

func TestAlreadyAdoptedT3CodeSubagentChatStaysReadOnlyAndNeverSends(t *testing.T) {
	for _, tc := range []struct {
		name     string
		threadID string
	}{
		{
			name:     "delegated task",
			threadID: "thread:delegated-task:command%3Amcp%3A5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90%3Adelegate-task%3Areview-42",
		},
		{
			name:     "provider subagent",
			threadID: "thread:subagent:a1b2c3d4e5f60718",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			f := newExternalSessionFixture(t)
			f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
				Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
			}})
			bin := t.TempDir()
			record := filepath.Join(bin, "record")
			script := "#!/bin/sh\necho invoked >> " + record + "\n"
			require.NoError(t, os.WriteFile(filepath.Join(bin, "t3"), []byte(script), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(bin, "herdr"), []byte(script), 0o755))
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			ws := &db.Workspace{
				ID: "ws-subagent", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
				RepoID: f.repoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42, GitHeadRef: "feature/login",
				WorkspaceBranch: "feature/login", WorktreePath: f.worktree, TmuxSession: "forge-ws-subagent",
				Status: "ready", ExternalWorktree: true,
			}
			require.NoError(t, f.database.InsertWorkspace(t.Context(), ws))
			row := db.WorkspaceRuntimeSession{
				WorkspaceID: ws.ID, SessionKey: "acp-subagent-1", TargetKey: "claude-chat", Label: "Claude chat",
				Kind: string(localruntime.LaunchTargetACP), Scope: "session", CreatedAt: time.Now().UTC(),
			}
			require.NoError(t, f.handler.workspaces.RecordRuntimeSession(t.Context(), row))
			session := db.ExternalAgentSession{
				Agent: "claude", SessionID: "subagent-1", CWD: f.worktree,
				HerdrPaneID: "w1:p1", HerdrSocketPath: "/run/herdr.sock",
				T3CodeThreadID: tc.threadID, Prompted: true,
			}
			require.NoError(t, f.database.RecordExternalAgentSession(t.Context(), session))
			require.NoError(t, f.database.AdoptExternalAgentSession(t.Context(), "claude", "subagent-1", ws.ID, row.SessionKey))
			require.NoError(t, f.database.MarkExternalAgentSessionEnded(t.Context(), "claude", "subagent-1", time.Now()))

			chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, row.SessionKey)
			require.NoError(t, err)
			state := chatState(t, chat)
			assert.True(state.ExternalReadOnly, "an already-adopted T3 Code subagent chat must be read-only")
			assert.True(state.StopElsewhere)

			prompt := localruntime.ACPCommand{Type: "prompt", ID: "p1", Text: "follow up"}
			require.ErrorIs(t, chat.Command(prompt), localruntime.ErrACPMirrorReadOnly)
			require.ErrorIs(t, f.handler.deliverToExternalAgent(t.Context(), session, prompt), errT3CodeSubagent)
			_, err = f.handler.startMirroredChat(t.Context(), ws, row, session)
			require.ErrorIs(t, err, localruntime.ErrACPMirrorStillRunning)
			assert.NoFileExists(record, "neither t3 nor herdr may be invoked for a T3 Code subagent thread")
		})
	}
}

func TestChatStaysReadOnlyWithoutAHerdrPaneAndStartsNothingWhileAgentRuns(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	key := rows[0].SessionKey

	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, key)
	require.NoError(t, err)
	assert.True(chatState(t, chat).ExternalReadOnly)
	require.ErrorIs(t, chat.Command(localruntime.ACPCommand{Type: "prompt", Text: "hello"}), localruntime.ErrACPMirrorReadOnly)
	_, err = f.handler.runtime.ACP(ws.ID, key)
	assert.Error(err, "no Forge-run agent started while the external agent runs")
}

func TestExitedExternalAgentNeedsAChatAgentToContinue(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	f.hook(t, "claude", "session-1", "SessionEnd", nil)

	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, rows[0].SessionKey)
	require.NoError(t, err)
	state := chatState(t, chat)
	assert.False(state.ExternalReadOnly)
	assert.NotEmpty(state.Messages)
	assert.ErrorContains(chat.Command(localruntime.ACPCommand{Type: "prompt", Text: "continue"}), `add a chat agent in Settings whose key starts with "claude"`)
}

// An adopted chat holds its session before Forge takes the agent over, so a
// new chat in the workspace cannot resume the same session beside it.
func TestAdoptedChatHoldsItsSessionAgainstResume(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	ws, _ := f.adopted(t)

	chats, err := f.handler.workspaceChats(t.Context(), ws.ID)
	require.NoError(t, err)
	_, err = f.handler.runtime.ResumeACPSession(t.Context(), ws.ID, ws.WorktreePath, "claude-chat", "session-1", chats, nil)
	require.ErrorIs(t, err, localruntime.ErrACPSessionInUse)
}

// A failed write while adopting into a new workspace still finishes the
// workspace's setup, and the next pass adds one chat, not a second.
func TestAdoptionWriteFailureLeavesNoStuckWorkspaceOrSpareChat(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	_, err := f.database.WriteDB().ExecContext(t.Context(), `CREATE TRIGGER refuse_adoption
		BEFORE UPDATE OF workspace_id ON forge_external_agent_sessions
		BEGIN SELECT RAISE(FAIL, 'adoption refused'); END`)
	require.NoError(t, err)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)

	_, rows := f.adopted(t)
	assert.Empty(t, rows, "a chat whose session was never adopted stayed")

	_, err = f.database.WriteDB().ExecContext(t.Context(), `DROP TRIGGER refuse_adoption`)
	require.NoError(t, err)
	f.hook(t, "claude", "session-1", "PostToolUse", runningAgentHeaders())
	f.pass(t)
	_, rows = f.adopted(t)
	assert.Len(t, rows, 1)
}

// A later agent's session waits while the first agent runs, and the resume
// picker offers it meanwhile. Once a chat resumed it there, adoption leaves it
// to that chat, so no second chat drives the same conversation.
func TestAdoptionSkipsASessionAResumedChatHolds(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "first", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	ws, _ := f.adopted(t)
	f.hook(t, "claude", "nested", "UserPromptSubmit", runningAgentHeaders())
	f.hook(t, "claude", "nested", "SessionEnd", nil)

	const resumedKey = "resumed-chat"
	require.NoError(t, f.database.UpsertWorkspaceRuntimeSession(t.Context(), &db.WorkspaceRuntimeSession{
		WorkspaceID: ws.ID, SessionKey: resumedKey, TargetKey: "claude-chat", Label: "Claude chat",
		Kind: "acp", Scope: "session", DisplayRegion: "workflow", CreatedAt: time.Now().UTC(),
	}))
	paths, err := ptyowner.NewSessionPaths(f.acpSessionsDir, resumedKey)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(paths.Dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(paths.Dir, "session.json"), []byte(`{"SessionID":"nested","LoadSession":true,"Import":true}`), 0o600))

	f.hook(t, "claude", "first", "SessionEnd", nil)
	f.pass(t)

	_, rows := f.adopted(t)
	assert.Len(t, rows, 2, "adoption added a chat for a session a resumed chat holds")
	nested, err := f.database.GetExternalAgentSession(t.Context(), "claude", "nested")
	require.NoError(t, err)
	assert.Empty(t, nested.WorkspaceID)
}

// This runtime has no way to run an owner, so the start stops there: past the
// point where it needs the chat agent's command, with the session still unclaimed.
func TestExitedExternalAgentContinuesInTheChatAgent(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	f.hook(t, "claude", "session-1", "SessionEnd", nil)

	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, rows[0].SessionKey)
	require.NoError(t, err)
	err = chat.Command(localruntime.ACPCommand{Type: "prompt", Text: "continue"})

	require.ErrorContains(t, err, "ACP requires tmux or ptyowner")
	session, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-1")
	require.NoError(t, err)
	assert.Nil(session.HandedOffAt, "a failed start leaves the session to the next prompt")
}

// A handoff launches an agent, so it is refused once Forge stops tracking the
// workspace's repository, and the session stays with the next prompt.
func TestHandoffRefusedForAnInactiveRepository(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	f.hook(t, "claude", "session-1", "SessionEnd", nil)
	spec, err := f.database.GetWorkspaceLaunchSpec(t.Context(), ws.ID)
	require.NoError(t, err)
	require.NotNil(t, spec)
	_, err = f.database.DeactivateRepository(t.Context(), platform.RepositoryIdentity{
		Provider: spec.Repository.Provider, PlatformHost: spec.Repository.PlatformHost, Key: spec.Repository.Key,
	})
	require.NoError(t, err)

	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, rows[0].SessionKey)
	require.NoError(t, err)
	err = chat.Command(localruntime.ACPCommand{Type: "prompt", Text: "continue"})

	require.ErrorIs(t, err, db.ErrRepositoryIdentityChanged)
	session, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-1")
	require.NoError(t, err)
	assert.Nil(t, session.HandedOffAt)
}

// A Stop that removed the chat while another view hands the session to Forge
// stays stopped: the handoff does not bring the chat's record back.
func TestHandoffAfterStopStartsNothing(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	key := rows[0].SessionKey
	f.hook(t, "claude", "session-1", "SessionEnd", nil)
	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, key)
	require.NoError(t, err)
	// A chat agent added after adoption makes the handoff update the record.
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	require.NoError(t, f.database.DeleteWorkspaceRuntimeSession(t.Context(), ws.ID, key))

	err = chat.Command(localruntime.ACPCommand{Type: "prompt", ID: "p1", Text: "continue"})

	require.ErrorIs(t, err, localruntime.ErrSessionNotFound)
	rows, err = f.database.ListWorkspaceRuntimeSessions(t.Context(), ws.ID)
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// A SessionEnd whose activity report cannot be cleared fails the hook, so the
// agent does not show as working on the chat indefinitely.
func TestExternalSessionEndThatCannotClearActivityFails(t *testing.T) {
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	f.adopted(t)
	f.hook(t, "claude", "session-1", "PostToolUse", runningAgentHeaders())
	entries, err := os.ReadDir(f.activityRoot)
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		path := filepath.Join(f.activityRoot, entry.Name())
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.Mkdir(path, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(path, "blocked"), nil, 0o600))
	}

	recorder := f.postHook(t, "claude", "session-1", "SessionEnd", nil, nil)

	assert.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
}

func TestRefusedCommandToAnExternalAgentIsAConflict(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/workspaces/"+ws.ID+"/runtime/sessions/"+rows[0].SessionKey+"/chat/commands",
		strings.NewReader(`{"type":"prompt","text":"hello","id":"p1"}`))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	f.mux.ServeHTTP(recorder, req)

	assert.Equal(http.StatusConflict, recorder.Code, recorder.Body.String())
	assert.Contains(recorder.Body.String(), `"reason":"external_agent"`)
}

func TestDeletingAnAdoptedWorkspaceKeepsTheWorktreeAndStaysDeleted(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)
	ws, _ := f.adopted(t)
	require.NoError(t, os.WriteFile(filepath.Join(f.worktree, "unsaved.txt"), []byte("wip\n"), 0o644))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/workspaces/"+ws.ID, nil)
	recorder := httptest.NewRecorder()
	f.mux.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())

	assert.FileExists(filepath.Join(f.worktree, "unsaved.txt"))
	assert.Equal("feature/login\n", string(gitfixture.Run(t, f.worktree, "branch", "--show-current")))

	f.hook(t, "claude", "session-1", "PostToolUse", runningAgentHeaders())
	f.pass(t)
	workspaces, err := f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	assert.Empty(workspaces, "the session came back after its workspace was deleted")
}

// A t3 that disappeared after the thread check never received the prompt, so
// the send reports it as not sent, which frees the prompt to be sent again.
func TestSendToT3CodeThreadWithoutTheCLIReportsNotSent(t *testing.T) {
	t.Parallel()
	err := sendToT3CodeThread(t.Context(), filepath.Join(t.TempDir(), "t3"), "thread-1", "hello")
	_, notSent := errors.AsType[t3PromptNotSentError](err)
	assert.True(t, notSent, "got %v", err)
	assert.ErrorIs(t, err, errT3CLINotFound)
}

// writeFakeT3CLI writes a fake `t3` binary that reads `true`/`false` from
// settledFile for `t3 thread show` and records every `t3 thread send` call.
func writeFakeT3CLI(t *testing.T, settledFile, sendRecord string) string {
	t.Helper()
	bin := t.TempDir()
	// A settled file holding "missing" answers like T3 Code v0.1.13 does for
	// an unknown thread, and "unreachable" like it does when its server
	// cannot be reached.
	script := `#!/bin/sh
if [ "$1" = "thread" ] && [ "$2" = "show" ]; then
  settled=$(cat ` + settledFile + `)
  if [ "$settled" = "missing" ]; then
    printf 'Thread %s is no longer available.\n' "$6" >&2
    exit 1
  fi
  if [ "$settled" = "unreachable" ]; then
    printf 'Could not reach the T3 Code server at http://127.0.0.1:3774.\n' >&2
    exit 1
  fi
  printf '{"thread":{"settled":%s}}\n' "$settled"
  exit 0
fi
{ for arg; do printf '%s\n' "$arg"; done; printf 'stdin=%s\n' "$(cat)"; } >> ` + sendRecord + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "t3"), []byte(script), 0o755))
	return bin
}

// Deleting an adopted T3 Code workspace permanently breaks the thread's bridge
// link, so neither the original session nor a new session in the same thread
// creates another Forge workspace.
func TestDeletingAdoptedT3CodeWorkspaceBreaksLink(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	settledFile := filepath.Join(t.TempDir(), "settled")
	sendRecord := filepath.Join(t.TempDir(), "sends")
	require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
	t.Setenv("PATH", writeFakeT3CLI(t, settledFile, sendRecord)+string(os.PathListSeparator)+os.Getenv("PATH"))

	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)
	ws, _ := f.adopted(t)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/workspaces/"+ws.ID, nil)
	recorder := httptest.NewRecorder()
	f.mux.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())

	unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), t3CodeHeaders()["X-Kenn-Forge-T3code-Thread"])
	require.NoError(t, err)
	assert.True(unlinked)

	// Both the original session and a brand-new session on the same T3 Code
	// thread must stay unlinked and never create a new workspace.
	f.hook(t, "claude", "session-1", "PostToolUse", t3CodeHeaders())
	f.hook(t, "claude", "session-2", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)

	workspaces, err := f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	assert.Empty(workspaces, "deleting the workspace broke the T3 Code thread link")
	s2, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-2")
	require.NoError(t, err)
	require.NotNil(t, s2)
	assert.True(s2.T3CodeUnlinked)
	assert.Empty(s2.WorkspaceID)
}

// Settling a T3 Code thread permanently breaks the bridge link: the Forge
// workspace and chat stay as frozen read-only history, prompts and Forge
// handoff/resume are refused, and unsettling the thread never renews the link.
func TestSettlingT3CodeThreadBreaksLinkAndUnsettlingDoesNotRenew(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	settledFile := filepath.Join(t.TempDir(), "settled")
	sendRecord := filepath.Join(t.TempDir(), "sends")
	require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
	t.Setenv("PATH", writeFakeT3CLI(t, settledFile, sendRecord)+string(os.PathListSeparator)+os.Getenv("PATH"))

	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	key := rows[0].SessionKey

	f.hook(t, "claude", "session-1", "PostToolUse", t3CodeHeaders())
	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, key)
	require.NoError(t, err)
	state := chatState(t, chat)
	assert.False(state.ExternalReadOnly)
	assert.False(state.ExternalUnlinked)
	assert.True(state.Busy)
	require.Len(t, state.Messages, 2)

	// Settle the thread in T3 Code and run a pass.
	require.NoError(t, os.WriteFile(settledFile, []byte("true"), 0o600))
	f.pass(t)

	// Workspace and chat stay in Forge, activity clears, and the chat becomes
	// read-only unlinked history.
	stillHere, err := f.database.GetWorkspace(t.Context(), ws.ID)
	require.NoError(t, err)
	require.NotNil(t, stillHere)
	assert.Empty(f.handler.agentActivity.LiveReportsForWorkspace(ws.WorktreePath, []string{key}))

	chat, err = f.handler.openWorkspaceChat(t.Context(), ws.ID, key)
	require.NoError(t, err)
	state = chatState(t, chat)
	assert.True(state.ExternalReadOnly)
	assert.True(state.ExternalUnlinked)
	assert.False(state.Busy)
	require.Len(t, state.Messages, 2)

	require.ErrorIs(t, chat.Command(localruntime.ACPCommand{Type: "prompt", ID: "p1", Text: "after settle"}), errT3CodeUnlinked)
	assert.NoFileExists(sendRecord, "settled thread must never receive t3 thread send")
	_, err = f.handler.runtime.ACP(ws.ID, key)
	require.Error(t, err, "settled thread must never hand off to a Forge-run agent")

	// Unsettle the thread in T3 Code, append a new turn to the transcript, and
	// report hooks for both the original session and a new session in the thread.
	require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
	file, err := os.OpenFile(f.transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = file.WriteString(`{"type":"user","timestamp":"2026-01-02T04:00:00Z","message":{"role":"user","content":"After unsettle"}}` + "\n")
	require.NoError(t, err)
	require.NoError(t, file.Close())

	f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
	f.hook(t, "claude", "session-1", "PostToolUse", t3CodeHeaders())
	f.hook(t, "claude", "session-2", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)

	// Unsettling must not renew the link: no new activity, no new messages in
	// the frozen chat, no second chat tab, and prompts remain refused.
	assert.Empty(f.handler.agentActivity.LiveReportsForWorkspace(ws.WorktreePath, []string{key}))
	_, rows = f.adopted(t)
	assert.Len(rows, 1, "unsettling must not adopt a new session from the unlinked thread")

	chat, err = f.handler.openWorkspaceChat(t.Context(), ws.ID, key)
	require.NoError(t, err)
	state = chatState(t, chat)
	assert.True(state.ExternalReadOnly)
	assert.True(state.ExternalUnlinked)
	assert.False(state.Busy)
	assert.Len(state.Messages, 2, "unsettling must not resume tailing into the detached chat")
	require.ErrorIs(t, chat.Command(localruntime.ACPCommand{Type: "prompt", ID: "p2", Text: "after unsettle"}), errT3CodeUnlinked)
	assert.NoFileExists(sendRecord)

	// Neither session from the unlinked T3 Code thread can be resumed into a
	// Forge-run agent while T3 Code owns them.
	for _, sessionID := range []string{"session-1", "session-2"} {
		_, err = f.handler.launchWorkspaceRuntimeService(t.Context(), ws.ID, "claude-chat", "", "", nil, sessionID)
		problem, ok := errors.AsType[*httpapi.ProblemError](err)
		require.True(t, ok, "expected conflict for %s, got %v", sessionID, err)
		assert.Equal(http.StatusConflict, problem.Status)
	}
}

// Sending a prompt right after a thread is settled (before the periodic pass
// polls T3 Code) breaks the link immediately and never calls `t3 thread send`.
// A thread T3 Code reports missing may still be committed by a launch whose
// reply was lost, so the prompt is refused without breaking the link.
func TestPromptToASettledOrMissingT3CodeThreadBeforePass(t *testing.T) {
	for name, tc := range map[string]struct {
		state    string
		status   int
		unlinked bool
	}{
		"settled": {"true", http.StatusConflict, true},
		"missing": {"missing", http.StatusServiceUnavailable, false},
	} {
		t.Run(name, func(t *testing.T) {
			assert := assert.New(t)
			f := newExternalSessionFixture(t)
			settledFile := filepath.Join(t.TempDir(), "settled")
			sendRecord := filepath.Join(t.TempDir(), "sends")
			require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
			t.Setenv("PATH", writeFakeT3CLI(t, settledFile, sendRecord)+string(os.PathListSeparator)+os.Getenv("PATH"))

			f.openPull(t, "feature/login", f.head)
			f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
			f.pass(t)
			ws, rows := f.adopted(t)
			key := rows[0].SessionKey

			require.NoError(t, os.WriteFile(settledFile, []byte(tc.state), 0o600))

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/api/v1/workspaces/"+ws.ID+"/runtime/sessions/"+key+"/chat/commands",
				strings.NewReader(`{"type":"prompt","text":"too late","id":"p1"}`))
			req.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			f.mux.ServeHTTP(recorder, req)

			assert.Equal(tc.status, recorder.Code, recorder.Body.String())
			assert.NoFileExists(sendRecord, "t3 thread send must not run")

			unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), t3CodeHeaders()["X-Kenn-Forge-T3code-Thread"])
			require.NoError(t, err)
			assert.Equal(tc.unlinked, unlinked)
		})
	}
}

// Resuming an unlinked T3 Code session outside T3 Code (for example in a Herdr
// pane or plain terminal without the T3 Code header) must keep its Forge chat
// frozen, refuse prompts without forwarding to Herdr, and never hand off to a
// Forge-run agent after exit.
func TestResumingUnlinkedT3CodeSessionOutsideT3CodeKeepsChatFrozen(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	settledFile := filepath.Join(t.TempDir(), "settled")
	sendRecord := filepath.Join(t.TempDir(), "sends")
	require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
	bin := writeFakeT3CLI(t, settledFile, sendRecord)
	herdrRecord := filepath.Join(bin, "herdr-sends")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "herdr"), []byte("#!/bin/sh\nprintf 'herdr\\n' >> "+herdrRecord+"\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)
	ws, rows := f.adopted(t)
	key := rows[0].SessionKey

	// Settle the thread in T3 Code to freeze the chat.
	require.NoError(t, os.WriteFile(settledFile, []byte("true"), 0o600))
	f.pass(t)

	// Resume the same native session outside T3 Code (in Herdr, without any
	// X-Kenn-Forge-T3code-Thread header) and append a new turn to its transcript.
	file, err := os.OpenFile(f.transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = file.WriteString(`{"type":"user","timestamp":"2026-01-02T05:00:00Z","message":{"role":"user","content":"Resumed outside T3 Code"}}` + "\n")
	require.NoError(t, err)
	require.NoError(t, file.Close())

	herdrHeaders := runningAgentHeaders()
	herdrHeaders["X-Kenn-Forge-Herdr-Pane"] = "w1:p1"
	herdrHeaders["X-Kenn-Forge-Herdr-Socket"] = "/run/herdr.sock"
	f.hook(t, "claude", "session-1", "UserPromptSubmit", herdrHeaders)
	f.hook(t, "claude", "session-1", "PostToolUse", herdrHeaders)
	f.pass(t)

	assert.Empty(f.handler.agentActivity.LiveReportsForWorkspace(ws.WorktreePath, []string{key}))
	chat, err := f.handler.openWorkspaceChat(t.Context(), ws.ID, key)
	require.NoError(t, err)
	state := chatState(t, chat)
	assert.True(state.ExternalReadOnly)
	assert.True(state.ExternalUnlinked)
	assert.False(state.Busy)
	assert.Len(state.Messages, 2, "resuming outside T3 Code must not unfreeze the transcript")

	require.ErrorIs(t, chat.Command(localruntime.ACPCommand{Type: "prompt", ID: "p1", Text: "try herdr"}), errT3CodeUnlinked)
	assert.NoFileExists(herdrRecord, "prompt must not forward to Herdr on an unlinked chat")
	assert.NoFileExists(sendRecord)

	// Even after the resumed external process exits, Forge must not hand off
	// the unlinked chat to a Forge-run agent.
	f.hook(t, "claude", "session-1", "SessionEnd", nil)
	f.pass(t)
	chat, err = f.handler.openWorkspaceChat(t.Context(), ws.ID, key)
	require.NoError(t, err)
	require.ErrorIs(t, chat.Command(localruntime.ACPCommand{Type: "prompt", ID: "p2", Text: "try handoff"}), errT3CodeUnlinked)
	_, err = f.handler.runtime.ACP(ws.ID, key)
	require.Error(t, err, "exiting after outside resume must not hand off an unlinked chat to Forge")

	saved, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-1")
	require.NoError(t, err)
	require.NotNil(t, saved)
	assert.True(saved.T3CodeUnlinked)
	assert.Equal(t3CodeHeaders()["X-Kenn-Forge-T3code-Thread"], saved.T3CodeThreadID)
	assert.Empty(saved.HerdrPaneID)
	assert.Nil(saved.HandedOffAt)
}

// Settling a T3 Code thread before its agent exits (or when process identity is
// unknown) must not block a different session in the same checkout from joining
// that workspace, while keeping the settled session itself held against resume.
func TestSettledT3CodeSessionWithoutPIDDoesNotBlockNewSessionInWorkspace(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "claude-chat", Label: "Claude chat", Kind: localruntime.LaunchTargetACP, Command: []string{"claude-agent-acp"}, Available: true,
	}})
	settledFile := filepath.Join(t.TempDir(), "settled")
	sendRecord := filepath.Join(t.TempDir(), "sends")
	require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
	t.Setenv("PATH", writeFakeT3CLI(t, settledFile, sendRecord)+string(os.PathListSeparator)+os.Getenv("PATH"))

	f.openPull(t, "feature/login", f.head)
	// Report without PID/start headers so externalProcessGone cannot detect exit.
	noPIDT3Headers := map[string]string{
		"X-Kenn-Forge-T3code-Thread": "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90",
	}
	f.hook(t, "claude", "session-1", "UserPromptSubmit", noPIDT3Headers)
	f.pass(t)
	ws, rows := f.adopted(t)
	require.Len(t, rows, 1)

	// Settle thread A while session-1 has no Recorded EndedAt and unknown PID.
	require.NoError(t, os.WriteFile(settledFile, []byte("true"), 0o600))
	f.pass(t)

	// A separate agent session in the same checkout must be adopted into the
	// existing workspace rather than blocked forever by the disconnected chat.
	f.hook(t, "claude", "session-other", "UserPromptSubmit", runningAgentHeaders())
	f.pass(t)

	_, rows = f.adopted(t)
	assert.Len(rows, 2, "a new session must be able to join the workspace after the previous T3 Code thread settled")
	other, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-other")
	require.NoError(t, err)
	require.NotNil(t, other)
	assert.Equal(ws.ID, other.WorkspaceID)

	// The settled T3 Code session itself must remain held against resume.
	_, err = f.handler.launchWorkspaceRuntimeService(t.Context(), ws.ID, "claude-chat", "", "", nil, "session-1")
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(t, ok, "expected conflict resuming settled session-1, got %v", err)
	assert.Equal(http.StatusConflict, problem.Status)
}

// Deleting a workspace while `t3 thread show` is in flight must prevent both
// recreating the deleted workspace for another session on that thread and
// delivering a prompt to the unlinked thread.
func TestWorkspaceDeleteDuringT3CodeStatusCheckBlocksAdoptionAndDelivery(t *testing.T) {
	writeBlockingT3CLI := func(t *testing.T, startedFile, releaseFile, sendRecord string) string {
		t.Helper()
		bin := t.TempDir()
		script := `#!/bin/sh
if [ "$1" = "thread" ] && [ "$2" = "show" ]; then
  : > ` + startedFile + `
  while [ ! -f ` + releaseFile + ` ]; do
    sleep 0.01
  done
  printf '{"thread":{"settled":false}}\n'
  exit 0
fi
printf 'sent\n' >> ` + sendRecord + "\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "t3"), []byte(script), 0o755))
		return bin
	}

	t.Run("adoption does not recreate deleted workspace", func(t *testing.T) {
		f := newExternalSessionFixture(t)
		dir := t.TempDir()
		settledFile := filepath.Join(dir, "settled")
		sendRecord := filepath.Join(dir, "sends")
		require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
		origPATH := os.Getenv("PATH")
		t.Setenv("PATH", writeFakeT3CLI(t, settledFile, sendRecord)+string(os.PathListSeparator)+origPATH)

		f.openPull(t, "feature/login", f.head)
		f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
		f.pass(t)
		ws, _ := f.adopted(t)

		// Record a second unadopted session on the same thread, then block `t3 thread show`.
		f.hook(t, "claude", "session-2", "UserPromptSubmit", t3CodeHeaders())
		started := filepath.Join(dir, "started")
		release := filepath.Join(dir, "release")
		t.Setenv("PATH", writeBlockingT3CLI(t, started, release, sendRecord)+string(os.PathListSeparator)+origPATH)

		s2, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-2")
		require.NoError(t, err)
		require.NotNil(t, s2)
		done := make(chan error, 1)
		go func() {
			done <- f.handler.adoptExternalSession(t.Context(), s2, []db.ExternalAgentSession{*s2})
		}()

		require.Eventually(t, func() bool {
			_, statErr := os.Stat(started)
			return statErr == nil
		}, 5*time.Second, 10*time.Millisecond)

		// Delete the workspace while `t3 thread show` is blocked.
		req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/workspaces/"+ws.ID, nil)
		recorder := httptest.NewRecorder()
		f.mux.ServeHTTP(recorder, req)
		require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())

		require.NoError(t, os.WriteFile(release, []byte("go"), 0o600))
		require.NoError(t, <-done)

		workspaces, err := f.database.ListWorkspaces(t.Context())
		require.NoError(t, err)
		assert.Empty(t, workspaces, "adoption completing after workspace delete must not recreate the workspace")
	})

	t.Run("delivery refuses prompt after workspace delete during status check", func(t *testing.T) {
		f := newExternalSessionFixture(t)
		dir := t.TempDir()
		settledFile := filepath.Join(dir, "settled")
		sendRecord := filepath.Join(dir, "sends")
		require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
		origPATH := os.Getenv("PATH")
		t.Setenv("PATH", writeFakeT3CLI(t, settledFile, sendRecord)+string(os.PathListSeparator)+origPATH)

		f.openPull(t, "feature/login", f.head)
		f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
		f.pass(t)
		ws, _ := f.adopted(t)

		started := filepath.Join(dir, "started")
		release := filepath.Join(dir, "release")
		t.Setenv("PATH", writeBlockingT3CLI(t, started, release, sendRecord)+string(os.PathListSeparator)+origPATH)

		s1, err := f.database.GetExternalAgentSession(t.Context(), "claude", "session-1")
		require.NoError(t, err)
		require.NotNil(t, s1)
		done := make(chan error, 1)
		go func() {
			done <- f.handler.deliverToExternalAgent(t.Context(), *s1, localruntime.ACPCommand{Type: "prompt", ID: "p1", Text: "too late"})
		}()

		require.Eventually(t, func() bool {
			_, statErr := os.Stat(started)
			return statErr == nil
		}, 5*time.Second, 10*time.Millisecond)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/workspaces/"+ws.ID, nil)
		recorder := httptest.NewRecorder()
		f.mux.ServeHTTP(recorder, req)
		require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())

		require.NoError(t, os.WriteFile(release, []byte("go"), 0o600))
		require.ErrorIs(t, <-done, errT3CodeUnlinked)
		assert.NoFileExists(t, sendRecord, "t3 thread send must not run after workspace delete unlinked the thread")
	})
}

// A T3 Code thread that is already settled before its pull request syncs is
// never adopted, and unsettling it afterwards does not adopt it.
func TestAlreadySettledT3CodeThreadIsNotAdoptedEvenAfterUnsettle(t *testing.T) {
	assert := assert.New(t)
	f := newExternalSessionFixture(t)
	settledFile := filepath.Join(t.TempDir(), "settled")
	sendRecord := filepath.Join(t.TempDir(), "sends")
	require.NoError(t, os.WriteFile(settledFile, []byte("true"), 0o600))
	t.Setenv("PATH", writeFakeT3CLI(t, settledFile, sendRecord)+string(os.PathListSeparator)+os.Getenv("PATH"))

	f.openPull(t, "feature/login", f.head)
	f.hook(t, "claude", "session-1", "UserPromptSubmit", t3CodeHeaders())
	f.pass(t)

	workspaces, err := f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	assert.Empty(workspaces)
	unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), t3CodeHeaders()["X-Kenn-Forge-T3code-Thread"])
	require.NoError(t, err)
	assert.True(unlinked)

	// Unsettling the thread afterwards must not adopt it.
	require.NoError(t, os.WriteFile(settledFile, []byte("false"), 0o600))
	f.hook(t, "claude", "session-1", "PostToolUse", t3CodeHeaders())
	f.pass(t)

	workspaces, err = f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	assert.Empty(workspaces)
}

// Herdr's argument handling and pane targeting are its own, so delivery runs
// against the real CLI on a private server.
func TestDeliveryReachesARealHerdrPane(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a Herdr server")
	}
	herdr, err := exec.LookPath("herdr")
	if err != nil {
		t.Skip("herdr is not installed")
	}
	// Herdr's socket path must fit a Unix socket address, which t.TempDir can exceed.
	root, err := os.MkdirTemp("/tmp", "herdr-test")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.RemoveAll(root)) })
	bin := filepath.Join(root, "bin")
	require.NoError(t, os.Mkdir(bin, 0o755))
	agent := "#!/bin/sh\nwhile IFS= read -r line; do printf 'received:%s\\n' \"$line\"; done\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(agent), 0o755))
	for _, name := range []string{"HERDR_PANE_ID", "HERDR_SESSION", "HERDR_ENV", "HERDR_TAB_ID", "HERDR_WORKSPACE_ID", "HERDR_BIN_PATH", "HERDR_SERVER_LAUNCHER"} {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_RUNTIME_DIR", root)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(root, "herdr.sock"))
	socket := os.Getenv("HERDR_SOCKET_PATH")

	server := procutil.CommandContext(context.WithoutCancel(t.Context()), herdr, "server")
	require.NoError(t, server.Start())
	t.Cleanup(func() {
		_ = exec.CommandContext(context.WithoutCancel(t.Context()), herdr, "server", "stop").Run()
		_ = server.Process.Kill()
		_ = server.Wait()
	})
	run := func(args ...string) string {
		output, err := exec.CommandContext(t.Context(), herdr, args...).CombinedOutput()
		require.NoError(t, err, string(output))
		return string(output)
	}
	require.Eventually(t, func() bool {
		return exec.CommandContext(t.Context(), herdr, "pane", "list").Run() == nil
	}, 10*time.Second, 50*time.Millisecond)
	run("workspace", "create", "--cwd", root)
	run("agent", "start", "demo", "--kind", "claude", "--pane", "w1:p1")

	f := &Handler{db: dbtest.Open(t)}
	session := db.ExternalAgentSession{Agent: "claude", SessionID: "s1", CWD: root, HerdrPaneID: "w1:p1", HerdrSocketPath: socket}
	require.NoError(t, f.db.RecordExternalAgentSession(t.Context(), session))

	for _, text := range []string{"plain words", "--wait", "-single dash"} {
		require.NoError(t, f.deliverToExternalAgent(t.Context(), session, localruntime.ACPCommand{Type: "prompt", Text: text}))
		require.Eventually(t, func() bool {
			return strings.Contains(run("pane", "read", "w1:p1"), "received:"+text)
		}, 10*time.Second, 50*time.Millisecond, text)
	}
	require.NoError(t, f.deliverToExternalAgent(t.Context(), session, localruntime.ACPCommand{Type: "cancel"}))

	missing := session
	missing.SessionID, missing.HerdrPaneID = "s2", "w9:p9"
	require.NoError(t, f.db.RecordExternalAgentSession(t.Context(), missing))
	assert.ErrorContains(t, f.deliverToExternalAgent(t.Context(), missing, localruntime.ACPCommand{Type: "prompt", Text: "hello"}), "herdr")
}
