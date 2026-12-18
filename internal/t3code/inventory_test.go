package t3code

import (
	"encoding/json/v2"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListThreadShellsKeepsOnlyMappableThreadsMappable(t *testing.T) {
	t.Parallel()
	f := newFakeT3(t)
	// Rows carry fields Forge does not read, as T3 Code's shell rows do.
	f.shell = `{
	  "schemaVersion": 1, "snapshotSequence": 7, "archivedThreads": [],
	  "projects": [{"id": "p1", "title": "demo", "workspaceRoot": "/work/root"}],
	  "threads": [
	    {"id": "open", "projectId": "p1", "title": "Open work \ud83d", "status": "completed",
	     "branch": "feat/demo", "worktreePath": "/work/demo", "modelSelection": {"model": "m"},
	     "lineage": {"parentThreadId": null, "relationshipToParent": null, "rootThreadId": "open"},
	     "settledOverride": null, "settledAt": null, "snoozedUntil": null, "delegatedFrom": null,
	     "archivedAt": null, "deletedAt": null, "updatedAt": "2026-01-02T03:04:05Z"},
	    {"id": "reopened", "worktreePath": "/work/b", "lineage": {"relationshipToParent": null},
	     "settledOverride": "active", "snoozedUntil": "2026-01-01T00:00:00Z"},
	    {"id": "fork", "worktreePath": "/work/f", "lineage": {"relationshipToParent": "fork"}},
	    {"id": "project-root", "projectId": "p1", "worktreePath": null, "lineage": {"relationshipToParent": null}},
	    {"id": "settled", "worktreePath": "/work/c", "lineage": {"relationshipToParent": null}, "settledOverride": "settled"},
	    {"id": "snoozed", "worktreePath": "/work/d", "lineage": {"relationshipToParent": null}, "snoozedUntil": "2026-02-01T00:00:00Z"},
	    {"id": "archived", "worktreePath": "/work/g", "lineage": {"relationshipToParent": null}, "archivedAt": "2026-01-02T03:04:05Z"},
	    {"id": "subagent", "worktreePath": "/work/e", "lineage": {"relationshipToParent": "subagent"}},
	    {"id": "side-chat", "worktreePath": "/work/demo", "lineage": {"relationshipToParent": "fork", "sideChat": true}},
	    {"id": "workflow-step", "worktreePath": "/work/demo", "lineage": {"relationshipToParent": null, "workflowStep": true}},
	    {"id": "delegated", "worktreePath": "/work/h", "lineage": {"relationshipToParent": null},
	     "delegatedFrom": {"environmentId": "env-2", "threadId": "t-2"}},
	    {"id": "departed", "worktreePath": "/work/i", "lineage": {"relationshipToParent": null},
	     "handoff": {"state": "departed", "handoffId": "h1", "environmentId": "env-2", "label": "laptop", "threadId": "t-3"}},
	    {"id": "handing-off", "worktreePath": "/work/j", "lineage": {"relationshipToParent": null},
	     "handoff": {"state": "pending", "handoffId": "h2", "environmentId": "env-2", "label": "laptop", "acceptedAt": "2026-01-02T03:04:05Z"}},
	    {"id": "failed-handoff", "worktreePath": "/work/k", "lineage": {"relationshipToParent": null},
	     "handoff": {"state": "failed", "handoffId": "h3", "environmentId": "env-2", "label": "laptop", "lastError": "offline"}},
	    {"id": "no-project", "projectId": "gone", "worktreePath": null, "lineage": {"relationshipToParent": null}}
	  ]
	}`
	var pid, pairs atomic.Int32
	pid.Store(4242)
	client := f.client(t, &pid, &pairs)

	inventory, err := client.ListThreadShells(t.Context())
	require.NoError(t, err)
	dirs := make(map[string]string, len(inventory.Threads))
	now := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	var mappable []string
	for _, thread := range inventory.Threads {
		dirs[thread.ID] = thread.Dir
		if thread.Mappable(now) {
			mappable = append(mappable, thread.ID)
		}
	}
	// A thread with no worktree runs in its project's root, as T3 Code runs it.
	assert.Equal(t, "/work/demo", dirs["open"])
	assert.Equal(t, "/work/root", dirs["project-root"])
	// A thread the user unsettled, whose snooze has run out, maps again, a
	// fork the user made is a thread of its own, and a failed handoff left the
	// thread here.
	assert.ElementsMatch(t, []string{"open", "reopened", "fork", "project-root", "failed-handoff"}, mappable)
}

// The cases follow isSnoozed in T3 Code's ThreadSettlementService.
func TestSnoozedMatchesT3CodeWakeRules(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	until := now.Add(24 * time.Hour)
	snoozedAt := now.Add(-time.Hour)
	before, after := snoozedAt.Add(-time.Minute), snoozedAt.Add(time.Minute)
	request := func(kind string, at time.Time) *RuntimeRequestSummary {
		return &RuntimeRequestSummary{Kind: kind, CreatedAt: at}
	}
	cases := []struct {
		name    string
		thread  ThreadShell
		snoozed bool
	}{
		{"running snooze", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt}, true},
		{"snooze ran out", ThreadShell{SnoozedUntil: &now, SnoozedAt: &snoozedAt}, false},
		{"guest message waits", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt, PendingGuestMessageCount: 1}, false},
		{"question from before the snooze", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt, PendingRuntimeRequest: request("user_input", before)}, true},
		{"question after the snooze", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt, PendingRuntimeRequest: request("user_input", after)}, false},
		{"approval request", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt, PendingRuntimeRequest: request("command", before)}, false},
		{"failure after the snooze", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt, Status: "failed", LatestRunCompletedAt: &after}, false},
		{"failure before the snooze", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt, Status: "failed", LatestRunCompletedAt: &before}, true},
		{"failure with no snooze time", ThreadShell{SnoozedUntil: &until, Status: "failed"}, false},
		{"failure with no finished run", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt, Status: "failed"}, true},
		{"question with no snooze time", ThreadShell{SnoozedUntil: &until, PendingRuntimeRequest: request("user_input", before)}, false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.snoozed, tc.thread.Snoozed(now), tc.name)
	}
}

