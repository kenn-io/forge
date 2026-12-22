package db

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigration116MarksPullRequestsWhoseRulesWereUnread(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	dbPath := filepath.Join(t.TempDir(), "forge.db")
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	const checks = `[{"name":"build","status":"completed","conclusion":"success","app":"build"}]`
	openAtVersionForTest(t, dbPath, 115, func(raw *sql.DB) {
		_, err := raw.ExecContext(t.Context(), `INSERT INTO forge_repos (id, platform, platform_host, platform_repo_id, owner, name, repo_path, owner_key, name_key, repo_path_key) VALUES
			(1, 'github', 'github.com', 1001, 'acme', 'widgets', 'acme/widgets', 'acme', 'widgets', 'acme/widgets'),
			(2, 'gitlab', 'gitlab.example.com', 1002, 'acme', 'tools', 'acme/tools', 'acme', 'tools', 'acme/tools')`)
		require.NoError(err)
		_, err = raw.ExecContext(t.Context(), `INSERT INTO forge_merge_requests
			(repo_id, platform_id, number, state, base_branch, ci_status, ci_checks_json, ci_observed_at, created_at, updated_at, last_activity_at) VALUES
			(1, 1, 1, 'open', 'main', 'pending', ?1, NULL, ?2, ?2, ?2),
			(1, 2, 2, 'open', 'main', 'failure', ?1, NULL, ?2, ?2, ?2),
			(1, 3, 3, 'open', 'main', 'pending', ?1, ?2, ?2, ?2, ?2),
			(1, 4, 4, 'open', 'main', '', '', NULL, ?2, ?2, ?2),
			(1, 5, 5, 'merged', 'main', 'success', ?1, NULL, ?2, ?2, ?2),
			(2, 6, 6, 'open', 'main', 'pending', '', NULL, ?2, ?2, ?2)`, checks, at)
		require.NoError(err)
	})

	d, err := Open(dbPath)
	require.NoError(err)
	t.Cleanup(func() { _ = d.Close() })

	for _, tt := range []struct {
		name       string
		repoID     int64
		number     int
		wantUnread bool
		wantStatus string
	}{
		{"unread rules", 1, 1, true, "pending"},
		{"unread rules with a known failure", 1, 2, true, "failure"},
		{"read rules", 1, 3, false, "pending"},
		{"no CI yet", 1, 4, false, ""},
		{"merged", 1, 5, false, "success"},
		{"GitLab", 2, 6, false, "pending"},
	} {
		mr, err := d.GetMergeRequestByRepoIDAndNumber(t.Context(), tt.repoID, tt.number)
		require.NoError(err)
		assert.Equal(t, tt.wantUnread, mr.CIRulesUnread, tt.name)
		assert.Equal(t, tt.wantStatus, mr.CIStatus, tt.name)
		if tt.wantStatus != "" && tt.repoID == 1 {
			assert.Equal(t, checks, mr.CIChecksJSON, tt.name)
		}
	}

	var integrity string
	require.NoError(d.ReadDB().QueryRowContext(t.Context(), `PRAGMA integrity_check`).Scan(&integrity))
	require.Equal("ok", integrity)
}
