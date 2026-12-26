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
