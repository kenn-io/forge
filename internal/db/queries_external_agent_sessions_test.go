package db

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExternalAgentSessionLifecycle(t *testing.T) {
	ctx := t.Context()
	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)

	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{
		Agent: "claude", SessionID: "s1", CWD: "/work/one", TranscriptPath: "/t/s1.jsonl",
		ProcessID: 7, ProcessStart: "100", HerdrPaneID: "w1:p1", HerdrSocketPath: "/run/herdr.sock",
		T3CodeThreadID: "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90", Prompted: true,
	}))
	saved, err := database.GetExternalAgentSession(ctx, "claude", "s1")
	require.NoError(err)
	require.NotNil(saved)
	assert.Equal("/t/s1.jsonl", saved.TranscriptPath)
	assert.Equal("mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90", saved.T3CodeThreadID)
	assert.False(saved.FirstSeenAt.IsZero())

	// A later event that omits fields keeps them, and moving panes follows the agent.
	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{
		Agent: "claude", SessionID: "s1", CWD: "/work/one/sub", HerdrPaneID: "w2:p3", HerdrSocketPath: "/run/herdr.sock",
	}))
	saved, err = database.GetExternalAgentSession(ctx, "claude", "s1")
	require.NoError(err)
	assert.Equal("/work/one/sub", saved.CWD)
	assert.Equal("/t/s1.jsonl", saved.TranscriptPath)
	assert.Equal(7, saved.ProcessID)
	assert.Equal("100", saved.ProcessStart)
	assert.Equal("w2:p3", saved.HerdrPaneID)
	assert.Empty(saved.T3CodeThreadID, "a report from outside T3 Code means T3 Code no longer runs the session")
	assert.True(saved.Prompted, "an event without a prompt does not undo an earlier one")

	// An exit seen for a process the session no longer runs in, as after a
	// resume reported since the check, leaves the session running. A reused
	// PID or a matching start time alone is another process.
	for _, stale := range []struct {
		pid   int
		start string
	}{{7, "90"}, {6, "100"}} {
		ended, err := database.MarkExternalAgentProcessEnded(ctx, "claude", "s1", stale.pid, stale.start, time.Now())
		require.NoError(err)
		assert.False(ended, "process %d started at %s", stale.pid, stale.start)
	}
	running, err := database.ListRunningExternalAgentSessions(ctx)
	require.NoError(err)
	assert.Len(running, 1)

	// An ended session stops being listed; a report means it runs again.
	ended, err := database.MarkExternalAgentProcessEnded(ctx, "claude", "s1", 7, "100", time.Now())
	require.NoError(err)
	assert.True(ended)
	running, err = database.ListRunningExternalAgentSessions(ctx)
	require.NoError(err)
	assert.Empty(running)
	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{Agent: "claude", SessionID: "s1", CWD: "/work/one"}))
	running, err = database.ListRunningExternalAgentSessions(ctx)
	require.NoError(err)
	assert.Len(running, 1)

	// Once Forge holds the session, reports under its ID change nothing.
	require.NoError(database.AdoptExternalAgentSession(ctx, "claude", "s1", "ws-1", "key-1"))
	byKey, err := database.GetExternalAgentSessionByRuntimeKey(ctx, "key-1")
	require.NoError(err)
	require.NotNil(byKey)
	assert.Equal("s1", byKey.SessionID)
	require.NoError(database.MarkExternalAgentSessionHandedOff(ctx, "claude", "s1", time.Now()))
	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{Agent: "claude", SessionID: "s1", CWD: "/elsewhere"}))
	saved, err = database.GetExternalAgentSession(ctx, "claude", "s1")
	require.NoError(err)
	assert.Equal("/work/one", saved.CWD)
	assert.NotNil(saved.HandedOffAt)
	running, err = database.ListRunningExternalAgentSessions(ctx)
	require.NoError(err)
	assert.Empty(running)

	missing, err := database.GetExternalAgentSessionByRuntimeKey(ctx, "no-such-key")
	require.NoError(err)
	assert.Nil(missing)
}

