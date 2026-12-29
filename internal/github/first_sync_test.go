package github

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	"go.kenn.io/kit/stacktest"
)

// firstSyncProvider lists the same open pull request in every repository.
type firstSyncProvider struct {
	*syncTestRepositoryReadProvider
	beforeList func(name string)
	failList   string
}

var _ platform.MergeRequestReader = (*firstSyncProvider)(nil)

func (p *firstSyncProvider) ListOpenMergeRequests(ctx context.Context, ref platform.RepoRef) ([]platform.MergeRequest, error) {
	if p.beforeList != nil {
		p.beforeList(ref.Name)
	}
	if ref.Name == p.failList {
		return nil, fmt.Errorf("list unavailable for %s", ref.Name)
	}
	return p.syncTestRepositoryReadProvider.ListOpenMergeRequests(ctx, ref)
}

type firstSyncFixture struct {
	syncBranchActivityFixture
	provider *firstSyncProvider
	routes   *delayedCloneRoutes
	tracker  *RateTracker
	syncer   *Syncer
	base     string
}

// newFirstSyncFixture has a syncer for count new repositories, project-0 and up.
// The first download waits until routes.release closes.
func newFirstSyncFixture(t *testing.T, count, workers int) firstSyncFixture {
	t.Helper()
	f := firstSyncFixture{syncBranchActivityFixture: setupSyncBranchActivityFixture(t, "main")}
	f.base = syncActivityCommitAndPush(t, f.Work, "file", "old\n", "base", "main")
	head := syncActivityCommitAndPush(t, f.Work, "file", "new\n", "change", "topic")
	now := time.Now().UTC()
	f.Provider.mergeRequests = []platform.MergeRequest{{
		PlatformID: 12, Number: 1, Title: "change", State: "open",
		BaseSHA: f.base, HeadSHA: head, UpdatedAt: now, LastActivityAt: now,
	}}
	f.Provider.getRepositoryFn = func(_ context.Context, ref platform.RepoRef) (platform.Repository, error) {
		ref.CloneURL, ref.DefaultBranch = f.Remote, "main"
		return platform.Repository{Ref: ref, CloneURL: f.Remote, DefaultBranch: "main"}, nil
	}
	repos := make([]RepoRef, 0, count)
	for i := range count {
		repo := f.Repo
		repo.Name = fmt.Sprintf("project-%d", i)
		repo.RepoPath = "group/" + repo.Name
		repo.Key = platform.RepositoryIDKey(int64(2000 + i))
		repos = append(repos, repo)
	}
	f.provider = &firstSyncProvider{syncTestRepositoryReadProvider: f.Provider}
	registry, err := platform.NewRegistry(f.provider)
	require.NoError(t, err)
	f.routes = &delayedCloneRoutes{started: make(chan struct{}), release: make(chan struct{})}
	f.tracker = NewPlatformRateTracker(f.DB, "gitlab", f.Repo.PlatformHost, "host", "rest")
	f.syncer = NewSyncerWithRegistry(
		registry, f.DB, gitclone.New(t.TempDir(), f.routes), repos, time.Minute,
		map[string]*RateTracker{RateBucketKey("gitlab", f.Repo.PlatformHost, "host"): f.tracker}, nil,
	)
	t.Cleanup(f.syncer.Stop)
	f.syncer.SetParallelism(workers)
	return f
}

// mergeBases returns the merge base of each stored pull request, which is empty
// until its repository is read in full.
func (f firstSyncFixture) mergeBases(t *testing.T) []string {
	t.Helper()
	rows, err := f.DB.ListMergeRequests(t.Context(), db.ListMergeRequestsOpts{State: "open"})
	require.NoError(t, err)
	bases := make([]string, 0, len(rows))
	for _, row := range rows {
		assert.Equal(t, "change", row.Title)
		bases = append(bases, row.MergeBaseSHA)
	}
	return bases
}

