package workspaceapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/workspacetest"
)

func TestAgentHookCheckoutOwnership(t *testing.T) {
	repo := gitfixture.NewRepository(t, false)
	subfolder := filepath.Join(repo.Dir, "subfolder")
	require.NoError(t, os.Mkdir(subfolder, 0o755))
	nested := filepath.Join(repo.Dir, "nested")
	gitfixture.Run(t, repo.Dir, "worktree", "add", "-b", "nested", nested)
	nestedSubfolder := filepath.Join(nested, "subfolder")
	require.NoError(t, os.Mkdir(nestedSubfolder, 0o755))
	for _, tc := range []struct {
		name, cwd, owner, source string
		conversation             bool
	}{
		{name: "subfolder", cwd: subfolder, owner: repo.Dir, source: "clear", conversation: true},
		{name: "nested worktree", cwd: nestedSubfolder, owner: nested},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database := dbtest.Open(t)
			require.NoError(t, database.InsertWorkspace(ctx, &db.Workspace{
				ID: "workspace", Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
				ItemKey: db.AdHocWorkspaceItemKey("work/test"), GitHeadRef: "work/test",
				WorkspaceBranch: "work/test", WorktreePath: repo.Dir, Status: "ready",
			}))
			require.NoError(t, database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
				WorkspaceID: "workspace", SessionKey: "terminal", TargetKey: "worker",
				Label: "Worker", Kind: "agent", Scope: "session", TmuxSession: "forge-terminal",
			}))
			if tc.conversation {
				imported, err := database.ImportWorkspaceRuntimeConversation(ctx, "terminal", "claude", "previous")
				require.NoError(t, err)
				require.True(t, imported)
			}
			activity := agentactivity.NewStore(t.TempDir())
			handler := New(Deps{DB: database, AgentActivity: activity})
			send := func(sessionID, event, reason, source string) {
				t.Helper()
				_, err := handler.receiveAgentHook(ctx, &receiveAgentHookInput{
					Agent: "claude", RuntimeSessionKey: "terminal",
					Body: agentactivity.HookEvent{SessionID: sessionID, CWD: tc.cwd, HookEventName: event, Reason: reason, Source: source},
				})
				require.NoError(t, err)
			}
			if tc.conversation {
				send("previous", "SessionEnd", "clear", "")
				saved, ok, err := database.RuntimeSessionConversation(ctx, "terminal")
				require.NoError(t, err)
				require.True(t, ok)
				assert.Equal(t, "previous", saved.ID)
				assert.Equal(t, "clear", saved.EndReason)
			}
			send("chat", "SessionStart", "", tc.source)
			require.Len(t, activity.LiveReportsForWorkspace(tc.owner, []string{"terminal"}), 1)
			if !tc.conversation {
				assert.Empty(t, activity.LiveReportsForWorkspace(repo.Dir, []string{"terminal"}))
				return
			}
			saved, ok, err := database.RuntimeSessionConversation(ctx, "terminal")
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, "chat", saved.ID)
			assert.Empty(t, saved.EndReason)
		})
	}
}

