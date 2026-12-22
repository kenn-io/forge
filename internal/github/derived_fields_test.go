package github

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

// TestCarryMergeRequestDerivedFieldsPersistence proves the carry semantics on
// the stored row, not just the helper's output: CI status and checks survive
// a terminal snapshot when the head is unchanged and clear when it moved,
// while ci_had_pending and detail_fetched_at are owned by the snapshot
// upsert itself (stored flag wins; a set marker is never cleared).
func TestCarryMergeRequestDerivedFieldsPersistence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		closedHeadSHA      string
		closedReview       string
		wantReviewDecision string
		wantCIStatus       string
		wantChecksJSON     string
	}{
		{
			name:               "same head keeps CI state",
			closedHeadSHA:      "HEAD-SHA",
			wantReviewDecision: "approved",
			wantCIStatus:       "success",
			wantChecksJSON:     `[{"name":"build"}]`,
		},
		{
			name:               "changed head drops head-derived CI state",
			closedHeadSHA:      "other-sha",
			wantReviewDecision: "approved",
		},
		{
			name:               "decision in the snapshot wins",
			closedHeadSHA:      "other-sha",
			closedReview:       "CHANGES_REQUESTED",
			wantReviewDecision: "CHANGES_REQUESTED",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			database := openTestDB(t)
			ctx := t.Context()
			now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
			repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
				Platform: "github", PlatformHost: "github.com",
				Key: platform.RepositoryIDKey(1), Owner: "owner", Name: "repo",
				RepoPath: "owner/repo",
			})
			require.NoError(err)
			seeded := &db.MergeRequest{
				RepoID: repoID, PlatformID: 1, Number: 1, Title: "Synthetic merge request",
				State: db.MergeRequestStateOpen, PlatformHeadSHA: "head-sha",
				CommentCount: 7, ReviewDecision: "approved",
				CIStatus: "success", CIChecksJSON: `[{"name":"build"}]`, CIHadPending: true,
				DetailFetchedAt: &now,
				CreatedAt:       now.Add(-time.Hour), UpdatedAt: now, LastActivityAt: now,
			}
			_, err = database.UpsertMergeRequest(ctx, seeded)
			require.NoError(err)

			closed := &db.MergeRequest{
				RepoID: repoID, PlatformID: 1, Number: 1, Title: "Synthetic merge request",
				State: db.MergeRequestStateClosed, PlatformHeadSHA: tt.closedHeadSHA,
				ReviewDecision: tt.closedReview,
				CreatedAt:      now.Add(-time.Hour), UpdatedAt: now.Add(time.Minute),
				LastActivityAt: now.Add(time.Minute),
			}
			CarryMergeRequestDerivedFields(closed, seeded)
			_, _, accepted, err := database.UpsertMergeRequestSnapshotWithLabels(ctx, closed)
			require.NoError(err)
			require.True(accepted)

			stored, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
			require.NoError(err)
			require.NotNil(stored)
			assert.Equal(db.MergeRequestStateClosed, stored.State)
			assert.Equal(7, stored.CommentCount)
			assert.Equal(tt.wantReviewDecision, stored.ReviewDecision)
			assert.Equal(tt.wantCIStatus, stored.CIStatus)
			assert.Equal(tt.wantChecksJSON, stored.CIChecksJSON)
			// Owned by the upsert, not the carry: the stored pending flag
			// always wins and a set detail marker is never cleared.
			assert.True(stored.CIHadPending)
			require.NotNil(stored.DetailFetchedAt)
			assert.Equal(now, stored.DetailFetchedAt.UTC())
		})
	}

	t.Run("missing stored row is a no-op", func(t *testing.T) {
		t.Parallel()
		assert := assert.New(t)
		normalized := db.MergeRequest{State: db.MergeRequestStateClosed}
		CarryMergeRequestDerivedFields(&normalized, nil)
		assert.Zero(normalized.CommentCount)
	})
}
