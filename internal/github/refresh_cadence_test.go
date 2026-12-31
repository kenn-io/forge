package github

import (
	"errors"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
)

func TestDormantCommentRefreshWaitsForDailyDeadline(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	repo := RepoRef{Owner: "acme", Name: "widgets", PlatformHost: "github.com"}
	repoID, err := reposeed.Seed(ctx, d, verifiedGitHubRepoIdentity("github.com", repo.Owner, repo.Name))
	require.NoError(err)
	now := time.Now().UTC()
	updated := now.Add(-14 * 24 * time.Hour)
	fetched := now.Add(-time.Hour)
	pr := &db.MergeRequest{
		RepoID: repoID, Number: 1, PlatformID: 101, State: "open",
		Title: "Dormant PR", CreatedAt: updated, UpdatedAt: updated,
		LastActivityAt: updated, DetailFetchedAt: &fetched,
	}
	pr.ID, err = d.UpsertMergeRequest(ctx, pr)
	require.NoError(err)
	issue := &db.Issue{
		RepoID: repoID, Number: 2, PlatformID: 102, State: "open",
		Title: "Dormant issue", CreatedAt: updated, UpdatedAt: updated,
		LastActivityAt: updated, DetailFetchedAt: &fetched,
	}
	issue.ID, err = d.UpsertIssue(ctx, issue)
	require.NoError(err)
	mock := &mockClient{}
	syncer := NewSyncer(map[string]Client{"github.com": mock}, d, nil,
		[]RepoRef{repo}, time.Minute, nil, testBudget(1000))

	syncer.queueRepoPRComments(ctx, repo)
	syncer.queueRepoIssueComments(ctx, repo)
	syncer.queuePRCommentSync(repo, repoID, 1, &fetched)
	syncer.queueIssueCommentSync(repo, repoID, 2, &fetched)
	syncer.drainPendingCommentSyncs(ctx, map[string]bool{"github.com": true})
	assert.Zero(t, mock.listIssueCommentsIfChangedCalls.Load(), "neither comment path should poll dormant items hourly")
}

func TestDailyIssueCheckRefreshesCommentsEvenWhenParentIsUnchanged(t *testing.T) {
	t.Parallel()

	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "failure stays overdue"}[fail], func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			ctx := t.Context()
			d := openTestDB(t)
			repo := RepoRef{Owner: "acme", Name: "widgets", PlatformHost: "github.com"}
			repoID, err := reposeed.Seed(ctx, d, verifiedGitHubRepoIdentity("github.com", repo.Owner, repo.Name))
			require.NoError(err)
			now := time.Now().UTC()
			fetched := now.Add(-25 * time.Hour)
			id, err := d.UpsertIssue(ctx, &db.Issue{
				RepoID: repoID, Number: 1, PlatformID: 101, State: "open", Title: "Dormant",
				CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-48 * time.Hour),
				LastActivityAt: now.Add(-48 * time.Hour), DetailFetchedAt: &fetched,
			})
			require.NoError(err)
			mock := &conditionalIssueTrackingClient{notModified: true}
			mock.comments = []*gh.IssueComment{{
				ID: new(int64(5)), Body: new("changed comment"),
				CreatedAt: makeTimestamp(now.Add(-48 * time.Hour)), UpdatedAt: makeTimestamp(now),
			}}
			if fail {
				mock.listIssueCommentsErr = errors.New("unavailable")
			}
			syncer := NewSyncer(map[string]Client{"github.com": mock}, d, nil,
				[]RepoRef{repo}, time.Minute, nil, testBudget(1000))
			_, err = syncer.fetchIssueDetail(ctx, repo, repoID, 1)
			if fail {
				require.Error(err)
				assert.Len(syncer.overdueDetails(ctx, nil), 1)
			} else {
				require.NoError(err)
				events, err := d.ListIssueEvents(ctx, id)
				require.NoError(err)
				require.Len(events, 1)
				assert.Equal("changed comment", events[0].Body)
				assert.Empty(syncer.overdueDetails(ctx, nil))
			}
		})
	}
}