func TestReceiveAgentHookRecordsActivityAndGeneratesClaudeContext(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	worktree := t.TempDir()
	_, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID:              "ws-agent-hook",
		Platform:        "github",
		PlatformHost:    "github.com",
		RepoOwner:       "acme",
		RepoName:        "widget",
		ItemType:        db.WorkspaceItemTypeIssue,
		ItemNumber:      42,
		GitHeadRef:      "kenn-forge/issue-42",
		WorkspaceBranch: "kenn-forge/issue-42",
		WorktreePath:    worktree,
		TmuxSession:     "kenn-forge-ws-agent-hook",
		Status:          "ready",
	}))
	require.NoError(database.PutWorkspaceLaunchSpec(
		t.Context(), "ws-agent-hook", workspaceLaunchSpecForRequest(
			providerplane.WorkspaceLaunchRequest{
				Repository: providerplane.RepositoryRoute{
					Provider: "github", PlatformHost: "github.com",
					Owner: "acme", Name: "widget",
				},
				ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 42,
				ItemKey: "42", GitHeadRef: "kenn-forge/issue-42",
			},
			time.Now().UTC(),
		),
	))
	require.NoError(os.WriteFile(
		filepath.Join(worktree, "CLAUDE.local.md"),
		[]byte("private user context that must never be forwarded\n"), 0o644,
	))
	root := t.TempDir()
	activity := agentactivity.NewStore(root)
	var events []Event
	handler := New(Deps{
		Broadcast:     func(event Event) uint64 { events = append(events, event); return uint64(len(events)) },
		DB:            database,
		Workspaces:    workspacetest.NewManager(t, database, t.TempDir()),
		AgentActivity: activity,
	})
	mux := http.NewServeMux()
	api := humago.NewWithPrefix(
		mux, "/api/v1", huma.DefaultConfig("workspace test", "1"),
	)
	handler.Register(api)

	post := func(agent, runtimeKey string, payload map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(payload)
		require.NoError(err)
		req := httptest.NewRequestWithContext(t.Context(),
			http.MethodPost, "/api/v1/agent-hooks/"+agent,
			bytes.NewReader(body),
		)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Kenn-Forge-Runtime-Session-Key", runtimeKey)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	send := func(event, notification, agentID string) {
		t.Helper()
		rec := post("claude", "runtime-2", map[string]any{"session_id": "agent-2", "cwd": worktree, "hook_event_name": event, "notification_type": notification, "agent_id": agentID})
		require.Equal(http.StatusOK, rec.Code, rec.Body.String())
	}
	send("UserPromptSubmit", "", "")
	send("PostToolUse", "", "")
	send("PermissionRequest", "", "")
	send("Notification", "elicitation_dialog", "")
	send("Stop", "", "")
	send("Notification", "idle_prompt", "")
	send("Notification", "ignored", "")
	send("UserPromptSubmit", "", "nested")
	require.Len(events, 4)
	send("SessionEnd", "", "")
	send("SessionEnd", "", "")
	require.Len(events, 5)
	for _, event := range events {
		assert.Equal("agent_activity_changed", event.Type)
		payload, err := json.Marshal(event.Data)
		require.NoError(err)
		assert.JSONEq("{}", string(payload))
	}
	working := post("gemini", "runtime-1", map[string]any{
		"session_id":      "agent-1",
		"cwd":             worktree,
		"hook_event_name": "UserPromptSubmit",
		"transcript_path": "/tmp/agent-transcript.jsonl",
		"permission_mode": "default",
	})
	require.Equal(http.StatusOK, working.Code, working.Body.String())
	snapshot, ok := activity.SnapshotForWorkspace(worktree, []string{"runtime-1"})
	require.True(ok)
	assert.Equal(agentactivity.StateWorking, snapshot.State)

	started := post("claude", "runtime-1", map[string]any{
		"session_id":      "agent-1",
		"cwd":             worktree,
		"hook_event_name": "SessionStart",
		"source":          "startup",
	})
	require.Equal(http.StatusOK, started.Code, started.Body.String())
	type hookResponse struct {
		HookOutput *struct {
			HookSpecificOutput struct {
				HookEventName     string `json:"hookEventName"`
				AdditionalContext string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		} `json:"hook_output"`
	}
	var response hookResponse
	require.NoError(json.NewDecoder(started.Body).Decode(&response))
	require.NotNil(response.HookOutput)
	assert.Equal("SessionStart", response.HookOutput.HookSpecificOutput.HookEventName)
	assert.Contains(response.HookOutput.HookSpecificOutput.AdditionalContext, "Workspace ID: ws-agent-hook")
	assert.Contains(response.HookOutput.HookSpecificOutput.AdditionalContext, "Issue: #42")
	assert.NotContains(response.HookOutput.HookSpecificOutput.AdditionalContext, "private user context")
	assert.NotContains(response.HookOutput.HookSpecificOutput.AdditionalContext, "<!-- generated by kenn-forge")

	entries, err := os.ReadDir(root)
	require.NoError(err)
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		require.NoError(os.Remove(path))
		require.NoError(os.Mkdir(path, 0o700))
		require.NoError(os.WriteFile(filepath.Join(path, "blocked"), nil, 0o600))
	}
	events = nil
	for _, event := range []string{"SessionEnd", "SessionStart"} {
		rec := post("claude", "runtime-1", map[string]any{"session_id": "agent-1", "cwd": worktree, "hook_event_name": event})
		if event == "SessionEnd" {
			assert.Equal(http.StatusInternalServerError, rec.Code)
			var problem generated.ProblemError
			require.NoError(json.Unmarshal(rec.Body.Bytes(), &problem))
			assert.Equal(generated.ProblemErrorCodeInternalError, problem.Code)
			require.NotNil(problem.Detail)
			assert.Contains(*problem.Detail, filepath.Clean(root))
			assert.Contains(*problem.Detail, ".json")
		} else {
			require.Equal(http.StatusOK, rec.Code, rec.Body.String())
			var failureResponse hookResponse
			require.NoError(json.Unmarshal(rec.Body.Bytes(), &failureResponse))
			require.NotNil(failureResponse.HookOutput)
			assert.Equal("SessionStart", failureResponse.HookOutput.HookSpecificOutput.HookEventName)
			assert.Contains(failureResponse.HookOutput.HookSpecificOutput.AdditionalContext, "Workspace ID: ws-agent-hook")
			assert.Contains(failureResponse.HookOutput.HookSpecificOutput.AdditionalContext, "Issue: #42")
		}
	}
	assert.Empty(events)
}