func TestRunOnceListsNewRepositoriesBeforeReadingAny(t *testing.T) {
	assert := assert.New(t)
	f := newFirstSyncFixture(t, 4, 1)
	f.syncer.SetActiveMRWindow(time.Hour)

	done := make(chan struct{})
	go func() { defer close(done); f.syncer.RunOnce(t.Context()) }()
	<-f.routes.started
	assert.Equal([]string{"", "", "", ""}, f.mergeBases(t), "all lists are stored while the first repository downloads")
	assert.Empty(f.syncer.watchedMRsForFastSync(t.Context(), time.Now()), "the pass reads the new rows, so nothing else reads them one by one")
	close(f.routes.release)
	<-done

	assert.Equal([]string{f.base, f.base, f.base, f.base}, f.mergeBases(t), "the pass then reads every repository in full")
	assert.EqualValues(4, f.Provider.listMRCalls.Load(), "no list is requested twice")
	assert.Len(f.syncer.watchedMRsForFastSync(t.Context(), time.Now()), 4, "later refreshes read the rows again")
	assert.Empty(f.syncer.Status().LastError)

	f.syncer.runOnce(t.Context(), true, nil, nil)
	assert.EqualValues(8, f.Provider.listMRCalls.Load())
}

func TestRunOnceReadsOtherNewRepositoriesWhileOneListIsSlow(t *testing.T) {
	f := newFirstSyncFixture(t, 4, 2)
	close(f.routes.release)
	slow := make(chan struct{})
	f.provider.beforeList = func(name string) {
		if name == "project-0" {
			<-slow
		}
	}
	synced := make(chan string, 4)
	f.syncer.SetOnRepoSynced(func(results []RepoSyncResult) { synced <- results[0].Name })

	done := make(chan struct{})
	go func() { defer close(done); f.syncer.RunOnce(t.Context()) }()
	assert.ElementsMatch(t, []string{"project-1", "project-2", "project-3"}, []string{<-synced, <-synced, <-synced})
	close(slow)
	<-done
	assert.Equal(t, "project-0", <-synced)
	assert.Equal(t, []string{f.base, f.base, f.base, f.base}, f.mergeBases(t))
}

func TestRunOnceChecksRateLimitsAgainAfterTheFirstLists(t *testing.T) {
	assert := assert.New(t)
	f := newFirstSyncFixture(t, 3, 1)
	close(f.routes.release)
	f.provider.beforeList = func(name string) {
		if name == "project-2" {
			f.tracker.Pause(time.Now().Add(time.Hour))
		}
	}
	var results []RepoSyncResult
	f.syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })

	f.syncer.RunOnce(t.Context())
	assert.Equal([]string{"", "", ""}, f.mergeBases(t))
	require.Len(t, results, 3)
	for _, result := range results {
		assert.Equal("skipped: rate limit throttled", result.Error, result.Name)
	}
	repos, err := f.DB.ListRepos(t.Context())
	require.NoError(t, err)
	for _, repo := range repos {
		assert.Nil(repo.LastSyncCompletedAt, repo.Name)
	}

	f.provider.beforeList = nil
	f.tracker.EndPauseForTesting()
	f.syncer.runOnce(t.Context(), true, nil, nil)
	assert.Equal([]string{f.base, f.base, f.base}, f.mergeBases(t), "the next pass reads them")
}

func TestRunOnceStopsWhileNewRepositoriesWait(t *testing.T) {
	f := newFirstSyncFixture(t, 3, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.provider.beforeList = func(name string) {
		if name == "project-2" {
			cancel()
		}
	}

	f.syncer.RunOnce(ctx)
	assert.Equal(t, context.Canceled.Error(), f.syncer.Status().LastError)
	select {
	case <-f.routes.started:
		assert.Fail(t, "a canceled pass downloaded a repository")
	default:
	}
}

func TestSkippedFirstSyncReadsItsListAgain(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com"}
	client := &partialFailureMock{}
	client.openPRs = []*gh.PullRequest{buildOpenPR(1, time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC))}
	syncer := NewSyncer(map[string]Client{"github.com": client}, d, gitclone.New(t.TempDir(), nil), []RepoRef{repo}, time.Minute, nil, nil)

	observation := repoObservation{resolved: repo}
	err := syncer.syncRepoResolving(t.Context(), repo, &observation, func(context.Context) error { return errSyncThrottled })
	require.ErrorIs(err, errSyncThrottled)
	indexed, err := d.CountIndexedOpenMergeRequestsForRepo(t.Context(), observation.id)
	require.NoError(err)
	require.Zero(indexed, "the pull request is only listed")

	// GitHub answers "not modified" until the cached list is dropped.
	syncer.clones = nil
	require.NoError(syncer.syncRepo(t.Context(), repo))
	indexed, err = d.CountIndexedOpenMergeRequestsForRepo(t.Context(), observation.id)
	require.NoError(err)
	require.Equal(1, indexed)
}

