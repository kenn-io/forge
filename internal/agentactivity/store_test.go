package agentactivity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreTracksHookLifecycleByRuntimeSession(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	root := t.TempDir()
	workspace := t.TempDir()
	store := NewStore(root)
	now := time.Date(2026, 7, 26, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "UserPromptSubmit",
	})
	snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime-a"})
	require.True(ok)
	assert.Equal(StateWorking, snapshot.State)
	assert.Equal(now, snapshot.UpdatedAt)

	now = now.Add(time.Minute)
	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "PreToolUse", "tool_name": "request_user_input",
	})
	snapshot, ok = store.SnapshotForWorkspace(workspace, []string{"runtime-a"})
	require.True(ok)
	assert.Equal(StateInput, snapshot.State)

	for _, tc := range []struct {
		name       string
		background []any
		crons      []any
		pending    bool
		state      State
	}{
		{name: "background task", background: []any{map[string]any{"id": "task-1", "type": "shell", "status": "running"}}, pending: true, state: StateWaiting},
		{name: "scheduled wakeup", crons: []any{map[string]any{"id": "cron-1", "schedule": "* * * * *", "recurring": true}}, pending: true, state: StateWaiting},
		{name: "empty arrays", background: []any{}, crons: []any{}, state: StateDone},
		{name: "absent arrays", state: StateDone},
	} {
		hook := map[string]any{"session_id": "agent-a", "cwd": workspace, "hook_event_name": "Stop"}
		if tc.background != nil {
			hook["background_tasks"] = tc.background
		}
		if tc.crons != nil {
			hook["session_crons"] = tc.crons
		}
		reportHook(t, store, "runtime-a", hook)
		snapshot, ok = store.SnapshotForWorkspace(workspace, []string{"runtime-a"})
		require.True(ok)
		assert.Equal(tc.state, snapshot.State, tc.name)
		reports := store.LiveReportsForWorkspace(workspace, []string{"runtime-a"})
		require.Len(reports, 1)
		assert.Equal(tc.pending, reports[0].PendingWork, tc.name)
		reportHook(t, store, "runtime-a", map[string]any{
			"session_id": "agent-a", "cwd": workspace,
			"hook_event_name": "Notification", "notification_type": "idle_prompt",
		})
		reports = store.LiveReportsForWorkspace(workspace, []string{"runtime-a"})
		require.Len(reports, 1)
		assert.Equal(tc.state, reports[0].State, tc.name+" after idle prompt")
		assert.Equal(tc.pending, reports[0].PendingWork, tc.name+" after idle prompt")
		reportHook(t, store, "runtime-a", map[string]any{
			"session_id": "agent-a", "cwd": workspace,
			"hook_event_name": "UserPromptSubmit",
		})
		reports = store.LiveReportsForWorkspace(workspace, []string{"runtime-a"})
		require.Len(reports, 1)
		assert.Equal(tc.pending, reports[0].PendingWork, tc.name+" after new prompt")
		reportHook(t, store, "runtime-a", map[string]any{
			"session_id": "agent-a", "cwd": workspace,
			"hook_event_name": "PermissionRequest",
		})
		reports = store.LiveReportsForWorkspace(workspace, []string{"runtime-a"})
		require.Len(reports, 1)
		assert.Equal(StateApproval, reports[0].State, tc.name)
		assert.Equal(tc.pending, reports[0].PendingWork, tc.name+" while awaiting approval")
	}

	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "SessionEnd",
	})
	_, ok = store.SnapshotForWorkspace(workspace, []string{"runtime-a"})
	assert.False(ok)
}

func TestStoreAggregatesOnlyLiveWorkspaceSessions(t *testing.T) {
	store := NewStore(t.TempDir())
	workspace := t.TempDir()
	reportHook(t, store, "runtime-stale", map[string]any{
		"session_id": "agent-stale", "cwd": workspace,
		"hook_event_name": "PermissionRequest",
	})
	reportHook(t, store, "runtime-live", map[string]any{
		"session_id": "agent-live", "cwd": workspace,
		"hook_event_name": "UserPromptSubmit",
	})

	snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime-live"})
	require.True(t, ok)
	assert.Equal(t, StateWorking, snapshot.State)
}

func TestStoreMatchesWorkspaceReachedThroughSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	require := require.New(t)
	workspace := t.TempDir()
	workspaceLink := filepath.Join(t.TempDir(), "workspace-link")
	require.NoError(os.Symlink(workspace, workspaceLink))
	store := NewStore(t.TempDir())
	reportHook(t, store, "runtime-live", map[string]any{
		"session_id": "agent-live", "cwd": workspaceLink,
		"hook_event_name": "UserPromptSubmit",
	})

	snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime-live"})
	require.True(ok)
	assert.Equal(t, StateWorking, snapshot.State)
}