func TestSyncChecksCommentsOncePerCycleAfterUnchangedDetail(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"pull request", "issue"} {
		for _, listUnchanged := range []bool{false, true} {
			listResult := map[bool]string{false: "list 200", true: "list 304"}[listUnchanged]
			t.Run(kind+"/"+listResult, func(t *testing.T) {
				t.Parallel()
				require := require.New(t)
				assert := assert.New(t)
				ctx := t.Context()
				d := openTestDB(t)
				repo := RepoRef{Owner: "acme", Name: "widgets", PlatformHost: "github.com"}
				repoID, err := reposeed.Seed(ctx, d, verifiedGitHubRepoIdentity("github.com", repo.Owner, repo.Name))
				require.NoError(err)
				now := time.Now().UTC().Truncate(time.Second)
				updated := now.Add(-2 * time.Hour)
				fetched := now.Add(-25 * time.Hour)
				var client Client
				var mock *mockClient
				var id int64
				if kind == "pull request" {
					id, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{
						RepoID: repoID, Number: 1, PlatformID: 101, State: "open", Title: "Active PR",
						CreatedAt: updated, UpdatedAt: updated, LastActivityAt: updated, DetailFetchedAt: &fetched,
					})
					require.NoError(err)
					prClient := &conditionalPRTrackingClient{notModified: true}
					mock = &prClient.mockClient
					client = prClient
					mock.openPRs = []*gh.PullRequest{{
						ID: new(int64(101)), Number: new(1),
						Title: new("Active PR"), State: new("open"), CreatedAt: makeTimestamp(updated),
						UpdatedAt: makeTimestamp(updated),
					}}
					if listUnchanged {
						mock.listOpenPRsErr = notModifiedErr()
					}
				} else {
					id, err = d.UpsertIssue(ctx, &db.Issue{
						RepoID: repoID, Number: 1, PlatformID: 101, State: "open", Title: "Active issue",
						CreatedAt: updated, UpdatedAt: updated, LastActivityAt: updated, DetailFetchedAt: &fetched,
					})
					require.NoError(err)
					issueClient := &conditionalIssueTrackingClient{notModified: true}
					mock = &issueClient.mockClient
					client = issueClient
					mock.openIssues = []*gh.Issue{{
						ID: new(int64(101)), Number: new(1),
						Title: new("Active issue"), State: new("open"), CreatedAt: makeTimestamp(updated),
						UpdatedAt: makeTimestamp(updated),
					}}
					if listUnchanged {
						mock.listOpenIssuesErr = notModifiedErr()
					}
				}
				mock.comments = []*gh.IssueComment{{
					ID: new(int64(5)), Body: new("edited comment"),
					CreatedAt: makeTimestamp(updated), UpdatedAt: makeTimestamp(now),
				}}
				syncer := NewSyncer(map[string]Client{"github.com": client}, d, nil,
					[]RepoRef{repo}, time.Minute, nil, testBudget(1000))

				mock.listIssueCommentsErr = errors.New("comments unavailable")
				syncer.RunOnce(ctx)
				assert.Equal(int32(1), mock.listIssueCommentsIfChangedCalls.Load(),
					"a failed detail comment request must not be retried by the queued pass")
				assert.Equal(1, syncer.Status().DetailRefreshOverdue, "failed details must remain overdue")
				details := syncer.Status().WithOverdueItems().OverdueItems
				require.Len(details, 1)
				assert.Equal("failed", details[0].Reason)
				require.NotNil(details[0].LastCheckedAt)
				assert.Equal(fetched, *details[0].LastCheckedAt)

				mock.listIssueCommentsErr = nil
				syncer.RunOnce(ctx)

				assert.Equal(int32(2), mock.listIssueCommentsIfChangedCalls.Load(), "retry on the next cycle only")
				assert.Zero(syncer.Status().DetailRefreshOverdue)
				if kind == "pull request" {
					events, err := d.ListMREvents(ctx, id)
					require.NoError(err)
					require.Len(events, 1)
					assert.Equal("edited comment", events[0].Body)
				} else {
					events, err := d.ListIssueEvents(ctx, id)
					require.NoError(err)
					require.Len(events, 1)
					assert.Equal("edited comment", events[0].Body)
				}
			})
		}
	}
}

