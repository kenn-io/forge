package db

import (
	"cmp"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func insertWorklistTestPull(t *testing.T, d *DB, repoID int64, number int, state MergeRequestState) {
	t.Helper()
	mr := testMR(repoID, number, withMRState(state))
	mr.PlatformHeadSHA = "aaa111"
	mr.CommentCount = 2
	mr.CIStatus = "success"
	mr.ReviewDecision = "REVIEW_REQUIRED"
	insertTestMRWithOptions(t, d, mr)
}

func TestPutWorklistCreatesListWithRecordedItemState(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	repoID := insertTestRepo(t, d, "acme", "widgets")
	insertWorklistTestPull(t, d, repoID, 7, MergeRequestStateOpen)
	insertTestIssue(t, d, repoID, 9, "Crash on start", baseTime())
	writtenAt := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	result, err := d.PutWorklist(ctx, PutWorklistParams{
		Title: "Ready to merge", Recipe: "open PRs with green CI", CreatedBy: "agent-a",
		WorkspaceID: "ws-1", Now: writtenAt,
		Items: []WorklistItemParams{
			{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7, Score: new(8), Section: "Ready", Note: "small fix"},
			{RepoID: repoID, ItemType: ItemTypeIssue, ItemNumber: 9, Section: "Triage", Caveat: "needs repro", CaveatLevel: "warning"},
		},
	})

	require.NoError(err)
	assert.True(result.Created)
	assert.Equal(2, result.ItemCount)
	detail, err := d.GetWorklist(ctx, result.ID, nil)
	require.NoError(err)
	assert.Equal("Ready to merge", detail.Title)
	assert.Equal("open PRs with green CI", detail.Recipe)
	assert.Equal("agent-a", detail.CreatedBy)
	assert.Equal("ws-1", detail.WorkspaceID)
	assert.Equal(writtenAt, detail.CreatedAt)
	assert.Equal(writtenAt, detail.UpdatedAt)
	assert.Nil(detail.DismissedAt)
	require.Len(detail.Items, 2)

	pull := detail.Items[0]
	assert.Equal(0, pull.Position)
	assert.Equal(ItemTypePR, pull.ItemType)
	assert.Equal(7, pull.ItemNumber)
	assert.Equal(new(8), pull.Score)
	assert.Equal("Ready", pull.Section)
	assert.Equal("small fix", pull.Note)
	assert.Equal("PR 7", pull.Title)
	assert.Equal("https://github.com/example/repo/pull/7", pull.URL)
	assert.Equal(writtenAt, pull.WrittenAt)
	assert.Equal(WorklistItemState{
		State: "open", HeadSHA: "aaa111", CommentCount: 2, CIStatus: "success",
		ReviewDecision: "REVIEW_REQUIRED", LastActivityAt: new(baseTime()),
	}, pull.Snapshot)
	require.NotNil(pull.Live)
	assert.Equal(pull.Snapshot, *pull.Live)
	assert.Equal(WorklistFresh, pull.Freshness)
	assert.Equal(WorklistChanges{}, pull.Changes)

	issue := detail.Items[1]
	assert.Equal(1, issue.Position)
	assert.Nil(issue.Score)
	assert.Equal("needs repro", issue.Caveat)
	assert.Equal("warning", issue.CaveatLevel)
	assert.Equal("Crash on start", issue.Title)
	assert.Equal(WorklistItemState{State: "open", LastActivityAt: new(baseTime())}, issue.Snapshot)
	assert.Equal(WorklistFresh, issue.Freshness)
}

func TestPutWorklistReplacesItemsAndResetsRecordedState(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	repoID := insertTestRepo(t, d, "acme", "widgets")
	insertWorklistTestPull(t, d, repoID, 7, MergeRequestStateOpen)
	insertWorklistTestPull(t, d, repoID, 8, MergeRequestStateOpen)
	created := time.Date(2026, 3, 4, 5, 0, 0, 0, time.UTC)
	first, err := d.PutWorklist(ctx, PutWorklistParams{
		Title: "First", Recipe: "r1", CreatedBy: "agent-a", Now: created,
		Items: []WorklistItemParams{{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7}},
	})
	require.NoError(err)
	require.NoError(d.SetWorklistDismissed(ctx, first.ID, true, created.Add(time.Minute)))
	_, err = d.WriteDB().ExecContext(ctx,
		`UPDATE forge_merge_requests SET comment_count = 6 WHERE repo_id = ? AND number IN (7, 8)`, repoID)
	require.NoError(err)
	stale, err := d.GetWorklist(ctx, first.ID, nil)
	require.NoError(err)
	require.Equal(WorklistChanged, stale.Items[0].Freshness)

	replaced := created.Add(time.Hour)
	result, err := d.PutWorklist(ctx, PutWorklistParams{
		ID: first.ID, Title: "Second", Recipe: "r2", CreatedBy: "agent-b", WorkspaceID: "ws-2", Now: replaced,
		Items: []WorklistItemParams{
			{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 8},
			{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
		},
	})

	require.NoError(err)
	assert.False(result.Created)
	assert.Equal(first.ID, result.ID)
	detail, err := d.GetWorklist(ctx, first.ID, nil)
	require.NoError(err)
	assert.Equal("Second", detail.Title)
	assert.Equal("r2", detail.Recipe)
	assert.Equal("agent-b", detail.CreatedBy)
	assert.Equal("ws-2", detail.WorkspaceID)
	assert.Equal(created, detail.CreatedAt)
	assert.Equal(replaced, detail.UpdatedAt)
	assert.Nil(detail.DismissedAt, "an agent rewrite restores a dismissed list")
	require.Len(detail.Items, 2)
	assert.Equal([]int{8, 7}, []int{detail.Items[0].ItemNumber, detail.Items[1].ItemNumber})
	for _, item := range detail.Items {
		assert.Equal(6, item.Snapshot.CommentCount)
		assert.Equal(replaced, item.WrittenAt)
		assert.Equal(WorklistFresh, item.Freshness)
	}
}

func TestPutWorklistRejectsMissingWorklistAndUnknownItems(t *testing.T) { //nolint:tparallel // subtests attempt writes to the same worklist before the parent checks that its title and items are unchanged.
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "acme", "widgets")
	insertWorklistTestPull(t, d, repoID, 7, MergeRequestStateOpen)
	insertTestIssue(t, d, repoID, 9, "removed issue", now)
	_, err := d.WriteDB().ExecContext(ctx, `
		INSERT INTO forge_archive_items (
			repo_id, item_type, item_number, provider_item_id,
			provider_created_at, provider_updated_at, lifecycle_state
		) VALUES (?, 'issue', 9, 'issue-9', ?, ?, 'removed_upstream')`, repoID, now, now)
	require.NoError(t, err)
	existing, err := d.PutWorklist(ctx, PutWorklistParams{
		Title: "Keep", Now: now,
		Items: []WorklistItemParams{{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7, Note: "original"}},
	})
	require.NoError(t, err)

	tests := []struct {
		name      string
		id        int64
		items     []WorklistItemParams
		wantIndex int
		wantType  string
	}{
		{
			name: "pull number without a synced pull",
			id:   existing.ID,
			items: []WorklistItemParams{
				{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
				{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 9},
			},
			wantIndex: 1, wantType: ItemTypePR,
		},
		{
			name:      "issue removed upstream",
			items:     []WorklistItemParams{{RepoID: repoID, ItemType: ItemTypeIssue, ItemNumber: 9}},
			wantIndex: 0, wantType: ItemTypeIssue,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			_, err := d.PutWorklist(ctx, PutWorklistParams{ID: tt.id, Title: "Replaced", Now: now, Items: tt.items})

			var notFound *WorklistItemNotFoundError
			require.ErrorAs(t, err, &notFound)
			assert.Equal(tt.wantIndex, notFound.Index)
			assert.Equal(tt.wantType, notFound.ItemType)
		})
	}

	lists, err := d.ListWorklists(ctx, true, nil)
	require.NoError(t, err)
	require.Len(t, lists, 1, "a failed put writes nothing")
	kept, err := d.GetWorklist(ctx, existing.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, "Keep", kept.Title)
	require.Len(t, kept.Items, 1)
	assert.Equal(t, "original", kept.Items[0].Note)

	_, err = d.PutWorklist(ctx, PutWorklistParams{ID: existing.ID + 100, Title: "Ghost", Now: now})
	require.ErrorIs(t, err, ErrWorklistNotFound)
}

func TestWorklistDismissalIsIdempotentAndHidesListByDefault(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "acme", "widgets")
	insertWorklistTestPull(t, d, repoID, 7, MergeRequestStateOpen)
	older, err := d.PutWorklist(ctx, PutWorklistParams{
		Title: "Older", Now: now,
		Items: []WorklistItemParams{{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7}},
	})
	require.NoError(err)
	newer, err := d.PutWorklist(ctx, PutWorklistParams{
		Title: "Newer", Now: now.Add(time.Minute),
		Items: []WorklistItemParams{{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7}},
	})
	require.NoError(err)

	dismissedAt := now.Add(time.Hour)
	require.NoError(d.SetWorklistDismissed(ctx, older.ID, true, dismissedAt))
	require.NoError(d.SetWorklistDismissed(ctx, older.ID, true, dismissedAt.Add(time.Hour)))

	summary, err := d.GetWorklistSummary(ctx, older.ID, nil)
	require.NoError(err)
	assert.Equal(new(dismissedAt), summary.DismissedAt, "repeat dismissal keeps the first time")
	visible, err := d.ListWorklists(ctx, false, nil)
	require.NoError(err)
	require.Len(visible, 1)
	assert.Equal(newer.ID, visible[0].ID)
	all, err := d.ListWorklists(ctx, true, nil)
	require.NoError(err)
	assert.Equal([]int64{newer.ID, older.ID}, []int64{all[0].ID, all[1].ID})

	require.NoError(d.SetWorklistDismissed(ctx, older.ID, false, now))
	require.NoError(d.SetWorklistDismissed(ctx, older.ID, false, now))
	visible, err = d.ListWorklists(ctx, false, nil)
	require.NoError(err)
	assert.Len(visible, 2)
	assert.ErrorIs(d.SetWorklistDismissed(ctx, newer.ID+100, true, now), ErrWorklistNotFound)
}