func TestVisibleRefreshLeavesNewRowsToTheFirstSync(t *testing.T) {
	h := newVisibleHarness(t)
	_, err := h.syncer.db.WriteDB().ExecContext(t.Context(),
		`UPDATE forge_merge_requests SET detail_fetched_at = NULL, mergeable_state = ''`)
	require.NoError(t, err)
	h.gql.set(func(s *freshnessGraphQLServer) { s.mergeState = "UNKNOWN" })
	repos, err := h.syncer.db.ListRepos(t.Context())
	require.NoError(t, err)

	h.syncer.firstReads.Store(repos[0].ID, struct{}{})
	assert.Empty(t, h.stale(t))
	h.syncer.firstReads.Delete(repos[0].ID)
	assert.Len(t, h.stale(t), 1)
}

func awaitFirstSync[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(10 * time.Second):
		stacktest.Dump(t)
		require.FailNow(t, "timed out waiting for repository sync")
		var zero T
		return zero
	}
}

func holdFirstSync(t *testing.T) (func(), <-chan struct{}, func()) {
	t.Helper()
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	return sync.OnceFunc(func() { close(started); <-release }), started, unblock
}

func TestSyncReadsNextAdditionWhileAllEarlierWorkersAreBusy(t *testing.T) {
	for _, mode := range []string{"initial clone", "cached clone", "failed list"} {
		t.Run(mode, func(t *testing.T) { checkNextAdditionDuringDownload(t, mode) })
	}
}

func checkNextAdditionDuringDownload(t *testing.T, mode string) {
	t.Helper()
	f := newFirstSyncFixture(t, 3, 1)
	repos := f.syncer.TrackedRepos()
	switch mode {
	case "cached clone":
		root := t.TempDir()
		f.syncer.clones = gitclone.New(root, nil)
		repos[1].CloneURL = f.Remote
		require.NoError(t, f.syncer.ensureClone(withCloneRepositoryIdentity(t.Context(), repos[1]), repos[1]))
		f.syncer.clones = gitclone.New(root, f.routes)
		require.False(t, f.syncer.needsInitialClone(t.Context(), repos[1]))
	case "failed list":
		f.provider.failList = repos[1].Name
	}
	f.syncer.SetRepos(repos[:1])
	hold, started, release := holdFirstSync(t)
	f.provider.beforeList = func(name string) {
		if name == repos[0].Name {
			hold()
		}
	}
	unblock := sync.OnceFunc(func() { close(f.routes.release) })
	t.Cleanup(unblock)
	listed := make(chan struct{}, len(repos))
	f.syncer.SetOnInitialMRList(func() { listed <- struct{}{} })
	require.True(t, f.syncer.TriggerRun(t.Context()))
	awaitFirstSync(t, started)
	f.syncer.SetRepos(repos[:2])
	f.syncer.TriggerRunForAdded(t.Context(), repos[1:2])
	awaitFirstSync(t, f.routes.started)
	f.syncer.SetRepos(repos)
	f.syncer.TriggerRunForAdded(t.Context(), repos[2:])
	want := []string{"", ""}
	if mode == "failed list" {
		want = []string{""}
	}
	for range want {
		awaitFirstSync(t, listed)
	}
	assert.Equal(t, want, f.mergeBases(t))
	unblock()
	release()
	f.syncer.wg.Wait()
	if mode == "failed list" {
		assert.Equal(t, []string{f.base, f.base}, f.mergeBases(t))
		return
	}
	assert.Equal(t, []string{f.base, f.base, f.base}, f.mergeBases(t))
	assert.EqualValues(t, 6, f.Provider.listMRCalls.Load())
}

