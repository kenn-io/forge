package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkspaceProjectMigrationPreservesExistingWorkspace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace-v109.db")
	openAtVersionForTest(t, path, 109, func(raw *sql.DB) {
		_, err := raw.ExecContext(t.Context(), `INSERT INTO forge_workspaces (id, platform_host, repo_owner, repo_name, item_number, git_head_ref, worktree_path, tmux_session, item_key) VALUES ('existing', 'github.com', 'example', 'repo', 1, 'feature', '/workspace', '', '1')`)
		require.NoError(t, err)
	})
	database, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	ws, err := database.GetWorkspace(t.Context(), "existing")
	require.NoError(t, err)
	require.NotNil(t, ws)
	require.Empty(t, ws.ProjectID)
	rows, err := database.ReadDB().QueryContext(t.Context(), `PRAGMA foreign_key_check`)
	require.NoError(t, err)
	defer rows.Close()
	require.False(t, rows.Next())
	require.NoError(t, rows.Err())
}
