package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeferredMergePersistenceAndCompareDelete(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")

	queuedAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	expiresAt := queuedAt.Add(24 * time.Hour)
	first := DeferredMerge{
		RepoID:            repoID,
		Number:            42,
		ID:                "token-1",
		CommitTitle:       "Merge #42",
		CommitMessage:     "Body",
		Method:            "squash",
		ExpectedHeadSHA:   "head-sha-1",
		DeleteWorkspaceID: "ws-1",
		WorkspaceHostKey:  "host-a",
		BypassRules:       true,
		HeadSHA:           "head-sha-1",
		BaseBranch:        "main",
		BaseSHA:           "base-sha-1",
		TargetNoCI:        false,
		PendingKeysJSON:   `[{"app":"CI","name":"build"}]`,
		BelowJSON:         `[{"number":41,"keys":[{"app":"CI","name":"unit"}],"no_ci":true}]`,
		QueuedAt:          queuedAt,
		ExpiresAt:         expiresAt,
	}
	require.NoError(d.SaveDeferredMerge(ctx, first))

	listed, err := d.ListDeferredMerges(ctx)
	require.NoError(err)
	require.Len(listed, 1)
	assert.Equal(first, listed[0])
	count, err := d.CountDeferredMerges(ctx)
	require.NoError(err)
	assert.Equal(1, count)

	require.NoError(d.FailDeferredMerge(ctx, repoID, 42, first.ID, "approval required"))
	require.NoError(d.DeleteDeferredMerge(ctx, repoID, 42, first.ID))
	failure, err := d.GetDeferredMergeFailure(ctx, repoID, 42)
	require.NoError(err)
	assert.Equal(&DeferredMergeFailure{HeadSHA: first.HeadSHA, Message: "approval required"}, failure)
	listed, err = d.ListDeferredMerges(ctx)
	require.NoError(err)
	assert.Empty(listed)
	count, err = d.CountDeferredMerges(ctx)
	require.NoError(err)
	assert.Zero(count)

	// Replacing the same PR updates the token and payload.
	second := first
	second.ID = "token-2"
	second.CommitTitle = "Merge #42 retry"
	second.QueuedAt = queuedAt.Add(time.Minute)
	second.ExpiresAt = second.QueuedAt.Add(24 * time.Hour)
	require.NoError(d.SaveDeferredMerge(ctx, second))

	require.NoError(d.FailDeferredMerge(ctx, repoID, 42, first.ID, "late failure"))
	failure, err = d.GetDeferredMergeFailure(ctx, repoID, 42)
	require.NoError(err)
	assert.Nil(failure)

	// A stale worker's compare-and-delete must not delete the newer token.
	require.NoError(d.DeleteDeferredMerge(ctx, repoID, 42, "token-1"))
	listed, err = d.ListDeferredMerges(ctx)
	require.NoError(err)
	require.Len(listed, 1)
	assert.Equal("token-2", listed[0].ID)

	// Matching token deletes the row.
	require.NoError(d.DeleteDeferredMerge(ctx, repoID, 42, "token-2"))
	listed, err = d.ListDeferredMerges(ctx)
	require.NoError(err)
	assert.Empty(listed)

	// DeleteDeferredMergeByItem deletes regardless of token.
	require.NoError(d.SaveDeferredMerge(ctx, first))
	require.NoError(d.DeleteDeferredMergeByItem(ctx, repoID, 42))
	listed, err = d.ListDeferredMerges(ctx)
	require.NoError(err)
	assert.Empty(listed)
	count, err = d.CountDeferredMerges(ctx)
	require.NoError(err)
	assert.Zero(count)
}

func TestAutoMergeEnabledByPersistence(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")

	mr := testMR(repoID, 7)
	mr.AutoMergeEnabled = true
	mr.AutoMergeEnabledBy = "alice"
	_, err := d.UpsertMergeRequest(ctx, mr)
	require.NoError(err)

	got, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.NotNil(got)
	assert.True(got.AutoMergeEnabled)
	assert.Equal("alice", got.AutoMergeEnabledBy)

	// A later sync with auto-merge still on and blank enabledBy keeps the known user.
	mr.UpdatedAt = mr.UpdatedAt.Add(time.Minute)
	mr.AutoMergeEnabledBy = ""
	_, err = d.UpsertMergeRequest(ctx, mr)
	require.NoError(err)
	got, err = d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	assert.Equal("alice", got.AutoMergeEnabledBy)

	// Capture the snapshot immediately before changing only auto_merge_enabled_by.
	snapBefore, err := d.DetailChangeSnapshot(ctx, repoID, 7)
	require.NoError(err)

	// Changing enabledBy updates the row and DetailChangeSnapshot.
	require.NoError(d.SetMergeRequestAutoMergeEnabled(ctx, repoID, 7, true, "bob"))
	got, err = d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	assert.Equal("bob", got.AutoMergeEnabledBy)
	snapAfter, err := d.DetailChangeSnapshot(ctx, repoID, 7)
	require.NoError(err)
	assert.NotEqual(snapBefore, snapAfter)

	// Disabling auto-merge clears enabledBy.
	require.NoError(d.SetMergeRequestAutoMergeEnabled(ctx, repoID, 7, false, "ignored"))
	got, err = d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	assert.False(got.AutoMergeEnabled)
	assert.Empty(got.AutoMergeEnabledBy)
}

func TestDeferredMergeDowngradeKeepsOnlyPendingRequests(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	now := time.Now()
	for number, id := range []string{"failed", "pending"} {
		require.NoError(d.SaveDeferredMerge(ctx, DeferredMerge{
			RepoID: repoID, Number: number + 1, ID: id, Method: "squash",
			QueuedAt: now, ExpiresAt: now.Add(time.Hour),
		}))
	}
	require.NoError(d.FailDeferredMerge(ctx, repoID, 1, "failed", "approval required"))

	down, err := migrationFiles.ReadFile("migrations/000116_deferred_merge_failure.down.sql")
	require.NoError(err)
	_, err = d.rwExecContext(ctx, string(down))
	require.NoError(err)
	var ids string
	require.NoError(d.roQueryRowContext(ctx, "SELECT group_concat(id) FROM forge_deferred_merges").Scan(&ids))
	require.Equal("pending", ids)
}