func TestStoreKeepsReportsUntilTheSessionIsTornDown(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	root := t.TempDir()
	workspace := t.TempDir()
	store := NewStore(root)
	now := time.Date(2026, 7, 27, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	reportHook(t, store, "runtime-quiet", map[string]any{
		"session_id": "agent-quiet", "cwd": workspace,
		"hook_event_name": "UserPromptSubmit",
	})
	// A launched agent may go hours without a lifecycle event while it works;
	// its hook state must not lapse to weaker signals on a timer.
	now = now.Add(6 * time.Hour)

	snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime-quiet"})
	require.True(ok)
	assert.Equal(StateWorking, snapshot.State)

	require.NoError(store.RemoveRuntimeSession("runtime-quiet"))
	_, ok = store.SnapshotForWorkspace(workspace, []string{"runtime-quiet"})
	assert.False(ok)
	entries, err := os.ReadDir(root)
	require.NoError(err)
	assert.Empty(entries)
}

func TestStoreCacheObservesReportsWrittenByAnotherProcess(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	workspace := t.TempDir()
	reader := NewStore(root)
	writer := NewStore(root)

	reportHook(t, writer, "runtime-live", map[string]any{
		"session_id": "agent-live", "cwd": workspace,
		"hook_event_name": "UserPromptSubmit",
	})
	snapshot, ok := reader.SnapshotForWorkspace(workspace, []string{"runtime-live"})
	require.True(ok)
	require.Equal(StateWorking, snapshot.State)
	dirInfo, err := os.Stat(root)
	require.NoError(err)

	reportHook(t, writer, "runtime-live", map[string]any{
		"session_id": "agent-live", "cwd": workspace,
		"hook_event_name": "PermissionRequest",
	})
	require.NoError(os.Chtimes(root, dirInfo.ModTime(), dirInfo.ModTime()))
	snapshot, ok = reader.SnapshotForWorkspace(workspace, []string{"runtime-live"})
	require.True(ok)
	require.Equal(StateApproval, snapshot.State)
}

func TestHandleEventRecordsWorkingState(t *testing.T) {
	t.Parallel()
	store := NewStore(t.TempDir())
	worktree := t.TempDir()

	require.NoError(t, store.HandleEvent(t.Context(), "codex", &HookEvent{
		SessionID:     "agent-1",
		CWD:           worktree,
		HookEventName: "UserPromptSubmit",
	}, "runtime-1"))

	snapshot, ok := store.SnapshotForWorkspace(worktree, []string{"runtime-1"})
	require.True(t, ok)
	assert.Equal(t, StateWorking, snapshot.State)
}

func TestStoreKeysReportsByAgentAndCodingSession(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		firstAgent, secondAgent string
		firstKey, secondKey     string
	}{
		{"agent", "codex", "claude", "shared-runtime", "shared-runtime"},
		{"runtime", "opencode", "opencode", "runtime-a", "runtime-b"},
	} {
		for _, source := range []string{"hook", "record"} {
			t.Run(tc.name+"/"+source, func(t *testing.T) {
				assert := assert.New(t)
				require := require.New(t)
				workspace := t.TempDir()
				store := NewStore(t.TempDir())
				now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
				store.now = func() time.Time { return now }
				recordDone := func(agent, key string) {
					if source == "record" {
						require.NoError(store.Record(agent, "shared-session", key, workspace, StateDone))
						return
					}
					require.NoError(store.HandleEvent(t.Context(), agent, &HookEvent{
						SessionID: "shared-session", CWD: workspace, HookEventName: "Stop",
					}, key))
				}

				recordDone(tc.firstAgent, tc.firstKey)
				firstCompletion := now
				now = now.Add(time.Minute)
				recordDone(tc.secondAgent, tc.secondKey)
				secondCompletion := now
				now = now.Add(time.Minute)
				recordDone(tc.firstAgent, tc.firstKey)

				liveKeys := []string{tc.firstKey, tc.secondKey}
				reports := store.LiveReportsForWorkspace(workspace, liveKeys)
				require.Len(reports, 2)
				assert.Equal(tc.secondAgent, reports[0].Agent)
				assert.Equal(tc.secondKey, reports[0].RuntimeSessionKey)
				assert.Equal(StateDone, reports[0].State)
				assert.Equal(secondCompletion, reports[0].UpdatedAt)
				assert.Equal(tc.firstAgent, reports[1].Agent)
				assert.Equal(tc.firstKey, reports[1].RuntimeSessionKey)
				assert.Equal(StateDone, reports[1].State)
				assert.Equal(firstCompletion, reports[1].UpdatedAt)

				if source == "hook" {
					survivor := reports[0]
					reportAgentHook(t, store, tc.firstAgent, tc.firstKey, map[string]any{
						"session_id": "shared-session", "cwd": workspace,
						"hook_event_name": "SessionEnd",
					})
					reports = store.LiveReportsForWorkspace(workspace, liveKeys)
					require.Len(reports, 1)
					assert.Equal(survivor, reports[0])
				}
			})
		}
	}
}

