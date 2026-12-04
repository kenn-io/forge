package db

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func providerStateRepositoryForTest() ProviderStateRepository {
	identity := verifiedTestRepoIdentity("github", "github.com", "acme", "widget")
	return ProviderStateRepository{
		Provider: identity.Platform, PlatformHost: identity.PlatformHost,
		Key: identity.Key, Owner: identity.Owner, Name: identity.Name,
	}
}

func seedProviderStateTargetForTest(t *testing.T, database *DB) int64 {
	t.Helper()
	repoID := insertTestRepo(t, database, "acme", "widget")
	insertTestMR(t, database, repoID, 7, "Review me", baseTime())
	return repoID
}

func providerReviewDraftForTest(body string) ProviderStateReviewDraftPayload {
	return ProviderStateReviewDraftPayload{
		Repository: providerStateRepositoryForTest(), PullNumber: 7,
		Body: body, Action: "comment", Comments: []ProviderStateReviewComment{{
			Body: "Inline note", Path: "internal/example.go", Side: "right",
			Line: 12, LineType: "add", DiffHeadSHA: "diff-head", CommitSHA: "commit-head",
		}},
	}
}

func TestProviderStateHandoffReviewDraftIsIdempotentAndConflictSafe(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	seedProviderStateTargetForTest(t, database)
	source := providerReviewDraftForTest("node draft")

	first, err := database.ImportProviderReviewDraft(t.Context(), source)
	require.NoError(err)
	assert.True(first.Imported)
	assert.NotEmpty(first.Receipt)
	assert.Nil(first.Conflict)

	retry, err := database.ImportProviderReviewDraft(t.Context(), source)
	require.NoError(err)
	assert.False(retry.Imported)
	assert.Equal(first.Receipt, retry.Receipt)
	assert.Nil(retry.Conflict)

	different := providerReviewDraftForTest("hub must keep this draft")
	conflicted, err := database.ImportProviderReviewDraft(t.Context(), different)
	require.NoError(err)
	require.NotNil(conflicted.Conflict)
	sourceRecord, err := different.Record()
	require.NoError(err)
	targetRecord, err := source.Record()
	require.NoError(err)
	assert.Equal(sourceRecord.ContentDigest, conflicted.Conflict.SourceDigest)
	assert.Equal(targetRecord.ContentDigest, conflicted.Conflict.TargetDigest)

	unchanged, err := database.ImportProviderReviewDraft(t.Context(), source)
	require.NoError(err)
	assert.Equal(first.Receipt, unchanged.Receipt)
}

func TestProviderStateHandoffInventoryUsesStableIdentityAndSemanticPayload(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	seedProviderStateTargetForTest(t, database)
	review := providerReviewDraftForTest("portable draft")
	_, err := database.ImportProviderReviewDraft(t.Context(), review)
	require.NoError(err)

	records, err := database.ListProviderStateForHandoff(t.Context())
	require.NoError(err)
	require.Len(records, 1)
	assert.Equal(ProviderStateReviewDraft, records[0].Kind)
	assert.Contains(records[0].SourceKey, providerStateRepositoryForTest().Key.String())
	assert.NotEmpty(records[0].ContentDigest)
	assert.Equal(review.Body, records[0].ReviewDraft.Body)
}

func TestProviderStateHandoffDigestUsesStableRepositoryIdentity(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	original := providerReviewDraftForTest("portable draft")
	routed := original
	routed.Repository.Provider = " GITHUB "
	routed.Repository.PlatformHost = " GITHUB.COM "
	routed.Repository.Owner = "renamed-owner"
	routed.Repository.Name = "renamed-repository"

	originalRecord, err := original.Record()
	require.NoError(err)
	routedRecord, err := routed.Record()
	require.NoError(err)
	assert.Equal(originalRecord.SourceKey, routedRecord.SourceKey)
	assert.Equal(originalRecord.ContentDigest, routedRecord.ContentDigest)
}

func TestProviderStateHandoffAcceptsReviewCommentWithoutCommitSHA(t *testing.T) {
	t.Parallel()

	payload := providerReviewDraftForTest("portable draft")
	payload.Comments[0].CommitSHA = ""

	_, err := payload.Record()
	require.NoError(t, err)
}

func TestProviderStateHandoffUsesSingleReadConnection(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	database := openTestDB(t)
	seedProviderStateTargetForTest(t, database)
	review := providerReviewDraftForTest("portable draft")
	_, err := database.ImportProviderReviewDraft(t.Context(), review)
	require.NoError(err)

	// Hold every read pool slot except one, matching the pool pressure created
	// while background Optimize reserves read connections.
	held := make([]*sql.Conn, 0, readPoolSize-1)
	for range readPoolSize - 1 {
		conn, err := database.ro.Conn(t.Context())
		require.NoError(err)
		held = append(held, conn)
	}
	defer func() {
		for _, conn := range held {
			_ = conn.Close()
		}
	}()

	records, err := database.ListProviderStateForHandoff(t.Context())
	require.NoError(err)
	require.Len(records, 1)
	require.NotNil(records[0].ReviewDraft)
	assert.Equal(review.Body, records[0].ReviewDraft.Body)
	assert.Equal(review.Comments, records[0].ReviewDraft.Comments)
}
