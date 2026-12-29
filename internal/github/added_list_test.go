package github

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
)

// No download finishes before the assertions, and project-1 is already cloned.
func TestAddedReposAreAllListedWhileNothingDownloads(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	f := newFirstSyncFixture(t, 7, 1)
	f.syncer.SetActiveMRWindow(time.Hour)
	repos := f.syncer.TrackedRepos()
	root := t.TempDir()
	f.syncer.clones = gitclone.New(root, nil)
	repos[1].CloneURL = f.Remote
	require.NoError(f.syncer.ensureClone(withCloneRepositoryIdentity(t.Context(), repos[1]), repos[1]))
	f.syncer.clones = gitclone.New(root, f.routes)
	f.syncer.SetRepos(repos[:1])
	release := sync.OnceFunc(func() { close(f.routes.release) })
	t.Cleanup(release)
	require.True(f.syncer.TriggerRun(t.Context()))
	<-f.routes.started
	for i := 1; i < len(repos); i++ {
		f.syncer.SetRepos(repos[:i+1])
		f.syncer.TriggerRunForAdded(t.Context(), repos[i:i+1])
	}
	require.Eventually(func() bool { return len(f.mergeBases(t)) == 7 }, 10*time.Second, 5*time.Millisecond)
	assert.Equal(make([]string, 7), f.mergeBases(t))
	assert.Empty(f.syncer.watchedMRsForFastSync(t.Context(), time.Now()))
	release()
	f.syncer.wg.Wait()
	for _, base := range f.mergeBases(t) {
		assert.Equal(f.base, base)
	}
	assert.EqualValues(14, f.Provider.listMRCalls.Load())
	assert.Len(f.syncer.watchedMRsForFastSync(t.Context(), time.Now()), 7)
	assert.Empty(f.syncer.Status().LastError)
}

func TestAddedRepoLimits(t *testing.T) {
	for _, mode := range []string{"reserve", "removed", "brief backoff"} {
		t.Run(mode, func(t *testing.T) {
			f := newFirstSyncFixture(t, 2, 1)
			repos := f.syncer.TrackedRepos()
			f.syncer.SetRepos(repos[:1])
			release := sync.OnceFunc(func() { close(f.routes.release) })
			t.Cleanup(release)
			require.True(t, f.syncer.TriggerRun(t.Context()))
			<-f.routes.started
			switch mode {
			case "reserve":
				f.syncer.SetRepos(repos)
				f.tracker.UpdateFromRate(Rate{Limit: 5000, Remaining: RateReserveBuffer, Reset: time.Now().Add(time.Hour)})
			case "brief backoff":
				f.syncer.SetRepos(repos)
				f.tracker.UpdateFromRate(Rate{Limit: 100, Remaining: 0, Reset: time.Now().Add(time.Second)})
			}
			f.syncer.TriggerRunForAdded(t.Context(), repos[1:])
			if mode == "brief backoff" {
				require.Eventually(t, func() bool { return len(f.mergeBases(t)) == 2 }, 10*time.Second, 5*time.Millisecond)
			}
			release()
			f.syncer.wg.Wait()
			if mode != "brief backoff" {
				assert.Len(t, f.mergeBases(t), 1)
			}
		})
	}
}

func TestAddedRepoShowsIssuesThenReadsTheirComments(t *testing.T) {
	t.Run("both lists", func(t *testing.T) { checkAddedIssues(t, false) })
	t.Run("pull requests unavailable", func(t *testing.T) { checkAddedIssues(t, true) })
}

