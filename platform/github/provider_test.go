package github

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestListMergeRequestReviewThreadsUsesPublishedComments(t *testing.T) {
	client := identityClient(t, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"edges":[{"cursor":"c1","node":{
		"id":"PRRT_1","comments":{"nodes":[
			{"id":"PRRC_1","state":"PENDING","createdAt":"2026-05-27T16:00:00Z"},
			{"id":"PRRC_2","state":"SUBMITTED","createdAt":"2026-05-27T16:01:00Z","publishedAt":"2026-05-27T17:00:00Z"}
		]}}}]}}}}}`)
	provider := &Provider{client: client}
	threads, err := provider.ListMergeRequestReviewThreads(t.Context(), platform.RepoRef{Owner: "acme", Name: "widget"}, 7)
	require.NoError(t, err)
	require.Len(t, threads, 1)
	require.Equal(t, "PRRC_2", threads[0].ProviderCommentID)
	require.Equal(t, time.Date(2026, 5, 27, 17, 0, 0, 0, time.UTC), threads[0].CreatedAt)
}

func TestGithubReviewLineRangeOutdatedAndCrossSide(t *testing.T) {
	t.Parallel()
	intPtr := func(v int) *int { return &v }

	tests := []struct {
		name            string
		thread          PullRequestReviewThread
		comment         PullRequestReviewThreadComment
		wantLine        int
		wantStartLine   *int
		wantSide        string
		wantStartSide   string
		wantDiffHeadSHA string
		wantCommitSHA   string
	}{
		{
			name: "outdated suggestion with newest commit binds original line to original commit",
			thread: PullRequestReviewThread{
				IsOutdated:        true,
				Path:              "app.go",
				Side:              "RIGHT",
				Line:              0,
				OriginalLine:      113,
				StartLine:         nil,
				OriginalStartLine: intPtr(110),
			},
			comment: PullRequestReviewThreadComment{
				SubjectType:      "LINE",
				OriginalLine:     113,
				CommitID:         "newest-head",
				OriginalCommitID: "old-head",
			},
			wantLine:        113,
			wantStartLine:   intPtr(110),
			wantSide:        "right",
			wantStartSide:   "right",
			wantDiffHeadSHA: "old-head",
			wantCommitSHA:   "old-head",
		},
		{
			name: "no current line without outdated flag still binds original line to original commit",
			thread: PullRequestReviewThread{
				IsOutdated:   false,
				Path:         "app.go",
				Side:         "RIGHT",
				Line:         0,
				OriginalLine: 42,
			},
			comment: PullRequestReviewThreadComment{
				SubjectType:      "LINE",
				OriginalLine:     42,
				CommitID:         "newest-head",
				OriginalCommitID: "old-head",
			},
			wantLine:        42,
			wantSide:        "right",
			wantDiffHeadSHA: "old-head",
			wantCommitSHA:   "old-head",
		},
		{
			name: "outdated thread with missing original commit leaves head empty instead of using newest commit",
			thread: PullRequestReviewThread{
				IsOutdated:   true,
				Path:         "app.go",
				Side:         "RIGHT",
				Line:         0,
				OriginalLine: 113,
			},
			comment: PullRequestReviewThreadComment{
				SubjectType:      "LINE",
				OriginalLine:     113,
				CommitID:         "newest-head",
				OriginalCommitID: "",
			},
			wantLine:        113,
			wantSide:        "right",
			wantDiffHeadSHA: "",
			wantCommitSHA:   "",
		},
		{
			name: "cross-side multiline range preserves startDiffSide",
			thread: PullRequestReviewThread{
				IsOutdated:        false,
				Path:              "app.go",
				Side:              "RIGHT",
				StartSide:         "LEFT",
				Line:              51,
				OriginalLine:      51,
				StartLine:         intPtr(48),
				OriginalStartLine: intPtr(48),
			},
			comment: PullRequestReviewThreadComment{
				SubjectType:      "LINE",
				Line:             51,
				OriginalLine:     51,
				CommitID:         "head-sha",
				OriginalCommitID: "head-sha",
			},
			wantLine:        51,
			wantStartLine:   intPtr(48),
			wantSide:        "right",
			wantStartSide:   "left",
			wantDiffHeadSHA: "head-sha",
			wantCommitSHA:   "head-sha",
		},
		{
			name: "missing current start line does not mix originalStartLine with current line",
			thread: PullRequestReviewThread{
				IsOutdated:        false,
				Path:              "app.go",
				Side:              "RIGHT",
				Line:              123,
				OriginalLine:      113,
				StartLine:         nil,
				OriginalStartLine: intPtr(110),
			},
			comment: PullRequestReviewThreadComment{
				SubjectType:      "LINE",
				Line:             123,
				OriginalLine:     113,
				CommitID:         "head-sha",
				OriginalCommitID: "old-head",
			},
			wantLine:        113,
			wantStartLine:   intPtr(110),
			wantSide:        "right",
			wantStartSide:   "right",
			wantDiffHeadSHA: "old-head",
			wantCommitSHA:   "old-head",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			got := GithubReviewLineRange(tt.thread, tt.comment)
			assert.Equal(tt.wantLine, got.Line)
			assert.Equal(tt.wantStartLine, got.StartLine)
			assert.Equal(tt.wantSide, got.Side)
			assert.Equal(tt.wantStartSide, got.StartSide)
			assert.Equal(tt.wantDiffHeadSHA, got.DiffHeadSHA)
			assert.Equal(tt.wantCommitSHA, got.CommitSHA)
		})
	}

	t.Run("outdated metadata preserved when original and current commit match", func(t *testing.T) {
		t.Parallel()
		converted := GithubReviewThreadComment(
			PullRequestReviewThread{
				NodeID:       "PRRT_base_moved",
				IsOutdated:   true,
				Path:         "app.go",
				Side:         "RIGHT",
				Line:         0,
				OriginalLine: 113,
			},
			PullRequestReviewThreadComment{
				NodeID:           "PRRC_base_moved",
				SubjectType:      "LINE",
				OriginalLine:     113,
				CommitID:         "same-head",
				OriginalCommitID: "same-head",
			},
		)
		assert.JSONEq(t, `{"provider_outdated":true}`, converted.MetadataJSON)
	})
}
