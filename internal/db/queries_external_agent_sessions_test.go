package db

import (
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