func TestWorklistItemsFollowRepositoryDeletion(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	kept := insertTestRepo(t, d, "acme", "widgets")
	removed := insertTestRepo(t, d, "acme", "gadgets")
	insertWorklistTestPull(t, d, kept, 7, MergeRequestStateOpen)
	insertWorklistTestPull(t, d, removed, 3, MergeRequestStateOpen)
	put, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Mixed", Now: baseTime(), Items: []WorklistItemParams{
		{RepoID: removed, ItemType: ItemTypePR, ItemNumber: 3},
		{RepoID: kept, ItemType: ItemTypePR, ItemNumber: 7},
	}})
	require.NoError(err)

	_, err = d.WriteDB().ExecContext(ctx, `DELETE FROM forge_repos WHERE id = ?`, removed)
	require.NoError(err)

	detail, err := d.GetWorklist(ctx, put.ID, nil)
	require.NoError(err)
	require.Len(detail.Items, 1)
	assert.Equal(t, kept, detail.Items[0].RepoID)
	summary, err := d.GetWorklistSummary(ctx, put.ID, nil)
	require.NoError(err)
	assert.Equal(t, 1, summary.ItemCount)
}

func TestWorklistItemsInUntrackedRepositoriesAreGone(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	tracked := insertTestRepo(t, d, "acme", "widgets")
	untracked := insertTestRepo(t, d, "acme", "gadgets")
	insertWorklistTestPull(t, d, tracked, 7, MergeRequestStateOpen)
	insertWorklistTestPull(t, d, untracked, 3, MergeRequestStateOpen)
	put, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Mixed", Now: baseTime(), Items: []WorklistItemParams{
		{RepoID: untracked, ItemType: ItemTypePR, ItemNumber: 3},
		{RepoID: tracked, ItemType: ItemTypePR, ItemNumber: 7},
	}})
	require.NoError(err)

	detail, err := d.GetWorklist(ctx, put.ID, []int64{tracked})
	require.NoError(err)
	require.Len(detail.Items, 2)
	assert.Equal(WorklistGone, detail.Items[0].Freshness)
	assert.Nil(detail.Items[0].Live)
	assert.Equal(WorklistFresh, detail.Items[1].Freshness)
	summary, err := d.GetWorklistSummary(ctx, put.ID, []int64{tracked})
	require.NoError(err)
	assert.Equal(2, summary.ItemCount)
	assert.Equal(1, summary.GoneCount)
	listed, err := d.ListWorklists(ctx, false, []int64{})
	require.NoError(err)
	require.Len(listed, 1)
	assert.Equal(2, listed[0].GoneCount, "an empty tracked set tracks nothing")

	_, err = d.WriteDB().ExecContext(ctx, `UPDATE forge_repos SET lifecycle_state = 'inactive' WHERE id = ?`, tracked)
	require.NoError(err)
	summary, err = d.GetWorklistSummary(ctx, put.ID, nil)
	require.NoError(err)
	assert.Equal(1, summary.GoneCount, "an inactive repository is untracked")
	assert.Equal(0, summary.ChangedCount)
}

