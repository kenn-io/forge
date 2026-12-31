package github

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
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

func newOrgRepos(t *testing.T, n int, url string, client Client) *Syncer {
	t.Helper()
	s := orgTestRepos(t, n, url, client)
	_, err := s.db.WriteDB().ExecContext(t.Context(), "UPDATE forge_repos SET last_sync_started_at=NULL,last_sync_completed_at=NULL")
	require.NoError(t, err)
	return s
}

func openNode(kind, name string, number int, at time.Time) string {
	return fmt.Sprintf(`{"__typename":%q,"id":"%s-item%d","number":%d,"databaseId":%d,"repository":{"databaseId":%d},"title":"Example","body":"Details","author":{"login":"alex"},"labels":{"nodes":[{"id":"label1","name":"bug","color":"ff0000"}]},"state":"OPEN","createdAt":%q,"updatedAt":%q}`, kind, name, number, number, number*1000, testRepoID("acme", name), at.Format(time.RFC3339), at.Format(time.RFC3339))
}

func TestOrgOpenFirstPass(t *testing.T) {
	for _, n := range []int{100, 101} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			ctx := t.Context()
			var searches atomic.Int32
			old := time.Now().UTC().Add(-48 * time.Hour)
			server := orgServer(t, func(req orgRequest) string {
				if !strings.Contains(req.Variables.Query, "is:open") {
					return ""
				}
				searches.Add(1)
				assert.Equal(t, 50, strings.Count(req.Variables.Query, "repo:acme/"))
				if !strings.Contains(req.Variables.Query, "repo:acme/repo090 ") {
					return ""
				}
				return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, openNode("Issue", "repo090", 1, old), openNode("PullRequest", "repo091", 2, old))
			})
			client := &mockClient{}
			s := newOrgRepos(t, n, server.URL, client)
			s.SetParallelism(2)
			if n == 100 {
				require.Len(t, orgRun(t, s), 100)
				require.Zero(t, searches.Load())
				return
			}
			f := setupSyncBranchActivityFixture(t, "main")
			t.Cleanup(f.Syncer.Stop)
			syncActivityCommitAndPush(t, f.Work, "first", "first", "first", "main")
			client.getRepositoryFn = func(_ context.Context, owner, name string) (*gh.Repository, error) {
				return &gh.Repository{ID: new(testRepoID(owner, name)), Owner: &gh.User{Login: &owner}, Name: &name, CloneURL: &f.Remote, DefaultBranch: new("main"), Permissions: &gh.RepositoryPermissions{Push: new(name == "repo091")}, AllowSquashMerge: new(true), AllowMergeCommit: new(false), AllowRebaseMerge: new(false)}, nil
			}
			s.clones = gitclone.New(t.TempDir(), nil)
			t.Cleanup(s.clones.Wait)
			repos := s.TrackedRepos()
			var results []RepoSyncResult
			s.SetOnSyncCompleted(func(rs []RepoSyncResult) { results = rs })
			s.runOnce(ctx, true, repos, nil)
			require.EqualValues(t, 2, searches.Load())
			require.Len(t, results, 1, s.Status().LastError)
			require.NotEmpty(t, s.existingRepoClonePath(ctx, repos[0]))
			require.Empty(t, s.existingRepoClonePath(ctx, repos[90]))
			require.Empty(t, s.overdueDetails(ctx, nil))
			require.Empty(t, s.buildDetailQueueItems(ctx, repos))
			issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, repos[90].RepoID, 1)
			require.NoError(t, err)
			require.NotNil(t, issue)
			require.Equal(t, "Example", issue.Title)
			require.Equal(t, "Details", issue.Body)
			require.Equal(t, "alex", issue.Author)
			require.Len(t, issue.Labels, 1)
			mr, err := s.db.GetMergeRequest(ctx, "github", "github.com", "acme", "repo091", 2)
			require.NoError(t, err)
			require.NotNil(t, mr)
			require.Equal(t, "Example", mr.Title)
			require.Equal(t, "alex", mr.Author)
			require.Equal(t, "Details", mr.Body)
			require.Len(t, mr.Labels, 1)
			require.False(t, mr.AdditionsKnown)
			require.Empty(t, mr.MergeableState)
			for _, repo := range repos[90:92] {
				row, err := s.db.GetRepoByID(ctx, repo.RepoID)
				require.NoError(t, err)
				require.Nil(t, row.LastSyncStartedAt)
				require.NotNil(t, row.LastSyncCompletedAt)

				_, _, err = s.reconcileRepoForDirectSync(ctx, repo)
				require.NoError(t, err)
				row, err = s.db.GetRepoByID(ctx, repo.RepoID)
				require.NoError(t, err)
				require.Equal(t, repo.Name == "repo091", row.ViewerCanMerge)
				require.True(t, row.AllowSquashMerge)
				require.False(t, row.AllowMergeCommit || row.AllowRebaseMerge)
			}
			applied, err := s.db.MarkIssueDetailFetchedSnapshot(ctx, issue.ID, issue.SnapshotRevision)
			require.NoError(t, err)
			require.True(t, applied)
			require.Len(t, s.buildDetailQueueItems(ctx, repos), 1)
			require.NoError(t, s.db.UpdateRepoSyncStarted(ctx, repos[91].RepoID, time.Now()))
			require.NoError(t, s.db.UpdateRepoSyncCompleted(ctx, repos[91].RepoID, time.Now(), "download failed"))
			require.Len(t, s.buildDetailQueueItems(ctx, repos), 2)
		})
	}
}

