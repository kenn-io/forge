package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

type archiveClaimPlanQueryer struct {
	rowQueryer
	t  *testing.T
	ro *sql.DB
}

func (q archiveClaimPlanQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	plan := strings.Join(explainQueryPlan(q.t, q.ro, query, args...), "\n")
	assert.Contains(q.t, plan, "SEARCH p USING INDEX idx_archive_dataset_progress_claim_order (repo_id=? AND item_type=?)")
	assert.NotContains(q.t, plan, "TEMP B-TREE FOR ORDER BY")
	return q.rowQueryer.QueryContext(ctx, query, args...)
}

func TestClaimArchiveItemQueryPlan(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"pending", "newest_pending", "complete"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			d := openTestDB(t)
			ctx := t.Context()
			repoID := insertTestRepo(t, d, "acme", "archive")
			now := archiveTestTime()
			require.NoError(t, d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
			require.NoError(t, d.StartFullArchives(ctx, []int64{repoID}, now))
			for number := 1; number <= 200; number++ {
				insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeIssue, number, now.Add(time.Duration(number)*time.Second))
				status := ArchiveDatasetProgressPending
				if state == "complete" || state == "newest_pending" && number <= 180 {
					status = ArchiveDatasetProgressComplete
				}
				insertArchiveProgressForTest(t, d, repoID, ArchiveItemTypeIssue, number, ArchiveDatasetLookup, status)
			}
			for _, stats := range []string{"without_stats", "with_stats"} {
				if stats == "with_stats" {
					require.NoError(t, d.Optimize(ctx))
				}
				t.Run(stats, func(t *testing.T) {
					q := archiveClaimPlanQueryer{rowQueryer: d.roStmts, t: t, ro: d.ReadDB()}
					_, err := claimArchiveItemsForRepo(t.Context(), q, repoID, now, nil, 4)
					require.NoError(t, err)
				})
			}
		})
	}
}

func TestArchiveClaimItemFollowsUpdatedCreatedAt(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "archive")
	require.NoError(t, d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(t, d.StartFullArchives(ctx, []int64{repoID}, now))
	first := archiveInventoryItemForTest(1, now)
	first.ProviderCreatedAt = now.Add(-time.Hour)
	second := archiveInventoryItemForTest(2, now)
	second.ProviderCreatedAt = now
	page := ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue, ScanGeneration: 1,
		NextCursor: "p2", Items: []ArchiveInventoryItem{first, second}, Now: now,
	}
	require.NoError(t, d.CommitArchiveInventoryPage(ctx, page))
	opts := ClaimArchiveItemOpts{RepoIDs: []int64{repoID}, Now: now}
	work, err := d.ClaimArchiveItem(ctx, opts)
	require.NoError(t, err)
	require.NotNil(t, work)
	assert.Equal(t, 1, work.ItemNumber)
	second.ProviderCreatedAt = now.Add(-2 * time.Hour)
	second.ProviderUpdatedAt = now.Add(time.Minute)
	page.InputCursor, page.NextCursor, page.Exhausted = "p2", "", true
	page.Items = []ArchiveInventoryItem{second}
	page.Now = now.Add(time.Minute)
	require.NoError(t, d.CommitArchiveInventoryPage(ctx, page))
	work, err = d.ClaimArchiveItem(ctx, opts)
	require.NoError(t, err)
	require.NotNil(t, work)
	assert.Equal(t, 2, work.ItemNumber)
}

func archiveTestTime() time.Time {
	return time.Date(2026, time.July, 13, 12, 0, 0, 0, time.UTC)
}

func insertArchiveItemForTest(t *testing.T, d *DB, repoID int64, itemType ArchiveItemType, number int, createdAt time.Time) {
	t.Helper()
	_, err := d.WriteDB().ExecContext(t.Context(), `
		INSERT INTO forge_archive_items (
			repo_id, item_type, item_number, provider_item_id,
			provider_created_at, provider_updated_at, lifecycle_state
		) VALUES (?, ?, ?, ?, ?, ?, 'active')`,
		repoID, itemType, number, string(itemType)+"-id-"+time.Unix(int64(number), 0).String(),
		createdAt, createdAt,
	)
	require.NoError(t, err)
}

func insertArchiveProgressForTest(
	t *testing.T,
	d *DB,
	repoID int64,
	itemType ArchiveItemType,
	number int,
	dataset ArchiveDataset,
	status ArchiveDatasetProgressStatus,
) {
	t.Helper()
	_, err := d.WriteDB().ExecContext(t.Context(), `
		INSERT INTO forge_archive_dataset_progress (
			repo_id, item_type, item_number, dataset, status, updated_at, item_created_at
		)
		SELECT repo_id, item_type, item_number, ?, ?, ?, provider_created_at
		FROM forge_archive_items WHERE repo_id = ? AND item_type = ? AND item_number = ?
		ON CONFLICT(repo_id, item_type, item_number, dataset) DO UPDATE SET
			status = excluded.status, updated_at = excluded.updated_at, item_created_at = excluded.item_created_at`,
		dataset, status, formatDatasetProgressTime(archiveTestTime()), repoID, itemType, number)
	require.NoError(t, err)
}

func archiveProgressStatusForTest(
	t *testing.T,
	d *DB,
	repoID int64,
	itemType ArchiveItemType,
	number int,
	dataset ArchiveDataset,
) ArchiveDatasetProgressStatus {
	t.Helper()
	progress, err := d.GetDatasetProgress(t.Context(), repoID, itemType, number, dataset)
	require.NoError(t, err)
	return progress.Status
}

func TestReconcileDiscoveryArchivesDefersRemovalPausingDuringGitHubConversion(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := openTestDB(t)
	now := archiveTestTime()
	repoID := insertPendingGitHubRepository(t, database, "R_pending", "acme", "pending")
	siblingID := insertPendingGitHubRepository(t, database, "R_sibling", "acme", "sibling")
	removed, err := database.ObserveRepository(ctx, RepoIdentity{
		Platform: "gitlab", PlatformHost: "gitlab.test", Key: platform.RepositoryIDKey(1003),
		Owner: "acme", Name: "removed", RepoPath: "acme/removed",
	})
	require.NoError(err)
	require.NotNil(removed)
	removedID := removed.Repository.ID
	otherHostID := insertTestRepoWithHost(t, database, "acme", "removed", "other.github.test")
	require.NoError(database.EnsureDiscoveryArchives(
		ctx, []int64{repoID, siblingID, removedID, otherHostID}, now,
	))

	require.NoError(database.CompleteGitHubRepositoryConversion(ctx, repoID, 1001))

	require.NoError(database.ReconcileDiscoveryArchives(ctx, nil, now))
	states, err := database.ListArchiveRepoStates(ctx, []int64{repoID, siblingID})
	require.NoError(err)
	require.Len(states, 2)
	for _, state := range states {
		assert.Equal(ArchiveOperatorStateActive, state.OperatorState, "repo %d", state.RepoID)
		assert.Nil(state.LastErrorCode, "repo %d", state.RepoID)
	}
	removedStates, err := database.ListArchiveRepoStates(ctx, []int64{removedID, otherHostID})
	require.NoError(err)
	require.Len(removedStates, 2)
	for _, state := range removedStates {
		assert.Equal(ArchiveOperatorStatePaused, state.OperatorState, "repo %d", state.RepoID)
		require.NotNil(state.LastErrorCode)
		assert.Equal(string(ArchiveErrorCodeConfigurationRemoved), *state.LastErrorCode)
	}

	require.NoError(database.CompleteGitHubRepositoryConversion(ctx, siblingID, 1002))
	require.NoError(database.ReconcileDiscoveryArchives(ctx, nil, now))
	states, err = database.ListArchiveRepoStates(ctx, []int64{repoID, siblingID})
	require.NoError(err)
	require.Len(states, 2)
	for _, state := range states {
		assert.Equal(ArchiveOperatorStatePaused, state.OperatorState, "repo %d", state.RepoID)
		require.NotNil(state.LastErrorCode)
		assert.Equal(string(ArchiveErrorCodeConfigurationRemoved), *state.LastErrorCode)
	}
}

func TestArchiveDiscoveryLifecyclePreservesExistingState(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	firstRepoID := insertTestRepoWithHost(t, d, "acme", "widget", "github.com")
	secondRepoID := insertTestRepoWithHost(t, d, "acme", "widget", "github.example.com")

	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{secondRepoID, firstRepoID}, now))
	states, err := d.ListArchiveRepoStates(ctx, nil)
	require.NoError(err)
	require.Len(states, 2)
	assert.Equal(firstRepoID, states[0].RepoID)
	assert.Equal(secondRepoID, states[1].RepoID)
	assert.Equal(ArchiveCollectionModeDiscovery, states[0].CollectionMode)
	assert.Equal(ArchiveOperatorStateActive, states[0].OperatorState)
	assert.False(states[0].IssueInventory.Complete())
	assert.False(states[0].MergeRequestInventory.Complete())
	assert.Equal(ArchiveCoverageUnknown, states[0].CommentsCoverage)
	assert.Equal(now, states[0].CreatedAt)
	assert.Equal(now, states[0].UpdatedAt)

	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repos
		SET collection_mode = 'full', operator_state = 'paused',
			maintenance_watermark = ?, updated_at = ?
		WHERE repo_id = ?`, now.Add(time.Hour), now.Add(2*time.Hour), firstRepoID)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans
		SET next_cursor = 'issue-cursor', status = 'running', page_count = 1
		WHERE repo_id = ? AND scan = 'issue_inventory'`, firstRepoID)
	require.NoError(err)
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{firstRepoID}, now.Add(3*time.Hour)))
	preserved, err := d.ListArchiveRepoStates(ctx, []int64{firstRepoID})
	require.NoError(err)
	require.Len(preserved, 1)
	assert.Equal(ArchiveCollectionModeFull, preserved[0].CollectionMode)
	assert.Equal(ArchiveOperatorStatePaused, preserved[0].OperatorState)
	assert.Equal("issue-cursor", *preserved[0].IssueInventory.NextCursor)
	assert.Equal(now.Add(time.Hour), *preserved[0].MaintenanceWatermark)
	assert.Equal(now.Add(2*time.Hour), preserved[0].UpdatedAt)
}