// An agent the terminal's agent runs in the same worktree inherits the
// terminal's runtime key. Its hooks must not replace the terminal's own saved
// conversation, which recovery resumes; /clear, which ends that conversation
// first, still does. An agent without SessionEnd hooks never shows an end,
// so its newest conversation is saved.
func TestAgentHooksKeepTheTerminalsOwnConversation(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	worktree := t.TempDir()
	require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
		ID: "workspace", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey: db.AdHocWorkspaceItemKey("work/nested"), GitHeadRef: "work/nested",
		WorkspaceBranch: "work/nested", WorktreePath: worktree, Status: "ready",
	}))
	for _, key := range []string{"terminal", "droid-terminal", "agy-terminal"} {
		require.NoError(database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
			WorkspaceID: "workspace", SessionKey: key, TargetKey: "worker",
			Label: "Worker", Kind: "agent", Scope: "session", TmuxSession: "forge-" + key,
		}))
	}
	handler := New(Deps{DB: database, AgentActivity: agentactivity.NewStore(t.TempDir())})
	send := func(agent, key string, hook agentactivity.HookEvent) {
		t.Helper()
		hook.CWD = worktree
		_, err := handler.receiveAgentHook(ctx, &receiveAgentHookInput{
			Agent: agent, RuntimeSessionKey: key, Body: hook,
		})
		require.NoError(err)
	}
	saved := func(key string) db.RuntimeConversation {
		t.Helper()
		conversation, ok, err := database.RuntimeSessionConversation(ctx, key)
		require.NoError(err)
		require.True(ok)
		return db.RuntimeConversation{Agent: conversation.Agent, ID: conversation.ID, EndReason: conversation.EndReason}
	}

	send("claude", "terminal", agentactivity.HookEvent{SessionID: "parent", HookEventName: "SessionStart", Source: "startup"})
	send("claude", "terminal", agentactivity.HookEvent{SessionID: "child", HookEventName: "SessionStart", Source: "startup"})
	send("claude", "terminal", agentactivity.HookEvent{SessionID: "child", HookEventName: "Stop"})
	send("codex", "terminal", agentactivity.HookEvent{SessionID: "codex-child", HookEventName: "Stop"})
	send("claude", "terminal", agentactivity.HookEvent{SessionID: "child", HookEventName: "SessionEnd", Reason: "other"})
	assert.Equal(db.RuntimeConversation{Agent: "claude", ID: "parent"}, saved("terminal"),
		"a nested agent leaves the terminal's conversation and its end in place")

	send("claude", "terminal", agentactivity.HookEvent{SessionID: "parent", HookEventName: "SessionEnd", Reason: "clear"})
	assert.Equal("clear", saved("terminal").EndReason)
	send("claude", "terminal", agentactivity.HookEvent{SessionID: "cleared", HookEventName: "SessionStart", Source: "clear"})
	assert.Equal(db.RuntimeConversation{Agent: "claude", ID: "cleared"}, saved("terminal"),
		"/clear replaces the conversation and clears its end")

	// A restart left the saved conversation's report behind. The resumed
	// runtime starts later, so that report does not hold the place of the
	// conversation the resumed agent reports.
	require.NoError(database.RecordWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
		WorkspaceID: "workspace", SessionKey: "terminal", TargetKey: "worker",
		Label: "Worker", Kind: "agent", Scope: "session", TmuxSession: "forge-resumed",
		CreatedAt: time.Now().UTC().Add(time.Hour),
	}))
	send("claude", "terminal", agentactivity.HookEvent{SessionID: "resumed", HookEventName: "SessionStart", Source: "resume"})
	assert.Equal("resumed", saved("terminal").ID)

	send("droid", "droid-terminal", agentactivity.HookEvent{SessionID: "first", HookEventName: "Stop"})
	send("droid", "droid-terminal", agentactivity.HookEvent{SessionID: "second", HookEventName: "Stop"})
	assert.Equal("first", saved("droid-terminal").ID,
		"Droid reports SessionEnd, so a nested conversation cannot take its place")
	send("droid", "droid-terminal", agentactivity.HookEvent{SessionID: "first", HookEventName: "SessionEnd", Reason: "clear"})
	assert.Equal("clear", saved("droid-terminal").EndReason)
	send("droid", "droid-terminal", agentactivity.HookEvent{SessionID: "second", HookEventName: "SessionStart", Source: "clear"})
	assert.Equal("second", saved("droid-terminal").ID)
	assert.Empty(saved("droid-terminal").EndReason)

	send("agy", "agy-terminal", agentactivity.HookEvent{SessionID: "first", HookEventName: "Stop"})
	send("agy", "agy-terminal", agentactivity.HookEvent{SessionID: "second", HookEventName: "Stop"})
	assert.Equal("second", saved("agy-terminal").ID,
		"an agent without SessionEnd hooks saves its newest conversation")
}

