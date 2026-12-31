package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/activityrelay"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/platform"
)

// No download finishes before the assertions.
func TestAddedReposAreAllListedWhileNothingDownloads(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	f := newFirstSyncFixture(t, 7, 1)
	f.syncer.SetActiveMRWindow(time.Hour)
	repos := f.syncer.TrackedRepos()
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

func TestAddedRepoHonorsReserve(t *testing.T) {
	f := newFirstSyncFixture(t, 2, 1)
	repos := f.syncer.TrackedRepos()
	f.syncer.SetRepos(repos[:1])
	release := sync.OnceFunc(func() { close(f.routes.release) })
	t.Cleanup(release)
	require.True(t, f.syncer.TriggerRun(t.Context()))
	<-f.routes.started
	f.syncer.SetRepos(repos)
	f.tracker.UpdateFromRate(Rate{Limit: 5000, Remaining: RateReserveBuffer, Reset: time.Now().Add(time.Hour)})
	f.syncer.TriggerRunForAdded(t.Context(), repos[1:])
	release()
	f.syncer.wg.Wait()
	assert.Len(t, f.mergeBases(t), 1)
}

func TestAddedRepoDuringGitLabPause(t *testing.T) {
	for _, source := range []string{"config", "settings"} {
		t.Run(source, func(t *testing.T) {
			f := newFirstSyncFixture(t, 2, 1)
			repos := f.syncer.TrackedRepos()
			f.syncer.SetRepos(repos[:1])
			release := sync.OnceFunc(func() { close(f.routes.release) })
			t.Cleanup(release)
			require.True(t, f.syncer.TriggerRun(t.Context()))
			<-f.routes.started
			f.tracker.Pause(time.Now().Add(time.Hour))
			f.syncer.SetRepos(repos)
			if source == "settings" {
				f.syncer.TriggerRunForAdded(t.Context(), repos[1:])
				require.Eventually(t, func() bool { return len(f.mergeBases(t)) == 2 }, 10*time.Second, 5*time.Millisecond)
			} else {
				f.syncer.SyncConfigAdditions(t.Context(), repos[:1], repos)
			}
			release()
			f.syncer.wg.Wait()
			if source == "config" {
				assert.EqualValues(t, 1, f.Provider.listMRCalls.Load())
			}
		})
	}
}

func TestAddedRepoReadsIssuesAndCommentsDuringSync(t *testing.T) {
	t.Run("new", func(t *testing.T) { checkAddedIssues(t, false) })
	t.Run("issues re-enabled", func(t *testing.T) { checkAddedIssues(t, true) })
}

func checkAddedIssues(t *testing.T, readded bool) {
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
	if readded {
		syncer.SetRepos(repos[1:])
		client.listOpenIssuesErr = platform.RepositoryFeatureDisabled(platform.KindGitHub, "github.com", platform.RepositoryFeatureIssues, errors.New("issues disabled"))
		syncer.RunOnce(t.Context())
		syncer.SetRepos(repos[:1])
		client.listOpenIssuesErr = nil
	}
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	hold := sync.OnceFunc(func() { close(started); <-release })
	now := time.Now().UTC()
	client.listOpenPRsFn = func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
		if name == "existing" {
			hold()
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
	unblock()
	syncer.wg.Wait()
	assert.EqualValues(t, 1, comments.Load())
}

func TestPatternDownloadsOnlyOnUse(t *testing.T) {
	f := setupSyncBranchActivityFixture(t, "main")
	t.Cleanup(f.Syncer.Stop)
	base := syncActivityCommitAndPush(t, f.Work, "file", "base\n", "base", "main")
	head := syncActivityCommitAndPush(t, f.Work, "file", "change\n", "change", "topic")
	pr := buildOpenPRWithSHA(1, time.Now().UTC().Truncate(time.Second), head)
	pr.Base.SHA = &base
	var archived atomic.Bool
	client := &mockClient{
		getRepositoryFn: func(_ context.Context, owner, name string) (*gh.Repository, error) {
			return &gh.Repository{ID: new(testRepoID(owner, name)), Name: &name, Owner: &gh.User{Login: &owner}, CloneURL: &f.Remote, Archived: new(archived.Load() && name == "two"), DefaultBranch: new("main")}, nil
		},
		getPullRequestFn: func(context.Context, string, string, int) (*gh.PullRequest, error) { return pr, nil },
		openPRs:          []*gh.PullRequest{pr},
	}
	repos := []RepoRef{}
	for _, name := range []string{"one", "two", "named"} {
		repos = append(repos, RepoRef{Owner: "owner", Name: name, PlatformHost: "github.com", Key: platform.RepositoryIDKey(testRepoID("owner", name)), CloneURL: f.Remote})
	}
	repos[2].ConfiguredRepoPath = "owner/named"
	set := NewExpandedRepoSet()
	for _, repo := range repos {
		set.Add(repo, true)
	}
	for _, exactFirst := range []bool{true, false} {
		pattern := repos[2]
		if exactFirst {
			pattern.Name = "exact-first"
		} else {
			pattern.Name = "pattern-first"
		}
		pattern.Key = platform.RepositoryIDKey(testRepoID("owner", pattern.Name))
		pattern.ConfiguredRepoPath = ""
		exact := pattern
		exact.ConfiguredRepoPath = "owner/" + pattern.Name
		if exactFirst {
			set.Add(exact, false)
		}
		set.Add(pattern, true)
		if !exactFirst {
			set.Add(exact, false)
		}
	}
	repos = set.Refs()
	clones := gitclone.New(t.TempDir(), nil)
	t.Cleanup(clones.Wait)
	s := NewSyncer(map[string]Client{"github.com": client}, f.DB, clones, repos, time.Minute, nil, testBudget(10000))
	t.Cleanup(s.Stop)
	var listed atomic.Int32
	s.SetOnInitialMRList(func() { listed.Add(1) })
	ctx := t.Context()
	s.RunOnce(ctx)
	require.Empty(t, s.Status().LastError)
	require.EqualValues(t, len(repos), listed.Load())
	for _, repo := range repos[2:] {
		require.NotEmpty(t, s.existingRepoClonePath(ctx, repo))
	}
	s.runOnce(ctx, true, nil, nil)
	require.EqualValues(t, len(repos), listed.Load())
	bg := WithSyncBudget(ctx)
	s.drainDetailQueue(bg, map[string]bool{"github.com": true}, s.TrackedRepos())
	s.SetActiveMRWindow(time.Hour)
	s.SyncWatchedMRs(ctx)
	require.NoError(t, s.SyncProbedMR(bg, platform.KindGitHub, "github.com", ProbedMR{WatchedMR: WatchedMR{Owner: "owner", Name: "one", Number: 1}}))
	archived.Store(true)
	repos[1].Archived = true
	s.SetRepos(repos)
	_, archiveErr := s.SyncArchiveItem(WithArchiveSyncBudget(ctx), platformRepoRef(repos[1]), db.ArchiveItemTypeMergeRequest, 1)
	require.NoError(t, archiveErr)
	hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: testRepoID("owner", "one"), Target: activityrelay.PullRequest, Number: 1}
	require.NoError(t, s.refreshRelayHint(bg, hint))
	hint.Target, hint.Number = activityrelay.Repository, 0
	require.NoError(t, s.refreshRelayHint(bg, hint))
	hint.Target = activityrelay.RepositoryRefs
	require.NoError(t, s.refreshRelayHint(bg, hint))
	for _, repo := range repos[:2] {
		require.Empty(t, s.existingRepoClonePath(ctx, repo))
	}
	row, err := f.DB.GetRepoByIdentity(ctx, verifiedGitHubRepoIdentity("github.com", "owner", "one"))
	require.NoError(t, err)
	require.NotNil(t, row)
	mr, err := f.DB.GetMergeRequestByRepoIDAndNumber(ctx, row.ID, 1)
	require.NoError(t, err)
	require.NotNil(t, mr)
	require.NotNil(t, mr.DetailFetchedAt)
	require.Empty(t, mr.MergeBaseSHA)
	require.NoError(t, s.SyncMROnProviderIfChanged(ctx, platform.KindGitHub, "github.com", "owner", "one", 1))
	mr, err = f.DB.GetMergeRequestByRepoIDAndNumber(ctx, row.ID, 1)
	require.NoError(t, err)
	require.Equal(t, base, mr.MergeBaseSHA)
	tip := syncActivityCommitAndPush(t, f.Work, "file", "next\n", "next", "main")
	s.runOnce(ctx, true, nil, nil)
	require.Empty(t, s.existingRepoClonePath(ctx, repos[1]))
	require.Equal(t, tip, syncActivityGitRun(t, s.existingRepoClonePath(ctx, repos[0]), "rev-parse", "refs/remotes/origin/main"))
	require.NoError(t, s.SyncMROnProviderIfChanged(ctx, platform.KindGitHub, "github.com", "owner", "two", 1))
	require.NotEmpty(t, s.existingRepoClonePath(ctx, repos[1]), "opening the archived pull downloads its code")
}

func TestAddedGitHubRepoGetsMergeBasesOnFollowUp(t *testing.T) {
	for _, mode := range []string{"downloading", "overlapping pull lists", "restart before download", "follow-up during first read"} {
		t.Run(mode, func(t *testing.T) { checkAddedMergeBases(t, mode) })
	}
}

func checkAddedMergeBases(t *testing.T, mode string) {
	t.Helper()
	require := require.New(t)
	f := setupSyncBranchActivityFixture(t, "main")
	t.Cleanup(f.Syncer.Stop)
	base := syncActivityCommitAndPush(t, f.Work, "file", "base\n", "base", "main")
	head := syncActivityCommitAndPush(t, f.Work, "file", "change\n", "change", "topic")
	now := time.Now().UTC().Truncate(time.Second)
	var prs []*gh.PullRequest
	var nodes []map[string]any
	for _, number := range []int{1, 2} {
		pr := buildOpenPRWithSHA(number, now, head)
		pr.Base.SHA = &base
		prs = append(prs, pr)
		node := bulkRefreshTestNode(number, now, false)
		node["headRefOid"], node["baseRefOid"] = head, base
		nodes = append(nodes, node)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Query string }
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&request)) {
			return
		}
		repository := map[string]any{"pullRequest": nil}
		if strings.Contains(request.Query, "pullRequests(first:") {
			repository = map[string]any{"pullRequests": map[string]any{"nodes": nodes, "totalCount": len(nodes)}}
		}
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": repository}}))
	}))
	t.Cleanup(server.Close)
	existing := &mockClient{
		getRepositoryFn: func(_ context.Context, owner, name string) (*gh.Repository, error) {
			return &gh.Repository{ID: new(testRepoID(owner, name)), Name: &name, Owner: &gh.User{Login: &owner}, CloneURL: &f.Remote}, nil
		},
		listOpenPRsErr:    notModifiedErr(),
		listOpenIssuesErr: notModifiedErr(),
	}
	client := &partialFailureMock{}
	client.getRepositoryFn = existing.getRepositoryFn
	client.openPRs = prs
	client.listOpenIssuesFn = func(context.Context, string, string) ([]*gh.Issue, error) {
		return nil, notModifiedErr()
	}
	repos := []RepoRef{
		{Owner: "owner", Name: "existing", ConfiguredRepoPath: "owner/existing", PlatformHost: "github.example.com", CloneURL: f.Remote},
		{Owner: "owner", Name: "added", ConfiguredRepoPath: "owner/added", PlatformHost: "github.com", CloneURL: f.Remote},
	}
	routes := &delayedCloneRoutes{started: make(chan struct{}), release: make(chan struct{})}
	clones := gitclone.New(t.TempDir(), routes)
	t.Cleanup(clones.Wait)
	syncer := NewSyncer(map[string]Client{"github.com": client, "github.example.com": existing}, f.DB, clones, repos[:1], time.Minute, nil, testBudget(1000))
	t.Cleanup(syncer.Stop)
	var completed atomic.Int32
	syncer.SetOnSyncCompleted(func([]RepoSyncResult) { completed.Add(1) })
	syncer.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, server.Client()), nil)})
	release := sync.OnceFunc(func() { close(routes.release) })
	t.Cleanup(release)
	var published, detailRequests atomic.Int32
	earlyDone := make(chan struct{})
	hold := make(chan struct{})
	resume := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(resume)
	if mode == "follow-up during first read" {
		client.getPullRequestFn = func(_ context.Context, _, _ string, number int) (*gh.PullRequest, error) {
			detailRequests.Add(1)
			return prs[number-1], nil
		}
	}
	syncer.SetOnInitialMRList(func() {
		switch published.Add(1) {
		case 1:
			if mode == "follow-up during first read" {
				// The list is cached, but the first read hasn't fetched details yet.
				<-hold
			}
		case 2:
			close(earlyDone)
		}
	})
	if mode == "overlapping pull lists" {
		client.listOpenPRsFn = overlappingPullLists(t, prs, release, earlyDone)
	}
	require.True(syncer.TriggerRun(t.Context()))
	<-routes.started
	syncer.SetRepos(repos)
	syncer.TriggerRunForAdded(t.Context(), repos[1:])
	require.Eventually(func() bool { return published.Load() >= 1 }, 10*time.Second, 5*time.Millisecond)
	rows, err := f.DB.ListMergeRequests(t.Context(), db.ListMergeRequestsOpts{State: "open"})
	require.NoError(err)
	require.Len(rows, 2)
	if mode != "overlapping pull lists" {
		for _, row := range rows {
			require.Empty(row.MergeBaseSHA)
		}
	}
	if mode == "restart before download" {
		go func() {
			<-syncer.stopCh
			release()
		}()
		syncer.Stop()
		restarted := NewSyncer(map[string]Client{"github.com": &mockClient{
			getRepositoryFn: existing.getRepositoryFn, openPRs: prs, listOpenIssuesErr: notModifiedErr(),
		}}, f.DB, clones, repos[1:], time.Minute, nil, testBudget(1000))
		t.Cleanup(restarted.Stop)
		restarted.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, server.Client()), nil)})
		restarted.RunOnce(t.Context())
	} else {
		release()
		require.Eventually(func() bool { return completed.Load() == 2 }, 10*time.Second, 5*time.Millisecond)
		if mode == "follow-up during first read" {
			assert.EqualValues(t, len(prs), detailRequests.Load(), "the follow-up must fetch missing details before the first read finishes")
		}
		resume()
		syncer.wg.Wait()
	}
	rows, err = f.DB.ListMergeRequests(t.Context(), db.ListMergeRequestsOpts{State: "open"})
	require.NoError(err)
	require.Len(rows, 2)
	for _, row := range rows {
		assert.Equal(t, base, row.MergeBaseSHA)
	}
}

