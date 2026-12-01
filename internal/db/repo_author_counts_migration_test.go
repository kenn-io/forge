package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRepoAuthorCountsMigrationAndWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	openAtVersionForTest(t, path, 105, func(raw *sql.DB) {
		_, err := raw.ExecContext(t.Context(), `
INSERT INTO forge_repos (id, platform_repo_id, owner, name, repo_path, owner_key, name_key, repo_path_key) VALUES
 (1, 1001, 'example', 'a', 'example/a', 'example', 'a', 'example/a'),
 (2, 1002, 'example', 'b', 'example/b', 'example', 'b', 'example/b');
INSERT INTO forge_merge_requests (repo_id, platform_id, number, author, created_at, updated_at, last_activity_at) VALUES
 (1, 1, 1, 'alice', '2026-01-01', '2026-01-01', '2026-01-01'),
 (1, 2, 2, '', '2026-01-01', '2026-01-01', '2026-01-01'),
 (2, 3, 1, 'bob', '2026-01-01', '2026-01-01', '2026-01-01');
INSERT INTO forge_issues (repo_id, platform_id, number, author, created_at, updated_at, last_activity_at) VALUES
 (1, 1, 1, 'alice', '2026-01-01', '2026-01-01', '2026-01-01'),
 (1, 3, 2, '', '2026-01-01', '2026-01-01', '2026-01-01'),
 (2, 2, 1, 'carol', '2026-01-01', '2026-01-01', '2026-01-01');`)
		require.NoError(t, err)
	})
	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, d.Close()) })
	assertRepoAuthorCounts(t, d)
	for _, statement := range []string{
		`UPDATE forge_merge_requests SET author = 'bob' WHERE repo_id = 1 AND number = 1`,
		`UPDATE forge_issues SET author = '' WHERE repo_id = 1 AND number = 1`,
		`UPDATE forge_merge_requests SET author = 'carol', repo_id = 2, number = 2 WHERE repo_id = 1 AND number = 2`,
		`DELETE FROM forge_issues WHERE repo_id = 2 AND number = 1`,
		`DELETE FROM forge_repos WHERE id = 1`,
	} {
		_, err := d.execContext(t.Context(), statement)
		require.NoError(t, err)
		assertRepoAuthorCounts(t, d)
	}
	assertDatabaseIntegrityForTest(t, d.ReadDB())
}

func TestRepoAuthorCountsFollowItemUpserts(t *testing.T) {
	d := openTestDB(t)
	ctx := t.Context()
	repoID := insertTestRepo(t, d, "example", "widgets")
	mr := testMR(repoID, 1, withMRAuthor("alice"))
	issue := testIssue(repoID, 1, withIssueAuthor("alice"))
	_, err := d.UpsertMergeRequest(ctx, mr)
	require.NoError(t, err)
	_, err = d.UpsertIssue(ctx, issue)
	require.NoError(t, err)

	check := func(want []RepoActivityAuthor) {
		t.Helper()
		assertRepoAuthorCounts(t, d)
		summaries, err := d.ListRepoSummaries(ctx)
		require.NoError(t, err)
		require.Len(t, summaries, 1)
		require.Equal(t, want, summaries[0].ActiveAuthors)
	}
	check([]RepoActivityAuthor{{Login: "alice", ItemCount: 2}})

	mr.Author = "bob"
	_, err = d.UpsertMergeRequest(ctx, mr)
	require.NoError(t, err)
	check([]RepoActivityAuthor{{Login: "alice", ItemCount: 1}, {Login: "bob", ItemCount: 1}})

	issue.Author = "bob"
	_, err = d.UpsertIssue(ctx, issue)
	require.NoError(t, err)
	check([]RepoActivityAuthor{{Login: "bob", ItemCount: 2}})
	_, err = d.UpsertMergeRequest(ctx, mr)
	require.NoError(t, err)
	_, err = d.UpsertIssue(ctx, issue)
	require.NoError(t, err)
	check([]RepoActivityAuthor{{Login: "bob", ItemCount: 2}})

	mr.Author = ""
	_, err = d.UpsertMergeRequest(ctx, mr)
	require.NoError(t, err)
	check([]RepoActivityAuthor{{Login: "bob", ItemCount: 1}})
	issue.Author = ""
	_, err = d.UpsertIssue(ctx, issue)
	require.NoError(t, err)
	check(nil)
	mr.Author = "alice"
	_, err = d.UpsertMergeRequest(ctx, mr)
	require.NoError(t, err)
	check([]RepoActivityAuthor{{Login: "alice", ItemCount: 1}})
	issue.Author = "bob"
	_, err = d.UpsertIssue(ctx, issue)
	require.NoError(t, err)
	check([]RepoActivityAuthor{{Login: "alice", ItemCount: 1}, {Login: "bob", ItemCount: 1}})
}

func assertRepoAuthorCounts(t *testing.T, d *DB) {
	t.Helper()
	var missing int
	err := d.ReadDB().QueryRowContext(t.Context(), `WITH actual AS (
 SELECT repo_id, author, SUM(n) AS item_count FROM (
  SELECT repo_id, author, COUNT(*) AS n FROM forge_merge_requests GROUP BY repo_id, author
  UNION ALL SELECT repo_id, author, COUNT(*) FROM forge_issues GROUP BY repo_id, author
 ) GROUP BY repo_id, author
), diff AS (
 SELECT * FROM (SELECT * FROM actual EXCEPT SELECT * FROM forge_repo_author_counts)
 UNION ALL SELECT * FROM (SELECT * FROM forge_repo_author_counts EXCEPT SELECT * FROM actual)
) SELECT COUNT(*) FROM diff`).Scan(&missing)
	require.NoError(t, err)
	require.Zero(t, missing)
}
