package db

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedMetadataTestMR(t *testing.T, database *DB) (int64, int64, int64) {
	t.Helper()
	ctx := t.Context()
	now := time.Date(2026, 8, 5, 10, 30, 0, 0, time.UTC)
	repoID := insertTestRepo(t, database, "owner", "repo")
	mrID, _, accepted, err := database.UpsertMergeRequestSnapshotWithLabels(ctx, &MergeRequest{
		RepoID: repoID, PlatformID: 1, Number: 1, Title: "Synthetic merge request",
		State: MergeRequestStateOpen, PlatformHeadSHA: "head", PlatformBaseSHA: "base",
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(t, err)
	require.True(t, accepted)
	require.NoError(t, database.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: mrID,
		EventType:      "commit",
		Author:         "developer",
		Summary:        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Body:           "Synthetic commit body",
		MetadataJSON:   `{"commit_order_key":1}`,
		CreatedAt:      now,
		DedupeKey:      "commit-1",
	}}))
	mr, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
	require.NoError(t, err)
	require.NotNil(t, mr)
	return repoID, mrID, mr.SnapshotRevision
}

func assertMetadataTestEvent(t *testing.T, database *DB, mrID int64, wantMetadata string) {
	t.Helper()
	assert := assert.New(t)
	events, err := database.ListMREventsOfType(t.Context(), mrID, "commit")
	require.NoError(t, err)
	require.Len(t, events, 1)
	event := events[0]
	assert.JSONEq(wantMetadata, event.MetadataJSON)
	assert.Equal("developer", event.Author)
	assert.Equal("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", event.Summary)
	assert.Equal("Synthetic commit body", event.Body)
}