func TestWorklistFreshnessComparesRecordedAndLiveState(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		itemType      string
		initialState  MergeRequestState
		mutate        string
		wantFreshness WorklistFreshness
		wantChanges   WorklistChanges
		wantLive      bool
	}{
		{name: "unchanged pull", itemType: ItemTypePR, wantFreshness: WorklistFresh, wantLive: true},
		{
			name: "new commits", itemType: ItemTypePR,
			mutate:        `UPDATE forge_merge_requests SET platform_head_sha = 'bbb222' WHERE repo_id = ? AND number = 7`,
			wantFreshness: WorklistChanged, wantChanges: WorklistChanges{NewCommits: true}, wantLive: true,
		},
		{
			name: "head no longer known", itemType: ItemTypePR,
			mutate:        `UPDATE forge_merge_requests SET platform_head_sha = '' WHERE repo_id = ? AND number = 7`,
			wantFreshness: WorklistFresh, wantLive: true,
		},
		{
			name: "new comments", itemType: ItemTypePR,
			mutate:        `UPDATE forge_merge_requests SET comment_count = 5 WHERE repo_id = ? AND number = 7`,
			wantFreshness: WorklistChanged, wantChanges: WorklistChanges{NewComments: 3}, wantLive: true,
		},
		{
			name: "fewer comments", itemType: ItemTypePR,
			mutate:        `UPDATE forge_merge_requests SET comment_count = 1 WHERE repo_id = ? AND number = 7`,
			wantFreshness: WorklistFresh, wantLive: true,
		},
		{
			name: "CI result", itemType: ItemTypePR,
			mutate:        `UPDATE forge_merge_requests SET ci_status = 'failure' WHERE repo_id = ? AND number = 7`,
			wantFreshness: WorklistChanged, wantChanges: WorklistChanges{CIFrom: "success", CITo: "failure"}, wantLive: true,
		},
		{
			name: "review decision", itemType: ItemTypePR,
			mutate:        `UPDATE forge_merge_requests SET review_decision = 'APPROVED' WHERE repo_id = ? AND number = 7`,
			wantFreshness: WorklistChanged, wantChanges: WorklistChanges{ReviewFrom: "REVIEW_REQUIRED", ReviewTo: "APPROVED"}, wantLive: true,
		},
		{
			name: "merged", itemType: ItemTypePR,
			mutate:        `UPDATE forge_merge_requests SET state = 'merged' WHERE repo_id = ? AND number = 7`,
			wantFreshness: WorklistGone, wantChanges: WorklistChanges{StateFrom: "open", StateTo: "merged"}, wantLive: true,
		},
		{
			name: "closed issue", itemType: ItemTypeIssue,
			mutate:        `UPDATE forge_issues SET state = 'closed' WHERE repo_id = ? AND number = 7`,
			wantFreshness: WorklistGone, wantChanges: WorklistChanges{StateFrom: "open", StateTo: "closed"}, wantLive: true,
		},
		{
			name: "reopened pull", itemType: ItemTypePR, initialState: MergeRequestStateClosed,
			mutate:        `UPDATE forge_merge_requests SET state = 'open' WHERE repo_id = ? AND number = 7`,
			wantFreshness: WorklistChanged, wantChanges: WorklistChanges{StateFrom: "closed", StateTo: "open"}, wantLive: true,
		},
		{
			name: "pull still closed", itemType: ItemTypePR, initialState: MergeRequestStateClosed,
			wantFreshness: WorklistFresh, wantLive: true,
		},
		{
			name: "closed pull merged", itemType: ItemTypePR, initialState: MergeRequestStateClosed,
			mutate:        `UPDATE forge_merge_requests SET state = 'merged' WHERE repo_id = ? AND number = 7`,
			wantFreshness: WorklistGone, wantChanges: WorklistChanges{StateFrom: "closed", StateTo: "merged"}, wantLive: true,
		},
		{
			name: "pull removed upstream", itemType: ItemTypePR,
			mutate: `INSERT INTO forge_archive_items (
				repo_id, item_type, item_number, provider_item_id,
				provider_created_at, provider_updated_at, lifecycle_state
			) VALUES (?, 'merge_request', 7, 'pull-7', '2024-01-15', '2024-01-15', 'removed_upstream')`,
			wantFreshness: WorklistGone,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			repoID := insertTestRepo(t, d, "acme", "widgets")
			if tt.itemType == ItemTypePR {
				insertWorklistTestPull(t, d, repoID, 7, cmp.Or(tt.initialState, MergeRequestStateOpen))
			} else {
				insertTestIssue(t, d, repoID, 7, "Issue 7", baseTime())
			}
			put, err := d.PutWorklist(ctx, PutWorklistParams{Title: "List", Now: baseTime(), Items: []WorklistItemParams{
				{RepoID: repoID, ItemType: tt.itemType, ItemNumber: 7},
			}})
			require.NoError(err)
			if tt.mutate != "" {
				_, err = d.WriteDB().ExecContext(ctx, tt.mutate, repoID)
				require.NoError(err)
			}

			detail, err := d.GetWorklist(ctx, put.ID, nil)

			require.NoError(err)
			require.Len(detail.Items, 1)
			item := detail.Items[0]
			assert.Equal(tt.wantFreshness, item.Freshness)
			assert.Equal(tt.wantChanges, item.Changes)
			assert.Equal(tt.wantLive, item.Live != nil)
			summary, err := d.GetWorklistSummary(ctx, put.ID, nil)
			require.NoError(err)
			assert.Equal(tt.wantFreshness == WorklistChanged, summary.ChangedCount == 1)
			assert.Equal(tt.wantFreshness == WorklistGone, summary.GoneCount == 1)
		})
	}
}