func TestSyncReportsDailyBacklogWhenBudgetOrProviderBlocksOpenItems(t *testing.T) {
	t.Parallel()
	require := require.New(t)

	ctx := t.Context()
	d := openTestDB(t)
	repo := RepoRef{Owner: "acme", Name: "widgets", PlatformHost: "github.com"}
	repoID, err := reposeed.Seed(ctx, d, verifiedGitHubRepoIdentity("github.com", repo.Owner, repo.Name))
	require.NoError(err)
	now := time.Now().UTC()
	for number, state := range []string{"open", "closed"} {
		_, err = d.UpsertIssue(ctx, &db.Issue{
			RepoID: repoID, PlatformID: int64(number + 1), Number: number + 1, State: state,
			Title: "Old issue", CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-48 * time.Hour),
			LastActivityAt: now.Add(-48 * time.Hour), DetailFetchedAt: new(now.Add(-25 * time.Hour)),
		})
		require.NoError(err)
	}
	budgets := testBudget(1000)
	budgets["github.com"].Spend(1000)
	tracker := NewRateTracker(d, "github.com", "host", "rest")
	mock := &mockClient{listOpenPRsErr: notModifiedErr(), listOpenIssuesErr: notModifiedErr()}
	syncer := NewSyncer(map[string]Client{"github.com": mock}, d, nil,
		[]RepoRef{repo}, time.Minute, map[string]*RateTracker{"github.com": tracker}, budgets)
	syncer.RunOnce(ctx)
	require.Equal(1, syncer.Status().DetailRefreshOverdue)
	require.Equal("budget", syncer.Status().WithOverdueItems().OverdueItems[0].Reason)

	budgets["github.com"].Reset()
	until := now.Add(time.Hour)
	tracker.Pause(until)
	syncer.RunOnce(ctx)
	items := syncer.Status().WithOverdueItems().OverdueItems
	require.Len(items, 1)
	assert.Equal(t, "throttled", items[0].Reason)
	assert.Equal(t, &until, items[0].ResetAt)
}

func TestDetailDrainHydratesRecentNeverFetchedBeforeActiveWork(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com"}
	repoID, err := reposeed.Seed(ctx, d, verifiedGitHubRepoIdentity("github.com", repo.Owner, repo.Name))
	require.NoError(err)
	now := time.Now().UTC().Truncate(time.Second)
	fetched := now.Add(-2 * time.Hour)
	// The first PR is due a refresh but unchanged; a change would go first.
	prs := []*gh.PullRequest{buildOpenPR(1, now.Add(-3*time.Hour)), buildOpenPR(2, now.Add(-6*time.Hour))}
	for i, pr := range prs {
		stored, err := NormalizePR(repoID, pr)
		require.NoError(err)
		if i == 0 {
			stored.DetailFetchedAt = &fetched
		}
		_, err = d.UpsertMergeRequest(ctx, stored)
		require.NoError(err)
	}
	// Enough admission capacity for one PR detail, not a second.
	budget := testBudget(26)
	mock := &detailTrackingClient{}
	mock.budget = budget["github.com"]
	mock.openPRs = prs
	mock.comments = []*gh.IssueComment{}
	syncer := NewSyncer(map[string]Client{"github.com": mock}, d, nil,
		[]RepoRef{repo}, time.Minute, nil, budget)
	require.Len(syncer.overdueDetails(ctx, nil), 1)

	syncer.drainDetailQueue(ctx, map[string]bool{"github.com": true}, []RepoRef{repo})

	assert.Equal(int32(1), mock.getPRCalls.Load())
	newPR, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 2)
	require.NoError(err)
	require.NotNil(newPR)
	assert.NotNil(newPR.DetailFetchedAt, "initial hydration must precede another active-item refresh")
	assert.Empty(syncer.overdueDetails(ctx, nil))
}
