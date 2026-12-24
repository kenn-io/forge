package github

import (
	"context"
	"sync"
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

// roundTripClient answers each read after one second of bubble time and records
// the most reads it had unanswered at once.
type roundTripClient struct {
	*mockClient
	reads *readCount
}

type readCount struct {
	mu           sync.Mutex
	total        int
	pending, max int
}

func (c roundTripClient) wait() {
	c.reads.mu.Lock()
	c.reads.total++
	c.reads.pending++
	c.reads.max = max(c.reads.max, c.reads.pending)
	c.reads.mu.Unlock()
	<-time.After(time.Second)
	c.reads.mu.Lock()
	c.reads.pending--
	c.reads.mu.Unlock()
}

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
		syncer := NewSyncer(map[string]Client{"github.com": roundTripClient{mock, &readCount{}}}, openTestDB(t), nil,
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

// GitHub refuses requests past 100 in flight, so pull requests that change
// together must not multiply one refresh's overlapping reads.
func TestSimultaneousRefreshesShareALimitOnOverlappingReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mock := &mockClient{getPullRequestFn: func(_ context.Context, _, _ string, number int) (*gh.PullRequest, error) {
			return buildOpenPR(number, time.Now().UTC()), nil
		}}
		reads := &readCount{}
		repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com"}
		syncer := NewSyncer(map[string]Client{"github.com": roundTripClient{mock, reads}}, openTestDB(t), nil,
			[]RepoRef{repo}, time.Minute, nil, nil)
		defer syncer.Stop()
		require.NoError(t, syncer.SyncMR(t.Context(), "owner", "repo", 1))
		alone := reads.max
		require.Greater(t, alone, 1)

		var refreshes sync.WaitGroup
		for number := 2; number <= 13; number++ {
			refreshes.Go(func() { assert.NoError(t, syncer.SyncMR(t.Context(), "owner", "repo", number)) })
		}
		refreshes.Wait()

		assert.LessOrEqual(t, reads.max, 3*alone+9, "three refreshes overlap their reads and nine send one at a time")
	})
}

// A scheduled pass can hold hundreds of pull requests that nobody is waiting
// for, so overlapping its reads would only use up GitHub's per-minute limit.
func TestScheduledRefreshesReadInTurn(t *testing.T) {
	for name, run := range map[string]func(context.Context, *Syncer){
		"detail pass": func(ctx context.Context, s *Syncer) { s.RunOnce(ctx) },
		"watched pass": func(ctx context.Context, s *Syncer) {
			s.SetWatchedMRs([]WatchedMR{{Owner: "owner", Name: "repo", Number: 7, PlatformHost: "github.com"}})
			s.syncWatchedMRs(ctx)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pr := buildOpenPR(7, time.Now().UTC())
				reads := &readCount{}
				repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com"}
				syncer := NewSyncer(map[string]Client{"github.com": roundTripClient{&mockClient{singlePR: pr, openPRs: []*gh.PullRequest{pr}}, reads}},
					openTestDB(t), nil, []RepoRef{repo}, time.Minute, nil, testBudget(1000))
				defer syncer.Stop()

				run(t.Context(), syncer)

				assert.GreaterOrEqual(t, reads.total, 9, "the pass read the pull request's detail")
				assert.Equal(t, 1, reads.max)
			})
		})
	}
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