func worklistHandledAt(t *testing.T, d *DB, id int64) map[int]*time.Time {
	t.Helper()
	detail, err := d.GetWorklist(t.Context(), id, nil)
	require.NoError(t, err)
	out := make(map[int]*time.Time, len(detail.Items))
	for _, item := range detail.Items {
		out[item.ItemNumber] = item.HandledAt
	}
	return out
}

func TestWorklistHandledMarksAreIdempotent(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "acme", "widgets")
	insertWorklistTestPull(t, d, repoID, 7, MergeRequestStateOpen)
	insertTestIssue(t, d, repoID, 9, "Crash on start", now)
	put, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Queue", Now: now, Items: []WorklistItemParams{
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
		{RepoID: repoID, ItemType: ItemTypeIssue, ItemNumber: 9},
	}})
	require.NoError(err)
	pull := WorklistItemKey{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7}
	markedAt := now.Add(time.Hour)

	require.NoError(d.SetWorklistItemsHandled(ctx, put.ID, []WorklistItemKey{pull}, true, markedAt))
	require.NoError(d.SetWorklistItemsHandled(ctx, put.ID, []WorklistItemKey{pull}, true, markedAt.Add(time.Hour)))

	assert.Equal(map[int]*time.Time{7: new(markedAt), 9: nil}, worklistHandledAt(t, d, put.ID),
		"marking again keeps the first time")
	summary, err := d.GetWorklistSummary(ctx, put.ID, nil)
	require.NoError(err)
	assert.Equal(1, summary.HandledCount)
	assert.Equal(now, summary.UpdatedAt, "a mark is not an agent write")

	require.NoError(d.SetWorklistItemsHandled(ctx, put.ID, []WorklistItemKey{pull}, false, markedAt))
	require.NoError(d.SetWorklistItemsHandled(ctx, put.ID, []WorklistItemKey{pull}, false, markedAt))
	assert.Equal(map[int]*time.Time{7: nil, 9: nil}, worklistHandledAt(t, d, put.ID))
}

func TestWorklistHandledMarkRejectsItemsNotOnTheList(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "acme", "widgets")
	insertWorklistTestPull(t, d, repoID, 7, MergeRequestStateOpen)
	insertWorklistTestPull(t, d, repoID, 8, MergeRequestStateOpen)
	put, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Queue", Now: now, Items: []WorklistItemParams{
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
	}})
	require.NoError(err)

	err = d.SetWorklistItemsHandled(ctx, put.ID, []WorklistItemKey{
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 8},
	}, true, now)

	notOnList, ok := errors.AsType[*WorklistItemNotOnListError](err)
	require.True(ok, "error %v", err)
	assert.Equal(1, notOnList.Index)
	assert.Equal(map[int]*time.Time{7: nil}, worklistHandledAt(t, d, put.ID), "a rejected request marks nothing")
	assert.ErrorIs(d.SetWorklistItemsHandled(ctx, put.ID+100, nil, true, now), ErrWorklistNotFound)
}

func TestPutWorklistCarriesHandledMarksForKeptItems(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "acme", "widgets")
	for _, number := range []int{7, 8, 9} {
		insertWorklistTestPull(t, d, repoID, number, MergeRequestStateOpen)
	}
	items := func(numbers ...int) []WorklistItemParams {
		out := make([]WorklistItemParams, 0, len(numbers))
		for _, number := range numbers {
			out = append(out, WorklistItemParams{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: number})
		}
		return out
	}
	put, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Queue", Now: now, Items: items(7, 8)})
	require.NoError(err)
	markedAt := now.Add(time.Minute)
	require.NoError(d.SetWorklistItemsHandled(ctx, put.ID, []WorklistItemKey{
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 8},
	}, true, markedAt))

	_, err = d.PutWorklist(ctx, PutWorklistParams{ID: put.ID, Title: "Queue", Now: now.Add(time.Hour), Items: items(9, 7)})
	require.NoError(err)
	assert.Equal(map[int]*time.Time{7: new(markedAt), 9: nil}, worklistHandledAt(t, d, put.ID),
		"a kept item keeps its mark; a new item starts unhandled")

	_, err = d.PutWorklist(ctx, PutWorklistParams{ID: put.ID, Title: "Queue", Now: now.Add(2 * time.Hour), Items: items(9, 7, 8)})
	require.NoError(err)
	assert.Equal(map[int]*time.Time{7: new(markedAt), 8: nil, 9: nil}, worklistHandledAt(t, d, put.ID),
		"an item removed and added back starts unhandled")

	copied, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Copy", Now: now.Add(3 * time.Hour), Items: items(7)})
	require.NoError(err)
	assert.Equal(map[int]*time.Time{7: nil}, worklistHandledAt(t, d, copied.ID), "a new list starts unhandled")
}