func TestStoreLiveReportsExcludeWrongWorkspaceDeadAndNestedSessions(t *testing.T) {
	assert := assert.New(t)
	workspace := t.TempDir()
	otherWorkspace := t.TempDir()
	store := NewStore(t.TempDir())

	reportAgentHook(t, store, "codex", "runtime-live", map[string]any{
		"session_id": "live", "cwd": workspace,
		"hook_event_name": "Interrupt",
	})
	reportAgentHook(t, store, "codex", "runtime-dead", map[string]any{
		"session_id": "dead", "cwd": workspace,
		"hook_event_name": "UserPromptSubmit",
	})
	reportAgentHook(t, store, "codex", "runtime-wrong-cwd", map[string]any{
		"session_id": "wrong-cwd", "cwd": otherWorkspace,
		"hook_event_name": "UserPromptSubmit",
	})
	reportAgentHook(t, store, "codex", "runtime-nested", map[string]any{
		"session_id": "nested", "agent_id": "child", "cwd": workspace,
		"hook_event_name": "UserPromptSubmit",
	})

	reports := store.LiveReportsForWorkspace(workspace, []string{
		"runtime-live", "runtime-wrong-cwd", "runtime-nested",
	})
	require.Len(t, reports, 1)
	assert.Equal("live", reports[0].SessionID)
	assert.Equal(StateDone, reports[0].State)
}

// A denied command sends no result, so the subagent's next tool call is the
// first sign its prompt was answered.
func TestStoreSubagentNextToolEventEndsItsApproval(t *testing.T) {
	t.Parallel()
	for _, result := range []string{"PostToolUse", "PostToolUseFailure", "PreToolUse"} {
		t.Run(result, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			store := NewStore(t.TempDir())
			workspace := t.TempDir()
			subagentDir := t.TempDir()
			report := func(input map[string]any) State {
				input["session_id"] = "chat"
				if input["cwd"] == nil {
					input["cwd"] = workspace
				}
				reportAgentHook(t, store, "claude", "runtime", input)
				snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime"})
				require.True(ok)
				return snapshot.State
			}

			report(map[string]any{"hook_event_name": "UserPromptSubmit"})
			assert.Equal(StateApproval, report(map[string]any{
				"hook_event_name": "PermissionRequest", "agent_id": "a", "cwd": subagentDir,
			}))
			report(map[string]any{"hook_event_name": "Stop", "background_tasks": []any{map[string]any{"id": "a", "type": "subagent", "status": "running"}}})
			assert.Equal(StateApproval, report(map[string]any{
				"hook_event_name": "Notification", "notification_type": "permission_prompt",
			}))
			// The main agent's turn is still over.
			assert.Equal(StateWaiting, report(map[string]any{
				"hook_event_name": result, "agent_id": "a", "cwd": subagentDir,
			}))
			assert.Equal(StateWaiting, report(map[string]any{
				"hook_event_name": "Notification", "notification_type": "idle_prompt",
			}))
		})
	}
}

func TestStoreSubagentResultKeepsAnotherAgentsApproval(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	store := NewStore(t.TempDir())
	workspace := t.TempDir()
	report := func(event, agentID string) State {
		reportAgentHook(t, store, "claude", "runtime", map[string]any{
			"session_id": "chat", "cwd": workspace,
			"hook_event_name": event, "agent_id": agentID,
			"notification_type": "permission_prompt",
		})
		snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime"})
		require.True(ok)
		return snapshot.State
	}

	report("UserPromptSubmit", "")
	report("PermissionRequest", "a")
	report("PermissionRequest", "b")
	assert.Equal(StateApproval, report("PreToolUse", "a"))
	assert.Equal(StateApproval, report("PostToolUse", "a"))
	assert.Equal(StateWorking, report("PostToolUse", "b"))

	// The later prompt is answered first.
	report("PermissionRequest", "a")
	report("PermissionRequest", "b")
	assert.Equal(StateApproval, report("PostToolUse", "b"))
	assert.Equal(StateWorking, report("PostToolUse", "a"))

	// A turn that ends with nothing running drops a denied prompt.
	report("PermissionRequest", "a")
	report("Stop", "")
	report("PermissionRequest", "b")
	assert.Equal(StateWorking, report("PostToolUse", "b"))

	report("PermissionRequest", "a")
	report("PermissionRequest", "")
	assert.Equal(StateApproval, report("PostToolUse", "a"))

	// A subagent's prompt doesn't take over the main agent's open one.
	report("PermissionRequest", "b")
	assert.Equal(StateApproval, report("PostToolUse", "b"))
}