// Let the early response populate the ETag cache after the follow-up has
// invalidated it, but before the follow-up sends its request.
func overlappingPullLists(t *testing.T, prs []*gh.PullRequest, release func(), earlyDone <-chan struct{}) func(context.Context, string, string) ([]*gh.PullRequest, error) {
	t.Helper()
	followUp := make(chan struct{})
	proceed := sync.OnceFunc(func() { close(followUp) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		release()
		select {
		case <-followUp:
		case <-r.Context().Done():
			return
		}
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"pulls"`)
		assert.NoError(t, json.NewEncoder(w).Encode(prs))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(proceed)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	var started atomic.Bool
	return func(ctx context.Context, owner, repo string) ([]*gh.PullRequest, error) {
		if started.Swap(true) {
			proceed()
			select {
			case <-earlyDone:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return client.ListOpenPullRequests(ctx, owner, repo)
	}
}

func TestQueuedAdditionSkipsRemovedRepository(t *testing.T) {
	f := newFirstSyncFixture(t, 3, 1)
	repos := f.syncer.TrackedRepos()
	f.syncer.SetRepos(repos[:1])
	release := sync.OnceFunc(func() { close(f.routes.release) })
	t.Cleanup(release)
	listed := make(chan string, 5)
	f.provider.beforeList = func(name string) { listed <- name }
	require.True(t, f.syncer.TriggerRun(t.Context()))
	<-f.routes.started
	require.Equal(t, repos[0].Name, <-listed)
	f.syncer.SetRepos(repos)
	f.syncer.TriggerRunForAdded(t.Context(), repos[1:])
	// The first addition occupies the only worker until its clone finishes.
	require.Equal(t, repos[1].Name, <-listed)
	f.syncer.SetRepos(repos[:2])
	release()
	f.syncer.wg.Wait()
	close(listed)
	for name := range listed {
		assert.NotEqual(t, repos[2].Name, name, "the removed repository should not be listed")
	}
	assert.Empty(t, f.syncer.existingRepoClonePath(t.Context(), repos[2]))
}

func TestPendingConfigReadDoesNotBlockUnrelatedRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		repos := []RepoRef{
			{Owner: "owner", Name: "existing", PlatformHost: "github.com"},
			{Owner: "owner", Name: "added", PlatformHost: "github.com"},
		}
		client := &partialFailureMock{}
		var existing, added atomic.Int32
		release := make(chan struct{})
		client.listOpenPRsFn = func(ctx context.Context, _, name string) ([]*gh.PullRequest, error) {
			if name == "added" {
				added.Add(1)
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			} else {
				existing.Add(1)
			}
			return nil, nil
		}
		syncer := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil, repos, time.Minute, nil, nil)
		t.Cleanup(syncer.Stop)
		defer close(release)
		syncer.SetAirplaneMode(true)
		syncer.SyncConfigAdditions(ctx, repos[:1], repos)
		synctest.Wait()
		require.Zero(t, added.Load(), "airplane mode must suppress config reads")

		syncer.SetAirplaneMode(false)
		syncer.SyncConfigAdditions(ctx, repos[:1], repos)
		synctest.Wait()
		require.EqualValues(t, 1, added.Load())
		require.True(t, syncer.TriggerRunForRepos(ctx, repos[:1]))
		synctest.Wait()
		assert.EqualValues(t, 1, existing.Load())
	})
}
