package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkspaceProjectMigrationUpgradesMainVersion110(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace-main-v110.db")
	openAtVersionForTest(t, path, 109, func(raw *sql.DB) {
		_, err := raw.ExecContext(t.Context(), `
			ALTER TABLE forge_workspace_runtime_sessions ADD COLUMN t3code_environment_id TEXT NOT NULL DEFAULT '';
			ALTER TABLE forge_workspace_runtime_sessions ADD COLUMN t3code_thread_id TEXT NOT NULL DEFAULT '';
			UPDATE schema_migrations SET version = 110, dirty = false`)
		require.NoError(t, err)
	})
	database, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	project, err := database.CreateProject(t.Context(), CreateProjectInput{DisplayName: "site", LocalPath: "/work/site"})
	require.NoError(t, err)
	require.NoError(t, database.InsertWorkspace(t.Context(), &Workspace{
		ID: "local", ProjectID: project.ID, RepoName: "site", ItemType: WorkspaceItemTypeAdHoc,
		ItemKey: AdHocWorkspaceItemKey("feature"), GitHeadRef: "feature", WorktreePath: "/worktree/site", Status: "ready",
	}))
	ws, err := database.GetWorkspace(t.Context(), "local")
	require.NoError(t, err)
	require.NotNil(t, ws)
	require.Equal(t, project.ID, ws.ProjectID)
	assertDatabaseIntegrityForTest(t, database.ReadDB())
}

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

func TestWorkspaceProjectMigrationDownRejectsAmbiguousWorkspaceIdentities(t *testing.T) {
	t.Parallel()
	raw, migrator := openMigratorForTest(t, filepath.Join(t.TempDir(), "workspace-project-down.db"))
	t.Cleanup(func() { _, _ = migrator.Close() })
	require.NoError(t, migrator.Migrate(111))
	_, err := raw.ExecContext(t.Context(), `
		INSERT INTO forge_projects (id, display_name, local_path) VALUES
			('prj_work', 'site', '/work/site'), ('prj_personal', 'site', '/personal/site');
		INSERT INTO forge_workspaces (id, platform, platform_host, repo_owner, repo_name, item_type, item_number, item_key, git_head_ref, worktree_path, tmux_session, project_id) VALUES
			('work', '', '', '', 'site', 'adhoc', 0, 'adhoc:feature', 'feature', '/worktree/work', '', 'prj_work'),
			('personal', '', '', '', 'site', 'adhoc', 0, 'adhoc:feature', 'feature', '/worktree/personal', '', 'prj_personal')`)
	require.NoError(t, err)
	require.ErrorContains(t, migrator.Steps(-1), "UNIQUE constraint failed")
	rows, err := raw.QueryContext(t.Context(), `SELECT id, project_id, item_key, git_head_ref FROM forge_workspaces ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id, projectID, itemKey, branch string
		require.NoError(t, rows.Scan(&id, &projectID, &itemKey, &branch))
		got = append(got, id+":"+projectID+":"+itemKey+":"+branch)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"personal:prj_personal:adhoc:feature:feature", "work:prj_work:adhoc:feature:feature"}, got)
	require.NoError(t, rows.Close())
	assertDatabaseIntegrityForTest(t, raw)
	var indexes int
	require.NoError(t, raw.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name IN ('idx_workspaces_project_item_key', 'idx_workspaces_legacy_provider_item_key')`).Scan(&indexes))
	require.Equal(t, 2, indexes)
}

func TestWorkspaceProjectMigrationDownPreservesUnambiguousWorkspace(t *testing.T) {
	t.Parallel()
	raw, migrator := openMigratorForTest(t, filepath.Join(t.TempDir(), "workspace-project-down-clear.db"))
	t.Cleanup(func() { _, _ = migrator.Close() })
	require.NoError(t, migrator.Migrate(111))
	_, err := raw.ExecContext(t.Context(), `
		INSERT INTO forge_projects (id, display_name, local_path) VALUES ('prj_work', 'site', '/work/site');
		INSERT INTO forge_workspaces (id, platform, platform_host, repo_owner, repo_name, item_type, item_number, item_key, git_head_ref, worktree_path, tmux_session, project_id)
		VALUES ('work', '', '', '', 'site', 'adhoc', 0, 'adhoc:feature', 'feature', '/worktree/work', '', 'prj_work')`)
	require.NoError(t, err)
	require.NoError(t, migrator.Steps(-1))
	var itemKey, branch, worktree string
	require.NoError(t, raw.QueryRowContext(t.Context(), `SELECT item_key, git_head_ref, worktree_path FROM forge_workspaces WHERE id = 'work'`).Scan(&itemKey, &branch, &worktree))
	require.Equal(t, "adhoc:feature", itemKey)
	require.Equal(t, "feature", branch)
	require.Equal(t, "/worktree/work", worktree)
	assertDatabaseIntegrityForTest(t, raw)
}