func TestOrgOpenPages(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	var items []string
	for i := range 51 {
		items = append(items, openNode("Issue", "repo001", i+1, at.Add(-time.Duration(i)*time.Second)))
	}
	for _, mode := range []string{"closed", "short", "unknown", "stalled"} {
		t.Run(mode, func(t *testing.T) {
			server := orgServer(t, func(req orgRequest) string {
				q := req.Variables.Query
				assert.Contains(t, q, "repo:acme/repo001 repo:acme/repo002 is:open sort:created-desc")
				if strings.Contains(q, "created:") {
					assert.Contains(t, q, "created:<="+at.Add(-49*time.Second).Format(time.RFC3339))
					switch mode {
					case "closed":
						return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s]}}`, strings.Join(items[49:], ","))
					case "short":
						return `{"search":{"issueCount":1,"nodes":[]}}`
					case "unknown":
						return `{"search":{"issueCount":1,"nodes":[{}]}}`
					}
				}
				return fmt.Sprintf(`{"search":{"issueCount":51,"nodes":[%s]}}`, strings.Join(items[:50], ","))
			})
			g := NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, http.DefaultClient), nil)
			got, err := g.fetchOpenItems(t.Context(), "acme", []string{"repo001", "repo002"})
			if mode != "closed" {
				require.Error(t, err)
				require.Empty(t, got)
				return
			}
			require.NoError(t, err)
			require.Len(t, got, 51)
			require.Equal(t, 51, got[50].Issue.Number)
		})
	}
}

func TestOrgOpenFailures(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(strconv.FormatBool(all), func(t *testing.T) {
			ctx := t.Context()
			var calls atomic.Int32
			server := orgServer(t, func(req orgRequest) string {
				if !strings.Contains(req.Variables.Query, "is:open") {
					return ""
				}
				calls.Add(1)
				if all || strings.Contains(req.Variables.Query, "repo090 ") {
					return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s]}}`, openNode("Issue", "repo090", 1, time.Now()))
				}
				return ""
			})
			s := newOrgRepos(t, 201, server.URL, &mockClient{})
			repos := s.TrackedRepos()
			require.Len(t, orgRun(t, s), 1)
			require.EqualValues(t, 4, calls.Load())
			require.Contains(t, s.Status().LastError, "1 of 2")
			row, err := s.db.GetRepoByID(ctx, repos[90].RepoID)
			require.NoError(t, err)
			require.Nil(t, row.LastSyncCompletedAt)
			issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, row.ID, 1)
			require.NoError(t, err)
			require.Nil(t, issue)
			if all {
				require.Len(t, orgRun(t, s), 1)
				return
			}
			row, err = s.db.GetRepoByID(ctx, repos[200].RepoID)
			require.NoError(t, err)
			require.NotNil(t, row.LastSyncCompletedAt)
			require.Contains(t, orgRun(t, s), "repo090")
		})
	}
}