// A main-agent question returns once a subagent's prompt is answered, and a
// subagent's own question leaves its denied prompt tracked.
func TestStoreSubagentKeepsQuestionsOpen(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	store := NewStore(t.TempDir())
	workspace := t.TempDir()
	report := func(event, agentID, tool string) State {
		reportAgentHook(t, store, "claude", "runtime", map[string]any{
			"session_id": "chat", "cwd": workspace,
			"hook_event_name": event, "agent_id": agentID, "tool_name": tool,
			"notification_type": "permission_prompt",
		})
		snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime"})
		require.True(ok)
		return snapshot.State
	}

	report("UserPromptSubmit", "", "")
	report("PermissionRequest", "a", "Bash")
	assert.Equal(StateApproval, report("PreToolUse", "a", "AskUserQuestion"))
	assert.Equal(StateWorking, report("PostToolUse", "a", "AskUserQuestion"))

	report("PreToolUse", "", "AskUserQuestion")
	assert.Equal(StateApproval, report("PermissionRequest", "a", "Bash"))
	assert.Equal(StateInput, report("PostToolUse", "a", "Bash"))

	report("UserPromptSubmit", "", "")
	report("PermissionRequest", "a", "Bash")
	assert.Equal(StateApproval, report("PreToolUse", "", "AskUserQuestion"))
	assert.Equal(StateInput, report("PostToolUse", "a", "Bash"))
}

// A result answers only the prompt for its own call, so the subagent's other
// calls can finish while one still waits.
func TestStoreSubagentResultAnswersOnlyItsOwnPrompt(t *testing.T) {
	t.Parallel()
	for name, started := range map[string][]string{
		"one of two calls waits":   {"PreToolUse first", "PreToolUse second", "PermissionRequest second"},
		"both calls ask to be run": {"PermissionRequest first", "PermissionRequest second"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			store := NewStore(t.TempDir())
			workspace := t.TempDir()
			report := func(step string) State {
				event, command, _ := strings.Cut(step, " ")
				input := map[string]any{"command": command}
				if event == "PermissionRequest" {
					// Codex explains its request only on the prompt.
					input["description"] = "needs network access"
				}
				reportAgentHook(t, store, "claude", "runtime", map[string]any{
					"session_id": "chat", "cwd": workspace, "hook_event_name": event,
					"agent_id": "a", "tool_name": "Bash", "tool_input": input,
				})
				snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime"})
				require.True(ok)
				return snapshot.State
			}

			reportAgentHook(t, store, "claude", "runtime", map[string]any{
				"session_id": "chat", "cwd": workspace, "hook_event_name": "UserPromptSubmit",
			})
			for _, step := range started {
				report(step)
			}
			assert.Equal(StateApproval, report("PostToolUse first"))
			assert.Equal(StateWorking, report("PostToolUse second"))
		})
	}
}

// A prompt raised and answered after the main agent's turn ended leaves the
// session waiting on its background work, not working.
func TestStoreSubagentResultRestoresWaiting(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	store := NewStore(t.TempDir())
	workspace := t.TempDir()
	report := func(input map[string]any) State {
		input["session_id"], input["cwd"] = "chat", workspace
		reportAgentHook(t, store, "claude", "runtime", input)
		snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime"})
		require.True(ok)
		return snapshot.State
	}

	report(map[string]any{"hook_event_name": "UserPromptSubmit"})
	report(map[string]any{"hook_event_name": "Stop", "background_tasks": []any{map[string]any{"id": "a"}}})
	report(map[string]any{"hook_event_name": "PermissionRequest", "agent_id": "a"})
	report(map[string]any{"hook_event_name": "Notification", "notification_type": "permission_prompt"})
	assert.Equal(StateWaiting, report(map[string]any{"hook_event_name": "PostToolUse", "agent_id": "a"}))
	assert.Equal(StateWaiting, report(map[string]any{"hook_event_name": "Notification", "notification_type": "idle_prompt"}))
}

// A subagent's open prompt stays on show whatever the main agent does next.
func TestStoreMainAgentEventsKeepSubagentApproval(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	store := NewStore(t.TempDir())
	workspace := t.TempDir()
	report := func(input map[string]any) State {
		input["session_id"], input["cwd"] = "chat", workspace
		reportAgentHook(t, store, "claude", "runtime", input)
		snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime"})
		require.True(ok)
		return snapshot.State
	}

	report(map[string]any{"hook_event_name": "UserPromptSubmit"})
	report(map[string]any{"hook_event_name": "PermissionRequest", "agent_id": "a"})
	for _, event := range []string{"PreToolUse", "PostToolUse", "UserPromptSubmit"} {
		assert.Equal(StateApproval, report(map[string]any{"hook_event_name": event}), event)
	}
	assert.Equal(StateApproval, report(map[string]any{"hook_event_name": "Stop", "background_tasks": []any{map[string]any{"id": "a"}}}))
	assert.Equal(StateWaiting, report(map[string]any{"hook_event_name": "PostToolUse", "agent_id": "a"}))

	// A resumed session has no subagent left to answer.
	report(map[string]any{"hook_event_name": "PermissionRequest", "agent_id": "a"})
	assert.Equal(StateIdle, report(map[string]any{"hook_event_name": "SessionStart", "source": "resume"}))
}

