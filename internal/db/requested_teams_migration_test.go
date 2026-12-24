package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestedTeamsMigrationRefreshesOpenPullRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	openAtVersionForTest(t, path, 119, func(raw *sql.DB) {
		_, err := raw.ExecContext(t.Context(), `
INSERT INTO forge_repos (id,platform,platform_repo_id,owner,name,repo_path,owner_key,name_key,repo_path_key)
VALUES (1,'github',1,'acme','app','acme/app','acme','app','acme/app'),
       (2,'gitlab',2,'acme','api','acme/api','acme','api','acme/api');
INSERT INTO forge_merge_requests (repo_id,platform_id,number,state,created_at,updated_at,last_activity_at,detail_fetched_at) VALUES
 (1,1,1,'open',datetime('now'),datetime('now'),datetime('now'),datetime('now'));
INSERT INTO forge_http_etags (platform,platform_host,owner_key,name_key,resource_type,resource_number,etag) VALUES
 ('github','github.com','acme','app','list:pulls?state=open',0,'a'),
 ('github','github.com','acme','app','list-detector:pulls?state=open',0,'b'),
 ('github','github.com','acme','app','list:issues?state=open',0,'c'),
 ('github','github.com','acme','app','pull_request',1,'d'),
 ('gitlab','gitlab.com','acme','api','list:pulls?state=open',0,'e');`)
		require.NoError(t, err)
	})

	d := migrateToVersionForTest(t, path, 120)
	t.Cleanup(func() { d.Close() })
	var tags string
	require.NoError(t, d.QueryRowContext(t.Context(), "SELECT group_concat(etag, '' ORDER BY etag) FROM forge_http_etags").Scan(&tags))
	require.Equal(t, "cde", tags)
	var fetched bool
	require.NoError(t, d.QueryRowContext(t.Context(), "SELECT detail_fetched_at IS NOT NULL FROM forge_merge_requests WHERE number=1").Scan(&fetched))
	require.True(t, fetched)
}