func TestSyncSkipsAdditionRemovedWhileWaitingForListSlot(t *testing.T) {
	f := newFirstSyncFixture(t, 3, 1)
	close(f.routes.release)
	repos := f.syncer.TrackedRepos()
	f.syncer.SetRepos(repos[:1])
	hold, started, release := holdFirstSync(t)
	holdAdded, listing, resume := holdFirstSync(t)
	f.provider.beforeList = func(name string) {
		switch name {
		case repos[0].Name:
			hold()
		case repos[1].Name:
			holdAdded()
		default:
			assert.NotEqual(t, repos[2].Name, name, "listed a repository removed while queued")
		}
	}
	require.True(t, f.syncer.TriggerRun(t.Context()))
	awaitFirstSync(t, started)
	f.syncer.SetRepos(repos[:2])
	f.syncer.TriggerRunForAdded(t.Context(), repos[1:2])
	awaitFirstSync(t, listing)
	f.syncer.SetRepos(repos)
	f.syncer.TriggerRunForAdded(t.Context(), repos[2:])
	f.syncer.SetRepos(repos[:2])
	resume()
	release()
	f.syncer.wg.Wait()
}

func TestRunOnceReadsUserAdditionAfterBriefBackoff(t *testing.T) {
	f := newFirstSyncFixture(t, 2, 1)
	close(f.routes.release)
	repos := f.syncer.TrackedRepos()
	f.syncer.SetRepos(repos[:1])
	hold, started, release := holdFirstSync(t)
	listed := make(chan bool, 2)
	f.provider.beforeList = func(name string) {
		if name == repos[0].Name {
			hold()
			return
		}
		backoff, _, _ := f.tracker.BackoffWithProviderReset()
		listed <- backoff
	}
	require.True(t, f.syncer.TriggerRun(t.Context()))
	awaitFirstSync(t, started)
	f.syncer.SetRepos(repos)
	f.tracker.UpdateFromRate(Rate{Limit: 100, Remaining: 0, Reset: time.Now().Add(time.Second)})
	f.syncer.TriggerRunForAdded(t.Context(), repos[1:])
	assert.False(t, awaitFirstSync(t, listed), "the list must wait for the provider reset")
	release()
	f.syncer.wg.Wait()
}

func TestRunOnceReadsUserAdditionDuringPause(t *testing.T) {
	f := newFirstSyncFixture(t, 2, 1)
	close(f.routes.release)
	repos := f.syncer.TrackedRepos()
	f.syncer.SetRepos(repos[:1])
	var pass sync.WaitGroup
	t.Cleanup(pass.Wait)
	hold, started, release := holdFirstSync(t)
	listed := make(chan string, 2)
	f.provider.beforeList = func(name string) {
		if name == repos[0].Name {
			hold()
		} else {
			listed <- name
		}
	}
	pass.Go(func() { f.syncer.RunOnce(t.Context()) })
	awaitFirstSync(t, started)
	f.tracker.Pause(time.Now().Add(time.Hour))
	f.syncer.SetRepos(repos)
	f.syncer.TriggerRunForAdded(t.Context(), repos[1:])
	assert.Equal(t, repos[1].Name, awaitFirstSync(t, listed))
	release()
	pass.Wait()
	f.syncer.wg.Wait()
}

func TestSyncListsBulkAdditionBeforeDownloads(t *testing.T) {
	f := newFirstSyncFixture(t, 4, 1)
	repos := f.syncer.TrackedRepos()
	f.syncer.SetRepos(repos[:1])
	hold, started, release := holdFirstSync(t)
	f.provider.beforeList = func(name string) {
		if name == repos[0].Name {
			hold()
		}
	}
	unblock := sync.OnceFunc(func() { close(f.routes.release) })
	t.Cleanup(unblock)
	listed := make(chan struct{}, len(repos))
	f.syncer.SetOnInitialMRList(func() { listed <- struct{}{} })
	require.True(t, f.syncer.TriggerRun(t.Context()))
	awaitFirstSync(t, started)
	f.syncer.SetRepos(repos)
	f.syncer.TriggerRunForAdded(t.Context(), repos[1:])
	awaitFirstSync(t, f.routes.started)
	for range repos[1:] {
		awaitFirstSync(t, listed)
	}
	assert.Equal(t, []string{"", "", ""}, f.mergeBases(t), "all added lists are visible before the first download finishes")
	unblock()
	release()
	f.syncer.wg.Wait()
	assert.Equal(t, []string{f.base, f.base, f.base, f.base}, f.mergeBases(t))
}

