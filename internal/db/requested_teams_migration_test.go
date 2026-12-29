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
INSERT INTO forge_http_etags (platform,platform_host,owner_key,name_key,resource_type,resource_number,etag) VALUES
 ('github','github.com','acme','app','list:pulls?state=open',0,'a'),
 ('github','github.com','acme','app','list-detector:pulls?state=open',0,'b'),
 ('github','github.com','acme','app','list:issues?state=open',0,'c'),
 ('github','github.com','acme','app','pull_request',1,'d');`)
		require.NoError(t, err)
	})

	d := migrateToVersionForTest(t, path, 120)
	t.Cleanup(func() { d.Close() })
	var tags string
	require.NoError(t, d.QueryRowContext(t.Context(), "SELECT group_concat(etag, '' ORDER BY etag) FROM forge_http_etags").Scan(&tags))
	require.Equal(t, "cd", tags)
}
