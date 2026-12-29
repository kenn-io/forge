package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigration116DeletesPendingGiteaAndForgejoReviews(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	path := filepath.Join(t.TempDir(), "pending-reviews-v115.db")
	openAtVersionForTest(t, path, 115, func(raw *sql.DB) {
		_, err := raw.ExecContext(t.Context(), `
			INSERT INTO forge_repos (id, platform, platform_host, platform_repo_id, owner, name, repo_path, owner_key, name_key, repo_path_key) VALUES
			(1, 'gitea', 'gitea.com', 1001, 'acme', 'widgets', 'acme/widgets', 'acme', 'widgets', 'acme/widgets'),
			(2, 'forgejo', 'codeberg.org', 1002, 'acme', 'tools', 'acme/tools', 'acme', 'tools', 'acme/tools'),
			(3, 'github', 'github.com', 1003, 'acme', 'site', 'acme/site', 'acme', 'site', 'acme/site');
			INSERT INTO forge_merge_requests (id, repo_id, platform_id, number, created_at, updated_at, last_activity_at) VALUES
			(1, 1, 101, 1, datetime('now'), datetime('now'), datetime('now')),
			(2, 2, 102, 1, datetime('now'), datetime('now'), datetime('now')),
			(3, 3, 103, 1, datetime('now'), datetime('now'), datetime('now'));
			INSERT INTO forge_mr_events (merge_request_id, repo_id, event_type, author, summary, created_at, dedupe_key) VALUES
			(1, 1, 'review', 'jules', 'REQUEST_REVIEW', datetime('now'), 'gitea-request'),
			(1, 1, 'review', 'sam', 'PENDING', datetime('now'), 'gitea-draft'),
			(1, 1, 'review', 'robin', 'APPROVED', datetime('now'), 'gitea-approved'),
			(1, 1, 'issue_comment', 'jules', 'PENDING', datetime('now'), 'gitea-comment'),
			(2, 2, 'review', 'jules', 'REQUEST_REVIEW', datetime('now'), 'forgejo-request'),
			(2, 2, 'review', 'sam', 'PENDING', datetime('now'), 'forgejo-draft'),
			(2, 2, 'review', 'robin', 'REQUEST_CHANGES', datetime('now'), 'forgejo-changes'),
			(2, 2, 'review', 'robin', 'COMMENT', datetime('now'), 'forgejo-commented'),
			(3, 3, 'review', 'robin', 'PENDING', datetime('now'), 'github-pending');
		`)
		require.NoError(err)
	})

	d, err := Open(path)
	require.NoError(err)
	t.Cleanup(func() { d.Close() })
	rows, err := d.ReadDB().QueryContext(t.Context(), `SELECT dedupe_key FROM forge_mr_events ORDER BY id`)
	require.NoError(err)
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var key string
		require.NoError(rows.Scan(&key))
		kept = append(kept, key)
	}
	require.NoError(rows.Err())
	assert.Equal(t, []string{
		"gitea-approved", "gitea-comment", "forgejo-changes", "forgejo-commented", "github-pending",
	}, kept)
	assertDatabaseIntegrityForTest(t, d.ReadDB())
}
