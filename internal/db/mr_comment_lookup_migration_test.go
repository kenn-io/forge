package db

import (
	"path/filepath"
	"strings"
	"testing"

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
			_, mrID, _ := seedMetadataTestMR(t, d)
			execPageFixtureNumbers(t, d, 5000, `
				INSERT INTO forge_mr_events (merge_request_id, platform_id, event_type, metadata_json, body, created_at, dedupe_key)
				SELECT ?1, n, 'issue_comment', CASE WHEN n = 2500 THEN '{"provider_hidden":true}' ELSE '{}' END,
				       'comment body', '2026-01-01T00:00:00Z', 'comment-' || n FROM numbers`, mrID)
			if upgrade {
				require.NoError(t, d.Close())
				d, err = Open(path)
				require.NoError(t, err)
			}
			t.Cleanup(func() { require.NoError(t, d.Close()) })
			require.NoError(t, d.Optimize(ctx))
			exists, err := d.MRCommentEventExists(ctx, mrID, 2500)
			require.NoError(t, err)
			assert.True(t, exists)
			metadata, err := d.HiddenMRCommentMetadata(ctx, mrID, 2500)
			require.NoError(t, err)
			assert.Equal(t, map[int64]string{2500: `{"provider_hidden":true}`}, metadata)
			assertDatabaseIntegrityForTest(t, d.ReadDB())

			d.roStmts.mu.Lock()
			var queries []string
			for query := range d.roStmts.entries {
				if strings.Contains(query, "SELECT platform_id, metadata_json FROM forge_mr_events") ||
					strings.Contains(query, "SELECT EXISTS (") && strings.Contains(query, "FROM forge_mr_events") {
					queries = append(queries, query)
				}
			}
			d.roStmts.mu.Unlock()
			require.Len(t, queries, 2)
			for _, query := range queries {
				plan := strings.Join(explainQueryPlan(t, d.ReadDB(), query, mrID, int64(2500)), "\n")
				assert.Contains(t, plan, "idx_mr_comment_provider_lookup (merge_request_id=? AND platform_id=?)")
			}
		})
	}
}
