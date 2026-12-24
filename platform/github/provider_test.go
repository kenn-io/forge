package github

import (
	"testing"
	"time"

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

func TestGithubReviewLineRangeUsesMatchingCommit(t *testing.T) {
	thread := PullRequestReviewThread{Line: 17, OriginalLine: 11}
	comment := PullRequestReviewThreadComment{CommitID: "head", OriginalCommitID: "original"}
	current := GithubReviewLineRange(thread, comment)
	require.Equal(t, 17, current.Line)
	require.Equal(t, "head", current.DiffHeadSHA)

	thread.Line = 0
	original := GithubReviewLineRange(thread, comment)
	require.Equal(t, 11, original.Line)
	require.Equal(t, "original", original.DiffHeadSHA)
	require.Equal(t, "original", original.CommitSHA)
}

func TestListMergeRequestReviewThreadsMissingOriginalCommit(t *testing.T) {
	client := identityClient(t, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"edges":[{"cursor":"c1","node":{
		"id":"PRRT_1","isOutdated":true,"line":null,"originalLine":11,"path":"main.go","diffSide":"RIGHT",
		"comments":{"nodes":[{"id":"PRRC_1","state":"SUBMITTED","commit":{"oid":"prior-sha"},"originalCommit":null,"createdAt":"2026-05-27T16:01:00Z"}]}
	}}]}}}}}`)
	provider := &Provider{client: client}
	threads, err := provider.ListMergeRequestReviewThreads(t.Context(), platform.RepoRef{Owner: "acme", Name: "widget"}, 7)
	require.NoError(t, err)
	require.Len(t, threads, 1)
	require.Equal(t, 11, threads[0].Range.Line)
	require.Equal(t, "prior-sha", threads[0].Range.DiffHeadSHA)
	require.Equal(t, "prior-sha", threads[0].Range.CommitSHA)
}