// The cases follow resolveThreadAwarenessPhaseV2 in T3 Code's agent awareness.
func TestActivityStateMatchesT3CodeAwareness(t *testing.T) {
	t.Parallel()
	request := func(kind string) *RuntimeRequestSummary { return &RuntimeRequestSummary{Kind: kind} }
	for _, tc := range []struct {
		thread ThreadShell
		want   string
	}{
		{ThreadShell{Status: "queued"}, ""},
		{ThreadShell{Status: "completed"}, "done"},
		{ThreadShell{Status: "preparing"}, "working"},
		{ThreadShell{Status: "starting"}, "working"},
		{ThreadShell{Status: "running"}, "working"},
		{ThreadShell{Status: "waiting"}, "working"},
		{ThreadShell{Status: "completed", ActivityRunStatus: "running"}, "working"},
		{ThreadShell{Status: "waiting", PendingRuntimeRequest: request("user_input")}, "input"},
		{ThreadShell{ActivityRunStatus: "running", PendingRuntimeRequest: request("command")}, "approval"},
		{ThreadShell{PendingRuntimeRequest: request("auth_refresh")}, ""},
	} {
		tc.thread.Dir = "/work/demo"
		assert.Equal(t, tc.want, tc.thread.WorkspaceActivity(time.Now()), "%+v", tc.thread)
	}
}

// The generator checks this fixture against T3's subscription schema.
func TestShellPatchesPreserveAbsentFieldsAndClearNulls(t *testing.T) {
	data, err := os.ReadFile("testdata/shell-patches.json")
	require.NoError(t, err)
	var updates []ShellUpdate
	require.NoError(t, json.Unmarshal(data, &updates))
	thread := &ThreadShell{ID: "demo", Status: "completed", ProjectID: "project"}
	inventory := ThreadInventory{
		Threads: map[string]*ThreadShell{thread.ID: thread},
		roots:   map[string]string{"project": "/work/demo"},
	}
	now := time.Now()
	var states []string
	for i := range updates {
		id, err := inventory.Apply(&updates[i], now)
		require.NoError(t, err)
		require.Equal(t, thread.ID, id)
		states = append(states, thread.WorkspaceActivity(now))
	}
	assert.Equal(t, []string{"working", "input", "working", "done", "done"}, states)
}
