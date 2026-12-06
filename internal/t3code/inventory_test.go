package t3code

import (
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
	  "schemaVersion": 1, "snapshotSequence": 7, "projects": [], "archivedThreads": [],
	  "threads": [
	    {"id": "open", "projectId": "p1", "title": "Open work", "status": "completed",
	     "branch": "feat/demo", "worktreePath": "/work/demo", "modelSelection": {"model": "m"},
	     "lineage": {"parentThreadId": null, "relationshipToParent": null, "rootThreadId": "open"},
	     "settledOverride": null, "settledAt": null, "snoozedUntil": null,
	     "archivedAt": null, "deletedAt": null, "updatedAt": "2026-01-02T03:04:05Z"},
	    {"id": "reopened", "branch": "feat/b", "worktreePath": "/work/b",
	     "lineage": {"relationshipToParent": null}, "settledOverride": "active",
	     "snoozedUntil": "2026-01-01T00:00:00Z", "archivedAt": null, "deletedAt": null,
	     "updatedAt": "2026-01-02T03:04:05Z"},
	    {"id": "settled", "branch": "feat/c", "worktreePath": "/work/c",
	     "lineage": {"relationshipToParent": null}, "settledOverride": "settled",
	     "archivedAt": null, "deletedAt": null, "updatedAt": "2026-01-02T03:04:05Z"},
	    {"id": "snoozed", "branch": "feat/d", "worktreePath": "/work/d",
	     "lineage": {"relationshipToParent": null}, "settledOverride": null,
	     "snoozedUntil": "2026-02-01T00:00:00Z", "archivedAt": null, "deletedAt": null,
	     "updatedAt": "2026-01-02T03:04:05Z"},
	    {"id": "subagent", "branch": "feat/e", "worktreePath": "/work/e",
	     "lineage": {"relationshipToParent": "subagent"}, "settledOverride": null,
	     "archivedAt": null, "deletedAt": null, "updatedAt": "2026-01-02T03:04:05Z"},
	    {"id": "project-root", "branch": "main", "worktreePath": null,
	     "lineage": {"relationshipToParent": null}, "settledOverride": null,
	     "archivedAt": null, "deletedAt": null, "updatedAt": "2026-01-02T03:04:05Z"}
	  ]
	}`
	var pid, pairs atomic.Int32
	pid.Store(4242)
	client := f.client(t, &pid, &pairs)

	shells, err := client.ListThreadShells(t.Context())
	require.NoError(t, err)
	require.Len(t, shells, 6)
	open := shells[0]
	assert.Equal(t, "open", open.ID)
	require.NotNil(t, open.Branch)
	require.NotNil(t, open.WorktreePath)
	assert.Equal(t, "feat/demo", *open.Branch)
	assert.Equal(t, "/work/demo", *open.WorktreePath)

	now := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	var mappable []string
	for i := range shells {
		if shells[i].Mappable(now) {
			mappable = append(mappable, shells[i].ID)
		}
	}
	// A thread the user unsettled, whose snooze has run out, maps again.
	assert.Equal(t, []string{"open", "reopened"}, mappable)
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
		{"approval request", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt, PendingRuntimeRequest: request("command_approval", before)}, false},
		{"failure after the snooze", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt, Status: "failed", LatestRunCompletedAt: &after}, false},
		{"failure before the snooze", ThreadShell{SnoozedUntil: &until, SnoozedAt: &snoozedAt, Status: "failed", LatestRunCompletedAt: &before}, true},
		{"failure with no snooze time", ThreadShell{SnoozedUntil: &until, Status: "failed"}, false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.snoozed, tc.thread.Snoozed(now), tc.name)
	}
}