// Each permission request stays open until its own call is answered.
func TestStoreKeepsEveryOpenPermissionRequest(t *testing.T) {
	t.Parallel()
	// Each call is the command it runs, then the subagent's ID if it has one.
	for name, calls := range map[string][2]string{
		"main agent asks first": {"lint", "fetch a"},
		"subagent asks first":   {"fetch a", "lint"},
		"main agent asks twice": {"lint", "fetch"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			store := NewStore(t.TempDir())
			workspace := t.TempDir()
			report := func(event, call string) State {
				command, agentID, _ := strings.Cut(call, " ")
				reportAgentHook(t, store, "claude", "runtime", map[string]any{
					"session_id": "chat", "cwd": workspace, "hook_event_name": event,
					"tool_name": "Bash", "tool_input": map[string]any{"command": command}, "agent_id": agentID,
				})
				snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime"})
				require.True(ok)
				return snapshot.State
			}

			report("UserPromptSubmit", "")
			report("PermissionRequest", calls[0])
			report("PermissionRequest", calls[1])
			// The main agent's call finishes first, whoever asked first.
			first, second := calls[0], calls[1]
			if strings.HasSuffix(first, " a") {
				first, second = second, first
			}
			assert.Equal(StateApproval, report("PostToolUse", first))
			assert.Equal(StateWorking, report("PostToolUse", second))
		})
	}
}

func TestStoreRemovesZeroLengthReportsDuringScan(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	store := NewStore(t.TempDir())
	cwd := t.TempDir()
	require.NoError(store.Record("claude", "live", "runtime", cwd, StateWorking))
	reports := store.LiveReportsForWorkspace(cwd, []string{"runtime"})
	require.Len(reports, 1)
	cached := &store.cacheReports[0]
	path := store.reportPath("claude", "chat", "runtime")
	require.NoError(os.WriteFile(path, nil, 0o600))
	assert.Equal(reports, store.LiveReportsForWorkspace(cwd, []string{"runtime"}))
	assert.NoFileExists(path)
	assert.Same(cached, &store.cacheReports[0], "an empty report must not invalidate the cached live reports")
	require.NoError(store.Record("claude", "chat", "runtime", cwd, StateDone))
	require.Len(store.LiveReportsForWorkspace(cwd, []string{"runtime"}), 2)
	require.NoError(os.Truncate(path, 0))
	assert.Equal(reports, store.LiveReportsForWorkspace(cwd, []string{"runtime"}))
	assert.NoFileExists(path)
	store = NewStore(store.root)
	require.NoError(os.WriteFile(path, nil, 0o600))
	assert.Equal(reports, store.LiveReportsForWorkspace(cwd, []string{"runtime"}))
	assert.NoFileExists(path)
}

func TestStoreRemovesLegacyAgentlessReportsDuringScan(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	root := t.TempDir()
	workspace := t.TempDir()
	legacyPath := filepath.Join(root, "legacy.json")
	require.NoError(os.WriteFile(legacyPath, fmt.Appendf(nil,
		`{"session_id":"legacy","runtime_session_key":"runtime-legacy","cwd":%q,"state":"working","updated_at":"2026-08-07T12:00:00Z"}`,
		workspace,
	), 0o600))
	store := NewStore(root)
	store.now = func() time.Time {
		return time.Date(2026, 8, 7, 12, 1, 0, 0, time.UTC)
	}

	assert.Empty(store.LiveReportsForWorkspace(workspace, []string{"runtime-legacy"}))
	_, err := os.Stat(legacyPath)
	require.ErrorIs(err, os.ErrNotExist)
}