func TestChildSnapshotEventMetadataUpdates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		updateKey    string
		wantMetadata string
	}{
		{
			name:         "matching event",
			updateKey:    "commit-1",
			wantMetadata: `{"commit_order_key":1,"obsolete":true}`,
		},
		{
			name:         "non-matching event",
			updateKey:    "commit-missing",
			wantMetadata: `{"commit_order_key":1}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			database := openTestDB(t)
			_, mrID, revision := seedMetadataTestMR(t, database)

			applied, err := database.CommitMergeRequestChildSnapshot(t.Context(), MergeRequestChildSnapshot{
				MergeRequestID:   mrID,
				ExpectedRevision: revision,
				EventMetadataUpdates: map[string]string{
					tt.updateKey: `{"commit_order_key":1,"obsolete":true}`,
				},
			})
			require.NoError(t, err)
			require.True(t, applied)
			assertMetadataTestEvent(t, database, mrID, tt.wantMetadata)
		})
	}
}

func TestChildSnapshotEventMetadataUpdatesRejectStaleRevision(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	repoID, mrID, staleRevision := seedMetadataTestMR(t, database)
	now := time.Date(2026, 8, 5, 11, 0, 0, 0, time.UTC)
	_, _, accepted, err := database.UpsertMergeRequestSnapshotWithLabels(ctx, &MergeRequest{
		RepoID: repoID, PlatformID: 1, Number: 1, Title: "advanced",
		State: MergeRequestStateOpen, PlatformHeadSHA: "head2", PlatformBaseSHA: "base",
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	require.True(accepted)

	applied, err := database.CommitMergeRequestChildSnapshot(ctx, MergeRequestChildSnapshot{
		MergeRequestID:   mrID,
		ExpectedRevision: staleRevision,
		EventMetadataUpdates: map[string]string{
			"commit-1": `{"commit_order_key":1,"obsolete":true}`,
		},
	})
	require.NoError(err)
	assert.False(applied)
	assertMetadataTestEvent(t, database, mrID, `{"commit_order_key":1}`)
}

func TestParentSnapshotComputesTerminalEventMetadataInTransaction(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	repoID, mrID, _ := seedMetadataTestMR(t, database)
	now := time.Date(2026, 8, 5, 10, 30, 0, 0, time.UTC)
	invocations := 0
	computer := func(id int64, events []MREvent) map[string]string {
		invocations++
		assert.Equal(mrID, id)
		if assert.Len(events, 1) {
			assert.Equal("commit-1", events[0].DedupeKey)
		}
		return map[string]string{
			"commit-1": `{"commit_order_key":1,"obsolete":true}`,
		}
	}
	upsert := func(state MergeRequestState, title string, updatedAt time.Time) bool {
		t.Helper()
		_, _, accepted, err := database.UpsertMergeRequestSnapshotWithLabelsAndEventMetadata(
			ctx, &MergeRequest{
				RepoID: repoID, PlatformID: 1, Number: 1, Title: title,
				State: state, PlatformHeadSHA: "head", PlatformBaseSHA: "base",
				CreatedAt: now.Add(-time.Hour), UpdatedAt: updatedAt,
				LastActivityAt: updatedAt,
			}, nil, computer,
		)
		require.NoError(t, err)
		return accepted
	}

	// A rejected snapshot (older updated_at) must invoke nothing and write
	// neither the terminal state nor any metadata.
	assert.False(upsert(MergeRequestStateClosed, "stale close", now.Add(-time.Minute)))
	assert.Equal(0, invocations)
	assertMetadataTestEvent(t, database, mrID, `{"commit_order_key":1}`)

	// An accepted open-state snapshot is not a terminal transition.
	assert.True(upsert(MergeRequestStateOpen, "still open", now.Add(30*time.Second)))
	assert.Equal(0, invocations)
	assertMetadataTestEvent(t, database, mrID, `{"commit_order_key":1}`)

	require.NoError(t, database.UpsertMREvents(ctx, []MREvent{{MergeRequestID: mrID, EventType: "issue_comment", Body: "unrelated", CreatedAt: now, DedupeKey: "comment"}}))

	// The accepted transition runs the computation inside the snapshot
	// transaction and lands state and metadata together.
	assert.True(upsert(MergeRequestStateClosed, "real close", now.Add(time.Minute)))
	assert.Equal(1, invocations)
	assertMetadataTestEvent(t, database, mrID, `{"commit_order_key":1,"obsolete":true}`)
	fresh, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
	require.NoError(t, err)
	require.NotNil(t, fresh)
	assert.Equal(MergeRequestStateClosed, fresh.State)

	// A later snapshot of the already-terminal MR is no transition: the
	// terminal record is never recomputed.
	assert.True(upsert(MergeRequestStateClosed, "closed again", now.Add(2*time.Minute)))
	assert.Equal(1, invocations)
}

func TestMarkDetailFetchedEventMetadataUpdates(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	_, mrID, revision := seedMetadataTestMR(t, database)

	// A stale-revision marker must reject the metadata updates with it.
	applied, err := database.MarkMergeRequestDetailFetchedSnapshot(
		ctx, mrID, revision+1, false, map[string]string{
			"commit-1": `{"commit_order_key":1,"obsolete":true}`,
		},
	)
	require.NoError(err)
	assert.False(applied)
	assertMetadataTestEvent(t, database, mrID, `{"commit_order_key":1}`)

	applied, err = database.MarkMergeRequestDetailFetchedSnapshot(
		ctx, mrID, revision, false, map[string]string{
			"commit-1": `{"commit_order_key":1,"obsolete":true}`,
		},
	)
	require.NoError(err)
	assert.True(applied)
	assertMetadataTestEvent(t, database, mrID, `{"commit_order_key":1,"obsolete":true}`)
	for _, tc := range []struct{ metadata, author string }{
		{`{"commit_author":"a"}`, "a"},
		{`{"commit_author":"b"}`, "b"},
		{`{}`, ""},
		{``, ""},
	} {
		applied, err = database.MarkMergeRequestDetailFetchedSnapshot(ctx, mrID, revision, false, map[string]string{"commit-1": tc.metadata})
		require.NoError(err)
		require.True(applied)
		var author string
		require.NoError(database.ReadDB().QueryRowContext(ctx, `SELECT commit_author FROM forge_mr_events WHERE merge_request_id = ? AND dedupe_key = 'commit-1'`, mrID).Scan(&author))
		assert.Equal(tc.author, author)
	}
}

func TestFilteredMREventReads(t *testing.T) {
	t.Parallel()
	database := openTestDB(t)
	ctx := t.Context()
	_, mrID, _ := seedMetadataTestMR(t, database)
	now := time.Date(2026, 8, 5, 11, 0, 0, 0, time.UTC)
	ids := []int64{11, 12, 13, 14, 15}
	events := []MREvent{
		{MergeRequestID: mrID, PlatformID: &ids[0], EventType: "issue_comment", MetadataJSON: `{"provider_hidden":true,"provider_hidden_reason":"OFF_TOPIC"}`, CreatedAt: now, DedupeKey: "hidden"},
		{MergeRequestID: mrID, PlatformID: &ids[1], EventType: "issue_comment", MetadataJSON: `{"provider_hidden":false}`, CreatedAt: now, DedupeKey: "visible"},
		{MergeRequestID: mrID, PlatformID: &ids[2], EventType: "issue_comment", MetadataJSON: "", CreatedAt: now, DedupeKey: "invalid"},
		{MergeRequestID: mrID, PlatformID: &ids[3], EventType: "merged", MetadataJSON: `{"provider_hidden":true}`, CreatedAt: now, DedupeKey: "merged"},
		{MergeRequestID: mrID, EventType: "issue_comment", MetadataJSON: `{"provider_hidden":true}`, CreatedAt: now, DedupeKey: "no-id"},
		{MergeRequestID: mrID, PlatformID: &ids[4], EventType: "commit", Body: "newer commit", CreatedAt: now, DedupeKey: "commit-2"},
	}
	require.NoError(t, database.UpsertMREvents(ctx, events))
	execPageFixtureNumbers(t, database, 10000, `
		INSERT INTO forge_mr_events (merge_request_id, platform_id, event_type, metadata_json, body, created_at, dedupe_key)
		SELECT ?1, 10000 + n, 'issue_comment', '{}', 'comment body', '2026-01-01T00:00:00Z', 'filler-' || n FROM numbers`, mrID)

	emptyType, err := database.ListMREventsOfType(ctx, mrID, "")
	require.Error(t, err)
	assert.Nil(t, emptyType)
	commits, err := database.ListMREventsOfType(ctx, mrID, "commit")
	require.NoError(t, err)
	assert.Len(t, commits, 2)

	hidden, err := database.HiddenMRCommentMetadata(ctx, mrID, 0)
	require.NoError(t, err)
	assert.Equal(t, map[int64]string{ids[0]: events[0].MetadataJSON}, hidden)
	hidden, err = database.HiddenMRCommentMetadata(ctx, mrID, ids[0])
	require.NoError(t, err)
	assert.Equal(t, map[int64]string{ids[0]: events[0].MetadataJSON}, hidden)
	hidden, err = database.HiddenMRCommentMetadata(ctx, mrID, ids[1])
	require.NoError(t, err)
	assert.Empty(t, hidden)
	exists, err := database.MRCommentEventExists(ctx, mrID, ids[1])
	require.NoError(t, err)
	assert.True(t, exists)
	assertMRReadPlans(t, database, mrID, ids[0])
	require.NoError(t, database.Optimize(ctx))
	assertMRReadPlans(t, database, mrID, ids[0])
}

func assertMRReadPlans(t *testing.T, d *DB, mrID, commentID int64) {
	t.Helper()
	d.roStmts.mu.Lock()
	var queries []string
	for query := range d.roStmts.entries {
		if strings.Contains(query, "FROM forge_mr_events") {
			queries = append(queries, query)
		}
	}
	d.roStmts.mu.Unlock()
	checked := make(map[string]int)
	for _, query := range queries {
		var args []any
		var index string
		switch {
		case strings.Contains(query, "SELECT platform_id, metadata_json"):
			args, index = []any{mrID}, "idx_mr_comment_hidden"
			if strings.Contains(query, "AND platform_id = ?") {
				args = append(args, commentID)
				index = "idx_mr_comment_hidden (merge_request_id=? AND platform_id=?)"
			}
		case strings.Contains(query, "SELECT EXISTS ("):
			args, index = []any{mrID, commentID}, "idx_mr_comment_provider_lookup (merge_request_id=? AND platform_id=?)"
		case strings.Contains(query, "SELECT id, merge_request_id") && strings.Contains(query, "AND event_type = ?"):
			args, index = []any{mrID, "commit"}, "idx_mr_events_type_created (merge_request_id=? AND event_type=?)"
		default:
			continue
		}
		checked[index]++
		plan := strings.Join(explainQueryPlan(t, d.ReadDB(), query, args...), "\n")
		assert.Contains(t, plan, index)
		assert.NotContains(t, plan, "SCAN forge_mr_events")
		assert.NotContains(t, plan, "USE TEMP B-TREE")
	}
	assert.Equal(t, 1, checked["idx_mr_comment_hidden"])
	assert.Equal(t, 1, checked["idx_mr_comment_hidden (merge_request_id=? AND platform_id=?)"])
	assert.Equal(t, 1, checked["idx_mr_comment_provider_lookup (merge_request_id=? AND platform_id=?)"])
	assert.Equal(t, 1, checked["idx_mr_events_type_created (merge_request_id=? AND event_type=?)"])
}