func TestDeleteEndedExternalSessionsKeepsAdoptedRunningAndRecentOnes(t *testing.T) {
	ctx := t.Context()
	require := require.New(t)
	database := openTestDB(t)
	for _, id := range []string{"ended", "recent", "running", "adopted"} {
		require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{Agent: "codex", SessionID: id, CWD: "/work"}))
	}
	cutoff := time.Now()
	require.NoError(database.AdoptExternalAgentSession(ctx, "codex", "adopted", "ws-1", "key-1"))
	require.NoError(database.MarkExternalAgentSessionEnded(ctx, "codex", "adopted", cutoff.Add(-time.Minute)))
	require.NoError(database.MarkExternalAgentSessionEnded(ctx, "codex", "ended", cutoff.Add(-time.Minute)))
	require.NoError(database.MarkExternalAgentSessionEnded(ctx, "codex", "recent", cutoff.Add(time.Minute)))

	recent, err := database.ListEndedUnadoptedExternalAgentSessions(ctx, cutoff)
	require.NoError(err)
	require.Len(recent, 1)
	assert.Equal(t, "recent", recent[0].SessionID)

	require.NoError(database.DeleteEndedUnadoptedExternalAgentSessions(ctx, cutoff))

	for id, kept := range map[string]bool{"ended": false, "recent": true, "running": true, "adopted": true} {
		saved, err := database.GetExternalAgentSession(ctx, "codex", id)
		require.NoError(err)
		assert.Equal(t, kept, saved != nil, id)
	}
}

func TestListActiveExternalAgentSessionsIncludesIdleT3CodeThreads(t *testing.T) {
	ctx := t.Context()
	require := require.New(t)
	database := openTestDB(t)

	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{Agent: "claude", SessionID: "running", CWD: "/work"}))
	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{Agent: "claude", SessionID: "ended", CWD: "/work"}))
	require.NoError(database.MarkExternalAgentSessionEnded(ctx, "claude", "ended", time.Now()))
	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{
		Agent: "claude", SessionID: "idle-t3", CWD: "/work", T3CodeThreadID: "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90",
	}))
	require.NoError(database.MarkExternalAgentSessionEnded(ctx, "claude", "idle-t3", time.Now()))
	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{
		Agent: "claude", SessionID: "handed-off", CWD: "/work", T3CodeThreadID: "mcp:6a1d2f3b-1c8e-5d2f-0b54-3e7a9f2c8d01",
	}))
	require.NoError(database.MarkExternalAgentSessionHandedOff(ctx, "claude", "handed-off", time.Now()))

	active, err := database.ListActiveExternalAgentSessions(ctx)
	require.NoError(err)
	ids := make([]string, 0, len(active))
	for _, session := range active {
		ids = append(ids, session.SessionID)
	}
	assert.Equal(t, []string{"running", "idle-t3"}, ids)

	// Ended unadopted T3 Code rows belong only to ListActiveExternalAgentSessions
	// so callers do not see duplicates when combining both lists.
	endedUnadopted, err := database.ListEndedUnadoptedExternalAgentSessions(ctx, time.Now().Add(-time.Hour))
	require.NoError(err)
	endedIDs := make([]string, 0, len(endedUnadopted))
	for _, session := range endedUnadopted {
		endedIDs = append(endedIDs, session.SessionID)
	}
	assert.Equal(t, []string{"ended"}, endedIDs)

	// Cleanup must keep idle T3 Code threads even past the non-T3 adoption
	// window so Forge never forgets ownership and offers to resume them.
	require.NoError(database.DeleteEndedUnadoptedExternalAgentSessions(ctx, time.Now().Add(time.Hour)))
	saved, err := database.GetExternalAgentSession(ctx, "claude", "idle-t3")
	require.NoError(err)
	assert.NotNil(t, saved)
	ended, err := database.GetExternalAgentSession(ctx, "claude", "ended")
	require.NoError(err)
	assert.Nil(t, ended)
}

