package db_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestBranchMergeRulesAndRepoMergeDialogFieldsRoundTrip(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)

	repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform:     "github",
		PlatformHost: "github.com",
		Key:          platform.RepositoryIDKey(555),
		Owner:        "acme",
		Name:         "widget",
		RepoPath:     "acme/widget",
	})
	require.NoError(err)

	require.NoError(database.UpdateRepoProviderObservation(ctx, repoID, db.RepoProviderMetadata{
		DefaultBranch: "main",
	}, &db.RepoMergeSettings{
		AllowSquashMerge: true,
		AllowMergeCommit: true,
		AllowRebaseMerge: false,
		FastForwardMerge: true,
	}, nil))

	storedRepo, err := database.GetRepoByID(ctx, repoID)
	require.NoError(err)
	require.NotNil(storedRepo)
	assert.True(storedRepo.FastForwardMerge)

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	_, err = database.UpsertMergeRequest(ctx, &db.MergeRequest{
		RepoID:         repoID,
		PlatformID:     101,
		Number:         7,
		URL:            "https://github.com/acme/widget/pull/7",
		Title:          "Test MR",
		Author:         "ada",
		State:          db.MergeRequestStateOpen,
		HeadBranch:     "feature",
		BaseBranch:     "dev",
		SquashOnMerge:  true,
		CreatedAt:      now,
		UpdatedAt:      now,
		LastActivityAt: now,
	})
	require.NoError(err)

	storedMR, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.NotNil(storedMR)
	assert.True(storedMR.SquashOnMerge)

	// Missing branch returns empty rules.
	emptyRules, err := database.GetBranchMergeRules(ctx, repoID, "dev")
	require.NoError(err)
	assert.Empty(emptyRules.DisallowedMethods())

	// Upsert branch rules for dev, then verify update replaces them.
	require.NoError(database.UpsertBranchMergeRules(ctx, repoID, "dev", db.BranchMergeRules{
		ForbidMergeCommit: true,
		ForbidRebaseMerge: true,
	}))
	rules, err := database.GetBranchMergeRules(ctx, repoID, "dev")
	require.NoError(err)
	assert.Equal([]string{"merge", "rebase"}, rules.DisallowedMethods())

	require.NoError(database.UpsertBranchMergeRules(ctx, repoID, "dev", db.BranchMergeRules{
		ForbidMergeCommit: true,
	}))
	updated, err := database.GetBranchMergeRules(ctx, repoID, "dev")
	require.NoError(err)
	assert.Equal([]string{"merge"}, updated.DisallowedMethods())

	// Readable rulesets with refused classic branch protection update squash/rebase
	// restrictions while preserving an existing forbid_merge_commit restriction.
	require.NoError(database.UpsertBranchRulesetMergeRules(ctx, repoID, "dev", db.BranchMergeRules{
		ForbidMergeCommit: false,
		ForbidSquashMerge: true,
		ForbidRebaseMerge: false,
	}))
	partial, err := database.GetBranchMergeRules(ctx, repoID, "dev")
	require.NoError(err)
	assert.Equal([]string{"merge", "squash"}, partial.DisallowedMethods())
}