func TestQueueArchivePromptByIdentityTargetsCurrentRouteOccupant(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	oldEntry, err := database.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	require.NoError(database.EnsureDiscoveryArchives(
		ctx, []int64{oldEntry.Repository.ID}, now,
	))
	require.NoError(database.StartFullArchives(
		ctx, []int64{oldEntry.Repository.ID}, now,
	))

	newEntry, err := database.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1002), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	require.NoError(database.ReconcileDiscoveryArchives(
		ctx, []int64{newEntry.Repository.ID}, now.Add(time.Minute),
	))
	require.NoError(database.StartFullArchives(
		ctx, []int64{newEntry.Repository.ID}, now.Add(time.Minute),
	))
	maintenanceSucceededAt := now.Add(2 * time.Minute)
	_, err = database.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repos
		SET maintenance_succeeded_at = ?
		WHERE repo_id = ?`, maintenanceSucceededAt, newEntry.Repository.ID)
	require.NoError(err)

	require.NoError(database.QueueArchivePromptByIdentity(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Owner: "acme", Name: "widget",
	}, now.Add(3*time.Minute)))

	states, err := database.ListArchiveRepoStates(
		ctx, []int64{oldEntry.Repository.ID, newEntry.Repository.ID},
	)
	require.NoError(err)
	require.Len(states, 2)
	stateByRepoID := map[int64]ArchiveRepoState{}
	for _, state := range states {
		stateByRepoID[state.RepoID] = state
	}
	assert.Equal(
		ArchiveOperatorStatePaused,
		stateByRepoID[oldEntry.Repository.ID].OperatorState,
	)
	assert.Nil(stateByRepoID[newEntry.Repository.ID].MaintenanceSucceededAt)
}

func TestStartFullArchiveCompletesEmptyFinishedInventory(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "empty")
	require.NoError(d.EnsureDiscoveryArchives(t.Context(), []int64{repoID}, now))
	_, err := d.WriteDB().ExecContext(t.Context(), `
		UPDATE forge_archive_repo_scans
		SET status = 'complete'
		WHERE repo_id = ? AND scan IN ('issue_inventory', 'merge_request_inventory')`, repoID)
	require.NoError(err)

	require.NoError(d.StartFullArchives(t.Context(), []int64{repoID}, now.Add(time.Minute)))
	states, err := d.ListArchiveRepoStates(t.Context(), []int64{repoID})
	require.NoError(err)
	require.NotNil(states[0].InitialCompletedAt)
	assert.Equal(now.Add(time.Minute), *states[0].InitialCompletedAt)
	require.NotNil(states[0].InitialStartedAt)
	assert.Equal(now, *states[0].InitialStartedAt)
}

func archiveInventoryItemForTest(number int, updatedAt time.Time) ArchiveInventoryItem {
	return ArchiveInventoryItem{
		Number: number, ProviderItemID: fmt.Sprintf("issue-%d", number),
		ProviderCreatedAt: updatedAt.Add(-time.Hour), ProviderUpdatedAt: updatedAt,
	}
}

func TestArchiveInventoryPageCommitUsesScanCursorCompareAndSwap(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "scan-cas")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now))

	pageOne := ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		ScanGeneration: 1, InputCursor: "", NextCursor: "p2", Now: now,
		Items: []ArchiveInventoryItem{archiveInventoryItemForTest(1, now)},
	}
	require.NoError(d.CommitArchiveInventoryPage(ctx, pageOne))
	states, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	scan := states[0].IssueInventory
	assert.Equal("p2", *scan.NextCursor)
	assert.Equal(1, scan.PageCount)
	assert.Equal(ArchiveScanRunning, scan.Status)

	// Duplicate delivery of the committed page is an idempotent no-op.
	require.NoError(d.CommitArchiveInventoryPage(ctx, pageOne))
	states, err = d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	assert.Equal(1, states[0].IssueInventory.PageCount)
	assert.Equal("p2", *states[0].IssueInventory.NextCursor)

	// An unrelated stale cursor is a typed rejection without cursor movement.
	stalePage := pageOne
	stalePage.InputCursor = "bogus"
	var stale *StaleArchiveScanError
	require.ErrorAs(d.CommitArchiveInventoryPage(ctx, stalePage), &stale)

	// A mismatched generation cannot advance the scan.
	staleGeneration := pageOne
	staleGeneration.InputCursor, staleGeneration.ScanGeneration = "p2", 99
	require.ErrorAs(d.CommitArchiveInventoryPage(ctx, staleGeneration), &stale)

	// An echoed cursor without exhaustion durably blocks the scan.
	echoed := ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		ScanGeneration: 1, InputCursor: "p2", NextCursor: "p2", Now: now,
		Items: []ArchiveInventoryItem{archiveInventoryItemForTest(2, now)},
	}
	var blocked *ScanBlockedError
	require.ErrorAs(d.CommitArchiveInventoryPage(ctx, echoed), &blocked)
	assert.Equal("invalid_cursor", blocked.Reason)
	states, err = d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	assert.True(states[0].IssueInventory.Blocked())
	require.NotNil(states[0].IssueInventory.LastErrorCode)
	assert.Equal("invalid_cursor", *states[0].IssueInventory.LastErrorCode)
	var echoedItems int
	require.NoError(d.ReadDB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM forge_archive_items
		WHERE repo_id = ? AND item_number = 2`, repoID).Scan(&echoedItems))
	assert.Zero(echoedItems, "a rejected page must not commit parent rows")

	// A blocked scan rejects later pages.
	valid := ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		ScanGeneration: 1, InputCursor: "p2", Exhausted: true, Now: now,
	}
	require.ErrorAs(d.CommitArchiveInventoryPage(ctx, valid), &blocked)
}

func TestArchiveInventoryCompletedScanRejectsStaleDeliveries(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "complete-cas")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now))

	pageOne := ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		ScanGeneration: 1, InputCursor: "", NextCursor: "p2", Now: now,
		Items: []ArchiveInventoryItem{archiveInventoryItemForTest(1, now)},
	}
	require.NoError(d.CommitArchiveInventoryPage(ctx, pageOne))
	finalPage := ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		ScanGeneration: 1, InputCursor: "p2", Exhausted: true, Now: now,
		Items: []ArchiveInventoryItem{archiveInventoryItemForTest(2, now)},
	}
	require.NoError(d.CommitArchiveInventoryPage(ctx, finalPage))
	states, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	require.True(states[0].IssueInventory.Complete())

	itemUpdatedAt := func(number int) time.Time {
		t.Helper()
		var updatedAt time.Time
		require.NoError(d.ReadDB().QueryRowContext(ctx, `
			SELECT provider_updated_at FROM forge_archive_items
			WHERE repo_id = ? AND item_type = 'issue' AND item_number = ?`,
			repoID, number).Scan(&updatedAt))
		return updatedAt
	}
	before := itemUpdatedAt(1)

	// Generation and cursor validation runs before a completed-scan replay can
	// update inventory state.
	newer := archiveInventoryItemForTest(1, now.Add(time.Hour))
	staleGeneration := ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		ScanGeneration: 99, InputCursor: "", NextCursor: "p2", Now: now.Add(time.Minute),
		Items: []ArchiveInventoryItem{newer},
	}
	var stale *StaleArchiveScanError
	require.ErrorAs(d.CommitArchiveInventoryPage(ctx, staleGeneration), &stale)
	assert.Equal(before, itemUpdatedAt(1), "stale generation must not mutate inventory")

	// A same-generation delivery with an unrelated cursor is equally stale.
	staleCursor := staleGeneration
	staleCursor.ScanGeneration, staleCursor.InputCursor = 1, "bogus"
	require.ErrorAs(d.CommitArchiveInventoryPage(ctx, staleCursor), &stale)
	assert.Equal(before, itemUpdatedAt(1), "stale cursor must not mutate inventory")

	// The exact final page (same generation and input cursor) is the one
	// permitted replay: an idempotent no-op that writes nothing.
	replay := finalPage
	replay.Items = []ArchiveInventoryItem{archiveInventoryItemForTest(2, now.Add(time.Hour))}
	require.NoError(d.CommitArchiveInventoryPage(ctx, replay))
	assert.Equal(before, itemUpdatedAt(2), "a final-page replay writes nothing")
	states, err = d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	assert.True(states[0].IssueInventory.Complete())
	assert.Equal(2, states[0].IssueInventory.PageCount)
}

