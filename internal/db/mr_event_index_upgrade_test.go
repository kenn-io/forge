package db

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMREventIndexUpgradeWithInvalidMetadata(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "events-v103.db")
	raw := migrateToVersionForTest(t, path, 103)
	require.NoError(t, raw.Close())

	previous, err := OpenPreparedForTest(path)
	require.NoError(t, err)
	repoID := insertTestRepoBeforeTangledDID(t, previous, "acme", "widget")
	mrID := insertTestMRBeforeAuthorType(t, previous, testMR(repoID, 7))
	commentID := int64(42)
	require.NoError(t, previous.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: mrID, PlatformID: &commentID, EventType: "issue_comment",
		MetadataJSON: `{invalid`, CreatedAt: baseTime(), DedupeKey: "invalid",
	}}))
	require.NoError(t, previous.Close())

	database, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	events, err := database.ListMREventsOfType(ctx, mrID, "issue_comment")
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, `{invalid`, events[0].MetadataJSON)
}