// Hooks can be lost while no daemon listens, as when the user runs /clear
// during a Forge restart and the agent keeps running in tmux. Reattachment
// keeps the runtime's start, so a report older than this daemon is stale.
// A nested agent that outlived the restart reports before its waiting
// parent, so only a conversation that starts takes a stale place. A
// conversation terminated by a signal holds the row until it reports again.
func TestAgentHooksJudgeSavedConversationsOnFreshEvidence(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	worktree := t.TempDir()
	require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
		ID: "workspace", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey: db.AdHocWorkspaceItemKey("work/fresh"), GitHeadRef: "work/fresh",
		WorkspaceBranch: "work/fresh", WorktreePath: worktree, Status: "ready",
	}))
	for _, key := range []string{"reattached", "terminated"} {
		require.NoError(database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
			WorkspaceID: "workspace", SessionKey: key, TargetKey: "worker",
			Label: "Worker", Kind: "agent", Scope: "session", TmuxSession: "forge-" + key,
		}))
	}
	activity := agentactivity.NewStore(t.TempDir())
	send := func(handler *Handler, key, sessionID string, hook agentactivity.HookEvent) {
		t.Helper()
		hook.SessionID = sessionID
		hook.CWD = worktree
		_, err := handler.receiveAgentHook(ctx, &receiveAgentHookInput{
			Agent: "claude", RuntimeSessionKey: key, Body: hook,
		})
		require.NoError(err)
	}
	saved := func(key string) db.RuntimeConversation {
		t.Helper()
		conversation, ok, err := database.RuntimeSessionConversation(ctx, key)
		require.NoError(err)
		require.True(ok)
		return db.RuntimeConversation{Agent: conversation.Agent, ID: conversation.ID, EndReason: conversation.EndReason}
	}

	first := New(Deps{DB: database, AgentActivity: activity})
	send(first, "reattached", "before-restart", agentactivity.HookEvent{HookEventName: "SessionStart", Source: "startup"})
	// Forge restarts and the runtime reattaches while a nested agent runs.
	restarted := New(Deps{DB: database, AgentActivity: activity})
	send(restarted, "reattached", "nested", agentactivity.HookEvent{HookEventName: "Stop"})
	assert.Equal("before-restart", saved("reattached").ID, "a nested agent's hook does not take a stale place")
	// A conversation the user started, such as after /clear, does.
	send(restarted, "reattached", "after-clear", agentactivity.HookEvent{HookEventName: "SessionStart", Source: "compact"})
	assert.Equal("after-clear", saved("reattached").ID, "a starting conversation takes a stale place")
	send(restarted, "reattached", "nested", agentactivity.HookEvent{HookEventName: "SessionStart", Source: "startup"})
	assert.Equal("after-clear", saved("reattached").ID, "a fresh report holds the row even against a start")

	send(restarted, "terminated", "parent", agentactivity.HookEvent{HookEventName: "SessionStart", Source: "startup"})
	send(restarted, "terminated", "parent", agentactivity.HookEvent{HookEventName: "SessionEnd", Reason: "other"})
	send(restarted, "terminated", "nested", agentactivity.HookEvent{HookEventName: "Stop"})
	assert.Equal(db.RuntimeConversation{Agent: "claude", ID: "parent", EndReason: "other"}, saved("terminated"),
		"a nested agent cannot replace a terminated parent")
	send(restarted, "terminated", "parent", agentactivity.HookEvent{HookEventName: "SessionStart", Source: "resume"})
	assert.Equal(db.RuntimeConversation{Agent: "claude", ID: "parent"}, saved("terminated"),
		"the resumed parent reports again")
}