func TestArchiveInventoryPageBoundBlocksScan(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "scan-bound")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now))
	_, err := d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans
		SET page_count = ?, next_cursor = 'deep', status = 'running'
		WHERE repo_id = ? AND scan = 'issue_inventory'`, maxScanPages, repoID)
	require.NoError(err)

	var blocked *ScanBlockedError
	require.ErrorAs(d.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		ScanGeneration: 1, InputCursor: "deep", NextCursor: "deeper", Now: now,
		Items: []ArchiveInventoryItem{archiveInventoryItemForTest(1, now)},
	}), &blocked)
	assert.Equal("page_bound", blocked.Reason)
	states, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	assert.True(states[0].IssueInventory.Blocked())
	require.NotNil(states[0].IssueInventory.LastErrorCode)
	assert.Equal("page_bound", *states[0].IssueInventory.LastErrorCode)
}

func TestArchiveEnsureDiscoveryRejectsMissingReposAtomically(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")

	err := d.EnsureDiscoveryArchives(t.Context(), []int64{repoID, repoID + 1000}, archiveTestTime())
	require.Error(err)
	var missing *ArchiveRepoStateNotFoundError
	require.ErrorAs(err, &missing)
	require.Equal([]int64{repoID + 1000}, missing.RepoIDs)
	states, listErr := d.ListArchiveRepoStates(t.Context(), nil)
	require.NoError(listErr)
	require.Empty(states)
}

func TestArchiveStartFullPromotesDiscoveryAndPreservesResumedProgress(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "widget")
	transientRepoID := insertTestRepo(t, d, "acme", "transient")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID, transientRepoID}, now))
	_, err := d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repos
		SET maintenance_watermark = ?,
			last_error_code = 'repository_blocked', last_error_detail = 'retry me', next_retry_at = NULL
		WHERE repo_id = ?`, now.Add(-time.Hour), repoID)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repos
		SET last_error_code = 'transient', last_error_detail = 'retry me', next_retry_at = ?
		WHERE repo_id = ?`, now.Add(time.Hour), transientRepoID)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans
		SET next_cursor = 'issues-next', status = 'running', page_count = 1
		WHERE repo_id = ? AND scan = 'issue_inventory'`, repoID)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans
		SET next_cursor = 'mrs-next', status = 'running', page_count = 1
		WHERE repo_id = ? AND scan = 'merge_request_inventory'`, repoID)
	require.NoError(err)
	insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeIssue, 7, now.Add(-2*time.Hour))
	insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeMergeRequest, 8, now.Add(-time.Hour))
	insertArchiveProgressForTest(t, d, repoID, ArchiveItemTypeIssue, 7, ArchiveDatasetLookup, ArchiveDatasetProgressComplete)
	insertArchiveProgressForTest(t, d, repoID, ArchiveItemTypeMergeRequest, 8, ArchiveDatasetLookup, ArchiveDatasetProgressFailed)

	require.NoError(d.StartFullArchives(ctx, []int64{repoID, transientRepoID}, now.Add(2*time.Hour)))
	transientStates, err := d.ListArchiveRepoStates(ctx, []int64{transientRepoID})
	require.NoError(err)
	require.Len(transientStates, 1)
	assert.Nil(transientStates[0].LastErrorCode)
	assert.Nil(transientStates[0].LastErrorDetail)
	assert.Nil(transientStates[0].NextRetryAt)
	states, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	require.Len(states, 1)
	state := states[0]
	assert.Equal(ArchiveCollectionModeFull, state.CollectionMode)
	assert.Equal(ArchiveOperatorStateActive, state.OperatorState)
	assert.Equal(now, *state.InitialStartedAt)
	assert.Equal("issues-next", *state.IssueInventory.NextCursor)
	assert.Equal("mrs-next", *state.MergeRequestInventory.NextCursor)
	assert.Nil(state.LastErrorCode)
	assert.Nil(state.LastErrorDetail)
	assert.Nil(state.NextRetryAt)

	assert.Equal(ArchiveDatasetProgressPending,
		archiveProgressStatusForTest(t, d, repoID, ArchiveItemTypeIssue, 7, ArchiveDatasetLookup))
	assert.Equal(ArchiveDatasetProgressPending,
		archiveProgressStatusForTest(t, d, repoID, ArchiveItemTypeMergeRequest, 8, ArchiveDatasetLookup))

	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repos
		SET operator_state = 'paused', maintenance_succeeded_at = ?,
			last_error_code = 'repository_blocked', last_error_detail = 'detail', next_retry_at = NULL
		WHERE repo_id = ?`, now.Add(3*time.Hour), repoID)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans SET status = 'complete'
		WHERE repo_id = ? AND scan = 'issue_inventory'`, repoID)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx,
		`UPDATE forge_archive_dataset_progress SET status = 'complete' WHERE repo_id = ?`, repoID)
	require.NoError(err)
	require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now.Add(5*time.Hour)))
	resumed, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	assert.Equal(ArchiveOperatorStateActive, resumed[0].OperatorState)
	assert.True(resumed[0].IssueInventory.Complete())
	assert.Equal(now.Add(3*time.Hour), *resumed[0].MaintenanceSucceededAt)
	assert.Equal(now, *resumed[0].InitialStartedAt)
	assert.Nil(resumed[0].LastErrorCode)
	assert.Nil(resumed[0].LastErrorDetail)
	assert.Nil(resumed[0].NextRetryAt)
	assert.Equal(ArchiveDatasetProgressComplete,
		archiveProgressStatusForTest(t, d, repoID, ArchiveItemTypeIssue, 7, ArchiveDatasetLookup),
		"a resumed full archive must not requeue satisfied items")
}

func TestArchiveStartFencesOldAuthenticationFailure(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "selected")
	otherID := insertTestRepo(t, d, "acme", "other")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID, otherID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{repoID, otherID}, now))
	for _, id := range []int64{repoID, otherID} {
		for n := 1; n <= 2; n++ {
			insertArchiveItemForTest(t, d, id, ArchiveItemTypeIssue, n, now)
			insertArchiveProgressForTest(t, d, id, ArchiveItemTypeIssue, n, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
		}
	}
	claims, err := d.ClaimArchiveItems(ctx, ClaimArchiveItemOpts{RepoIDs: []int64{repoID}, Now: now}, 2)
	require.NoError(err)
	require.Len(claims, 2)
	fail := func(work ArchiveItemWork, detail string) {
		require.NoError(d.FailArchiveItemSync(ctx, ArchiveItemSyncCommit{
			RepoID: work.RepoID, ItemType: work.ItemType, ItemNumber: work.ItemNumber,
			ScanGeneration: work.ScanGeneration, ErrorDetail: detail, Now: now,
		}, ArchiveErrorCodeAuthentication, nil, true))
	}
	fail(claims[0], "first refusal")
	otherClaims, err := d.ClaimArchiveItems(ctx, ClaimArchiveItemOpts{RepoIDs: []int64{otherID}, Now: now}, 2)
	require.NoError(err)
	require.Len(otherClaims, 2)
	fail(otherClaims[0], "other refusal")
	_, err = d.WriteDB().ExecContext(ctx, `UPDATE forge_archive_dataset_progress
		SET attempt_count = 3,
		    last_error_code = 'transient', last_error_detail = 'earlier failure'
		WHERE repo_id = ? AND item_type = ? AND item_number = ? AND dataset = 'lookup'`,
		repoID, claims[1].ItemType, claims[1].ItemNumber)
	require.NoError(err)
	require.NoError(d.PauseArchives(ctx, []int64{otherID}, now))
	before, err := d.GetDatasetProgress(ctx, repoID, claims[1].ItemType, claims[1].ItemNumber, ArchiveDatasetLookup)
	require.NoError(err)
	otherBefore, err := d.GetDatasetProgress(ctx, otherID, otherClaims[1].ItemType, otherClaims[1].ItemNumber, ArchiveDatasetLookup)
	require.NoError(err)
	require.NoError(d.PauseArchives(ctx, []int64{repoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now.Add(time.Minute)))
	fail(claims[1], "late refusal")
	states, err := d.ListArchiveRepoStates(ctx, []int64{repoID, otherID})
	require.NoError(err)
	require.Len(states, 2)
	assert.Nil(states[0].LastErrorCode)
	assert.Nil(states[0].LastErrorDetail)
	assert.Nil(states[0].NextRetryAt)
	require.NotNil(states[1].LastErrorCode)
	assert.Equal(string(ArchiveErrorCodeAuthentication), *states[1].LastErrorCode)
	require.NotNil(states[1].LastErrorDetail)
	assert.Equal("other refusal", *states[1].LastErrorDetail)
	progress, err := d.GetDatasetProgress(ctx, repoID, claims[1].ItemType, claims[1].ItemNumber, ArchiveDatasetLookup)
	require.NoError(err)
	assert.Greater(progress.ScanGeneration, before.ScanGeneration)
	before.ScanGeneration = progress.ScanGeneration
	before.UpdatedAt = progress.UpdatedAt
	assert.Equal(before, progress)
	otherAfter, err := d.GetDatasetProgress(ctx, otherID, otherClaims[1].ItemType, otherClaims[1].ItemNumber, ArchiveDatasetLookup)
	require.NoError(err)
	assert.Equal(otherBefore, otherAfter)
	fresh, err := d.ClaimArchiveItem(ctx, ClaimArchiveItemOpts{RepoIDs: []int64{repoID}, Now: now.Add(time.Minute)})
	require.NoError(err)
	require.NotNil(fresh)
	fail(*fresh, "fresh refusal")
	states, err = d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	require.NotNil(states[0].LastErrorCode)
	assert.Equal(string(ArchiveErrorCodeAuthentication), *states[0].LastErrorCode)
	assert.Equal("fresh refusal", *states[0].LastErrorDetail)
	assert.Nil(states[0].NextRetryAt)
}

func TestArchiveStartClearsBlocksAndRetainsBudgetFailure(t *testing.T) {
	t.Parallel()

	now := archiveTestTime()
	activeUpdatedAt := now.Add(6 * time.Hour)
	retryAt := now.Add(7 * time.Hour)
	for _, tt := range []struct {
		name    string
		code    ArchiveErrorCode
		detail  string
		retryAt *time.Time
		clears  bool
	}{
		{name: "authentication", code: ArchiveErrorCodeAuthentication, detail: "credentials rejected", retryAt: &retryAt, clears: true},
		{name: "repository", code: ArchiveErrorCodeRepoBlocked, detail: "provider contract", retryAt: &retryAt, clears: true},
		{name: "budget", code: ArchiveErrorCodeBudgetExhausted, detail: "budget exhausted", retryAt: &retryAt},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			repoID := insertTestRepo(t, d, "acme", tt.name)
			require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
			insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeIssue, 1, now)
			insertArchiveProgressForTest(t, d, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
			require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now))
			_, err := d.WriteDB().ExecContext(ctx, `
				UPDATE forge_archive_repos
				SET last_error_code = ?, last_error_detail = ?, next_retry_at = ?, updated_at = ?
				WHERE repo_id = ?`, tt.code, tt.detail, tt.retryAt, activeUpdatedAt, repoID)
			require.NoError(err)
			before, err := d.GetDatasetProgress(ctx, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup)
			require.NoError(err)

			require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now.Add(8*time.Hour)))
			active, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
			require.NoError(err)
			require.Len(active, 1)
			require.NotNil(active[0].LastErrorCode)
			require.NotNil(active[0].LastErrorDetail)
			assert.Equal(string(tt.code), *active[0].LastErrorCode)
			assert.Equal(tt.detail, *active[0].LastErrorDetail)
			assert.Equal(tt.retryAt, active[0].NextRetryAt)
			assert.Equal(activeUpdatedAt, active[0].UpdatedAt)
			activeProgress, err := d.GetDatasetProgress(ctx, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup)
			require.NoError(err)
			assert.Equal(before.ScanGeneration, activeProgress.ScanGeneration)

			require.NoError(d.PauseArchives(ctx, []int64{repoID}, now.Add(9*time.Hour)))
			require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now.Add(10*time.Hour)))
			restarted, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
			require.NoError(err)
			require.Len(restarted, 1)
			assert.Equal(ArchiveOperatorStateActive, restarted[0].OperatorState)
			if tt.clears {
				assert.Nil(restarted[0].LastErrorCode)
				assert.Nil(restarted[0].LastErrorDetail)
				assert.Nil(restarted[0].NextRetryAt)
				return
			}
			require.NotNil(restarted[0].LastErrorCode)
			assert.Equal(string(tt.code), *restarted[0].LastErrorCode)
			require.NotNil(restarted[0].LastErrorDetail)
			assert.Equal(tt.detail, *restarted[0].LastErrorDetail)
			assert.Equal(tt.retryAt, restarted[0].NextRetryAt)
		})
	}
}

func TestArchiveStartAndPauseAreAtomicAndIdempotent(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	firstRepoID := insertTestRepo(t, d, "acme", "one")
	secondRepoID := insertTestRepo(t, d, "acme", "two")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{firstRepoID}, now))

	err := d.StartFullArchives(ctx, []int64{firstRepoID, secondRepoID}, now.Add(time.Hour))
	require.Error(err)
	var missing *ArchiveRepoStateNotFoundError
	require.ErrorAs(err, &missing)
	require.Equal([]int64{secondRepoID}, missing.RepoIDs)
	states, listErr := d.ListArchiveRepoStates(ctx, []int64{firstRepoID})
	require.NoError(listErr)
	assert.Equal(ArchiveCollectionModeDiscovery, states[0].CollectionMode)

	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{secondRepoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{firstRepoID, secondRepoID}, now.Add(time.Hour)))
	require.NoError(d.StartFullArchives(ctx, []int64{secondRepoID, firstRepoID}, now.Add(2*time.Hour)))
	require.NoError(d.PauseArchives(ctx, []int64{firstRepoID, secondRepoID}, now.Add(3*time.Hour)))
	require.NoError(d.PauseArchives(ctx, []int64{secondRepoID, firstRepoID}, now.Add(4*time.Hour)))
	require.NoError(d.StartFullArchives(ctx, nil, now))
	require.NoError(d.PauseArchives(ctx, nil, now))

	states, err = d.ListArchiveRepoStates(ctx, nil)
	require.NoError(err)
	require.Len(states, 2)
	assert.Equal(firstRepoID, states[0].RepoID)
	assert.Equal(secondRepoID, states[1].RepoID)
	assert.Equal(ArchiveOperatorStatePaused, states[0].OperatorState)
	assert.Equal(ArchiveOperatorStatePaused, states[1].OperatorState)
	assert.Equal(now, *states[0].InitialStartedAt)
	assert.Equal(now, *states[1].InitialStartedAt)
}

func TestClaimArchiveItemsReturnsOldestDueAcrossRepositories(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	firstRepoID := insertTestRepoWithHost(t, d, "acme", "widget", "github.com")
	secondRepoID := insertTestRepoWithHost(t, d, "acme", "widget", "github.example.com")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{firstRepoID, secondRepoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{firstRepoID, secondRepoID}, now))

	type item struct {
		repoID   int64
		itemType ArchiveItemType
		number   int
	}
	created := now.Add(-4 * time.Hour)
	byAge := []item{
		{firstRepoID, ArchiveItemTypeIssue, 1},
		{secondRepoID, ArchiveItemTypeIssue, 1},
		{firstRepoID, ArchiveItemTypeIssue, 2},
		{secondRepoID, ArchiveItemTypeMergeRequest, 2},
		{firstRepoID, ArchiveItemTypeMergeRequest, 3},
		{firstRepoID, ArchiveItemTypeIssue, 4},
	}
	for age, due := range byAge {
		insertArchiveItemForTest(t, d, due.repoID, due.itemType, due.number, created.Add(time.Duration(age)*time.Minute))
		insertArchiveProgressForTest(t, d, due.repoID, due.itemType, due.number, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
	}

	claimed, err := d.ClaimArchiveItems(ctx, ClaimArchiveItemOpts{
		RepoIDs: []int64{secondRepoID, firstRepoID}, Now: now,
	}, 4)
	require.NoError(err)
	var got []item
	for _, work := range claimed {
		got = append(got, item{work.RepoID, work.ItemType, work.ItemNumber})
	}
	require.Equal(byAge[:4], got)
}

func TestArchiveClaimItemUsesEligibleDueWorkAndStableOrder(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	firstRepoID := insertTestRepoWithHost(t, d, "acme", "widget", "github.com")
	secondRepoID := insertTestRepoWithHost(t, d, "acme", "widget", "github.example.com")
	unconfiguredRepoID := insertTestRepoWithHost(t, d, "acme", "widget", "git.example.com")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{firstRepoID, secondRepoID, unconfiguredRepoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{firstRepoID, secondRepoID, unconfiguredRepoID}, now))

	oldest := now.Add(-4 * time.Hour)
	insertArchiveItemForTest(t, d, unconfiguredRepoID, ArchiveItemTypeIssue, 1, oldest.Add(-time.Hour))
	insertArchiveProgressForTest(t, d, unconfiguredRepoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
	insertArchiveItemForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 1, oldest)
	insertArchiveProgressForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
	insertArchiveItemForTest(t, d, secondRepoID, ArchiveItemTypeIssue, 1, oldest)
	insertArchiveProgressForTest(t, d, secondRepoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
	insertArchiveItemForTest(t, d, firstRepoID, ArchiveItemTypeMergeRequest, 1, oldest)
	insertArchiveProgressForTest(t, d, firstRepoID, ArchiveItemTypeMergeRequest, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
	insertArchiveItemForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 2, oldest.Add(-time.Minute))
	insertArchiveProgressForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 2, ArchiveDatasetLookup, ArchiveDatasetProgressFailed)
	_, err := d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_dataset_progress
		SET next_retry_at = ?
		WHERE repo_id = ? AND item_type = 'issue' AND item_number = 2`,
		formatDatasetProgressTime(now.Add(time.Hour)), firstRepoID)
	require.NoError(err)
	insertArchiveItemForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 3, oldest.Add(-2*time.Minute))
	insertArchiveProgressForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 3, ArchiveDatasetLookup, ArchiveDatasetProgressComplete)
	insertArchiveItemForTest(t, d, firstRepoID, ArchiveItemTypeMergeRequest, 4, oldest.Add(-3*time.Minute))
	insertArchiveProgressForTest(t, d, firstRepoID, ArchiveItemTypeMergeRequest, 4, ArchiveDatasetLookup, ArchiveDatasetProgressUnsupported)
	insertArchiveItemForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 5, oldest.Add(-4*time.Minute))
	insertArchiveProgressForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 5, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_items SET lifecycle_state = 'removed_upstream'
		WHERE repo_id = ? AND item_type = 'issue' AND item_number = 5`, firstRepoID)
	require.NoError(err)

	var candidateRepoIDs []int64
	claim, err := d.claimArchiveItem(ctx, ClaimArchiveItemOpts{
		RepoIDs: []int64{secondRepoID, firstRepoID},
		Now:     now,
	}, func(candidates []ArchiveItemWork) {
		for _, candidate := range candidates {
			candidateRepoIDs = append(candidateRepoIDs, candidate.RepoID)
		}
	})
	require.NoError(err)
	require.NotNil(claim)
	assert.Equal([]int64{firstRepoID, secondRepoID}, candidateRepoIDs)
	assert.Equal(firstRepoID, claim.RepoID)
	assert.Equal(ArchiveItemTypeIssue, claim.ItemType)
	assert.Equal(1, claim.ItemNumber)

	again, err := d.ClaimArchiveItem(ctx, ClaimArchiveItemOpts{
		RepoIDs: []int64{firstRepoID, secondRepoID},
		Now:     now,
	})
	require.NoError(err)
	require.NotNil(again)
	assert.Equal(*claim, *again)

	require.NoError(d.PauseArchives(ctx, []int64{firstRepoID}, now))
	claim, err = d.ClaimArchiveItem(ctx, ClaimArchiveItemOpts{
		RepoIDs: []int64{firstRepoID, secondRepoID},
		Now:     now,
	})
	require.NoError(err)
	require.NotNil(claim)
	assert.Equal(secondRepoID, claim.RepoID)

	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repos SET next_retry_at = ? WHERE repo_id = ?`,
		now.Add(time.Hour), secondRepoID)
	require.NoError(err)
	claim, err = d.ClaimArchiveItem(ctx, ClaimArchiveItemOpts{
		RepoIDs: []int64{firstRepoID, secondRepoID},
		Now:     now,
	})
	require.NoError(err)
	assert.Nil(claim)
}

