package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/shurcooL/githubv4"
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

func TestAddedRepoReadsIssuesAndCommentsDuringSync(t *testing.T) {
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

func TestAddedGitHubRepoGetsMergeBasesOnFollowUp(t *testing.T) {
	t.Run("early read finished", func(t *testing.T) { checkAddedMergeBases(t, false) })
	t.Run("still listing issues", func(t *testing.T) { checkAddedMergeBases(t, true) })
}

func checkAddedMergeBases(t *testing.T, slowIssues bool) {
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
	issues := make(chan struct{})
	resume := sync.OnceFunc(func() { close(issues) })
	var readingIssues atomic.Bool
	client.listOpenIssuesFn = func(context.Context, string, string) ([]*gh.Issue, error) {
		if slowIssues && readingIssues.CompareAndSwap(false, true) {
			<-issues
		}
		return nil, notModifiedErr()
	}
	repos := []RepoRef{
		{Owner: "owner", Name: "existing", PlatformHost: "github.example.com", CloneURL: f.Remote},
		{Owner: "owner", Name: "added", PlatformHost: "github.com", CloneURL: f.Remote},
	}
	routes := &delayedCloneRoutes{started: make(chan struct{}), release: make(chan struct{})}
	clones := gitclone.New(t.TempDir(), routes)
	t.Cleanup(clones.Wait)
	syncer := NewSyncer(map[string]Client{"github.com": client, "github.example.com": existing}, f.DB, clones, repos[:1], time.Minute, nil, testBudget(1000))
	t.Cleanup(syncer.Stop)
	t.Cleanup(resume)
	var completed atomic.Int32
	syncer.SetOnSyncCompleted(func([]RepoSyncResult) { completed.Add(1) })
	syncer.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, server.Client()), nil)})
	release := sync.OnceFunc(func() { close(routes.release) })
	t.Cleanup(release)
	var published atomic.Int32
	syncer.SetOnInitialMRList(func() { published.Add(1) })
	require.True(syncer.TriggerRun(t.Context()))
	<-routes.started
	syncer.SetRepos(repos)
	syncer.TriggerRunForAdded(t.Context(), repos[1:])
	require.Eventually(func() bool { return readingIssues.Load() || published.Load() == 2 }, 10*time.Second, 5*time.Millisecond)
	rows, err := f.DB.ListMergeRequests(t.Context(), db.ListMergeRequestsOpts{State: "open"})
	require.NoError(err)
	require.Len(rows, 2)
	for _, row := range rows {
		require.Empty(row.MergeBaseSHA)
	}
	release()
	require.Eventually(func() bool { return completed.Load() == 2 }, 10*time.Second, 5*time.Millisecond)
	resume()
	syncer.wg.Wait()
	rows, err = f.DB.ListMergeRequests(t.Context(), db.ListMergeRequestsOpts{State: "open"})
	require.NoError(err)
	require.Len(rows, 2)
	for _, row := range rows {
		assert.Equal(t, base, row.MergeBaseSHA)
	}
}