func TestStoreReadsReportsSavedBeforePerTerminalNames(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	root := t.TempDir()
	workspace := t.TempDir()
	sum := sha256.Sum256([]byte("claude\x00shared"))
	legacy := filepath.Join(root, hex.EncodeToString(sum[:])+".json")
	writeLegacy := func(state, updated string) {
		require.NoError(os.WriteFile(legacy, fmt.Appendf(nil,
			`{"agent":"claude","session_id":"shared","runtime_session_key":"runtime-a","cwd":%q,"state":%q,"updated_at":%q}`,
			workspace, state, updated,
		), 0o600))
	}
	s := NewStore(root)
	s.now = func() time.Time { return time.Date(2026, 8, 7, 12, 5, 0, 0, time.UTC) }
	state := func() State {
		reports := s.LiveReportsForWorkspace(workspace, []string{"runtime-a"})
		require.Len(reports, 1)
		return reports[0].State
	}

	writeLegacy("approval", "2026-08-07T12:00:00Z")
	assert.Equal(StateApproval, state())

	require.NoError(s.Record("claude", "shared", "runtime-a", workspace, StateDone))
	assert.Equal(StateDone, state())

	// An agent started before the upgrade still writes the old name.
	writeLegacy("approval", "2026-08-07T12:10:00Z")
	assert.Equal(StateApproval, state())

	// Claude Code's idle_prompt leaves a pending approval saved under the old name alone.
	reportAgentHook(t, s, "claude", "runtime-a", map[string]any{
		"session_id": "shared", "cwd": workspace,
		"hook_event_name": "Notification", "notification_type": "idle_prompt",
	})
	assert.Equal(StateApproval, state())

	writeLegacy("done", "2026-08-07T12:20:00Z")
	s.now = func() time.Time { return time.Date(2026, 8, 7, 12, 30, 0, 0, time.UTC) }
	require.NoError(s.Record("claude", "shared", "runtime-a", workspace, StateDone))
	reports := s.LiveReportsForWorkspace(workspace, []string{"runtime-a"})
	require.Len(reports, 1)
	assert.Equal(time.Date(2026, 8, 7, 12, 20, 0, 0, time.UTC), reports[0].UpdatedAt)

	require.NoError(s.Remove("claude", "shared", "runtime-a"))
	entries, err := os.ReadDir(root)
	require.NoError(err)
	assert.Empty(entries)
}

func TestStoreSessionEndWithInvalidLegacyReport(t *testing.T) {
	t.Parallel()
	for _, content := range []string{"", "corrupt", "{}", `{"state":"unknown"}`} {
		t.Run(content, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			store := NewStore(t.TempDir())
			cwd := t.TempDir()
			legacy := store.legacyReportPath("claude", "chat")
			require.NoError(t, os.WriteFile(legacy, []byte(content), 0o600))
			require.NoError(t, store.Record("claude", "chat", "runtime", cwd, StateDone))
			assert.NoError(store.HandleEvent(t.Context(), "claude", &HookEvent{SessionID: "chat", HookEventName: "SessionEnd"}, "runtime"))
			assert.NoFileExists(store.reportPath("claude", "chat", "runtime"))
			if content == "" {
				assert.NoFileExists(legacy)
			} else {
				data, err := os.ReadFile(legacy)
				require.NoError(t, err)
				assert.Equal(content, string(data))
			}
			assert.Empty(store.LiveReportsForWorkspace(cwd, []string{"runtime"}))
		})
	}
}

func reportHook(t *testing.T, store *Store, runtimeKey string, input map[string]any) {
	t.Helper()
	reportAgentHook(t, store, "codex", runtimeKey, input)
}

func reportAgentHook(
	t *testing.T,
	store *Store,
	agent string,
	runtimeKey string,
	input map[string]any,
) {
	t.Helper()
	data, err := json.Marshal(input)
	require.NoError(t, err)
	require.NoError(t, store.HandleHook(t.Context(), agent, strings.NewReader(string(data)), runtimeKey))
}

func TestStoreTreatsIdlePromptAsDone(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	store := NewStore(t.TempDir())
	workspace := t.TempDir()

	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "Stop",
	})
	// Claude Code raises idle_prompt roughly a minute after Stop when the
	// turn ended with nothing pending; it must not turn done into input.
	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "Notification", "notification_type": "idle_prompt",
	})
	snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime-a"})
	require.True(ok)
	assert.Equal(StateDone, snapshot.State)

	// A real question for the user still surfaces as input.
	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "Notification", "notification_type": "elicitation_dialog",
	})
	snapshot, ok = store.SnapshotForWorkspace(workspace, []string{"runtime-a"})
	require.True(ok)
	assert.Equal(StateInput, snapshot.State)
}

func TestStoreKeepsDoneTimestampAcrossIdlePrompt(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	store := NewStore(t.TempDir())
	workspace := t.TempDir()
	now := time.Date(2026, 7, 27, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "Stop",
	})
	stoppedAt := now
	now = now.Add(time.Minute)
	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "Notification", "notification_type": "idle_prompt",
	})

	// The sidebar acknowledges a completion by its timestamp; a later
	// idle_prompt must not mint a new one.
	snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime-a"})
	require.True(ok)
	assert.Equal(StateDone, snapshot.State)
	assert.Equal(stoppedAt, snapshot.UpdatedAt)

	// A new turn resets the clock as before.
	now = now.Add(time.Minute)
	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "UserPromptSubmit",
	})
	now = now.Add(time.Minute)
	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "Stop",
	})
	snapshot, ok = store.SnapshotForWorkspace(workspace, []string{"runtime-a"})
	require.True(ok)
	assert.Equal(StateDone, snapshot.State)
	assert.Equal(now, snapshot.UpdatedAt)
}