func TestArchiveClaimItemExcludesFeatureScope(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "feature-scope")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now))
	insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeIssue, 1, now.Add(-time.Hour))
	insertArchiveProgressForTest(
		t, d, repoID, ArchiveItemTypeIssue, 1,
		ArchiveDatasetLookup, ArchiveDatasetProgressPending,
	)
	insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeMergeRequest, 2, now)
	insertArchiveProgressForTest(
		t, d, repoID, ArchiveItemTypeMergeRequest, 2,
		ArchiveDatasetLookup, ArchiveDatasetProgressPending,
	)

	claim, err := d.ClaimArchiveItem(ctx, ClaimArchiveItemOpts{
		RepoIDs: []int64{repoID},
		Now:     now,
		ExcludedScopes: []ArchiveItemScope{{
			RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		}},
	})
	require.NoError(err)
	require.NotNil(claim)
	assert.Equal(ArchiveItemTypeMergeRequest, claim.ItemType)
	assert.Equal(2, claim.ItemNumber)
}

func TestArchivePromptRediscoveryMakesTerminalItemClaimable(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, database, "acme", "restored")
	require.NoError(database.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(database.StartFullArchives(ctx, []int64{repoID}, now))
	item := archiveInventoryItemForTest(7, now)
	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		RefreshReason: ArchiveRefreshReasonInitial, ScanGeneration: 1,
		Exhausted: true, Items: []ArchiveInventoryItem{item}, Now: now,
	}))
	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeMergeRequest,
		RefreshReason: ArchiveRefreshReasonInitial, ScanGeneration: 1,
		Exhausted: true, Now: now,
	}))
	progress, err := database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeIssue, item.Number, ArchiveDatasetLookup,
	)
	require.NoError(err)
	require.NoError(database.CommitArchiveItemSync(ctx, ArchiveItemSyncCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue, ItemNumber: item.Number,
		ScanGeneration: progress.ScanGeneration, Outcome: ArchiveLookupRemoved, Now: now.Add(time.Minute),
	}))
	claim, err := database.ClaimArchiveItem(ctx, ClaimArchiveItemOpts{RepoIDs: []int64{repoID}, Now: now.Add(2 * time.Minute)})
	require.NoError(err)
	assert.Nil(claim)
	state, err := database.BeginArchivePromptMaintenance(
		ctx, repoID, now, now.Add(3*time.Minute),
	)
	require.NoError(err)

	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		RefreshReason: ArchiveRefreshReasonPrompt, ScanGeneration: state.MaintenanceIssues.Generation,
		Exhausted: true, Items: []ArchiveInventoryItem{item}, Now: now.Add(3 * time.Minute),
	}))
	refreshed, err := database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeIssue, item.Number, ArchiveDatasetLookup,
	)
	require.NoError(err)
	assert.Equal(ArchiveDatasetProgressPending, refreshed.Status)
	assert.Greater(refreshed.ScanGeneration, progress.ScanGeneration)
	claim, err = database.ClaimArchiveItem(ctx, ClaimArchiveItemOpts{
		RepoIDs: []int64{repoID}, Now: now.Add(4 * time.Minute),
	})
	require.NoError(err)
	require.NotNil(claim)
	assert.Equal(item.Number, claim.ItemNumber)
}

func TestArchivePromptReopensEqualOrNewerObservations(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	discoveredAt := archiveTestTime()
	promptSince := discoveredAt.Add(time.Hour)
	repoID := insertTestRepo(t, database, "acme", "selective-refresh")
	require.NoError(database.EnsureDiscoveryArchives(ctx, []int64{repoID}, discoveredAt))
	require.NoError(database.StartFullArchives(ctx, []int64{repoID}, discoveredAt))

	equal := archiveInventoryItemForTest(1, promptSince.Add(time.Hour))
	changed := archiveInventoryItemForTest(2, promptSince.Add(2*time.Hour))
	stale := archiveInventoryItemForTest(3, promptSince.Add(3*time.Hour))
	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		RefreshReason: ArchiveRefreshReasonInitial, ScanGeneration: 1,
		Exhausted: true,
		Items:     []ArchiveInventoryItem{equal, changed, stale},
		Now:       discoveredAt,
	}))
	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeMergeRequest,
		RefreshReason: ArchiveRefreshReasonInitial, ScanGeneration: 1,
		Exhausted: true, Now: discoveredAt,
	}))
	_, err := database.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_dataset_progress SET status = 'complete'
		WHERE repo_id = ?`, repoID)
	require.NoError(err)
	_, err = database.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repos SET initial_completed_at = ? WHERE repo_id = ?`,
		discoveredAt, repoID)
	require.NoError(err)

	state, err := database.BeginArchivePromptMaintenance(
		ctx, repoID, promptSince, promptSince.Add(time.Minute),
	)
	require.NoError(err)
	changed.ProviderUpdatedAt = changed.ProviderUpdatedAt.Add(time.Minute)
	stale.ProviderUpdatedAt = stale.ProviderUpdatedAt.Add(-time.Minute)
	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		RefreshReason:  ArchiveRefreshReasonPrompt,
		ScanGeneration: state.MaintenanceIssues.Generation,
		Exhausted:      true,
		Items:          []ArchiveInventoryItem{equal, changed, stale},
		Now:            promptSince.Add(2 * time.Minute),
	}))

	assert.Equal(
		ArchiveDatasetProgressPending,
		archiveProgressStatusForTest(t, database, repoID, ArchiveItemTypeIssue, equal.Number, ArchiveDatasetLookup),
	)
	assert.Equal(
		ArchiveDatasetProgressPending,
		archiveProgressStatusForTest(t, database, repoID, ArchiveItemTypeIssue, changed.Number, ArchiveDatasetLookup),
	)
	assert.Equal(
		ArchiveDatasetProgressComplete,
		archiveProgressStatusForTest(t, database, repoID, ArchiveItemTypeIssue, stale.Number, ArchiveDatasetLookup),
	)
}

