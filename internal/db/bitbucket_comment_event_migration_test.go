package db

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigration115RenamesStoredBitbucketComments(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "forge.db")
	at := func(hour int) time.Time { return time.Date(2026, 9, 1, hour, 0, 0, 0, time.UTC) }
	openAtVersionForTest(t, dbPath, 114, func(raw *sql.DB) {
		for _, seed := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO forge_repos (id, platform, platform_host, platform_repo_id, bitbucket_repository_uuid, owner, name, repo_path, owner_key, name_key, repo_path_key) VALUES
				(1, 'bitbucket', 'bitbucket.org', 0, '11111111-1111-4111-8111-111111111111', 'team', 'widgets', 'team/widgets', 'team', 'widgets', 'team/widgets'),
				(2, 'github', 'github.com', 1002, '', 'acme', 'tools', 'acme/tools', 'acme', 'tools', 'acme/tools')`, nil},
			// Detail sync stored a zero count for the closed Bitbucket items. Pull 8
			// has no stored comments yet, so it still has the provider's count.
			{`INSERT INTO forge_merge_requests (id, repo_id, platform_id, number, state, comment_count, created_at, updated_at, last_activity_at) VALUES
				(11, 1, 7, 7, 'merged', 0, ?1, ?1, ?1), (12, 1, 8, 8, 'open', 5, ?1, ?1, ?1), (13, 2, 9, 9, 'closed', 6, ?1, ?1, ?1)`, []any{at(0)}},
			{`INSERT INTO forge_issues (id, repo_id, platform_id, number, state, comment_count, created_at, updated_at, last_activity_at) VALUES
				(21, 1, 4, 4, 'closed', 0, ?1, ?1, ?1)`, []any{at(0)}},
			{`INSERT INTO forge_mr_events (id, merge_request_id, repo_id, platform_id, platform_external_id, event_type, created_at, dedupe_key) VALUES
				(101, 11, 1, 10, '10', 'comment', ?1, 'comment:10'),
				(102, 11, 1, 11, '11', 'comment', ?2, 'comment:11'),
				(103, 11, 1, NULL, '12', 'review_comment', ?1, 'review_comment:12'),
				(104, 11, 1, NULL, '', 'review', ?1, 'approval:a'),
				-- Reply 12 sent from Forge, stored a second time under the review event above.
				(106, 11, 1, 12, '12', 'comment', ?1, 'comment:12'),
				-- One comment under both names.
				(107, 11, 1, 13, '13', 'issue_comment', ?1, 'other:13'),
				(108, 11, 1, 13, '13', 'comment', ?1, 'comment:13'),
				-- Rows without a provider ID are never copies of each other.
				(109, 11, 1, NULL, '', 'comment', ?1, 'no-id'),
				-- A comment that shares its ID with an unrelated event.
				(112, 11, 1, 14, '14', 'comment', ?1, 'comment:14'),
				(113, 11, 1, NULL, '14', 'review', ?1, 'review:14'),
				(105, 13, 2, 30, '30', 'issue_comment', ?1, 'comment:30'),
				(110, 13, 2, 31, '31', 'comment', ?1, 'comment:31'),
				(111, 13, 2, NULL, '31', 'review_comment', ?1, 'review_comment:31')`, []any{at(1), at(3)}},
			// Reply 15 sent from Forge to inline thread 12 and not synced since.
			// Comment 16 replies to conversation comment 10, which is not a review thread.
			{`INSERT INTO forge_mr_review_threads (merge_request_id, provider_thread_id, provider_comment_id, path, side, line, line_type, diff_head_sha, commit_sha, body, created_at, updated_at) VALUES
				(11, '12', '12', 'main.go', 'RIGHT', 2, '', '', '', '', ?1, ?1)`, []any{at(1)}},
			{`INSERT INTO forge_mr_events (id, merge_request_id, repo_id, platform_id, platform_external_id, event_type, created_at, dedupe_key, thread_id) VALUES
				(114, 11, 1, 15, '15', 'comment', ?1, 'comment:15', '12'),
				(115, 11, 1, 16, '16', 'comment', ?2, 'comment:16', '10'),
				-- Reply 17 whose key another event already holds must not stop the upgrade.
				(116, 11, 1, 17, '17', 'comment', ?2, 'comment:17', '12'),
				(117, 11, 1, NULL, '', 'review', ?2, 'review_comment:17', NULL)`, []any{at(3), at(1)}},
			{`INSERT INTO forge_issue_events (id, issue_id, repo_id, platform_id, platform_external_id, event_type, created_at, dedupe_key) VALUES
				(201, 21, 1, 20, '20', 'comment', ?1, 'comment:20'),
				(202, 21, 1, 22, '22', 'issue_comment', ?1, 'other:22'),
				(203, 21, 1, 22, '22', 'comment', ?1, 'comment:22'),
				(204, 21, 1, 23, '23', 'comment', ?1, 'comment:23'),
				(205, 21, 1, NULL, '23', 'closed', ?1, 'closed:23')`, []any{at(1)}},
			{`INSERT INTO forge_worklists (id, title, recipe, created_by, workspace_id, created_at, updated_at) VALUES (1, 'Review', '', '', '', ?1, ?1)`, []any{at(2)}},
			{
				`INSERT INTO forge_worklist_items (worklist_id, position, repo_id, item_type, item_number, section, note, caveat, written_at, snap_last_activity_at, snap_state, snap_head_sha, snap_comment_count, snap_ci_status, snap_review_decision) VALUES
				(1, 0, 1, 'pr', 7, '', '', '', ?1, ?2, 'merged', '', 0, '', ''),
				(1, 1, 1, 'pr', 8, '', '', '', ?1, ?2, 'open', '', 5, '', ''),
				(1, 2, 1, 'issue', 4, '', '', '', ?1, NULL, 'closed', '', 0, '', ''),
				(1, 3, 2, 'pr', 9, '', '', '', ?1, ?2, 'closed', '', 6, '', '')`,
				// Forge's clock runs ahead of the provider's here.
				[]any{at(5), at(2)},
			},
		} {
			_, err := raw.ExecContext(ctx, seed.query, seed.args...)
			require.NoError(err)
		}
	})
	database, err := Open(dbPath)
	require.NoError(err)
	t.Cleanup(func() { database.Close() })
	assertDatabaseIntegrityForTest(t, database.ReadDB())

	pullEvents, err := database.ListMREvents(ctx, 11)
	require.NoError(err)
	otherEvents, err := database.ListMREvents(ctx, 13)
	require.NoError(err)
	issueEvents, err := database.ListIssueEvents(ctx, 21)
	require.NoError(err)
	types := map[int64]string{}
	for _, event := range append(pullEvents, otherEvents...) {
		types[event.ID] = event.EventType
	}
	for _, event := range issueEvents {
		types[event.ID] = event.EventType
	}
	assert.Equal(map[int64]string{
		101: "issue_comment", 102: "issue_comment", 103: "review_comment", 104: "review",
		107: "issue_comment", 109: "issue_comment", 112: "issue_comment", 113: "review",
		114: "review_comment", 115: "issue_comment", 116: "issue_comment", 117: "review",
		105: "issue_comment", 110: "comment", 111: "review_comment",
		201: "issue_comment", 202: "issue_comment", 204: "issue_comment", 205: "closed",
	}, types)

	items, err := database.ListActivity(ctx, ListActivityOpts{Types: []string{"comment"}, Limit: 50})
	require.NoError(err)
	assert.Len(items, 11)

	counts := map[string]int{}
	rows, err := database.ReadDB().QueryContext(ctx, `
		SELECT 'pr', number, comment_count FROM forge_merge_requests
		UNION ALL SELECT 'issue', number, comment_count FROM forge_issues`)
	require.NoError(err)
	defer rows.Close()
	for rows.Next() {
		var kind, number string
		var count int
		require.NoError(rows.Scan(&kind, &number, &count))
		counts[kind+number] = count
	}
	require.NoError(rows.Err())
	assert.Equal(map[string]int{"pr7": 7, "pr8": 5, "pr9": 6, "issue4": 3}, counts)

	worklists, err := database.listWorklistItems(ctx, []int64{1}, nil)
	require.NoError(err)
	newComments := make([]int, 0, 4)
	for _, item := range worklists[1] {
		newComments = append(newComments, item.Changes.NewComments)
	}
	assert.Equal([]int{2, 0, 0, 0}, newComments, "only the comment and inline reply newer than the saved provider activity are new")

	// The next sync matches migrated rows by their keys instead of adding copies.
	id, thread := int64(10), "12"
	require.NoError(database.UpsertMREvents(ctx, []MREvent{
		{
			MergeRequestID: 11, PlatformID: &id, PlatformExternalID: "10", EventType: "issue_comment",
			Body: "edited", CreatedAt: at(1), DedupeKey: "comment:10",
		},
		{
			MergeRequestID: 11, PlatformExternalID: "15", EventType: "review_comment",
			CreatedAt: at(3), DedupeKey: "review_comment:15", ThreadID: &thread,
		},
	}))
	synced, err := database.ListMREvents(ctx, 11)
	require.NoError(err)
	assert.Len(synced, len(pullEvents))
	for _, event := range pullEvents {
		if event.ID == 114 {
			assert.Contains(synced, event, "the converted reply already has the form sync stores")
		}
	}
}
