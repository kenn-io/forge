package db

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMREventReadIndexesUpgradeFrom103(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "events-v103.db")
	raw := migrateToVersionForTest(t, path, 103)
	require.NoError(t, raw.Close())

	previous, err := OpenPreparedForTest(path)
	require.NoError(t, err)
	_, mrID, _ := seedMetadataTestMR(t, previous)
	commentID, invalidID := int64(42), int64(43)
	require.NoError(t, previous.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: mrID, PlatformID: &commentID, EventType: "issue_comment",
		MetadataJSON: `{"provider_hidden":true}`, CreatedAt: time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC), DedupeKey: "hidden",
	}, {
		MergeRequestID: mrID, PlatformID: &invalidID, EventType: "issue_comment",
		MetadataJSON: `{invalid`, CreatedAt: time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC), DedupeKey: "invalid",
	}}))
	require.NoError(t, previous.Close())

	database, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	for _, name := range []string{"idx_mr_comment_provider_lookup", "idx_mr_events_type_created", "idx_mr_comment_hidden"} {
		var count int
		err := database.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&count)
		require.NoError(t, err)
		assert.Equal(t, 1, count, name)
	}
	hidden, err := database.HiddenMRCommentMetadata(ctx, mrID, commentID)
	require.NoError(t, err)
	assert.Equal(t, map[int64]string{commentID: `{"provider_hidden":true}`}, hidden)
	events, err := database.ListMREvents(ctx, mrID)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(events, func(event MREvent) bool { return event.DedupeKey == "invalid" && event.MetadataJSON == `{invalid` }))
	assertDatabaseIntegrityForTest(t, database.ReadDB())
}