// Recording a runtime imports a conversation its hooks reported before the
// row existed, but never over one the row already saves: after a reboot the
// only leftover report can be a nested agent's.
func TestRecordingARuntimeKeepsItsSavedConversation(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	worktree := t.TempDir()
	require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
		ID: "workspace", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey: db.AdHocWorkspaceItemKey("work/import"), GitHeadRef: "work/import",
		WorkspaceBranch: "work/import", WorktreePath: worktree, Status: "ready",
	}))
	require.NoError(database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
		WorkspaceID: "workspace", SessionKey: "terminal", TargetKey: "worker",
		Label: "Worker", Kind: "agent", Scope: "session", TmuxSession: "forge-terminal",
	}))
	_, err := database.RecordWorkspaceRuntimeConversation(ctx, "terminal", "claude", "parent")
	require.NoError(err)
	activity := agentactivity.NewStore(t.TempDir())
	require.NoError(activity.HandleEvent(t.Context(), "claude", &agentactivity.HookEvent{
		SessionID: "nested", CWD: worktree, HookEventName: "Stop",
	}, "terminal"))
	handler := New(Deps{DB: database, AgentActivity: activity})

	handler.importEarlyConversation(ctx, "workspace", "terminal")

	saved, ok, err := database.RuntimeSessionConversation(ctx, "terminal")
	require.NoError(err)
	require.True(ok)
	require.Equal("parent", saved.ID)
}