func TestOrgOpenRestartAndChanges(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	var failed atomic.Bool
	server := orgServer(t, func(req orgRequest) string {
		if req.Variables.Query == "" {
			return ""
		}
		if strings.Contains(req.Variables.Query, "is:open") {
			if strings.Contains(req.Variables.Query, "repo090 ") {
				return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[%s]}}`, openNode("Issue", "repo090", 2, now.Add(-24*time.Hour)))
			}
			return ""
		}
		if failed.Load() {
			return `null,"errors":[{"message":"offline"}]`
		}
		return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"repository":{"databaseId":%d},"updatedAt":%q}]}}`, testRepoID("acme", "repo090"), now.Add(-20*time.Minute).Format(time.RFC3339))
	})
	edited := buildOpenIssue(2, now)
	edited.Comments = new(1)
	client := &mockClient{openIssues: []*gh.Issue{edited}, comments: []*gh.IssueComment{{ID: new(int64(9)), Body: new("New comment"), User: &gh.User{Login: new("alex")}, CreatedAt: makeTimestamp(now), UpdatedAt: makeTimestamp(now)}}}
	first := newOrgRepos(t, 101, server.URL, client)
	repos := first.TrackedRepos()
	budgets := testBudget(2500)
	budgets["github.com"].Spend(1000)
	s := NewSyncer(map[string]Client{"github.com": client}, first.db, nil, repos, 20*time.Minute, nil, budgets)
	t.Cleanup(s.Stop)
	s.SetFetchers(first.hosts().fetchers)
	listed := now.Add(500 * time.Millisecond)
	_, err := s.db.WriteDB().ExecContext(ctx, "UPDATE forge_repos SET created_at = ?", listed)
	require.NoError(t, err)
	s.SetClock(func() time.Time { return listed })
	var results []RepoSyncResult
	s.SetOnSyncCompleted(func(rs []RepoSyncResult) { results = rs })
	s.runOnceWithSlot(ctx, false, nil, nil, repos, false, 0)
	require.Empty(t, results)
	row, err := s.db.GetRepoByID(ctx, repos[90].RepoID)
	require.NoError(t, err)
	require.NotNil(t, row.LastSyncCompletedAt)
	require.True(t, listed.Equal(*row.LastSyncCompletedAt))
	failed.Store(true)
	require.Empty(t, orgRun(t, s))
	require.Contains(t, s.Status().LastError, "offline")
	row, err = s.db.GetRepoByID(ctx, repos[90].RepoID)
	require.NoError(t, err)
	require.True(t, listed.Equal(*row.LastSyncCompletedAt))
	failed.Store(false)
	s.SetClock(func() time.Time { return now.Add(72 * time.Hour) })
	s.SetParallelism(1)
	require.Equal(t, []string{"repo090", "repo000", "repo001"}, orgRun(t, s))
	issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, row.ID, 2)
	require.NoError(t, err)
	require.NotNil(t, issue)
	events, err := s.db.ListIssueEvents(ctx, issue.ID)
	require.NoError(t, err)
	require.NotEmpty(t, events)
	require.Equal(t, "New comment", events[0].Body)
}

func TestOrgOpenAlongsideOtherReads(t *testing.T) {
	started, read := make(chan struct{}), make(chan struct{})
	signal := sync.OnceFunc(func() { close(started) })
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Variables.Query, "is:open") {
			signal()
			select {
			case <-read:
			case <-time.After(5 * time.Second):
				assert.Fail(t, "other read waited for listing")
			}
		}
		return ""
	})
	client := &mockClient{listOpenPRsFn: func(_ context.Context, owner, _ string) ([]*gh.PullRequest, error) {
		if owner == "other" {
			select {
			case <-started:
				close(read)
			case <-time.After(5 * time.Second):
				assert.Fail(t, "listing did not start")
			}
		}
		return nil, nil
	}}
	s := newOrgRepos(t, 101, server.URL, client)
	repos := s.TrackedRepos()
	other := RepoRef{Owner: "other", Name: "existing", PlatformHost: "github.com", Key: verifiedGitHubRepoIdentity("github.com", "other", "existing").Key}
	s.SetRepos(append(repos, other))
	require.Contains(t, orgRun(t, s), "existing")
}