func TestClearWorklistMarksUnmarksEveryItem(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "acme", "widgets")
	for _, number := range []int{7, 8, 9} {
		insertWorklistTestPull(t, d, repoID, number, MergeRequestStateOpen)
	}
	put, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Queue", Now: now, Items: []WorklistItemParams{
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 8},
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 9},
	}})
	require.NoError(err)
	other, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Other", Now: now, Items: []WorklistItemParams{
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
	}})
	require.NoError(err)
	marked := []WorklistItemKey{
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 9},
	}
	require.NoError(d.SetWorklistItemsHandled(ctx, put.ID, marked, true, now))
	require.NoError(d.SetWorklistItemsHandled(ctx, other.ID, marked[:1], true, now))

	cleared, err := d.ClearWorklistMarks(ctx, put.ID)

	require.NoError(err)
	assert.Equal(2, cleared)
	assert.Equal(map[int]*time.Time{7: nil, 8: nil, 9: nil}, worklistHandledAt(t, d, put.ID))
	assert.Equal(map[int]*time.Time{7: new(now)}, worklistHandledAt(t, d, other.ID), "other lists keep their marks")
	cleared, err = d.ClearWorklistMarks(ctx, put.ID)
	require.NoError(err)
	assert.Equal(0, cleared)
	_, err = d.ClearWorklistMarks(ctx, other.ID+100)
	assert.ErrorIs(err, ErrWorklistNotFound)
}

func TestWorklistHandledMarksAreIndependentOfFreshness(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "acme", "widgets")
	insertWorklistTestPull(t, d, repoID, 7, MergeRequestStateOpen)
	insertWorklistTestPull(t, d, repoID, 8, MergeRequestStateOpen)
	put, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Queue", Now: now, Items: []WorklistItemParams{
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 8},
	}})
	require.NoError(err)
	require.NoError(d.SetWorklistItemsHandled(ctx, put.ID, []WorklistItemKey{
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 8},
	}, true, now))

	_, err = d.WriteDB().ExecContext(ctx,
		`UPDATE forge_merge_requests SET platform_head_sha = 'bbb222' WHERE repo_id = ? AND number = 7`, repoID)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx,
		`UPDATE forge_merge_requests SET state = 'merged' WHERE repo_id = ? AND number = 8`, repoID)
	require.NoError(err)

	detail, err := d.GetWorklist(ctx, put.ID, nil)
	require.NoError(err)
	assert.Equal(WorklistChanged, detail.Items[0].Freshness)
	assert.Equal(new(now), detail.Items[0].HandledAt)
	assert.Equal(WorklistGone, detail.Items[1].Freshness)
	assert.Equal(new(now), detail.Items[1].HandledAt)
	summary, err := d.GetWorklistSummary(ctx, put.ID, nil)
	require.NoError(err)
	assert.Equal([3]int{1, 1, 2}, [3]int{summary.ChangedCount, summary.GoneCount, summary.HandledCount})
}

func TestWorklistRemainingCountExcludesHandledAndClosedItems(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "acme", "widgets")
	items := make([]WorklistItemParams, 0, 6)
	for number := 7; number <= 11; number++ {
		insertWorklistTestPull(t, d, repoID, number, MergeRequestStateOpen)
		items = append(items, WorklistItemParams{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: number})
	}
	insertWorklistTestPull(t, d, repoID, 12, MergeRequestStateClosed)
	items = append(items, WorklistItemParams{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 12})
	put, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Queue", Now: now, Items: items})
	require.NoError(err)
	// 7 is handled and gone, 8 is gone, 9 is handled, 12 was already closed
	// when written; 10 and 11 remain.
	require.NoError(d.SetWorklistItemsHandled(ctx, put.ID, []WorklistItemKey{
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
		{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 9},
	}, true, now))
	_, err = d.WriteDB().ExecContext(ctx,
		`UPDATE forge_merge_requests SET state = 'merged' WHERE repo_id = ? AND number IN (7, 8)`, repoID)
	require.NoError(err)

	summary, err := d.GetWorklistSummary(ctx, put.ID, nil)
	require.NoError(err)
	assert.Equal([3]int{6, 2, 2}, [3]int{summary.ItemCount, summary.GoneCount, summary.HandledCount})
	assert.Equal(2, summary.RemainingCount, "handled and closed items, however they overlap, do not remain")
	listed, err := d.ListWorklists(ctx, false, nil)
	require.NoError(err)
	require.Len(listed, 1)
	assert.Equal(2, listed[0].RemainingCount)
}