func TestSyncReadsAdditionDuringArchivedRefresh(t *testing.T) {
	for _, phase := range []string{"metadata", "issue"} {
		t.Run(phase, func(t *testing.T) { checkAdditionDuringArchivedRefresh(t, phase) })
	}
}

func checkAdditionDuringArchivedRefresh(t *testing.T, phase string) {
	t.Helper()
	require := require.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	id, err := reposeed.Seed(ctx, d, verifiedGitHubRepoIdentity("github.com", "owner", "frozen"))
	require.NoError(err)
	open := buildOpenIssue(2, time.Now().UTC())
	issue, err := NormalizeIssue(id, open)
	require.NoError(err)
	_, err = d.UpsertIssue(ctx, issue)
	require.NoError(err)

	client := &mockClient{}
	repos := []RepoRef{
		{Owner: "owner", Name: "frozen", PlatformHost: "github.com", Archived: true},
		{Owner: "owner", Name: "added", PlatformHost: "github.com"},
	}
	syncer := NewSyncer(map[string]Client{"github.com": client}, d, nil, repos[:1], time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	hold, started, release := holdFirstSync(t)
	client.getRepositoryFn = func(_ context.Context, owner, name string) (*gh.Repository, error) {
		if phase == "metadata" && name == "frozen" {
			hold()
		}
		return &gh.Repository{ID: new(testRepoID(owner, name)), Name: &name, Owner: &gh.User{Login: &owner}, Archived: new(name == "frozen")}, nil
	}
	client.getIssueFn = func(context.Context, string, string, int) (*gh.Issue, error) {
		if phase == "issue" {
			hold()
		}
		return open, nil
	}
	synced := make(chan string, 2)
	syncer.SetOnRepoSynced(func(results []RepoSyncResult) { synced <- results[0].Name })
	require.True(syncer.TriggerRun(ctx))
	awaitFirstSync(t, started)
	syncer.SetRepos(repos)
	syncer.TriggerRunForAdded(ctx, repos[1:])
	assert.Equal(t, "added", awaitFirstSync(t, synced))
	release()
	syncer.wg.Wait()
}

func TestSeparateAdditionsShareListSlots(t *testing.T) {
	f := newFirstSyncFixture(t, 7, 2)
	close(f.routes.release)
	repos := f.syncer.TrackedRepos()
	f.syncer.SetRepos(repos[:1])
	hold, started, release := holdFirstSync(t)
	gate := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(unblock)
	var active atomic.Int32
	entered := make(chan struct{}, 2*len(repos))
	f.provider.beforeList = func(name string) {
		if name == repos[0].Name {
			hold()
			return
		}
		assert.LessOrEqual(t, active.Add(1), int32(2))
		defer active.Add(-1)
		entered <- struct{}{}
		<-gate
	}
	require.True(t, f.syncer.TriggerRun(t.Context()))
	awaitFirstSync(t, started)
	for i := 1; i < len(repos); i++ {
		f.syncer.SetRepos(repos[:i+1])
		f.syncer.TriggerRunForAdded(t.Context(), repos[i:i+1])
	}
	awaitFirstSync(t, entered)
	awaitFirstSync(t, entered)
	unblock()
	release()
	f.syncer.wg.Wait()
	assert.EqualValues(t, 2*len(repos), f.Provider.listMRCalls.Load())
}

func TestBulkAdditionContinuesWhileOneListIsSlow(t *testing.T) {
	f := newFirstSyncFixture(t, 5, 2)
	close(f.routes.release)
	repos := f.syncer.TrackedRepos()
	f.syncer.SetRepos(repos[:1])
	hold, started, release := holdFirstSync(t)
	slow, _, resume := holdFirstSync(t)
	f.provider.beforeList = func(name string) {
		switch name {
		case repos[0].Name:
			hold()
		case repos[1].Name:
			slow()
		}
	}
	synced := make(chan string, 10)
	f.syncer.SetOnRepoSynced(func(results []RepoSyncResult) { synced <- results[0].Name })
	require.True(t, f.syncer.TriggerRun(t.Context()))
	awaitFirstSync(t, started)
	f.syncer.SetRepos(repos)
	f.syncer.TriggerRunForAdded(t.Context(), repos[1:])
	assert.ElementsMatch(t, []string{"project-2", "project-3", "project-4"}, []string{
		awaitFirstSync(t, synced), awaitFirstSync(t, synced), awaitFirstSync(t, synced),
	})
	resume()
	release()
	f.syncer.wg.Wait()
	assert.EqualValues(t, 10, f.Provider.listMRCalls.Load())
}

func TestAddedRepoHonorsProviderReserve(t *testing.T) {
	for _, phase := range []string{"list", "download"} {
		t.Run(phase, func(t *testing.T) {
			f := newFirstSyncFixture(t, 1, 1)
			close(f.routes.release)
			reachReserve := func() {
				f.tracker.UpdateFromRate(Rate{Limit: 5000, Remaining: RateReserveBuffer, Reset: time.Now().Add(time.Hour)})
			}
			if phase == "list" {
				reachReserve()
			} else {
				f.syncer.SetOnInitialMRList(reachReserve)
			}
			repo := f.syncer.TrackedRepos()[0]
			f.syncer.readAddedRepo(WithUserRefresh(t.Context()), repo, f.syncer.addedLists, f.syncer.addedDownloads)
			if phase == "list" {
				assert.Zero(t, f.Provider.listMRCalls.Load())
			} else {
				assert.Equal(t, []string{""}, f.mergeBases(t), "the list is stored but the download must wait")
			}
		})
	}
}

func TestRunOnceReportsFailedFirstListDespitePause(t *testing.T) {
	f := newFirstSyncFixture(t, 2, 1)
	close(f.routes.release)
	f.provider.failList = "project-0"
	f.provider.beforeList = func(name string) {
		if name == f.provider.failList {
			f.tracker.Pause(time.Now().Add(time.Hour))
		}
	}
	f.syncer.RunOnce(t.Context())
	assert.Empty(t, f.syncer.existingRepoClonePath(t.Context(), f.syncer.TrackedRepos()[0]))
	assert.Contains(t, f.syncer.Status().LastError, "list unavailable for project-0")
	require.Len(t, f.syncer.Status().RepoErrors, 1)
	assert.Contains(t, f.syncer.Status().RepoErrors[0].Error, "list unavailable for project-0")
}

func TestUnchangedPullListReleasesSlotBeforeIssues(t *testing.T) {
	repos := []RepoRef{
		{Owner: "owner", Name: "existing", PlatformHost: "github.com"},
		{Owner: "owner", Name: "cached", PlatformHost: "github.com"},
		{Owner: "owner", Name: "added", PlatformHost: "github.com"},
	}
	client := &partialFailureMock{}
	syncer := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil, repos[:1], time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.SetParallelism(1)
	hold, started, release := holdFirstSync(t)
	holdIssues, readingIssues, resume := holdFirstSync(t)
	listed := make(chan string, 2)
	client.listOpenPRsFn = func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
		switch name {
		case "existing":
			hold()
		case "cached":
			return nil, notModifiedErr()
		case "added":
			listed <- name
		}
		return nil, nil
	}
	client.listOpenIssuesFn = func(_ context.Context, _, name string) ([]*gh.Issue, error) {
		if name == "cached" {
			holdIssues()
		}
		return nil, nil
	}
	require.True(t, syncer.TriggerRun(t.Context()))
	awaitFirstSync(t, started)
	syncer.SetRepos(repos[:2])
	syncer.TriggerRunForAdded(t.Context(), repos[1:2])
	awaitFirstSync(t, readingIssues)
	syncer.SetRepos(repos)
	syncer.TriggerRunForAdded(t.Context(), repos[2:])
	assert.Equal(t, "added", awaitFirstSync(t, listed))
	resume()
	release()
	syncer.wg.Wait()
}