func TestCommitArchiveItemSyncRejectsMismatchedMergeEvidence(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, database, "acme", "verified-merge")
	require.NoError(database.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(database.StartFullArchives(ctx, []int64{repoID}, now))
	mergedAt := now.Add(-time.Hour)
	_, err := database.UpsertMergeRequest(ctx, &MergeRequest{
		RepoID: repoID, PlatformID: 7, Number: 7,
		State: MergeRequestStateMerged, PlatformHeadSHA: "head-sha",
		MergeCommitSHA: "replacement-merge-sha", FilesChanged: new(9),
		CreatedAt: mergedAt.Add(-time.Hour), UpdatedAt: mergedAt,
		LastActivityAt: mergedAt, MergedAt: &mergedAt, ClosedAt: &mergedAt,
	})
	require.NoError(err)
	insertArchiveItemForTest(
		t, database, repoID, ArchiveItemTypeMergeRequest, 7, mergedAt,
	)
	insertArchiveProgressForTest(
		t, database, repoID, ArchiveItemTypeMergeRequest, 7,
		ArchiveDatasetLookup, ArchiveDatasetProgressPending,
	)
	progress, err := database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeMergeRequest, 7, ArchiveDatasetLookup,
	)
	require.NoError(err)

	err = database.CommitArchiveItemSync(ctx, ArchiveItemSyncCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeMergeRequest, ItemNumber: 7,
		ScanGeneration: progress.ScanGeneration, Outcome: ArchiveLookupPresent,
		MergeRequestEvidence: &ArchiveMergeRequestEvidence{
			Merged: true, HeadSHA: "head-sha", MergeCommitSHA: "canonical-merge-sha",
			FilesChanged: new(4),
		},
		Now: now,
	})
	require.ErrorIs(err, ErrArchiveItemEvidenceChanged)
	assert.Equal(
		ArchiveDatasetProgressPending,
		archiveProgressStatusForTest(
			t, database, repoID, ArchiveItemTypeMergeRequest, 7, ArchiveDatasetLookup,
		),
	)
}

func TestRequeueArchiveLifecycleDetailsOnlyReopensIncompleteGitHubRows(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, database, "acme", "metrics")
	require.NoError(database.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(database.StartFullArchives(ctx, []int64{repoID}, now))
	prepareLifecycleArchiveCoverage(t, database, repoID, now)
	mergedAt := now.Add(-time.Hour)
	mrID, err := database.UpsertMergeRequest(ctx, &MergeRequest{
		RepoID: repoID, PlatformID: 7, Number: 7, State: "merged",
		CreatedAt: mergedAt.Add(-time.Hour), UpdatedAt: mergedAt,
		LastActivityAt: mergedAt, MergedAt: &mergedAt,
	})
	require.NoError(err)
	insertArchiveItemForTest(t, database, repoID, ArchiveItemTypeMergeRequest, 7, mergedAt)
	insertArchiveProgressForTest(
		t, database, repoID, ArchiveItemTypeMergeRequest, 7,
		ArchiveDatasetLookup, ArchiveDatasetProgressComplete,
	)
	_, err = database.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_dataset_progress
		SET scan_generation = ?
		WHERE repo_id = ? AND item_type = 'merge_request'
		  AND item_number = 7 AND dataset = 'lookup'`, int64(1<<32), repoID)
	require.NoError(err)
	issueID := insertArchiveReportIssue(
		t, database, repoID, 8, "issue-8", "Closed issue", "author", mergedAt.Add(-time.Hour),
	)
	_, err = database.WriteDB().ExecContext(ctx, `
		UPDATE forge_issues SET state = 'closed', closed_at = ? WHERE id = ?`,
		mergedAt, issueID)
	require.NoError(err)
	insertArchiveItemForTest(t, database, repoID, ArchiveItemTypeIssue, 8, mergedAt)
	insertArchiveProgressForTest(
		t, database, repoID, ArchiveItemTypeIssue, 8,
		ArchiveDatasetLookup, ArchiveDatasetProgressComplete,
	)
	insertArchiveReportIssueEvent(
		t, database, issueID, "closed", "closed-8-old", "", "old-closer",
		mergedAt.Add(-time.Hour),
	)

	require.NoError(database.RequeueArchiveLifecycleDetails(ctx, []int64{repoID}, now))
	progress, err := database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeMergeRequest, 7, ArchiveDatasetLookup,
	)
	require.NoError(err)
	assert.Equal(ArchiveDatasetProgressPending, progress.Status)
	assert.Zero(progress.ScanGeneration % 2)
	issueProgress, err := database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeIssue, 8, ArchiveDatasetLookup,
	)
	require.NoError(err)
	assert.Equal(ArchiveDatasetProgressPending, issueProgress.Status)

	_, err = database.WriteDB().ExecContext(ctx, `
		UPDATE forge_merge_requests
		SET files_changed = 1, merge_commit_sha = 'abc123'
		WHERE repo_id = ? AND number = 7`, repoID)
	require.NoError(err)
	insertArchiveReportMREvent(
		t, database, mrID, "merged", "merged-7", "", "merger", mergedAt,
	)
	insertArchiveReportIssueEvent(
		t, database, issueID, "closed", "closed-8", "", "closer", mergedAt,
	)
	_, err = database.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_dataset_progress
		SET status = 'complete'
		WHERE repo_id = ? AND (
			(item_type = 'merge_request' AND item_number = 7)
			OR (item_type = 'issue' AND item_number = 8)
		)`, repoID)
	require.NoError(err)

	require.NoError(database.RequeueArchiveLifecycleDetails(ctx, []int64{repoID}, now.Add(time.Minute)))
	progress, err = database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeMergeRequest, 7, ArchiveDatasetLookup,
	)
	require.NoError(err)
	assert.Equal(ArchiveDatasetProgressComplete, progress.Status)
	issueProgress, err = database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeIssue, 8, ArchiveDatasetLookup,
	)
	require.NoError(err)
	assert.Equal(ArchiveDatasetProgressComplete, issueProgress.Status)
}

func TestRequeueArchiveLifecycleDetailsChecksUnavailableDataOnlyOnce(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, database, "acme", "unavailable")
	require.NoError(database.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(database.StartFullArchives(ctx, []int64{repoID}, now))
	prepareLifecycleArchiveCoverage(t, database, repoID, now)
	mergedAt := now.Add(-time.Hour)
	_, err := database.UpsertMergeRequest(ctx, &MergeRequest{
		RepoID: repoID, PlatformID: 7, Number: 7, State: "merged",
		CreatedAt: mergedAt.Add(-time.Hour), UpdatedAt: mergedAt,
		LastActivityAt: mergedAt, MergedAt: &mergedAt,
	})
	require.NoError(err)
	insertArchiveItemForTest(
		t, database, repoID, ArchiveItemTypeMergeRequest, 7, mergedAt,
	)
	insertArchiveProgressForTest(
		t, database, repoID, ArchiveItemTypeMergeRequest, 7,
		ArchiveDatasetLookup, ArchiveDatasetProgressComplete,
	)

	require.NoError(database.RequeueArchiveLifecycleDetails(ctx, []int64{repoID}, now))
	progress, err := database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeMergeRequest, 7, ArchiveDatasetLookup,
	)
	require.NoError(err)
	require.Equal(ArchiveDatasetProgressPending, progress.Status)
	require.NoError(database.CommitArchiveItemSync(ctx, ArchiveItemSyncCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeMergeRequest, ItemNumber: 7,
		ScanGeneration: progress.ScanGeneration, Outcome: ArchiveLookupPresent,
		Now: now.Add(time.Minute),
	}))

	require.NoError(database.RequeueArchiveLifecycleDetails(
		ctx, []int64{repoID}, now.Add(2*time.Minute),
	))
	progress, err = database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeMergeRequest, 7, ArchiveDatasetLookup,
	)
	require.NoError(err)
	assert.Equal(ArchiveDatasetProgressComplete, progress.Status)
}

func TestRequeueArchiveLifecycleDetailsIncludesSupportedProviderRows(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"gitlab", "gitea", "forgejo"} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			database := openTestDB(t)
			ctx := t.Context()
			now := archiveTestTime()
			repoID, err := seedTestRepo(ctx, database, RepoIdentity{
				Platform: provider, PlatformHost: provider + ".example.com",
				Owner: "acme", Name: "metrics",
			})
			require.NoError(err)
			require.NoError(database.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
			require.NoError(database.StartFullArchives(ctx, []int64{repoID}, now))
			prepareLifecycleArchiveCoverage(t, database, repoID, now)
			mergedAt := now.Add(-time.Hour)
			_, err = database.UpsertMergeRequest(ctx, &MergeRequest{
				RepoID: repoID, PlatformID: 7, Number: 7, State: "merged",
				CreatedAt: mergedAt.Add(-time.Hour), UpdatedAt: mergedAt,
				LastActivityAt: mergedAt, MergedAt: &mergedAt,
			})
			require.NoError(err)
			insertArchiveItemForTest(
				t, database, repoID, ArchiveItemTypeMergeRequest, 7, mergedAt,
			)
			insertArchiveProgressForTest(
				t, database, repoID, ArchiveItemTypeMergeRequest, 7,
				ArchiveDatasetLookup, ArchiveDatasetProgressComplete,
			)

			require.NoError(database.RequeueArchiveLifecycleDetails(ctx, []int64{repoID}, now))
			progress, err := database.GetDatasetProgress(
				ctx, repoID, ArchiveItemTypeMergeRequest, 7, ArchiveDatasetLookup,
			)
			require.NoError(err)
			require.Equal(ArchiveDatasetProgressPending, progress.Status)
		})
	}
}

func TestRequeueArchiveLifecycleDetailsIncludesGitLabKnownMergeRequests(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID, err := seedTestRepo(ctx, database, RepoIdentity{
		Platform: "gitlab", PlatformHost: "gitlab.example.com",
		Owner: "acme", Name: "metrics",
	})
	require.NoError(err)
	require.NoError(database.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(database.StartFullArchives(ctx, []int64{repoID}, now))
	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeMergeRequest,
		RefreshReason: ArchiveRefreshReasonInitial, ScanGeneration: 1,
		Exhausted: true, Coverage: ArchiveCoverageUnsupported, Now: now,
	}))
	mergedAt := now.Add(-time.Hour)
	_, err = database.UpsertMergeRequest(ctx, &MergeRequest{
		RepoID: repoID, PlatformID: 7, Number: 7, State: "merged",
		CreatedAt: mergedAt.Add(-time.Hour), UpdatedAt: mergedAt,
		LastActivityAt: mergedAt, MergedAt: &mergedAt,
	})
	require.NoError(err)
	insertArchiveItemForTest(
		t, database, repoID, ArchiveItemTypeMergeRequest, 7, mergedAt,
	)
	insertArchiveProgressForTest(
		t, database, repoID, ArchiveItemTypeMergeRequest, 7,
		ArchiveDatasetLookup, ArchiveDatasetProgressComplete,
	)

	require.NoError(database.RequeueArchiveLifecycleDetails(ctx, []int64{repoID}, now))
	progress, err := database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeMergeRequest, 7, ArchiveDatasetLookup,
	)
	require.NoError(err)
	require.Equal(ArchiveDatasetProgressPending, progress.Status)
}