func TestOrgOpenReopened(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	server := orgServer(t, func(orgRequest) string { return "" })
	client := &mockClient{openIssues: []*gh.Issue{buildOpenIssue(1, now)}, openPRs: []*gh.PullRequest{buildOpenPR(2, now)}}
	s := newOrgRepos(t, 102, server.URL, client)
	repo := s.TrackedRepos()[90]
	require.NoError(t, s.db.UpdateRepoViewerCanMerge(ctx, repo.RepoID, true))
	_, err := s.db.UpsertIssue(ctx, &db.Issue{RepoID: repo.RepoID, Number: 1, State: "closed", PlatformID: 1, UpdatedAt: now.Add(-time.Hour)})
	require.NoError(t, err)
	_, err = s.db.UpsertMergeRequest(ctx, &db.MergeRequest{RepoID: repo.RepoID, Number: 2, State: "closed", PlatformID: 2, UpdatedAt: now.Add(-time.Hour)})
	require.NoError(t, err)
	require.Contains(t, orgRun(t, s), repo.Name)
	issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, repo.RepoID, 1)
	require.NoError(t, err)
	require.Equal(t, "open", issue.State)
	mr, err := s.db.GetMergeRequest(ctx, "github", "github.com", "acme", repo.Name, 2)
	require.NoError(t, err)
	require.EqualValues(t, "open", mr.State)
	row, err := s.db.GetRepoByID(ctx, repo.RepoID)
	require.NoError(t, err)
	require.True(t, row.ViewerCanMerge)
}

func TestOrgOpenConfigReload(t *testing.T) {
	ctx := t.Context()
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	block := sync.OnceFunc(func() {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	client := &mockClient{listOpenPRsFn: func(context.Context, string, string) ([]*gh.PullRequest, error) { block(); return nil, nil }}
	var searches atomic.Int32
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Variables.Query, "is:open") {
			searches.Add(1)
		}
		return ""
	})
	s := newOrgRepos(t, 102, server.URL, client)
	t.Cleanup(unblock)
	repos := s.TrackedRepos()
	s.SetRepos(repos[:1])
	require.True(t, s.TriggerRun(ctx))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "pass did not start")
	}
	s.SetRepos(repos)
	s.SyncConfigAdditions(ctx, repos[:1], repos)
	unblock()
	require.Eventually(t, func() bool { return searches.Load() == 2 && !s.Syncing() }, 5*time.Second, 10*time.Millisecond)
}

func TestOrgOpenCredentialQuota(t *testing.T) {
	client := &mockClient{}
	var searches atomic.Int32
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Variables.Query, "is:open") {
			searches.Add(1)
			assert.NotContains(t, req.Variables.Query, "repo101 ")
		}
		return ""
	})
	s := newOrgRepos(t, 202, server.URL, client)
	repos := s.TrackedRepos()
	exhausted := NewRateTracker(s.db, "github.com", "user:2", "graphql")
	exhausted.UpdateFromRate(Rate{Limit: 5000, Remaining: 0, Reset: time.Now().Add(time.Hour)})
	var routes []*Route
	for i, r := range repos {
		credential := "user:1"
		var tracker *RateTracker
		if i >= 101 {
			credential = "user:2"
			tracker = exhausted
		}
		routes = append(routes, &Route{Key: RouteKey{Host: "github.com", Owner: r.Owner, Name: r.Name}, CredentialKey: credential, ReadIdentity: IdentityKey{Host: "github.com", Principal: credential}, Client: client, Fetcher: NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, server.Client()), tracker)})
	}
	router, err := NewHostRouter("github.com", routes...)
	require.NoError(t, err)
	s.SetGitHubRouters(map[string]*HostRouter{"github.com": router})
	orgRun(t, s)
	require.EqualValues(t, 2, searches.Load())
	require.Contains(t, s.Status().LastError, "acme/repo102")
	for _, i := range []int{90, 190} {
		row, err := s.db.GetRepoByID(t.Context(), repos[i].RepoID)
		require.NoError(t, err)
		require.Equal(t, i == 90, row.LastSyncCompletedAt != nil)
	}
}

