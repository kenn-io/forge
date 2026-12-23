package github

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	platformgithub "go.kenn.io/forge/platform/github"
)

// roundTripClient answers each read after one second of bubble time.
type roundTripClient struct {
	*mockClient
}

func (roundTripClient) wait() { <-time.After(time.Second) }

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

// The approval answer can arrive after a newer refresh has stored a new head.
func TestSupersededRefreshKeepsNewerWorkflowApproval(t *testing.T) {
	require := require.New(t)
	database := openTestDB(t)
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "owner", "repo"))
	require.NoError(err)
	now := time.Date(2026, 4, 28, 12, 0, 0, 0, time.UTC)
	newerStored := make(chan struct{})
	mock := &mockClient{
		singlePR: buildOpenPRWithSHA(7, now, "old-head"),
		listIssueCommentsFn: func(ctx context.Context, _, _ string, _ int) ([]*gh.IssueComment, error) {
			defer close(newerStored)
			newer, err := NormalizePR(repoID, buildOpenPRWithSHA(7, now.Add(time.Minute), "new-head"))
			if err != nil {
				return nil, err
			}
			if _, err := database.UpsertMergeRequest(ctx, newer); err != nil {
				return nil, err
			}
			return nil, database.UpdateMRWorkflowApproval(ctx, repoID, 7, now, "new-head", true, 1)
		},
		listWorkflowRunsFn: func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
			<-newerStored
			return nil, nil
		},
	}
	syncer := NewSyncer(map[string]Client{"github.com": mock}, database, nil,
		[]RepoRef{{Owner: "owner", Name: "repo", PlatformHost: "github.com"}}, time.Minute, nil, nil)
	defer syncer.Stop()

	require.NoError(syncer.SyncMR(t.Context(), "owner", "repo", 7))

	stored, err := database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 7)
	require.NoError(err)
	require.Equal("new-head", stored.WorkflowApprovalHeadSHA)
	require.Equal(db.MergeRequestStateOpen, stored.State)
	require.True(stored.WorkflowApprovalRequired)
}
