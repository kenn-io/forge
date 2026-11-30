package db

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMRCommentLookupIndexOnFreshAndUpgradedDatabase(t *testing.T) {
	t.Parallel()
	for _, upgrade := range []bool{false, true} {
		name := "fresh"
		if upgrade {
			name = "upgrade"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "comments.db")
			if upgrade {
				raw := migrateToVersionForTest(t, path, 103)
				require.NoError(t, raw.Close())
			}
			var d *DB
			var err error
			if upgrade {
				d, err = OpenPreparedForTest(path)
			} else {
				d, err = Open(path)
			}
			require.NoError(t, err)
			repoID, mrID, _ := seedMetadataTestMR(t, d)
			otherMR := insertTestMR(t, d, repoID, 2, "Other", baseTime())
			now := time.Date(2026, 8, 5, 10, 30, 0, 0, time.UTC)
			hiddenID, visibleID, malformedID := int64(101), int64(102), int64(103)
			require.NoError(t, d.UpsertMREvents(ctx, []MREvent{
				{MergeRequestID: mrID, EventType: "commit", Summary: "second commit", Body: "commit body", CreatedAt: now, DedupeKey: "commit-2"},
				{MergeRequestID: mrID, EventType: "merged", Author: "maintainer", CreatedAt: now, DedupeKey: "merged"},
				{MergeRequestID: mrID, PlatformID: &hiddenID, EventType: "issue_comment", MetadataJSON: `{"provider_hidden":true,"provider_hidden_reason":"ABUSE"}`, CreatedAt: now, DedupeKey: "hidden"},
				{MergeRequestID: mrID, PlatformID: &visibleID, EventType: "issue_comment", MetadataJSON: `{}`, CreatedAt: now, DedupeKey: "visible"},
				{MergeRequestID: mrID, PlatformID: &malformedID, EventType: "issue_comment", MetadataJSON: `{invalid`, CreatedAt: now, DedupeKey: "malformed"},
			}))
			before, err := d.ListMREventsOfType(ctx, mrID, "commit")
			require.NoError(t, err)
			require.Len(t, before, 2)
			if upgrade {
				require.NoError(t, d.Close())
				d, err = Open(path)
				require.NoError(t, err)
			}
			t.Cleanup(func() { require.NoError(t, d.Close()) })
			offset := 0
			for _, batch := range []int{1000, 9000} {
				for _, parent := range []int64{mrID, otherMR} {
					execPageFixtureNumbers(t, d, batch, fmt.Sprintf(`
						INSERT INTO forge_mr_events (merge_request_id, platform_id, event_type, metadata_json, body, created_at, dedupe_key)
						SELECT ?1, 10000 + %d + n, 'issue_comment', '{}', 'comment body', '2026-01-01T00:00:00Z', 'filler-%d-' || n FROM numbers`, offset, batch), parent)
				}
				offset += batch
				commits, err := d.ListMREventsOfType(ctx, mrID, "commit")
				require.NoError(t, err)
				assert.Equal(t, before, commits)
				merged, err := d.ListMREventsOfType(ctx, mrID, "merged")
				require.NoError(t, err)
				require.Len(t, merged, 1)
				assert.Equal(t, "maintainer", merged[0].Author)
				hidden, err := d.HiddenMRCommentMetadata(ctx, mrID, 0)
				require.NoError(t, err)
				assert.Equal(t, map[int64]string{hiddenID: `{"provider_hidden":true,"provider_hidden_reason":"ABUSE"}`}, hidden)
				hidden, err = d.HiddenMRCommentMetadata(ctx, mrID, hiddenID)
				require.NoError(t, err)
				assert.Len(t, hidden, 1)
				hidden, err = d.HiddenMRCommentMetadata(ctx, mrID, visibleID)
				require.NoError(t, err)
				assert.Empty(t, hidden)
				exists, err := d.MRCommentEventExists(ctx, mrID, visibleID)
				require.NoError(t, err)
				assert.True(t, exists)
				assertMRReadPlans(t, d, mrID, hiddenID)
				require.NoError(t, d.Optimize(ctx))
				assertMRReadPlans(t, d, mrID, hiddenID)
			}
			_, err = d.WriteDB().ExecContext(ctx, `UPDATE forge_mr_events SET metadata_json = '{"provider_hidden":true}' WHERE merge_request_id = ? AND platform_id = ?`, mrID, visibleID)
			require.NoError(t, err)
			hidden, err := d.HiddenMRCommentMetadata(ctx, mrID, 0)
			require.NoError(t, err)
			assert.Len(t, hidden, 2)
			all, err := d.ListMREvents(ctx, mrID)
			require.NoError(t, err)
			assert.True(t, slices.ContainsFunc(all, func(event MREvent) bool { return event.DedupeKey == "malformed" && event.MetadataJSON == `{invalid` }))
			assertDatabaseIntegrityForTest(t, d.ReadDB())
		})
	}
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