func TestWorklistMergeQueuedPullCountsAsMergedUntilTheQueueRemovesIt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		savedState    MergeRequestState
		wantFreshness WorklistFreshness
		wantChanges   WorklistChanges
	}{
		{name: "saved open", savedState: MergeRequestStateOpen, wantFreshness: WorklistFresh},
		{
			name: "saved closed, then reopened", savedState: MergeRequestStateClosed,
			wantFreshness: WorklistChanged, wantChanges: WorklistChanges{StateFrom: "closed", StateTo: "open"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			now := baseTime()
			repoID := insertTestRepo(t, d, "acme", "widgets")
			insertWorklistTestPull(t, d, repoID, 7, tt.savedState)
			put, err := d.PutWorklist(ctx, PutWorklistParams{Title: "Ready", Now: now, Items: []WorklistItemParams{
				{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7},
			}})
			require.NoError(err)
			_, err = d.WriteDB().ExecContext(ctx,
				`UPDATE forge_merge_requests SET state = 'open' WHERE repo_id = ? AND number = 7`, repoID)
			require.NoError(err)
			read := func() (WorklistItem, WorklistSummary) {
				t.Helper()
				detail, err := d.GetWorklist(ctx, put.ID, nil)
				require.NoError(err)
				require.Len(detail.Items, 1)
				summary, err := d.GetWorklistSummary(ctx, put.ID, nil)
				require.NoError(err)
				return detail.Items[0], *summary
			}
			setQueue := func(state MergeQueueState) {
				t.Helper()
				state.Number, state.BaseBranch, state.Enabled, state.ObservedAt = 7, "main", true, now
				_, err := d.UpsertMergeQueueState(ctx, repoID, state)
				require.NoError(err)
			}

			setQueue(MergeQueueState{Queued: true, Position: 2, State: "QUEUED", EnqueuedAt: new(now)})
			item, summary := read()
			require.NotNil(item.Live)
			assert.True(item.Live.MergeQueued)
			assert.False(item.Snapshot.MergeQueued)
			assert.Equal(WorklistGone, item.Freshness, "a queued pull request is gone as if merged")
			assert.Equal([2]int{1, 0}, [2]int{summary.GoneCount, summary.RemainingCount})

			setQueue(MergeQueueState{
				State: "UNMERGEABLE", RemovedAt: new(now.Add(time.Minute)), RemovalReason: "failed checks",
			})
			item, summary = read()
			require.NotNil(item.Live)
			assert.False(item.Live.MergeQueued)
			assert.Equal(tt.wantFreshness, item.Freshness, "the queue ejecting it brings it back")
			assert.Equal(tt.wantChanges, item.Changes)
			assert.Equal([2]int{0, 1}, [2]int{summary.GoneCount, summary.RemainingCount})
		})
	}
}

// worklistEventTarget drives one synced pull request or issue through provider
// updates, so the same freshness cases run against both event tables. Every
// time it takes is on the provider's clock.
type worklistEventTarget struct {
	syncParent      func(state string, updatedAt time.Time)
	addReopened     func(at time.Time)
	replaceComments func(at ...time.Time)
	postComment     func(at time.Time)
	// setCommentCount stores a provider count without fetching the comments.
	setCommentCount func(count int)
}

func newWorklistEventTarget(t *testing.T, d *DB, repoID int64, itemType string) worklistEventTarget {
	t.Helper()
	ctx := t.Context()
	require := require.New(t)
	commentKey := func(at time.Time) string { return "comment-" + at.Format(time.RFC3339) }
	if itemType == ItemTypePR {
		id := insertTestMR(t, d, repoID, 7, "PR 7", baseTime())
		return worklistEventTarget{
			syncParent: func(state string, updatedAt time.Time) {
				_, err := d.WriteDB().ExecContext(ctx,
					`UPDATE forge_merge_requests SET state = ?, last_activity_at = ? WHERE id = ?`, state, updatedAt, id)
				require.NoError(err)
			},
			addReopened: func(at time.Time) {
				require.NoError(d.UpsertMREvents(ctx, []MREvent{{
					MergeRequestID: id, EventType: "reopened", CreatedAt: at, DedupeKey: "reopened",
				}}))
			},
			replaceComments: func(at ...time.Time) {
				events := make([]MREvent, 0, len(at))
				for _, created := range at {
					events = append(events, MREvent{
						MergeRequestID: id, EventType: "issue_comment", CreatedAt: created, DedupeKey: commentKey(created),
					})
				}
				require.NoError(d.ReplaceMRCommentEvents(ctx, id, events))
			},
			postComment: func(at time.Time) {
				require.NoError(d.AddPostedMRComment(ctx, MREvent{
					MergeRequestID: id, EventType: "issue_comment", CreatedAt: at, DedupeKey: commentKey(at),
				}))
			},
			setCommentCount: func(count int) {
				_, err := d.WriteDB().ExecContext(ctx, `UPDATE forge_merge_requests SET comment_count = ? WHERE id = ?`, count, id)
				require.NoError(err)
			},
		}
	}
	id := insertTestIssue(t, d, repoID, 7, "Issue 7", baseTime())
	return worklistEventTarget{
		syncParent: func(state string, updatedAt time.Time) {
			_, err := d.WriteDB().ExecContext(ctx,
				`UPDATE forge_issues SET state = ?, last_activity_at = ? WHERE id = ?`, state, updatedAt, id)
			require.NoError(err)
		},
		addReopened: func(at time.Time) {
			require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{{
				IssueID: id, EventType: "reopened", CreatedAt: at, DedupeKey: "reopened",
			}}))
		},
		replaceComments: func(at ...time.Time) {
			events := make([]IssueEvent, 0, len(at))
			for _, created := range at {
				events = append(events, IssueEvent{
					IssueID: id, EventType: "issue_comment", CreatedAt: created, DedupeKey: commentKey(created),
				})
			}
			require.NoError(d.ReplaceIssueCommentEvents(ctx, id, events, nil))
		},
		postComment: func(at time.Time) {
			require.NoError(d.AddPostedIssueComment(ctx, IssueEvent{
				IssueID: id, EventType: "issue_comment", CreatedAt: at, DedupeKey: commentKey(at),
			}))
		},
		setCommentCount: func(count int) {
			_, err := d.WriteDB().ExecContext(ctx, `UPDATE forge_issues SET comment_count = ? WHERE id = ?`, count, id)
			require.NoError(err)
		},
	}
}