func TestUnlinkT3CodeThreadAndDeleteWorkspaceBreakLink(t *testing.T) {
	ctx := t.Context()
	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)

	const threadA = "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90"
	const threadB = "mcp:6a1d2f3b-1c8e-5d2f-0b54-3e7a9f2c8d01"

	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{
		Agent: "claude", SessionID: "s1", CWD: "/work/a", T3CodeThreadID: threadA,
	}))
	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{
		Agent: "claude", SessionID: "s2", CWD: "/work/b", T3CodeThreadID: threadB,
	}))

	unlinked, err := database.IsT3CodeThreadUnlinked(ctx, threadA)
	require.NoError(err)
	assert.False(unlinked)

	// Unlinking threadA freezes its transcript limit and marks both existing
	// and later sessions on threadA unlinked without affecting threadB.
	require.NoError(database.UnlinkT3CodeThread(ctx, threadA, time.Now(), ExternalAgentTranscriptLimit{
		Agent: "claude", SessionID: "s1", Bytes: 128,
	}))
	// A second call must keep the original frozen byte limit.
	require.NoError(database.UnlinkT3CodeThread(ctx, threadA, time.Now(), ExternalAgentTranscriptLimit{
		Agent: "claude", SessionID: "s1", Bytes: 512,
	}))

	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{
		Agent: "claude", SessionID: "s1-later", CWD: "/work/a", T3CodeThreadID: threadA,
	}))

	s1, err := database.GetExternalAgentSession(ctx, "claude", "s1")
	require.NoError(err)
	require.NotNil(s1)
	assert.True(s1.T3CodeUnlinked)
	require.NotNil(s1.UnlinkedTranscriptBytes)
	assert.Equal(int64(128), *s1.UnlinkedTranscriptBytes)

	// Resuming an unlinked session outside T3 Code must keep its saved thread
	// identity, frozen transcript limit, and unlinked status intact.
	require.NoError(database.RecordExternalAgentSession(ctx, ExternalAgentSession{
		Agent: "claude", SessionID: "s1", CWD: "/work/a", HerdrPaneID: "w9:p1", HerdrSocketPath: "/run/herdr.sock",
	}))
	s1AfterResume, err := database.GetExternalAgentSession(ctx, "claude", "s1")
	require.NoError(err)
	require.NotNil(s1AfterResume)
	assert.True(s1AfterResume.T3CodeUnlinked)
	assert.Equal(threadA, s1AfterResume.T3CodeThreadID)
	assert.Empty(s1AfterResume.HerdrPaneID)
	require.NotNil(s1AfterResume.UnlinkedTranscriptBytes)
	assert.Equal(int64(128), *s1AfterResume.UnlinkedTranscriptBytes)

	s1Later, err := database.GetExternalAgentSession(ctx, "claude", "s1-later")
	require.NoError(err)
	require.NotNil(s1Later)
	assert.True(s1Later.T3CodeUnlinked)

	s2, err := database.GetExternalAgentSession(ctx, "claude", "s2")
	require.NoError(err)
	require.NotNil(s2)
	assert.False(s2.T3CodeUnlinked)

	byThread, err := database.ListExternalAgentSessionsByT3CodeThread(ctx, threadA)
	require.NoError(err)
	require.Len(byThread, 2)

	// Deleting a workspace permanently unlinks every T3 Code thread adopted
	// into it, including sessions recorded on that thread afterwards.
	require.NoError(database.InsertWorkspace(ctx, &Workspace{
		ID: "ws-b", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: WorkspaceItemTypePullRequest, ItemNumber: 42, GitHeadRef: "feature/b",
		WorkspaceBranch: "feature/b", WorktreePath: "/work/b", TmuxSession: "forge-ws-b", Status: "ready",
		ExternalWorktree: true,
	}))
	require.NoError(database.AdoptExternalAgentSession(ctx, "claude", "s2", "ws-b", "key-b"))
	require.NoError(database.DeleteWorkspace(ctx, "ws-b"))

	unlinkedB, err := database.IsT3CodeThreadUnlinked(ctx, threadB)
	require.NoError(err)
	assert.True(unlinkedB)

	s2After, err := database.GetExternalAgentSession(ctx, "claude", "s2")
	require.NoError(err)
	require.NotNil(s2After)
	assert.True(s2After.T3CodeUnlinked)
}

