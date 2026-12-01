package db

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNotificationAckUncertaintyMigration(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "notifications.db")
	raw := migrateToVersionForTest(t, path, 103)
	_, err := raw.ExecContext(ctx, `INSERT INTO forge_notification_items
		(platform, platform_host, platform_notification_id, repo_owner, repo_name, subject_type, subject_title, reason, unread, source_updated_at, synced_at)
		VALUES ('github', 'github.com', 'thread-1', 'example', 'widget', 'PullRequest', 'Review', 'mention', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	require.NoError(t, err)
	require.NoError(t, raw.Close())
	database, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { database.Close() })
	_, err = seedTestRepo(ctx, database, verifiedTestRepoIdentity("github", "github.com", "example", "widget"))
	require.NoError(t, err)
	items, err := database.ListNotifications(ctx, ListNotificationsOpts{State: "unread"})
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "thread-1", items[0].PlatformNotificationID)
	var uncertain int
	require.NoError(t, database.ReadDB().QueryRowContext(ctx, `SELECT source_ack_uncertain FROM forge_notification_items WHERE id = ?`, items[0].ID).Scan(&uncertain))
	assert.Zero(t, uncertain)
	assertDatabaseIntegrityForTest(t, database.ReadDB())
}
