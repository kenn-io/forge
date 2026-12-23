package github

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	platformgithub "go.kenn.io/forge/platform/github"
)

// roundTripClient answers each read after one second of bubble time.
type roundTripClient struct {
	*mockClient
}

func (roundTripClient) wait() { time.Sleep(time.Second) }

func (c roundTripClient) ListIssueComments(ctx context.Context, owner, repo string, number int) ([]*gh.IssueComment, error) {
	c.wait()
	return c.mockClient.ListIssueComments(ctx, owner, repo, number)
}

func (c roundTripClient) ListReviews(ctx context.Context, owner, repo string, number int) ([]*gh.PullRequestReview, error) {
	c.wait()
	return c.mockClient.ListReviews(ctx, owner, repo, number)
}

func (c roundTripClient) ListCommits(ctx context.Context, owner, repo string, number int) ([]*gh.RepositoryCommit, error) {
	c.wait()
	return c.mockClient.ListCommits(ctx, owner, repo, number)
}

func (c roundTripClient) ListPullRequestTimelineEvents(
	ctx context.Context, owner, repo string, number int,
) ([]platformgithub.PullRequestTimelineEvent, error) {
	c.wait()
	return c.mockClient.ListPullRequestTimelineEvents(ctx, owner, repo, number)
}

func (c roundTripClient) ListCheckRunsForRef(ctx context.Context, owner, repo, ref string) ([]*gh.CheckRun, error) {
	c.wait()
	return c.mockClient.ListCheckRunsForRef(ctx, owner, repo, ref)
}

func (c roundTripClient) GetCombinedStatus(ctx context.Context, owner, repo, ref string) (*gh.CombinedStatus, error) {
	c.wait()
	return c.mockClient.GetCombinedStatus(ctx, owner, repo, ref)
}

func (c roundTripClient) GetRequiredChecks(
	ctx context.Context, owner, repo, branch string,
) (platformgithub.RequiredChecks, error) {
	c.wait()
	return c.mockClient.GetRequiredChecks(ctx, owner, repo, branch)
}

func (c roundTripClient) ListAllWorkflowRunsForHeadSHA(
	ctx context.Context, owner, repo, headSHA string,
) ([]*gh.WorkflowRun, error) {
	c.wait()
	return c.mockClient.ListAllWorkflowRunsForHeadSHA(ctx, owner, repo, headSHA)
}

func (c roundTripClient) ListWorkflowRunsForHeadSHA(
	ctx context.Context, owner, repo, headSHA string,
) ([]*gh.WorkflowRun, error) {
	c.wait()
	return c.mockClient.ListWorkflowRunsForHeadSHA(ctx, owner, repo, headSHA)
}

// A reader waits for the whole refresh, so reads that do not need each other's
// answers must overlap: one after another they took nine round trips here.
func TestPullRequestRefreshReadsDetailInOneRoundTrip(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		pr := buildOpenPR(7, time.Now().UTC())
		mock := &mockClient{
			singlePR:  pr,
			comments:  []*gh.IssueComment{{ID: new(int64(1)), Body: new("Looks good"), User: &gh.User{Login: new("user-a")}}},
			checkRuns: passingBuildRun(),
		}
		repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com"}
		syncer := NewSyncer(map[string]Client{"github.com": roundTripClient{mock}}, openTestDB(t), nil,
			[]RepoRef{repo}, time.Minute, nil, nil)
		defer syncer.Stop()

		started := time.Now()
		require.NoError(syncer.SyncMR(t.Context(), "owner", "repo", 7))

		assert.Equal(time.Second, time.Since(started))
		stored, err := syncer.db.GetMergeRequest(t.Context(), "github", "github.com", "owner", "repo", 7)
		require.NoError(err)
		require.NotNil(stored)
		assert.Equal("success", stored.CIStatus)
		assert.Equal(1, stored.CommentCount)
		assert.NotNil(stored.DetailFetchedAt)
	})
}