type worklistClockCase struct {
	name        string
	itemType    string
	forgeOffset time.Duration
}

// worklistClockCases covers both item types while the Forge clock that stamps
// the list agrees with, trails, and leads the provider's clock by more than
// the gaps between a test's events.
func worklistClockCases() []worklistClockCase {
	var cases []worklistClockCase
	for _, itemType := range []string{ItemTypePR, ItemTypeIssue} {
		cases = append(cases,
			worklistClockCase{name: itemType + "/clocks agree", itemType: itemType},
			worklistClockCase{name: itemType + "/provider clock ahead", itemType: itemType, forgeOffset: -150 * time.Minute},
			worklistClockCase{name: itemType + "/provider clock behind", itemType: itemType, forgeOffset: 150 * time.Minute},
		)
	}
	return cases
}

func TestWorklistReopenChangesEveryListWrittenBeforeIt(t *testing.T) {
	t.Parallel()
	for _, clock := range worklistClockCases() {
		t.Run(clock.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			now := baseTime()
			repoID := insertTestRepo(t, d, "acme", "widgets")
			target := newWorklistEventTarget(t, d, repoID, clock.itemType)
			write := func(title string, providerNow time.Time) int64 {
				t.Helper()
				put, err := d.PutWorklist(ctx, PutWorklistParams{
					Title: title, Now: providerNow.Add(clock.forgeOffset),
					Items: []WorklistItemParams{{RepoID: repoID, ItemType: clock.itemType, ItemNumber: 7}},
				})
				require.NoError(err)
				return put.ID
			}
			check := func(id int64, freshness WorklistFreshness, changes WorklistChanges) {
				t.Helper()
				detail, err := d.GetWorklist(ctx, id, nil)
				require.NoError(err)
				require.Len(detail.Items, 1)
				assert.Equal(freshness, detail.Items[0].Freshness, detail.Title)
				assert.Equal(changes, detail.Items[0].Changes, detail.Title)
				summary, err := d.GetWorklistSummary(ctx, id, nil)
				require.NoError(err)
				assert.Equal(freshness == WorklistChanged, summary.ChangedCount == 1, detail.Title)
			}
			reopened := WorklistChanges{StateFrom: "closed", StateTo: "open"}
			reopenedAt := now.Add(2 * time.Hour)

			beforeClose := write("before close", now)
			target.syncParent("closed", now.Add(time.Hour))
			whileClosed := write("while closed", now.Add(time.Hour))
			target.syncParent("open", reopenedAt)
			beforeEventSync := write("after reopen, before its event synced", now.Add(3*time.Hour))
			target.addReopened(reopenedAt)
			afterReopen := write("after reopen", now.Add(3*time.Hour))

			check(beforeClose, WorklistChanged, reopened)
			check(whileClosed, WorklistChanged, reopened)
			check(beforeEventSync, WorklistFresh, WorklistChanges{})
			check(afterReopen, WorklistFresh, WorklistChanges{})

			target.syncParent("closed", now.Add(4*time.Hour))
			check(beforeClose, WorklistGone, WorklistChanges{StateFrom: "open", StateTo: "closed"})
			check(whileClosed, WorklistFresh, WorklistChanges{})
		})
	}
}

func TestWorklistReopenBeforeTheListButSyncedAfterItIsAChange(t *testing.T) {
	t.Parallel()
	for _, clock := range worklistClockCases() {
		t.Run(clock.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			now := baseTime()
			repoID := insertTestRepo(t, d, "acme", "widgets")
			target := newWorklistEventTarget(t, d, repoID, clock.itemType)
			reopenedAt := now.Add(2 * time.Hour)
			put, err := d.PutWorklist(ctx, PutWorklistParams{
				Title: "List", Now: now.Add(3 * time.Hour).Add(clock.forgeOffset),
				Items: []WorklistItemParams{{RepoID: repoID, ItemType: clock.itemType, ItemNumber: 7}},
			})
			require.NoError(err)

			target.syncParent("open", reopenedAt)
			target.addReopened(reopenedAt)

			detail, err := d.GetWorklist(ctx, put.ID, nil)
			require.NoError(err)
			require.Len(detail.Items, 1)
			assert.Equal(t, WorklistChanged, detail.Items[0].Freshness)
			assert.Equal(t, WorklistChanges{StateFrom: "closed", StateTo: "open"}, detail.Items[0].Changes)
		})
	}
}

func TestWorklistCommentPostedBeforeTheListIsNotNew(t *testing.T) {
	t.Parallel()
	older, posted := baseTime().Add(-time.Hour), baseTime().Add(time.Hour)
	reply := posted.Add(time.Hour)
	tests := []struct {
		name            string
		prepare         func(worklistEventTarget)
		synced          []time.Time
		wantNewComments int
	}{
		{name: "first comment", prepare: func(worklistEventTarget) {}, synced: []time.Time{posted}},
		{
			name:    "earlier comments fetched",
			prepare: func(target worklistEventTarget) { target.replaceComments(older) },
			synced:  []time.Time{older, posted},
		},
		{
			name:    "earlier comments counted but not fetched",
			prepare: func(target worklistEventTarget) { target.setCommentCount(1) },
			synced:  []time.Time{older, posted},
		},
		{
			name:    "sync stored the comment first",
			prepare: func(target worklistEventTarget) { target.replaceComments(posted) },
			synced:  []time.Time{posted},
		},
		{
			name:    "reply after the list",
			prepare: func(target worklistEventTarget) { target.setCommentCount(1) },
			synced:  []time.Time{older, posted, reply}, wantNewComments: 1,
		},
	}
	for _, tt := range tests {
		for _, itemType := range []string{ItemTypePR, ItemTypeIssue} {
			t.Run(tt.name+"/"+itemType, func(t *testing.T) {
				t.Parallel()
				require := require.New(t)
				d := openTestDB(t)
				ctx := t.Context()
				repoID := insertTestRepo(t, d, "acme", "widgets")
				target := newWorklistEventTarget(t, d, repoID, itemType)
				tt.prepare(target)
				target.postComment(posted)
				put, err := d.PutWorklist(ctx, PutWorklistParams{
					Title: "List", Now: posted.Add(time.Minute),
					Items: []WorklistItemParams{{RepoID: repoID, ItemType: itemType, ItemNumber: 7}},
				})
				require.NoError(err)

				target.replaceComments(tt.synced...)

				detail, err := d.GetWorklist(ctx, put.ID, nil)
				require.NoError(err)
				require.Len(detail.Items, 1)
				assert.Equal(t, len(tt.synced)-tt.wantNewComments, detail.Items[0].Snapshot.CommentCount)
				assert.Equal(t, WorklistChanges{NewComments: tt.wantNewComments}, detail.Items[0].Changes)
			})
		}
	}
}