func TestStoreIdlePromptKeepsPendingInputAndApproval(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	store := NewStore(t.TempDir())
	workspace := t.TempDir()

	for _, tc := range []struct {
		name  string
		event map[string]any
		want  State
	}{
		{"question", map[string]any{"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion"}, StateInput},
		{"permission", map[string]any{"hook_event_name": "PermissionRequest"}, StateApproval},
	} {
		event := map[string]any{"session_id": "agent-" + tc.name, "cwd": workspace}
		maps.Copy(event, tc.event)
		reportHook(t, store, "runtime-"+tc.name, event)
		// Claude Code raises idle_prompt after a minute of waiting for an
		// answer; the question is still pending.
		reportHook(t, store, "runtime-"+tc.name, map[string]any{
			"session_id": "agent-" + tc.name, "cwd": workspace,
			"hook_event_name": "Notification", "notification_type": "idle_prompt",
		})
		snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"runtime-" + tc.name})
		require.True(ok, tc.name)
		assert.Equal(tc.want, snapshot.State, tc.name)
	}
}

func TestStoreIdlePromptDoesNotFinishAnUnpromptedSession(t *testing.T) {
	t.Parallel()
	store := NewStore(t.TempDir())
	workspace := t.TempDir()
	idlePrompt := map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "Notification", "notification_type": "idle_prompt",
	}

	// With no recorded turn there is nothing to call done.
	reportHook(t, store, "runtime-a", idlePrompt)
	assert.Empty(t, store.LiveReportsForWorkspace(workspace, []string{"runtime-a"}))

	reportHook(t, store, "runtime-a", map[string]any{
		"session_id": "agent-a", "cwd": workspace,
		"hook_event_name": "SessionStart", "source": "startup",
	})
	reportHook(t, store, "runtime-a", idlePrompt)
	reports := store.LiveReportsForWorkspace(workspace, []string{"runtime-a"})
	require.Len(t, reports, 1)
	assert.Equal(t, StateIdle, reports[0].State, "a session never prompted stays idle")
	assert.False(t, reports[0].Continued)
}

func TestSnapshotRanksWaitingBetweenWorkingAndDone(t *testing.T) {
	store := NewStore(t.TempDir())
	workspace := t.TempDir()
	stop := func(runtime string, background []any) {
		reportHook(t, store, runtime, map[string]any{
			"session_id": "agent-" + runtime, "cwd": workspace,
			"hook_event_name": "Stop", "background_tasks": background,
		})
	}
	stop("waiting", []any{map[string]any{"id": "task-1"}})
	stop("done", nil)
	snapshot, ok := store.SnapshotForWorkspace(workspace, []string{"waiting", "done"})
	require.True(t, ok)
	assert.Equal(t, StateWaiting, snapshot.State, "a session still waiting on its own work outranks a finished one")

	reportHook(t, store, "working", map[string]any{
		"session_id": "agent-working", "cwd": workspace, "hook_event_name": "UserPromptSubmit",
	})
	snapshot, ok = store.SnapshotForWorkspace(workspace, []string{"waiting", "done", "working"})
	require.True(t, ok)
	assert.Equal(t, StateWorking, snapshot.State, "a running turn outranks a session waiting on background work")
}

func TestStoreConcurrentEventCannotOverwriteStopPendingWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewStore(t.TempDir())
		workspace := t.TempDir()
		reportHook(t, store, "runtime-a", map[string]any{
			"session_id": "agent-a", "cwd": workspace, "hook_event_name": "UserPromptSubmit",
		})

		// The next report blocks between reading the saved report and writing
		// its own, until released.
		release := make(chan struct{})
		var calls atomic.Int32
		store.now = func() time.Time {
			if calls.Add(1) == 1 {
				<-release
			}
			return time.Now()
		}
		notified := make(chan error, 1)
		go func() {
			notified <- store.HandleEvent(t.Context(), "codex", &HookEvent{
				SessionID: "agent-a", CWD: workspace,
				HookEventName: "Notification", NotificationType: "permission_prompt",
			}, "runtime-a")
		}()
		synctest.Wait()
		stopped := make(chan error, 1)
		go func() {
			stopped <- store.HandleEvent(t.Context(), "codex", &HookEvent{
				SessionID: "agent-a", CWD: workspace, HookEventName: "Stop",
				BackgroundTasks: []any{map[string]any{"id": "task-1"}},
			}, "runtime-a")
		}()
		// Unserialized, Stop finishes here and the notification then overwrites it.
		synctest.Wait()
		close(release)
		require.NoError(t, <-notified)
		require.NoError(t, <-stopped)

		reports := store.LiveReportsForWorkspace(workspace, []string{"runtime-a"})
		require.Len(t, reports, 1)
		assert.Equal(t, StateWaiting, reports[0].State)
		assert.True(t, reports[0].PendingWork, "Stop's pending work must survive a concurrent notification")
	})
}