func TestUnlinkedT3CodeThreadsMigrationBackfillsDeletedWorkspaces(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := assert.New(t)
	require := require.New(t)

	const deletedThread = "mcp:11111111-2222-3333-4444-555555555555"
	const liveThread = "mcp:66666666-7777-8888-9999-aaaaaaaaaaaa"
	const unadoptedThread = "mcp:bbbbbbbb-cccc-dddd-eeee-ffffffffffff"

	dbPath := filepath.Join(t.TempDir(), "forge.db")
	openAtVersionForTest(t, dbPath, 104, func(raw *sql.DB) {
		_, err := raw.ExecContext(ctx, `
			INSERT INTO forge_repos (
				id, platform, platform_host, platform_repo_id,
				owner, name, repo_path, owner_key, name_key, repo_path_key, lifecycle_state
			) VALUES (1, 'github', 'github.com', 101, 'org-a', 'project-a', 'org-a/project-a',
				'org-a', 'project-a', 'org-a/project-a', 'active');
			INSERT INTO forge_workspaces (
				id, platform, platform_host, repo_owner, repo_name,
				repo_owner_key, repo_name_key, repo_path_key, repo_id,
				item_type, item_number, item_key, git_head_ref,
				workspace_branch, worktree_path, tmux_session, status
			) VALUES ('ws-live', 'github', 'github.com', 'org-a', 'project-a',
				'org-a', 'project-a', 'org-a/project-a', 1,
				'pull_request', 7, '7', 'feature', 'feature', '/tmp/ws-live', 'ws-live', 'ready');
			INSERT INTO forge_external_agent_sessions
				(agent, session_id, cwd, t3code_thread_id, workspace_id, runtime_session_key)
			VALUES
				('claude', 's-deleted', '/tmp/ws-gone', '`+deletedThread+`', 'ws-gone', 'key-gone'),
				('claude', 's-live', '/tmp/ws-live', '`+liveThread+`', 'ws-live', 'key-live'),
				('claude', 's-unadopted', '/tmp/ws-new', '`+unadoptedThread+`', '', ''),
				('claude', 's-non-t3', '/tmp/ws-gone-2', '', 'ws-gone-2', 'key-gone-2');
		`)
		require.NoError(err)
	})

	database, err := Open(dbPath)
	require.NoError(err)
	t.Cleanup(func() { _ = database.Close() })

	unlinkedDeleted, err := database.IsT3CodeThreadUnlinked(ctx, deletedThread)
	require.NoError(err)
	assert.True(unlinkedDeleted, "deleted workspace's T3 Code thread must be backfilled as unlinked")

	unlinkedLive, err := database.IsT3CodeThreadUnlinked(ctx, liveThread)
	require.NoError(err)
	assert.False(unlinkedLive, "live workspace's T3 Code thread must stay linked")

	unlinkedUnadopted, err := database.IsT3CodeThreadUnlinked(ctx, unadoptedThread)
	require.NoError(err)
	assert.False(unlinkedUnadopted, "unadopted T3 Code thread must stay linked")

	var count int
	require.NoError(database.roQueryRowContext(ctx, `SELECT COUNT(*) FROM forge_unlinked_t3code_threads`).Scan(&count))
	assert.Equal(1, count, "only deleted-workspace T3 Code threads belong in forge_unlinked_t3code_threads")

	var integrity string
	require.NoError(database.roQueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity))
	assert.Equal("ok", integrity)
	rows, err := database.roQueryContext(ctx, `PRAGMA foreign_key_check`)
	require.NoError(err)
	defer rows.Close()
	assert.False(rows.Next(), "foreign_key_check must report no violations")
	require.NoError(rows.Err())
}