func TestOrgOpenViewerWithoutPermission(t *testing.T) {
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Variables.Query, "repo:acme/repo090 ") {
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[%s]}}`, openNode("PullRequest", "repo090", 1, time.Now()))
		}
		return ""
	})
	s := newOrgRepos(t, 101, server.URL, &mockClient{})
	orgRun(t, s)
	mr, err := s.db.GetMergeRequest(t.Context(), "github", "github.com", "acme", "repo090", 1)
	require.NoError(t, err)
	require.NotNil(t, mr)
	row, err := s.db.GetRepoByID(t.Context(), mr.RepoID)
	require.NoError(t, err)
	require.False(t, row.ViewerCanMerge)
}

func TestOrgOpenReusedName(t *testing.T) {
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Variables.Query, "repo:acme/repo090 ") {
			return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, openNode("Issue", "replacement", 1, time.Now()), openNode("Issue", "repo091", 2, time.Now()))
		}
		return ""
	})
	s := newOrgRepos(t, 101, server.URL, &mockClient{})
	orgRun(t, s)
	repos := s.TrackedRepos()
	issue, err := s.db.GetIssueByRepoIDAndNumber(t.Context(), repos[91].RepoID, 2)
	require.NoError(t, err)
	require.NotNil(t, issue)
	row, err := s.db.GetRepoByID(t.Context(), repos[90].RepoID)
	require.NoError(t, err)
	require.Nil(t, row.LastSyncCompletedAt)
}

func TestOrgOpenYieldsAfterInterval(t *testing.T) {
	now := time.Now()
	var searches atomic.Int32
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Variables.Query, "is:open") {
			searches.Add(1)
		}
		return ""
	})
	s := newOrgRepos(t, 201, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return now.Add(time.Duration(searches.Load()) * s.interval) })
	orgRun(t, s)
	require.EqualValues(t, 1, searches.Load())
}

func TestOrgOpenCommentBeforeRetry(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	server := orgServer(t, func(req orgRequest) string {
		q := req.Variables.Query
		if strings.Contains(q, "repo:acme/repo090 ") {
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[%s]}}`, openNode("Issue", "repo090", 1, now.Add(-time.Hour)))
		}
		if strings.Contains(q, "updated:") {
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"repository":{"databaseId":%d},"updatedAt":%q}]}}`, testRepoID("acme", "repo090"), now.Add(time.Minute).Format(time.RFC3339))
		}
		return ""
	})
	s := newOrgRepos(t, 101, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return now.Add(10 * time.Minute) })
	orgRun(t, s)
	require.Contains(t, orgRun(t, s), "repo090")
}

func TestOrgOpenTiedCreationTimes(t *testing.T) {
	at := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	var items []string
	for i := range 51 {
		items = append(items, openNode("Issue", "repo090", i+1, at))
	}
	server := orgServer(t, func(req orgRequest) string {
		if !strings.Contains(req.Variables.Query, "repo:acme/repo090 ") {
			return ""
		}
		if !strings.Contains(req.Query, "pageInfo") {
			return fmt.Sprintf(`{"search":{"issueCount":51,"nodes":[%s]}}`, strings.Join(items[:50], ","))
		}
		if req.Variables.Cursor == "after50" {
			return fmt.Sprintf(`{"search":{"issueCount":51,"nodes":[%s],"pageInfo":{"hasNextPage":false}}}`, items[50])
		}
		return fmt.Sprintf(`{"search":{"issueCount":51,"nodes":[%s],"pageInfo":{"hasNextPage":true,"endCursor":"after50"}}}`, strings.Join(items[:50], ","))
	})
	s := newOrgRepos(t, 101, server.URL, &mockClient{})
	orgRun(t, s)
	require.Empty(t, s.Status().LastError)
	numbers, err := s.db.GetPreviouslyOpenIssueNumbers(t.Context(), s.TrackedRepos()[90].RepoID, nil)
	require.NoError(t, err)
	require.Len(t, numbers, 51)
}