func TestWorklistCountsRepliesWrittenSinceTheList(t *testing.T) {
	t.Parallel()
	written := baseTime().Add(3 * time.Hour)
	older, old := written.Add(-2*time.Hour), written.Add(-time.Hour)
	reply, secondReply := written.Add(time.Hour), written.Add(2*time.Hour)
	tests := []struct {
		name            string
		comments        []time.Time
		wantFreshness   WorklistFreshness
		wantNewComments int
	}{
		{name: "nothing new", comments: []time.Time{older, old}, wantFreshness: WorklistFresh},
		{name: "reply replaces an old comment", comments: []time.Time{old, reply}, wantFreshness: WorklistChanged, wantNewComments: 1},
		{name: "replies outnumber the net increase", comments: []time.Time{old, reply, secondReply}, wantFreshness: WorklistChanged, wantNewComments: 2},
		{name: "only the reply is left", comments: []time.Time{reply}, wantFreshness: WorklistChanged, wantNewComments: 1},
		{name: "old comment deleted without a reply", comments: []time.Time{old}, wantFreshness: WorklistFresh},
		{
			name:     "older comment synced late",
			comments: []time.Time{older, old, old.Add(-time.Minute)}, wantFreshness: WorklistChanged, wantNewComments: 1,
		},
	}
	for _, tt := range tests {
		for _, clock := range worklistClockCases() {
			t.Run(tt.name+"/"+clock.name, func(t *testing.T) {
				t.Parallel()
				assert := assert.New(t)
				require := require.New(t)
				d := openTestDB(t)
				ctx := t.Context()
				repoID := insertTestRepo(t, d, "acme", "widgets")
				target := newWorklistEventTarget(t, d, repoID, clock.itemType)
				// A comment can be stored before its parent row's activity
				// time catches up with it.
				target.syncParent("open", older)
				target.replaceComments(older, old)
				put, err := d.PutWorklist(ctx, PutWorklistParams{
					Title: "List", Now: written.Add(clock.forgeOffset),
					Items: []WorklistItemParams{{RepoID: repoID, ItemType: clock.itemType, ItemNumber: 7}},
				})
				require.NoError(err)

				target.replaceComments(tt.comments...)

				detail, err := d.GetWorklist(ctx, put.ID, nil)
				require.NoError(err)
				require.Len(detail.Items, 1)
				assert.Equal(tt.wantFreshness, detail.Items[0].Freshness)
				assert.Equal(WorklistChanges{NewComments: tt.wantNewComments}, detail.Items[0].Changes)
				summary, err := d.GetWorklistSummary(ctx, put.ID, nil)
				require.NoError(err)
				assert.Equal(tt.wantFreshness == WorklistChanged, summary.ChangedCount == 1)
			})
		}
	}
}

func TestWorklistCountsReviewCommentsSinceSnapshot(t *testing.T) {
	t.Parallel()

	for name, inlineOffset := range map[string]time.Duration{"review last": 0, "inline last": 2 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			repoID := insertTestRepo(t, d, "acme", "widgets")
			id := insertTestMR(t, d, repoID, 7, "PR 7", baseTime())
			at := baseTime().Add(time.Hour)
			require.NoError(d.UpsertMREvents(ctx, []MREvent{
				{MergeRequestID: id, EventType: "review_comment", Body: "Why?", CreatedAt: at.Add(inlineOffset), DedupeKey: "inline"},
				{MergeRequestID: id, EventType: "review", Body: "Please clarify", CreatedAt: at.Add(time.Minute), DedupeKey: "review"},
			}))
			put, err := d.PutWorklist(ctx, PutWorklistParams{
				Title: "List", Now: at.Add(3 * time.Minute),
				Items: []WorklistItemParams{{RepoID: repoID, ItemType: ItemTypePR, ItemNumber: 7}},
			})
			require.NoError(err)

			later := at.Add(time.Hour)
			require.NoError(d.UpsertMREvents(ctx, []MREvent{
				{MergeRequestID: id, EventType: "review_comment", Body: "For clarity", CreatedAt: later, DedupeKey: "reply"},
				{MergeRequestID: id, EventType: "review", Body: "Looks good", CreatedAt: later, DedupeKey: "followup"},
				{MergeRequestID: id, EventType: "review", Body: " \t\r\n", CreatedAt: later, DedupeKey: "blank"},
				{MergeRequestID: id, EventType: "review", Body: "\u00a0", CreatedAt: later, DedupeKey: "nonbreaking-space"},
			}))
			detail, err := d.GetWorklist(ctx, put.ID, nil)
			require.NoError(err)
			require.Len(detail.Items, 1)
			require.Equal(WorklistChanged, detail.Items[0].Freshness)
			require.Equal(2, detail.Items[0].Changes.NewComments)
		})
	}
}