func TestStoreRetainRuntimeSessionsRemovesOthers(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	root := t.TempDir()
	store := NewStore(root)
	workspace := t.TempDir()
	for _, key := range []string{"runtime-a", "runtime-b"} {
		reportHook(t, store, key, map[string]any{
			"session_id": "agent-" + key, "cwd": workspace,
			"hook_event_name": "UserPromptSubmit",
		})
	}

	require.NoError(store.RetainRuntimeSessions(map[string]struct{}{"runtime-a": {}}))

	entries, err := os.ReadDir(root)
	require.NoError(err)
	assert.Len(entries, 1)
	_, ok := store.SnapshotForWorkspace(workspace, []string{"runtime-a"})
	assert.True(ok)
	_, ok = store.SnapshotForWorkspace(workspace, []string{"runtime-b"})
	assert.False(ok, "the report of a runtime not in the keep set is removed")
}

func TestRecordKeepsFirstCompletionAndRemovesSession(t *testing.T) {
	store := NewStore(t.TempDir())
	cwd := t.TempDir()
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	require.NoError(t, store.Record("acp", "chat", "runtime", cwd, StateDone))
	now = now.Add(time.Minute)
	require.NoError(t, store.Record("acp", "chat", "runtime", cwd, StateDone))
	reports := store.LiveReportsForWorkspace(cwd, []string{"runtime"})
	require.Len(t, reports, 1)
	assert.Equal(t, time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC), reports[0].UpdatedAt)

	require.NoError(t, store.Record("acp", "chat", "runtime", cwd, StateWorking))
	require.NoError(t, store.Record("acp", "chat", "runtime", cwd, StateDone))
	reports = store.LiveReportsForWorkspace(cwd, []string{"runtime"})
	require.Len(t, reports, 1)
	assert.Equal(t, now, reports[0].UpdatedAt, "a new turn completes as new")
	require.Error(t, store.Record("acp", "chat", "runtime", cwd, "unknown"))

	require.NoError(t, store.Record("acp", "chat", "other-runtime", cwd, StateWorking))
	require.NoError(t, store.Remove("acp", "chat", "runtime"))
	assert.Empty(t, store.LiveReportsForWorkspace(cwd, []string{"runtime"}))
	reports = store.LiveReportsForWorkspace(cwd, []string{"other-runtime"})
	require.Len(t, reports, 1)
	assert.Equal(t, StateWorking, reports[0].State)
}

func TestSessionStartSourceMarksContinuedConversation(t *testing.T) {
	t.Parallel()
	for source, continued := range map[string]bool{"resume": true, "fork": true, "compact": false, "startup": false, "clear": false, "": false} {
		store := NewStore(t.TempDir())
		worktree := t.TempDir()
		require.NoError(t, store.HandleEvent(t.Context(), "claude", &HookEvent{SessionID: "agent-1", CWD: worktree, HookEventName: "SessionStart", Source: source}, "runtime-1"))
		reports := store.LiveReportsForWorkspace(worktree, []string{"runtime-1"})
		require.Len(t, reports, 1)
		assert.Equal(t, continued, reports[0].Continued, "source %q", source)
	}
}

func TestReportsByRuntime(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	store := NewStore(dir)
	none, complete := NewStore(filepath.Join(dir, "missing")).ReportsByRuntime()
	assert.True(complete, "a fresh install has nothing to report yet")
	assert.Empty(none)
	notDir := filepath.Join(t.TempDir(), "file")
	require.NoError(os.WriteFile(notDir, nil, 0o600))
	_, complete = NewStore(notDir).ReportsByRuntime()
	assert.False(complete)
	worktree := t.TempDir()
	require.NoError(store.Record("codex", "private", "worker", worktree, StateWaiting))
	reports, complete := store.ReportsByRuntime()
	require.True(complete)
	require.Len(reports["worker"], 1)
	for name, body := range map[string]string{"empty.json": "", "bad.json": "bad"} {
		require.NoError(os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	partial, complete := store.ReportsByRuntime()
	assert.False(complete)
	assert.Equal(reports, partial)
	entries, err := os.ReadDir(dir)
	require.NoError(err)
	assert.Len(entries, 3)
}

func TestMalformedReportKeepsTheReportCache(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	store := NewStore(t.TempDir())
	cwd := t.TempDir()
	require.NoError(store.Record("codex", "live", "runtime", cwd, StateWorking))
	bad := filepath.Join(store.root, "bad.json")
	require.NoError(os.WriteFile(bad, []byte("bad"), 0o600))
	require.Len(store.LiveReportsForWorkspace(cwd, []string{"runtime"}), 1)
	cached := &store.cacheReports[0]
	for range 2 {
		reports, complete := store.ReportsByRuntime()
		assert.False(complete, "a cached read must still say a report was unreadable")
		assert.Len(reports["runtime"], 1)
		require.Len(store.LiveReportsForWorkspace(cwd, []string{"runtime"}), 1)
		assert.Same(cached, &store.cacheReports[0], "unchanged files must not be read again")
	}
	require.NoError(os.Remove(bad))
	_, complete := store.ReportsByRuntime()
	assert.True(complete)
}
