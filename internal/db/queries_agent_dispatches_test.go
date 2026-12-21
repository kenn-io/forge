package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentDispatchUpgradeAndReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "dispatch.db")
	openAtVersionForTest(t, path, 113, func(raw *sql.DB) {
		_, err := raw.ExecContext(ctx, `
  INSERT INTO forge_workspaces (id, platform, platform_host, repo_owner, repo_name, item_type, item_number, item_key, git_head_ref, worktree_path, tmux_session)
  VALUES ('work','github','github.com','acme','site','adhoc',0,'adhoc:feature','feature','/worktree/work','')`)
		require.NoError(t, err)
	})
	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	row := AgentDispatch{ID: "d", RequestHash: [32]byte{1}, Evidence: []byte("reserved")}
	first, err := d.ReserveAgentDispatch(ctx, row)
	require.NoError(t, err)
	require.True(t, first)
	other := AgentDispatch{ID: "d", RequestHash: [32]byte{2}, Evidence: []byte("changed")}
	second, err := d.ReserveAgentDispatch(ctx, other)
	require.NoError(t, err)
	assert.False(t, second)
	require.Error(t, d.SaveAgentDispatch(ctx, other))
	row.Evidence = []byte("saved")
	require.NoError(t, d.SaveAgentDispatch(ctx, row))
	require.NoError(t, d.Close())
	reopened, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	got, err := reopened.GetAgentDispatch(ctx, row.ID)
	require.NoError(t, err)
	assert.Equal(t, row.RequestHash, got.RequestHash)
	assert.Equal(t, row.Evidence, got.Evidence)
	require.False(t, got.UpdatedAt.IsZero())
	_, err = reopened.GetAgentDispatch(ctx, "missing")
	require.ErrorIs(t, err, sql.ErrNoRows)
	assertDatabaseIntegrityForTest(t, reopened.ReadDB())
	require.NoError(t, reopened.Close())
	raw, m := openMigratorForTest(t, path)
	t.Cleanup(func() { _, _ = m.Close() })
	require.NoError(t, m.Migrate(113))
	var id string
	require.NoError(t, raw.QueryRowContext(ctx, "SELECT id FROM forge_workspaces").Scan(&id))
	require.Equal(t, "work", id)
	require.ErrorIs(t, raw.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE name='forge_agent_dispatches'").Scan(&id), sql.ErrNoRows)
	assertDatabaseIntegrityForTest(t, raw)
}
