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