// Recording a runtime imports an early report only when one conversation
// reported: with several, a nested agent reported too, and nothing tells
// which is the terminal's own.
func TestRecordingARuntimeImportsOnlyAnUnambiguousConversation(t *testing.T) {
	t.Parallel()
	for name, sessionIDs := range map[string][]string{
		"one conversation":  {"parent"},
		"two conversations": {"parent", "nested"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			ctx := t.Context()
			database := dbtest.Open(t)
			worktree := t.TempDir()
			require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
				ID: "workspace", Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
				ItemKey: db.AdHocWorkspaceItemKey("work/early"), GitHeadRef: "work/early",
				WorkspaceBranch: "work/early", WorktreePath: worktree, Status: "ready",
			}))
			require.NoError(database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
				WorkspaceID: "workspace", SessionKey: "terminal", TargetKey: "worker",
				Label: "Worker", Kind: "agent", Scope: "session", TmuxSession: "forge-terminal",
			}))
			activity := agentactivity.NewStore(t.TempDir())
			for _, sessionID := range sessionIDs {
				require.NoError(activity.HandleEvent(t.Context(), "claude", &agentactivity.HookEvent{
					SessionID: sessionID, CWD: worktree, HookEventName: "SessionStart", Source: "startup",
				}, "terminal"))
			}
			handler := New(Deps{DB: database, AgentActivity: activity})

			handler.importEarlyConversation(ctx, "workspace", "terminal")

			saved, ok, err := database.RuntimeSessionConversation(ctx, "terminal")
			require.NoError(err)
			require.True(ok)
			if len(sessionIDs) == 1 {
				require.Equal("parent", saved.ID)
				return
			}
			require.Empty(saved.ID, "an ambiguous import waits for the next hook")
		})
	}
}

func TestReceiveAgentHookReturnsClaudeContextFromSubfolder(t *testing.T) {
	t.Parallel()
	repo := gitfixture.NewRepository(t, false)
	subfolder := filepath.Join(repo.Dir, "frontend")
	require.NoError(t, os.Mkdir(subfolder, 0o755))

	for _, runtimeKey := range []string{"runtime-1", ""} {
		name := "launched"
		if runtimeKey == "" {
			name = "external"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			ctx := t.Context()
			database := dbtest.Open(t)
			_, err := reposeed.Seed(ctx, database, db.RepoIdentity{
				Platform: "github", PlatformHost: "github.com",
				Owner: "acme", Name: "widget",
			})
			require.NoError(err)
			require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
				ID: "ws-sub", Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeIssue,
				ItemNumber: 77, GitHeadRef: "kenn-forge/issue-77",
				WorkspaceBranch: "kenn-forge/issue-77", WorktreePath: repo.Dir,
				TmuxSession: "kenn-forge-ws-sub", Status: "ready",
			}))
			require.NoError(database.PutWorkspaceLaunchSpec(
				ctx, "ws-sub", workspaceLaunchSpecForRequest(
					providerplane.WorkspaceLaunchRequest{
						Repository: providerplane.RepositoryRoute{
							Provider: "github", PlatformHost: "github.com",
							Owner: "acme", Name: "widget",
						},
						ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 77,
						ItemKey: "77", GitHeadRef: "kenn-forge/issue-77",
					},
					time.Now().UTC(),
				),
			))
			handler := New(Deps{
				DB:            database,
				Workspaces:    workspacetest.NewManager(t, database, t.TempDir()),
				AgentActivity: agentactivity.NewStore(t.TempDir()),
			})

			res, err := handler.receiveAgentHook(ctx, &receiveAgentHookInput{
				Agent: "claude", RuntimeSessionKey: runtimeKey,
				Body: agentactivity.HookEvent{
					SessionID: "chat-sub", CWD: subfolder,
					HookEventName: "SessionStart", Source: "startup",
				},
			})
			require.NoError(err)
			require.NotNil(res.Body.HookOutput)
			assert.Equal("SessionStart", res.Body.HookOutput.HookSpecificOutput.HookEventName)
			assert.Contains(res.Body.HookOutput.HookSpecificOutput.AdditionalContext, "Workspace ID: ws-sub")
			assert.Contains(res.Body.HookOutput.HookSpecificOutput.AdditionalContext, "Issue: #77")
		})
	}

	assert.True(t, hookShowsPrompt(agentactivity.HookEvent{
		HookEventName: "Notification", NotificationType: "elicitation_url_dialog",
	}))
}