func TestReconcileArchiveCoverageRequeuesKnownItemsWhenInventoryReturns(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID, err := seedTestRepo(ctx, database, RepoIdentity{
		Platform: "gitea", PlatformHost: "gitea.example.com",
		Owner: "acme", Name: "metrics",
	})
	require.NoError(err)
	require.NoError(database.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(database.StartFullArchives(ctx, []int64{repoID}, now))
	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeMergeRequest,
		RefreshReason: ArchiveRefreshReasonInitial, ScanGeneration: 1,
		Exhausted: true, Coverage: ArchiveCoverageUnsupported, Now: now,
	}))
	mergedAt := now.Add(-time.Hour)
	_, err = database.UpsertMergeRequest(ctx, &MergeRequest{
		RepoID: repoID, PlatformID: 7, Number: 7, State: "merged",
		CreatedAt: mergedAt.Add(-time.Hour), UpdatedAt: mergedAt,
		LastActivityAt: mergedAt, MergedAt: &mergedAt,
	})
	require.NoError(err)
	insertArchiveItemForTest(
		t, database, repoID, ArchiveItemTypeMergeRequest, 7, mergedAt,
	)
	insertArchiveProgressForTest(
		t, database, repoID, ArchiveItemTypeMergeRequest, 7,
		ArchiveDatasetLookup, ArchiveDatasetProgressComplete,
	)
	_, err = database.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_dataset_progress
		SET scan_generation = ?
		WHERE repo_id = ? AND item_type = 'merge_request'
		  AND item_number = 7 AND dataset = 'lookup'`,
		archiveLifecycleDetailsGeneration, repoID)
	require.NoError(err)

	require.NoError(database.ReconcileArchiveCoverage(ctx, repoID, ArchiveCoverageSet{
		Issues: ArchiveCoverageUnsupported, MergeRequests: ArchiveCoverageSupported,
		Comments: ArchiveCoverageUnsupported, Reviews: ArchiveCoverageUnsupported,
		InlineComments: ArchiveCoverageUnsupported,
	}, now.Add(time.Minute)))
	progress, err := database.GetDatasetProgress(
		ctx, repoID, ArchiveItemTypeMergeRequest, 7, ArchiveDatasetLookup,
	)
	require.NoError(err)
	require.Equal(ArchiveDatasetProgressPending, progress.Status)
	require.Greater(progress.ScanGeneration, archiveLifecycleDetailsGeneration)
}

func TestReconcileArchiveInventoryAvailablePreservesPromptBoundary(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, database, "acme", "reenabled-issues")
	require.NoError(database.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(database.StartFullArchives(ctx, []int64{repoID}, now))
	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		RefreshReason: ArchiveRefreshReasonInitial, ScanGeneration: 1,
		Exhausted: true, Coverage: ArchiveCoverageUnsupported, Now: now,
	}))
	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeMergeRequest,
		RefreshReason: ArchiveRefreshReasonInitial, ScanGeneration: 1,
		Exhausted: true, Coverage: ArchiveCoverageSupported, Now: now,
	}))
	insertArchiveItemForTest(t, database, repoID, ArchiveItemTypeIssue, 7, now)
	insertArchiveProgressForTest(
		t, database, repoID, ArchiveItemTypeIssue, 7,
		ArchiveDatasetLookup, ArchiveDatasetProgressComplete,
	)
	promptAt := now.Add(time.Hour)
	before, err := database.BeginArchivePromptMaintenance(ctx, repoID, now, promptAt)
	require.NoError(err)
	require.NotNil(before.PromptScanStartedAt)

	require.NoError(database.CommitArchiveInventoryPage(ctx, ArchiveInventoryCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue,
		RefreshReason:  ArchiveRefreshReasonPrompt,
		ScanGeneration: before.MaintenanceIssues.Generation,
		InputCursor:    before.MaintenanceIssues.Cursor(), Exhausted: true,
		InventoryAvailable: true, Now: promptAt,
	}))

	states, err := database.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	require.Len(states, 1)
	state := states[0]
	assert.False(state.IssueInventory.Complete())
	assert.Greater(state.IssueInventory.Generation, before.IssueInventory.Generation)
	assert.Equal(ArchiveCoverageUnknown, state.IssuesCoverage)
	assert.Nil(state.InitialCompletedAt)
	require.NotNil(state.PromptScanStartedAt)
	assert.Equal(promptAt, *state.PromptScanStartedAt)
	assert.Equal(before.MaintenanceIssues.Generation, state.MaintenanceIssues.Generation)
	assert.Equal(
		ArchiveDatasetProgressPending,
		archiveProgressStatusForTest(
			t, database, repoID, ArchiveItemTypeIssue, 7, ArchiveDatasetLookup,
		),
	)
}

func prepareLifecycleArchiveCoverage(
	t *testing.T,
	database *DB,
	repoID int64,
	now time.Time,
) {
	t.Helper()
	require := require.New(t)
	for _, itemType := range []ArchiveItemType{
		ArchiveItemTypeIssue, ArchiveItemTypeMergeRequest,
	} {
		require.NoError(database.CommitArchiveInventoryPage(t.Context(), ArchiveInventoryCommit{
			RepoID: repoID, ItemType: itemType,
			RefreshReason: ArchiveRefreshReasonInitial, ScanGeneration: 1,
			Exhausted: true, Now: now,
		}))
	}
	require.NoError(database.ReconcileArchiveCoverage(t.Context(), repoID, ArchiveCoverageSet{
		Issues: ArchiveCoverageSupported, MergeRequests: ArchiveCoverageSupported,
		Comments: ArchiveCoverageSupported, Reviews: ArchiveCoverageSupported,
		InlineComments: ArchiveCoverageSupported,
	}, now))
}

func TestArchiveClaimItemExcludesDiscoveryAndEmptyEligibility(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "widget")
	require.NoError(d.EnsureDiscoveryArchives(t.Context(), []int64{repoID}, now))
	insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeIssue, 1, now)
	insertArchiveProgressForTest(t, d, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)

	claim, err := d.ClaimArchiveItem(t.Context(), ClaimArchiveItemOpts{RepoIDs: []int64{repoID}, Now: now})
	require.NoError(err)
	assert.Nil(claim)
	claim, err = d.ClaimArchiveItem(t.Context(), ClaimArchiveItemOpts{Now: now})
	require.NoError(err)
	assert.Nil(claim)
}

func TestArchiveDeriveProgressStatusAndOrderedPhases(t *testing.T) {
	t.Parallel()

	now := archiveTestTime()
	completedAt := now.Add(-time.Hour)
	watermark := now.Add(-30 * time.Minute)
	succeededBeforeWatermark := now.Add(-2 * time.Hour)
	budgetReset := now.Add(15 * time.Minute)
	expiredBudgetReset := now.Add(-time.Minute)
	base := ArchiveRepoState{
		RepoID:                   42,
		CollectionMode:           ArchiveCollectionModeFull,
		OperatorState:            ArchiveOperatorStateActive,
		IssueInventory:           ArchiveScanState{Generation: 1, Status: ArchiveScanComplete},
		MergeRequestInventory:    ArchiveScanState{Generation: 1, Status: ArchiveScanComplete},
		MaintenanceIssues:        ArchiveScanState{Generation: 1, Status: ArchiveScanPending},
		MaintenanceMergeRequests: ArchiveScanState{Generation: 1, Status: ArchiveScanPending},
		InitialCompletedAt:       &completedAt,
	}
	tests := []struct {
		name              string
		mutateState       func(*ArchiveRepoState)
		counts            ArchiveProgressCounts
		wantStatus        ArchiveStatus
		wantPhases        []ArchivePhase
		wantBudgetWaitTil *time.Time
	}{
		{
			name: "interleaved inventories and hydration",
			mutateState: func(state *ArchiveRepoState) {
				state.IssueInventory.Status = ArchiveScanPending
				state.MergeRequestInventory.Status = ArchiveScanPending
				state.InitialCompletedAt = nil
			},
			counts:     ArchiveProgressCounts{ItemCount: 3, PendingItemCount: 1, DueItemCount: 1},
			wantStatus: ArchiveStatusRunning,
			wantPhases: []ArchivePhase{
				ArchivePhaseIssueInventory,
				ArchivePhaseMergeRequestInventory,
				ArchivePhaseHydration,
			},
		},
		{
			name: "maintenance remains gated by hydration",
			mutateState: func(state *ArchiveRepoState) {
				state.MaintenanceWatermark = &watermark
				state.MaintenanceSucceededAt = &succeededBeforeWatermark
				state.InitialCompletedAt = nil
			},
			counts:     ArchiveProgressCounts{ItemCount: 1, PendingItemCount: 1, DueItemCount: 1},
			wantStatus: ArchiveStatusRunning,
			wantPhases: []ArchivePhase{ArchivePhaseHydration},
		},
		{
			name: "prompt maintenance runs after initial work",
			mutateState: func(state *ArchiveRepoState) {
				state.MaintenanceWatermark = &watermark
				state.MaintenanceSucceededAt = &succeededBeforeWatermark
			},
			counts:     ArchiveProgressCounts{ItemCount: 1, CompleteItemCount: 1},
			wantStatus: ArchiveStatusRunning,
			wantPhases: []ArchivePhase{ArchivePhasePromptMaintenance},
		},
		{
			name: "prompt maintenance pending item uses hydration",
			mutateState: func(state *ArchiveRepoState) {
				state.MaintenanceWatermark = &watermark
				state.MaintenanceSucceededAt = &succeededBeforeWatermark
			},
			counts:     ArchiveProgressCounts{ItemCount: 1, PendingItemCount: 1, DueItemCount: 1},
			wantStatus: ArchiveStatusRunning,
			wantPhases: []ArchivePhase{ArchivePhaseHydration, ArchivePhasePromptMaintenance},
		},
		{
			name:       "unsupported terminal work is partial",
			counts:     ArchiveProgressCounts{ItemCount: 1, UnsupportedItemCount: 1},
			wantStatus: ArchiveStatusPartial,
		},
		{
			name:       "inaccessible terminal work is partial",
			counts:     ArchiveProgressCounts{ItemCount: 1, InaccessibleItemCount: 1},
			wantStatus: ArchiveStatusPartial,
		},
		{
			name: "pause takes precedence",
			mutateState: func(state *ArchiveRepoState) {
				state.OperatorState = ArchiveOperatorStatePaused
				state.IssueInventory.Status = ArchiveScanPending
			},
			counts:     ArchiveProgressCounts{PendingItemCount: 1, DueItemCount: 1},
			wantStatus: ArchiveStatusPaused,
		},
		{
			name: "repository authentication failure is blocked",
			mutateState: func(state *ArchiveRepoState) {
				code := string(ArchiveErrorCodeAuthentication)
				state.LastErrorCode = &code
				state.IssueInventory.Status = ArchiveScanPending
			},
			wantStatus: ArchiveStatusBlocked,
			wantPhases: []ArchivePhase{ArchivePhaseIssueInventory},
		},
		{
			name:       "future retry work remains running",
			counts:     ArchiveProgressCounts{ItemCount: 1, FailedItemCount: 1},
			wantStatus: ArchiveStatusRunning,
			wantPhases: []ArchivePhase{ArchivePhaseHydration},
		},
		{
			name: "budget marker with future hydration retry remains running",
			mutateState: func(state *ArchiveRepoState) {
				code := string(ArchiveErrorCodeBudgetExhausted)
				state.LastErrorCode = &code
				state.NextRetryAt = &budgetReset
			},
			counts:            ArchiveProgressCounts{ItemCount: 1, FailedItemCount: 1},
			wantStatus:        ArchiveStatusRunning,
			wantPhases:        []ArchivePhase{ArchivePhaseHydration},
			wantBudgetWaitTil: &budgetReset,
		},
		{
			name: "budget wait before initial completion",
			mutateState: func(state *ArchiveRepoState) {
				code := string(ArchiveErrorCodeBudgetExhausted)
				state.LastErrorCode = &code
				state.NextRetryAt = &budgetReset
				state.IssueInventory.Status = ArchiveScanPending
				state.InitialCompletedAt = nil
			},
			wantStatus:        ArchiveStatusWaitingForBudget,
			wantPhases:        []ArchivePhase{ArchivePhaseIssueInventory},
			wantBudgetWaitTil: &budgetReset,
		},
		{
			name: "expired budget wait resumes pending work",
			mutateState: func(state *ArchiveRepoState) {
				code := string(ArchiveErrorCodeBudgetExhausted)
				state.LastErrorCode = &code
				state.NextRetryAt = &expiredBudgetReset
				state.IssueInventory.Status = ArchiveScanPending
				state.InitialCompletedAt = nil
			},
			wantStatus:        ArchiveStatusRunning,
			wantPhases:        []ArchivePhase{ArchivePhaseIssueInventory},
			wantBudgetWaitTil: &expiredBudgetReset,
		},
		{
			name: "missing initial completion timestamp remains running",
			mutateState: func(state *ArchiveRepoState) {
				state.InitialCompletedAt = nil
			},
			wantStatus: ArchiveStatusRunning,
		},
		{
			name: "successful initial completion is current",
			counts: ArchiveProgressCounts{
				ItemCount: 1, CompleteItemCount: 1,
			},
			wantStatus: ArchiveStatusCurrent,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			state := base
			if tt.mutateState != nil {
				tt.mutateState(&state)
			}
			got := deriveArchiveProgress(state, tt.counts, now)
			assert.Equal(tt.wantStatus, got.Status)
			assert.Equal(tt.wantPhases, got.ActivePhases)
			assert.Equal(tt.wantBudgetWaitTil, got.BudgetWaitUntil)
			assert.Equal(tt.counts, got.Counts)
			assert.Equal(state.RepoID, got.RepoID)
		})
	}
}

func TestArchiveProgressBudgetWaitReason(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	retryAt := now.Add(time.Minute)
	code := string(ArchiveErrorCodeBudgetExhausted)

	for _, tc := range []struct {
		name   string
		detail string
		want   ArchiveBudgetWaitReason
	}{
		{name: "provider quota unknown", detail: "provider quota unknown", want: ArchiveBudgetWaitProviderQuotaUnknown},
		{name: "provider rate reserve", detail: "provider rate reserve reached", want: ArchiveBudgetWaitProviderRateReserve},
		{name: "archive surplus budget", detail: "archive surplus budget unavailable", want: ArchiveBudgetWaitArchiveBudgetUnavailable},
		{name: "arbitrary raw error detail omitted", detail: "/private/path?token=secret", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			detail := tc.detail
			state := ArchiveRepoState{
				RepoID:          1,
				CollectionMode:  ArchiveCollectionModeFull,
				OperatorState:   ArchiveOperatorStateActive,
				LastErrorCode:   &code,
				LastErrorDetail: &detail,
				NextRetryAt:     &retryAt,
				IssueInventory:  ArchiveScanState{Status: ArchiveScanPending},
			}
			got := deriveArchiveProgress(state, ArchiveProgressCounts{}, now)
			assert.Equal(t, ArchiveStatusWaitingForBudget, got.Status)
			assert.Equal(t, tc.want, got.BudgetWaitReason)
		})
	}

	t.Run("in-memory pause sets rate limit pause reason", func(t *testing.T) {
		t.Parallel()
		state := ArchiveRepoState{
			RepoID:         1,
			CollectionMode: ArchiveCollectionModeFull,
			OperatorState:  ArchiveOperatorStateActive,
			IssueInventory: ArchiveScanState{Status: ArchiveScanPending},
		}
		base := deriveArchiveProgress(state, ArchiveProgressCounts{}, now)
		paused := ArchiveProgressDuringPause(state, base, retryAt, now)
		assert.Equal(t, ArchiveStatusWaitingForBudget, paused.Status)
		assert.Equal(t, ArchiveBudgetWaitProviderRateLimitPause, paused.BudgetWaitReason)
	})
}

func TestArchiveProgressRecordsFinishedItem(t *testing.T) {
	t.Parallel()
	for _, outcome := range []ArchiveLookupOutcome{ArchiveLookupPresent, ArchiveLookupRemoved} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			now := archiveTestTime()
			repoID := insertTestRepo(t, d, "acme", "item")
			require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
			require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now))
			_, err := d.UpsertMergeRequest(ctx, &MergeRequest{RepoID: repoID, Number: 1, PlatformID: 7, State: MergeRequestStateOpen, CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
			require.NoError(err)
			insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeMergeRequest, 1, now)
			insertArchiveProgressForTest(t, d, repoID, ArchiveItemTypeMergeRequest, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
			commit := ArchiveItemSyncCommit{RepoID: repoID, ItemType: ArchiveItemTypeMergeRequest, ItemNumber: 1, ScanGeneration: 1, Outcome: outcome, Now: now}
			require.NoError(d.CommitArchiveItemSync(ctx, commit))
			states, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
			require.NoError(err)
			require.NotNil(states[0].LastProgressAt)
			require.Equal(now, *states[0].LastProgressAt)
		})
	}
}

func TestArchiveGetProgressDerivesCountsFromDurableRows(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	firstRepoID := insertTestRepoWithHost(t, d, "acme", "widget", "github.com")
	secondRepoID := insertTestRepoWithHost(t, d, "acme", "widget", "github.example.com")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{firstRepoID, secondRepoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{firstRepoID, secondRepoID}, now))
	_, err := d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repos SET initial_completed_at = ?`, now)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans SET status = 'complete'
		WHERE scan IN ('issue_inventory', 'merge_request_inventory')`)
	require.NoError(err)
	insertArchiveItemForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 1, now.Add(-3*time.Hour))
	insertArchiveProgressForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup, ArchiveDatasetProgressComplete)
	insertArchiveItemForTest(t, d, firstRepoID, ArchiveItemTypeMergeRequest, 2, now.Add(-2*time.Hour))
	insertArchiveProgressForTest(t, d, firstRepoID, ArchiveItemTypeMergeRequest, 2, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
	insertArchiveItemForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 3, now.Add(-time.Hour))
	insertArchiveProgressForTest(t, d, firstRepoID, ArchiveItemTypeIssue, 3, ArchiveDatasetLookup, ArchiveDatasetProgressFailed)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_dataset_progress SET next_retry_at = ?
		WHERE repo_id = ? AND item_type = 'issue' AND item_number = 3`,
		formatDatasetProgressTime(now.Add(time.Hour)), firstRepoID)
	require.NoError(err)
	insertArchiveItemForTest(t, d, secondRepoID, ArchiveItemTypeMergeRequest, 4, now.Add(-time.Hour))
	insertArchiveProgressForTest(t, d, secondRepoID, ArchiveItemTypeMergeRequest, 4, ArchiveDatasetLookup, ArchiveDatasetProgressComplete)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_items SET lifecycle_state = 'removed_upstream'
		WHERE repo_id = ? AND item_type = 'merge_request' AND item_number = 4`, secondRepoID)
	require.NoError(err)

	selected, err := d.GetArchiveProgress(ctx, ArchiveProgressOpts{RepoIDs: []int64{firstRepoID}, Now: now})
	require.NoError(err)
	require.Len(selected, 1)
	assert.Equal(firstRepoID, selected[0].RepoID)
	assert.Equal(ArchiveStatusRunning, selected[0].Status)
	assert.Equal([]ArchivePhase{ArchivePhaseHydration}, selected[0].ActivePhases)
	assert.Equal(ArchiveProgressCounts{
		ItemCount:         3,
		CompleteItemCount: 1,
		PendingItemCount:  1,
		FailedItemCount:   1,
		DueItemCount:      1,
	}, selected[0].Counts)

	all, err := d.GetArchiveProgress(ctx, ArchiveProgressOpts{Now: now})
	require.NoError(err)
	require.Len(all, 2)
	assert.Equal(firstRepoID, all[0].RepoID)
	assert.Equal(secondRepoID, all[1].RepoID)
	assert.Equal(ArchiveStatusCurrent, all[1].Status)
	assert.Zero(all[1].Counts.UnsupportedItemCount)
}

func TestArchiveGetProgressUsesOneReadSnapshot(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "widget")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now))
	_, err := d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repos
		SET initial_completed_at = ?
		WHERE repo_id = ?`, now, repoID)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans SET status = 'complete'
		WHERE repo_id = ? AND scan IN ('issue_inventory', 'merge_request_inventory')`, repoID)
	require.NoError(err)
	insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeIssue, 1, now)
	insertArchiveProgressForTest(t, d, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)

	progress, err := d.getArchiveProgress(ctx, ArchiveProgressOpts{RepoIDs: []int64{repoID}, Now: now}, func() error {
		_, err := d.WriteDB().ExecContext(ctx, `
			UPDATE forge_archive_dataset_progress
			SET status = 'complete'
			WHERE repo_id = ? AND item_type = 'issue' AND item_number = 1`, repoID)
		return err
	})
	require.NoError(err)
	require.Len(progress, 1)
	assert.Equal(ArchiveStatusRunning, progress[0].Status)
	assert.Equal(1, progress[0].Counts.PendingItemCount)
	assert.Zero(progress[0].Counts.CompleteItemCount)

	after, err := d.GetArchiveProgress(ctx, ArchiveProgressOpts{RepoIDs: []int64{repoID}, Now: now})
	require.NoError(err)
	require.Len(after, 1)
	assert.Equal(ArchiveStatusCurrent, after[0].Status)
	assert.Zero(after[0].Counts.PendingItemCount)
	assert.Equal(1, after[0].Counts.CompleteItemCount)
}

func TestArchiveDBBoundariesNormalizeTimestampsToUTC(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now, err := time.Parse(time.RFC3339, "2026-07-13T17:30:00+05:30")
	require.NoError(err)
	repoID := insertTestRepo(t, d, "acme", "widget")

	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	states, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	require.Len(states, 1)
	assert.Equal(now.UTC(), states[0].CreatedAt)
	assert.Equal(time.UTC, states[0].CreatedAt.Location())

	startAt := now.Add(time.Minute)
	require.NoError(d.StartFullArchives(ctx, []int64{repoID}, startAt))
	states, err = d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	require.NotNil(states[0].InitialStartedAt)
	assert.Equal(now.UTC(), *states[0].InitialStartedAt)
	assert.Equal(time.UTC, states[0].InitialStartedAt.Location())

	pauseAt := now.Add(2 * time.Minute)
	require.NoError(d.PauseArchives(ctx, []int64{repoID}, pauseAt))
	states, err = d.ListArchiveRepoStates(ctx, []int64{repoID})
	require.NoError(err)
	assert.Equal(pauseAt.UTC(), states[0].UpdatedAt)
	assert.Equal(time.UTC, states[0].UpdatedAt.Location())
	require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now.Add(3*time.Minute)))

	insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeIssue, 1, now.UTC())
	insertArchiveProgressForTest(t, d, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
	retryAt := now.Add(4 * time.Minute)
	itemProgress, err := d.GetDatasetProgress(ctx, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup)
	require.NoError(err)
	require.NoError(d.FailArchiveItemSync(ctx, ArchiveItemSyncCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue, ItemNumber: 1,
		ScanGeneration: itemProgress.ScanGeneration, ErrorDetail: "retry later", Now: retryAt,
	}, ArchiveErrorCodeTransient, &retryAt, false))
	failedProgress, err := d.GetDatasetProgress(ctx, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup)
	require.NoError(err)
	require.NotNil(failedProgress.NextRetryAt)
	assert.Equal(retryAt.UTC(), failedProgress.NextRetryAt.UTC())
	assert.Equal(time.UTC, failedProgress.NextRetryAt.Location())

	claimAt := retryAt.Add(time.Second)
	claim, err := d.ClaimArchiveItem(ctx, ClaimArchiveItemOpts{RepoIDs: []int64{repoID}, Now: claimAt})
	require.NoError(err)
	require.NotNil(claim)
	assert.Equal(1, claim.ItemNumber)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repos
		SET initial_completed_at = ?
		WHERE repo_id = ?`, now.UTC(), repoID)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans SET status = 'complete'
		WHERE repo_id = ? AND scan IN ('issue_inventory', 'merge_request_inventory')`, repoID)
	require.NoError(err)
	progress, err := d.GetArchiveProgress(ctx, ArchiveProgressOpts{RepoIDs: []int64{repoID}, Now: claimAt})
	require.NoError(err)
	require.Len(progress, 1)
	assert.Equal(1, progress[0].Counts.DueItemCount)
}

func TestClaimArchiveItemCarriesAttemptCount(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "attempt-count")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now))
	insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeIssue, 1, now)
	insertArchiveProgressForTest(t, d, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)

	fresh, err := d.ClaimArchiveItem(ctx, ClaimArchiveItemOpts{RepoIDs: []int64{repoID}, Now: now})
	require.NoError(err)
	require.NotNil(fresh)
	assert.Zero(fresh.AttemptCount)

	progress, err := d.GetDatasetProgress(ctx, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup)
	require.NoError(err)
	for range 2 {
		require.NoError(d.FailArchiveItemSync(ctx, ArchiveItemSyncCommit{
			RepoID: repoID, ItemType: ArchiveItemTypeIssue, ItemNumber: 1,
			ScanGeneration: progress.ScanGeneration, ErrorDetail: "boom", Now: now,
		}, ArchiveErrorCodeTransient, nil, false))
	}

	claim, err := d.ClaimArchiveItem(ctx, ClaimArchiveItemOpts{RepoIDs: []int64{repoID}, Now: now})
	require.NoError(err)
	require.NotNil(claim)
	assert.Equal(2, claim.AttemptCount)

	// A retry that runs out of capacity has not established recovery.
	retryAt := now.Add(time.Minute)
	require.NoError(d.FailArchiveItemSync(ctx, ArchiveItemSyncCommit{
		RepoID: repoID, ItemType: ArchiveItemTypeIssue, ItemNumber: 1,
		ScanGeneration: progress.ScanGeneration, ErrorDetail: "budget wait", Now: now,
	}, ArchiveErrorCodeBudgetExhausted, &retryAt, true))
	deferred, err := d.GetDatasetProgress(ctx, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup)
	require.NoError(err)
	assert.Equal(ArchiveDatasetProgressFailed, deferred.Status)
	assert.Equal(2, deferred.AttemptCount)
	require.NotNil(deferred.LastErrorCode)
	assert.Equal(string(ArchiveErrorCodeTransient), *deferred.LastErrorCode)
	require.NotNil(deferred.LastErrorDetail)
	assert.Equal("boom", *deferred.LastErrorDetail)
	require.NotNil(deferred.NextRetryAt)
	assert.Equal(retryAt, *deferred.NextRetryAt)
}

func TestArchiveStartFencesOldScanAuthenticationFailure(t *testing.T) {
	t.Parallel()
	for _, discovery := range []bool{false, true} {
		name := "paused full"
		if discovery {
			name = "discovery"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			now := archiveTestTime()
			repoID := insertTestRepo(t, d, "acme", "selected")
			require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
			if !discovery {
				require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now))
			} else {
				insertArchiveItemForTest(t, d, repoID, ArchiveItemTypeIssue, 1, now)
				insertArchiveProgressForTest(t, d, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup, ArchiveDatasetProgressPending)
			}
			_, err := d.WriteDB().ExecContext(ctx, `UPDATE forge_archive_repo_scans
				SET scan_generation = 6, status = 'running', next_cursor = 'saved', page_count = 2
				WHERE repo_id = ? AND scan = 'issue_inventory'`, repoID)
			require.NoError(err)
			applied, err := d.RecordArchiveRepositoryFailureForScan(ctx, repoID, ArchiveScanIssueInventory, 6, ArchiveErrorCodeAuthentication, "first refusal", nil, now)
			require.NoError(err)
			require.True(applied)
			require.NoError(d.PauseArchives(ctx, []int64{repoID}, now))
			require.NoError(d.StartFullArchives(ctx, []int64{repoID}, now.Add(time.Minute)))
			if discovery {
				progress, err := d.GetDatasetProgress(ctx, repoID, ArchiveItemTypeIssue, 1, ArchiveDatasetLookup)
				require.NoError(err)
				assert.Equal(int64(1), progress.ScanGeneration)
			}
			applied, err = d.RecordArchiveRepositoryFailureForScan(ctx, repoID, ArchiveScanIssueInventory, 6, ArchiveErrorCodeAuthentication, "late refusal", nil, now)
			require.NoError(err)
			assert.False(applied)
			states, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
			require.NoError(err)
			require.Len(states, 1)
			assert.Nil(states[0].LastErrorCode)
			assert.Nil(states[0].LastErrorDetail)
			assert.Nil(states[0].NextRetryAt)
			assert.Equal("saved", *states[0].IssueInventory.NextCursor)
			assert.Equal(2, states[0].IssueInventory.PageCount)
			assert.Greater(states[0].IssueInventory.Generation, int64(6))
			applied, err = d.RecordArchiveRepositoryFailureForScan(ctx, repoID, ArchiveScanIssueInventory, states[0].IssueInventory.Generation, ArchiveErrorCodeAuthentication, "fresh refusal", nil, now)
			require.NoError(err)
			assert.True(applied)
			states, err = d.ListArchiveRepoStates(ctx, []int64{repoID})
			require.NoError(err)
			require.NotNil(states[0].LastErrorCode)
			assert.Equal(string(ArchiveErrorCodeAuthentication), *states[0].LastErrorCode)
		})
	}
}

func TestScanScopedRepositoryFailureIsClaimFenced(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := archiveTestTime()
	repoID := insertTestRepo(t, d, "acme", "scan-failure-fence")
	require.NoError(d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
	_, err := d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans
		SET scan_generation = 6, status = 'running'
		WHERE repo_id = ? AND scan = 'issue_inventory'`, repoID)
	require.NoError(err)
	retry := now.Add(time.Hour)

	repoErrorCode := func() *string {
		states, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
		require.NoError(err)
		require.Len(states, 1)
		return states[0].LastErrorCode
	}

	applied, err := d.RecordArchiveRepositoryFailureForScan(
		ctx, repoID, ArchiveScanIssueInventory, 4,
		ArchiveErrorCodeAuthentication, "stale generation", &retry, now,
	)
	require.NoError(err)
	assert.False(applied)
	assert.Nil(repoErrorCode())

	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans SET status = 'complete'
		WHERE repo_id = ? AND scan = 'issue_inventory'`, repoID)
	require.NoError(err)
	applied, err = d.RecordArchiveRepositoryFailureForScan(
		ctx, repoID, ArchiveScanIssueInventory, 6,
		ArchiveErrorCodeAuthentication, "completed scan", &retry, now,
	)
	require.NoError(err)
	assert.False(applied)
	assert.Nil(repoErrorCode())

	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_archive_repo_scans SET status = 'running'
		WHERE repo_id = ? AND scan = 'issue_inventory'`, repoID)
	require.NoError(err)
	applied, err = d.RecordArchiveRepositoryFailureForScan(
		ctx, repoID, ArchiveScanIssueInventory, 6,
		ArchiveErrorCodeAuthentication, "current claim", &retry, now,
	)
	require.NoError(err)
	assert.True(applied)
	require.NotNil(repoErrorCode())
	assert.Equal(string(ArchiveErrorCodeAuthentication), *repoErrorCode())
}