func checkAddedIssues(t *testing.T, failPRs bool) {
	t.Helper()
	require := require.New(t)
	repos := []RepoRef{
		{Owner: "owner", Name: "existing", PlatformHost: "github.com"},
		{Owner: "owner", Name: "added", PlatformHost: "github.com"},
	}
	client := &partialFailureMock{}
	d := openTestDB(t)
	syncer := NewSyncer(map[string]Client{"github.com": client}, d, nil, repos[:1], time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	hold := sync.OnceFunc(func() { close(started); <-release })
	now := time.Now().UTC()
	client.listOpenPRsFn = func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
		if name == "existing" {
			hold()
			return nil, nil
		}
		if failPRs {
			return nil, errors.New("list unavailable")
		}
		return nil, nil
	}
	client.listOpenIssuesFn = func(_ context.Context, _, name string) ([]*gh.Issue, error) {
		if name == "added" {
			return []*gh.Issue{buildOpenIssue(3, now)}, nil
		}
		return nil, nil
	}
	var comments atomic.Int32
	client.listIssueCommentsFn = func(context.Context, string, string, int) ([]*gh.IssueComment, error) {
		comments.Add(1)
		return nil, nil
	}
	var published atomic.Bool
	syncer.SetOnInitialMRList(func() { published.Store(true) })
	require.True(syncer.TriggerRun(t.Context()))
	<-started
	syncer.SetRepos(repos)
	syncer.TriggerRunForAdded(t.Context(), repos[1:])
	require.Eventually(published.Load, 10*time.Second, 5*time.Millisecond)
	rows, err := d.ListIssues(t.Context(), db.ListIssuesOpts{State: "open"})
	require.NoError(err)
	require.Len(rows, 1)
	assert.Zero(t, comments.Load())
	unblock()
	syncer.wg.Wait()
	if failPRs {
		assert.Contains(t, syncer.Status().LastError, "list unavailable")
		return
	}
	assert.EqualValues(t, 1, comments.Load())
}

func TestFollowUpReconcilesLateAddedLists(t *testing.T) {
	for _, item := range []string{"pull request", "issue"} {
		t.Run(item, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { checkLateAddedList(t, item) })
		})
	}
}

func checkLateAddedList(t *testing.T, item string) {
	t.Helper()
	require := require.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	repos := []RepoRef{
		{Owner: "owner", Name: "existing", PlatformHost: "github.com"},
		{Owner: "owner", Name: "added", PlatformHost: "github.com"},
	}
	client := &partialFailureMock{}
	syncer := NewSyncer(map[string]Client{"github.com": client}, d, nil, repos[:1], time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.SetAirplaneMode(true)
	started, release := make(chan struct{}), make(chan struct{})
	hold := sync.OnceFunc(func() { close(started); <-release })
	listing, respond := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	now := time.Now().UTC()
	client.listOpenPRsFn = func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
		if name == "existing" {
			hold()
		} else if item == "pull request" && first.CompareAndSwap(false, true) {
			close(listing)
			<-respond
			return []*gh.PullRequest{buildOpenPR(1, now)}, nil
		}
		return nil, nil
	}
	client.listOpenIssuesFn = func(_ context.Context, _, name string) ([]*gh.Issue, error) {
		if name == "added" && item == "issue" && first.CompareAndSwap(false, true) {
			close(listing)
			<-respond
			return []*gh.Issue{buildOpenIssue(2, now)}, nil
		}
		return nil, nil
	}
	client.singlePR = buildOpenPR(1, now)
	client.singlePR.State, client.singlePR.ClosedAt = new("closed"), makeTimestamp(now)
	client.getIssueFn = func(context.Context, string, string, int) (*gh.Issue, error) {
		issue := buildOpenIssue(2, now)
		issue.State, issue.ClosedAt = new("closed"), makeTimestamp(now)
		return issue, nil
	}

	require.True(syncer.TriggerRun(ctx))
	<-started
	syncer.SetRepos(repos)
	syncer.TriggerRunForAdded(ctx, repos[1:])
	<-listing
	// The item closes after the first list is requested. Let the original
	// sync finish before the stale response arrives.
	close(release)
	synctest.Wait()
	close(respond)
	syncer.wg.Wait()
	require.Empty(syncer.Status().LastError)
	prs, err := d.ListMergeRequests(ctx, db.ListMergeRequestsOpts{State: "open"})
	require.NoError(err)
	assert.Empty(t, prs)
	issues, err := d.ListIssues(ctx, db.ListIssuesOpts{State: "open"})
	require.NoError(err)
	assert.Empty(t, issues)
}