func TestLiveMergeRequestPresenceRejectsUnprovenRediscovery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		providerID int64
		age        time.Duration
		wantError  bool
	}{
		{name: "different identity", providerID: 8, wantError: true},
		{name: "missing identity", wantError: true},
		{name: "older snapshot", providerID: 7, age: -time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			database := openTestDB(t)
			ctx := t.Context()
			now := archiveTestTime()
			repoID := insertTestRepo(t, database, "owner", "repo")
			original := &MergeRequest{
				RepoID: repoID, Number: 1, PlatformID: 7, PlatformExternalID: "PR_7",
				Title: "Retained snapshot", State: MergeRequestStateOpen,
				CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
			}
			_, err := database.UpsertMergeRequest(ctx, original)
			require.NoError(err)
			require.NoError(database.RecordRemovedMergeRequest(ctx, repoID, 1, "Not Found", now))
			observed := *original
			observed.PlatformID = tc.providerID
			observed.UpdatedAt = now.Add(tc.age)
			err = database.RecordLiveMergeRequestPresence(ctx, &observed)
			if tc.wantError {
				require.ErrorContains(err, "different provider identity")
			} else {
				require.NoError(err)
			}
			removed, err := database.IsArchiveItemRemovedUpstream(ctx, repoID, ArchiveItemTypeMergeRequest, 1)
			require.NoError(err)
			assert.True(removed)
			progress, err := database.GetDatasetProgress(ctx, repoID, ArchiveItemTypeMergeRequest, 1, ArchiveDatasetLookup)
			require.NoError(err)
			assert.Equal(ArchiveDatasetProgressTerminal, progress.Status)
			require.NotNil(progress.LastErrorCode)
			assert.Equal("not_found", *progress.LastErrorCode)
		})
	}
}

func TestArchiveRepositoryWaitKeepsBlock(t *testing.T) {
	t.Parallel()
	now := archiveTestTime()
	retryAt := now.Add(time.Minute)
	for _, tc := range []struct {
		name          string
		first, second ArchiveErrorCode
		want          ArchiveErrorCode
	}{
		{name: "budget wait after authentication failure", first: ArchiveErrorCodeAuthentication, second: ArchiveErrorCodeBudgetExhausted, want: ArchiveErrorCodeAuthentication},
		{name: "budget wait after repository block", first: ArchiveErrorCodeRepoBlocked, second: ArchiveErrorCodeBudgetExhausted, want: ArchiveErrorCodeRepoBlocked},
		{name: "transient wait after repository block", first: ArchiveErrorCodeRepoBlocked, second: ArchiveErrorCodeTransient, want: ArchiveErrorCodeRepoBlocked},
		{name: "repository block after budget wait", first: ArchiveErrorCodeBudgetExhausted, second: ArchiveErrorCodeRepoBlocked, want: ArchiveErrorCodeRepoBlocked},
		{name: "authentication failure after repository block", first: ArchiveErrorCodeRepoBlocked, second: ArchiveErrorCodeAuthentication, want: ArchiveErrorCodeAuthentication},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := openTestDB(t)
			ctx := t.Context()
			repoID := insertTestRepo(t, d, "acme", "archive")
			require.NoError(t, d.EnsureDiscoveryArchives(ctx, []int64{repoID}, now))
			record := func(code ArchiveErrorCode) {
				var retry *time.Time
				if code == ArchiveErrorCodeBudgetExhausted || code == ArchiveErrorCodeTransient {
					retry = &retryAt
				}
				require.NoError(t, d.RecordArchiveRepositoryFailure(ctx, repoID, code, string(code)+" detail", retry, now))
			}
			record(tc.first)
			record(tc.second)

			states, err := d.ListArchiveRepoStates(ctx, []int64{repoID})
			require.NoError(t, err)
			require.Len(t, states, 1)
			require.NotNil(t, states[0].LastErrorCode)
			assert.Equal(t, string(tc.want), *states[0].LastErrorCode)
			require.NotNil(t, states[0].LastErrorDetail)
			assert.Equal(t, string(tc.want)+" detail", *states[0].LastErrorDetail)
			assert.Nil(t, states[0].NextRetryAt)
		})
	}
}
