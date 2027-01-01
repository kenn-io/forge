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
	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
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
	ctx := t.Context()
	var searches atomic.Int32
	old := time.Now().UTC().Add(-48 * time.Hour)
	server := orgServer(t, func(req orgRequest) string {
		if !strings.Contains(req.Variables.Query, "is:open") {
			return ""
		}
		searches.Add(1)
		assert.LessOrEqual(t, strings.Count(req.Variables.Query, "repo:acme/"), 50)
		if !strings.Contains(req.Variables.Query, "repo:acme/repo090 ") {
			return ""
		}
		return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, openNode("Issue", "repo090", 1, old), openNode("PullRequest", "repo091", 2, old))
	})
	s := newOrgRepos(t, 101, server.URL, &mockClient{})
	repos := s.TrackedRepos()
	var results []RepoSyncResult
	s.SetOnSyncCompleted(func(rs []RepoSyncResult) { results = rs })
	s.runOnce(ctx, true, repos, nil)
	require.EqualValues(t, 2, searches.Load())
	require.Len(t, results, 1, s.Status().LastError)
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
	}
	applied, err := s.db.MarkIssueDetailFetchedSnapshot(ctx, issue.ID, issue.SnapshotRevision)
	require.NoError(t, err)
	require.True(t, applied)
	require.Len(t, s.buildDetailQueueItems(ctx, repos), 1)
	require.NoError(t, s.db.UpdateRepoSyncStarted(ctx, repos[91].RepoID, time.Now()))
	require.NoError(t, s.db.UpdateRepoSyncCompleted(ctx, repos[91].RepoID, time.Now(), "download failed"))
	require.Len(t, s.buildDetailQueueItems(ctx, repos), 2)
}

func TestOrgOpenPages(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	for _, mode := range []string{"closed", "short", "unknown", "stalled", "tied", "last"} {
		t.Run(mode, func(t *testing.T) {
			var items []string
			step := time.Second
			filter := "is:open"
			count := 51
			if mode == "last" {
				filter = "is:closed"
				count = 52
			}
			if mode == "tied" || mode == "last" {
				step = 0
			}
			for i := range 51 {
				items = append(items, openNode("Issue", "repo001", i+1, at.Add(-time.Duration(i)*step)))
			}
			server := orgServer(t, func(req orgRequest) string {
				q := req.Variables.Query
				assert.Contains(t, q, "repo:acme/repo001 repo:acme/repo002 "+filter+" sort:created-desc")
				if strings.Contains(q, "created:") {
					assert.Contains(t, q, "created:<="+at.Add(-49*step).Format(time.RFC3339))
					switch mode {
					case "closed":
						return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s]}}`, strings.Join(items[49:], ","))
					case "short":
						return `{"search":{"issueCount":1,"nodes":[]}}`
					case "unknown":
						return `{"search":{"issueCount":1,"nodes":[{}]}}`
					}
				}
				if mode == "tied" || mode == "last" {
					if req.Variables.Cursor == "after50" {
						return fmt.Sprintf(`{"search":{"issueCount":%d,"nodes":[%s],"pageInfo":{"hasNextPage":false}}}`, count, items[50])
					}
					return fmt.Sprintf(`{"search":{"issueCount":%d,"nodes":[%s],"pageInfo":{"hasNextPage":true,"endCursor":"after50"}}}`, count, strings.Join(items[:50], ","))
				}
				return fmt.Sprintf(`{"search":{"issueCount":51,"nodes":[%s]}}`, strings.Join(items[:50], ","))
			})
			g := NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, http.DefaultClient), nil)
			got, err := g.fetchItems(t.Context(), "acme", []string{"repo001", "repo002"}, filter, 0)
			if mode != "closed" && mode != "tied" {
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
			s := newOrgRepos(t, 102, server.URL, &mockClient{})
			repos := s.TrackedRepos()
			require.Equal(t, []string{"repo000"}, orgRun(t, s))
			require.EqualValues(t, 3, calls.Load())
			require.Contains(t, s.Status().LastError, "1 of 2")
			row, err := s.db.GetRepoByID(ctx, repos[90].RepoID)
			require.NoError(t, err)
			require.Nil(t, row.LastSyncCompletedAt)
			issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, row.ID, 1)
			require.NoError(t, err)
			require.Nil(t, issue)
			if all {
				require.Equal(t, []string{"repo001"}, orgRun(t, s))
				return
			}
			row, err = s.db.GetRepoByID(ctx, repos[101].RepoID)
			require.NoError(t, err)
			require.NotNil(t, row.LastSyncCompletedAt)
			require.Equal(t, []string{"repo051"}, orgRun(t, s))
			require.Equal(t, []string{"repo052"}, orgRun(t, s))
			require.EqualValues(t, 5, calls.Load())
		})
	}
}

func TestOrgOpenRefreshDuringFullSync(t *testing.T) {
	for _, listed := range []bool{false, true} {
		t.Run(fmt.Sprintf("already listed=%t", listed), func(t *testing.T) {
			ctx := t.Context()
			server := orgServer(t, func(orgRequest) string { return "" })
			s := newOrgRepos(t, 103, server.URL, &mockClient{})
			s.updateHosts(func(state *providerHostState) {
				state.budgets = testBudget(2500)
				state.budgets["github.com"].Spend(2300)
			})
			target := s.TrackedRepos()[90]
			queue := sync.OnceFunc(func() {
				assert.True(t, s.TriggerRun(ctx))
				assert.True(t, s.TriggerRunForRepos(ctx, []RepoRef{target}))
			})
			s.SetOnSyncCompleted(func([]RepoSyncResult) { queue() })
			if listed {
				require.True(t, s.TriggerRun(ctx))
			} else {
				require.True(t, s.TriggerRunForRepos(ctx, s.TrackedRepos()[:1]))
			}
			require.Eventually(t, func() bool { return !s.Syncing() }, 5*time.Second, 10*time.Millisecond)
			row, err := s.db.GetRepoByID(ctx, target.RepoID)
			require.NoError(t, err)
			require.NotNil(t, row.LastSyncCompletedAt)
			require.NotNil(t, row.LastSyncStartedAt)
		})
	}
}

func TestOrgOpenChanges(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	var indexed atomic.Bool
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Query, "fragment summary") {
			return repoAnswers(req, func(i int, row map[string]any) {
				if i == 90 {
					row["issues"] = map[string]int{"totalCount": 1}
				}
			})
		}
		if req.Variables.Query == "" {
			return ""
		}
		if strings.Contains(req.Variables.Query, "is:open") {
			if strings.Contains(req.Variables.Query, "repo090 ") {
				return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[%s]}}`, openNode("Issue", "repo090", 2, now.Add(-24*time.Hour)))
			}
			return ""
		}
		if !indexed.Load() {
			return ""
		}
		return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"repository":{"databaseId":%d},"updatedAt":%q}]}}`, testRepoID("acme", "repo090"), now.Add(-20*time.Minute).Format(time.RFC3339))
	})
	s := newOrgRepos(t, 101, server.URL, &mockClient{})
	repos := s.TrackedRepos()
	s.interval = 20 * time.Minute
	s.updateHosts(func(state *providerHostState) {
		state.budgets = testBudget(2500)
		state.budgets["github.com"].Spend(2300)
	})
	added := now.Add(500 * time.Millisecond)
	_, err := s.db.WriteDB().ExecContext(ctx, "UPDATE forge_repos SET created_at = ?", added)
	require.NoError(t, err)
	s.SetClock(func() time.Time { return added.Add(10 * time.Minute) })
	var results []RepoSyncResult
	s.SetOnSyncCompleted(func(rs []RepoSyncResult) { results = rs })
	s.runOnceWithSlot(ctx, false, nil, nil, repos, false, 0)
	require.Empty(t, results)
	row, err := s.db.GetRepoByID(ctx, repos[90].RepoID)
	require.NoError(t, err)
	require.NotNil(t, row.LastSyncCompletedAt)
	require.True(t, added.Equal(*row.LastSyncCompletedAt))
	// A quiet pass advances completion before GitHub indexes the comment.
	require.Empty(t, orgRun(t, s))
	indexed.Store(true)
	s.updateHosts(func(state *providerHostState) { state.budgets = testBudget(2500) })
	s.SetClock(func() time.Time { return now.Add(72 * time.Hour) })
	s.SetParallelism(1)
	require.Equal(t, []string{"repo090", "repo000", "repo001"}, orgRun(t, s))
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

func TestOrgOpenReopenedPullRequest(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	server := orgServer(t, func(orgRequest) string { return "" })
	client := &mockClient{openPRs: []*gh.PullRequest{buildOpenPR(2, now)}}
	s := newOrgRepos(t, 102, server.URL, client)
	repo := s.TrackedRepos()[90]
	_, err := s.db.UpsertMergeRequest(ctx, &db.MergeRequest{RepoID: repo.RepoID, Number: 2, State: "closed", PlatformID: 2, UpdatedAt: now.Add(-time.Hour)})
	require.NoError(t, err)
	require.Contains(t, orgRun(t, s), repo.Name)
	mr, err := s.db.GetMergeRequest(ctx, "github", "github.com", "acme", repo.Name, 2)
	require.NoError(t, err)
	require.EqualValues(t, "open", mr.State)
}

func TestOrgOpenConfigReload(t *testing.T) {
	for _, existing := range []int{1, 101} {
		t.Run(fmt.Sprintf("adding %d", 102-existing), func(t *testing.T) {
			ctx := t.Context()
			started, release, added := make(chan struct{}), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			block := sync.OnceFunc(func() {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
			seen := sync.OnceFunc(func() { close(added) })
			client := &mockClient{listOpenPRsFn: func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
				switch name {
				case "repo000":
					block()
				case "repo101":
					seen()
				}
				return nil, nil
			}}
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
			s.SetRepos(repos[:existing])
			if existing == 1 {
				require.True(t, s.TriggerRun(ctx))
			} else {
				require.True(t, s.TriggerRunForRepos(ctx, repos[:1]))
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "pass did not start")
			}
			s.SetRepos(repos)
			if existing == 101 {
				s.TriggerRunForAdded(ctx, repos[existing:])
				select {
				case <-added:
				case <-time.After(5 * time.Second):
					require.FailNow(t, "addition waited for the running pass")
				}
				return
			}
			s.SyncConfigAdditions(ctx, repos[:existing], repos)
			unblock()
			require.Eventually(t, func() bool { return searches.Load() == 2 && !s.Syncing() }, 5*time.Second, 10*time.Millisecond)
		})
	}
}

func TestOrgOpenCredentialQuota(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared=%t", shared), func(t *testing.T) {
			client := &mockClient{}
			var searches atomic.Int32
			server := orgServer(t, func(req orgRequest) string {
				if strings.Contains(req.Variables.Query, "is:open") {
					searches.Add(1)
				}
				return ""
			})
			s := newOrgRepos(t, 202, server.URL, client)
			repos := s.TrackedRepos()
			exhausted := NewRateTracker(s.db, "github.com", "user:2", "graphql")
			exhausted.UpdateFromRate(Rate{Limit: 5000, Remaining: 0, Reset: time.Now().Add(time.Hour)})
			httpClient := server.Client()
			if shared {
				s.SetParallelism(1)
				httpClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					searches.Add(1)
					return nil, platform.ErrRateLimited
				})}
			}
			var routes []*Route
			for i, r := range repos {
				credential := "user:1"
				var tracker *RateTracker
				if i >= 101 {
					credential = "user:2"
					tracker = exhausted
				}
				principal := credential
				if shared {
					principal = "user:123"
					tracker = nil
				}
				routes = append(routes, &Route{Key: RouteKey{Host: "github.com", Owner: r.Owner, Name: r.Name}, CredentialKey: credential, ReadIdentity: IdentityKey{Host: "github.com", Principal: principal}, Client: client, Fetcher: NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, httpClient), tracker)})
			}
			router, err := NewHostRouter("github.com", routes...)
			require.NoError(t, err)
			s.SetGitHubRouters(map[string]*HostRouter{"github.com": router})
			if shared {
				bucket, err := s.bucketKeyForRepo(repos[0], false)
				require.NoError(t, err)
				s.updateHosts(func(state *providerHostState) {
					state.budgets = map[string]*SyncBudget{bucket: testBudget(16)["github.com"]}
				})
				require.Empty(t, orgRun(t, s))
				require.EqualValues(t, 1, searches.Load())
				return
			}
			orgRun(t, s)
			require.EqualValues(t, 2, searches.Load())
			require.Contains(t, s.Status().LastError, "rate_limited")
			for _, i := range []int{90, 190} {
				row, err := s.db.GetRepoByID(t.Context(), repos[i].RepoID)
				require.NoError(t, err)
				require.Equal(t, i == 90, row.LastSyncCompletedAt != nil)
			}
		})
	}
}

func TestOrgOpenReusedName(t *testing.T) {
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Variables.Query, "repo:acme/repo051 ") {
			return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, openNode("Issue", "replacement", 1, time.Now()), openNode("Issue", "repo091", 2, time.Now()))
		}
		return ""
	})
	client := &mockClient{getRepositoryFn: func(_ context.Context, owner, name string) (*gh.Repository, error) {
		id := testRepoID(owner, name)
		if name == "repo051" {
			name = "renamed"
		}
		return &gh.Repository{ID: &id, Owner: &gh.User{Login: &owner}, Name: &name}, nil
	}, getIssueFn: func(_ context.Context, _, _ string, number int) (*gh.Issue, error) {
		return buildOpenIssue(number, time.Now()), nil
	}}
	s := newOrgRepos(t, 101, server.URL, client)
	orgRun(t, s)
	repos := s.TrackedRepos()
	issue, err := s.db.GetIssueByRepoIDAndNumber(t.Context(), repos[91].RepoID, 2)
	require.NoError(t, err)
	require.NotNil(t, issue)
	row, err := s.db.GetRepoByID(t.Context(), repos[51].RepoID)
	require.NoError(t, err)
	require.Nil(t, row.LastSyncCompletedAt)
	require.ElementsMatch(t, []string{"repo051", "repo091"}, orgRun(t, s))
	row, err = s.db.GetRepoByID(t.Context(), repos[51].RepoID)
	require.NoError(t, err)
	require.Equal(t, "renamed", row.Name)
	require.NotNil(t, row.LastSyncCompletedAt)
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
	s := newOrgRepos(t, 101, server.URL, &mockClient{})
	s.SetParallelism(1)
	s.SetClock(func() time.Time { return now.Add(time.Duration(searches.Load()) * s.interval) })
	orgRun(t, s)
	require.EqualValues(t, 1, searches.Load())
}

func TestOrgOpenArchiveSeed(t *testing.T) {
	for _, n := range []int{100, 101} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			d := openTestDB(t)
			provider := &syncTestRepositoryReadProvider{syncTestReadProvider: &syncTestReadProvider{kind: platform.KindGitHub, host: "github.com"}, getRepositoryFn: func(_ context.Context, ref platform.RepoRef) (platform.Repository, error) {
				return platform.Repository{Ref: ref}, nil
			}}
			registry, err := platform.NewRegistry(provider)
			require.NoError(t, err)
			s := NewSyncerWithRegistry(registry, d, nil, nil, time.Hour, nil, nil)
			t.Cleanup(s.Stop)
			service, err := archive.NewService(d, registry, nil, s, nil, nil)
			require.NoError(t, err)
			s.SetArchiveService(service)
			var repos []RepoRef
			for i := range n {
				name := fmt.Sprintf("repo%03d", i)
				repos = append(repos, RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "acme", Name: name, RepoPath: "acme/" + name, Key: platform.RepositoryIDKey(int64(i + 1))})
			}
			repos[0].ConfiguredRepoPath = repos[0].RepoPath
			require.NoError(t, s.SetReposWithContext(t.Context(), repos, false))
			if n == 100 {
				require.EqualValues(t, 100, provider.getRepositoryCalls.Load())
			} else {
				require.EqualValues(t, 1, provider.getRepositoryCalls.Load())
				_, err = d.WriteDB().ExecContext(t.Context(), `INSERT INTO forge_repos (platform,platform_host,platform_repo_id,github_node_id,owner,name,repo_path,owner_key,name_key,repo_path_key,lifecycle_state)
 VALUES ('github','github.com',0,'R_example','acme','legacy','acme/legacy','acme','legacy','acme/legacy','inactive')`)
				require.NoError(t, err)
				legacy := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "acme", Name: "legacy", RepoPath: "acme/legacy", Key: platform.RepositoryIDKey(999)}
				require.NoError(t, s.SetReposWithContext(t.Context(), append(repos, legacy), false))
				require.Contains(t, s.TrackedRepos(), legacy)
			}
		})
	}
}

func TestOrgOpenArchiveBeforeDeadline(t *testing.T) {
	var lists, lookups atomic.Int32
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Query, "fragment summary") {
			return repoAnswers(req, func(i int, row map[string]any) { row["isArchived"] = i == 100 })
		}
		if strings.Contains(req.Variables.Query, "is:open") {
			lists.Add(1)
		}
		return ""
	})
	client := &mockClient{getRepositoryFn: func(_ context.Context, o, n string) (*gh.Repository, error) {
		if n == "repo100" {
			lookups.Add(1)
		}
		return &gh.Repository{ID: new(testRepoID(o, n)), Owner: &gh.User{Login: &o}, Name: &n, Archived: new(n == "repo100")}, nil
	}}
	s := newOrgRepos(t, 101, server.URL, client)
	repos := s.TrackedRepos()
	repos[100].Archived = true
	s.SetRepos(repos)
	s.SetParallelism(1)
	now := time.Now().UTC()
	s.SetClock(func() time.Time { return now.Add(time.Duration(lists.Load()) * s.interval) })
	for range 3 {
		orgRun(t, s)
	}
	require.EqualValues(t, 1, lookups.Load())
}

func TestOrgOpenIdleAdditionWithoutSpare(t *testing.T) {
	ctx := t.Context()
	var read atomic.Bool
	server := orgServer(t, func(orgRequest) string { return "" })
	s := orgTestRepos(t, 102, server.URL, &mockClient{listOpenPRsFn: func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
		if name == "repo101" {
			read.Store(true)
		}
		return nil, nil
	}})
	repos := s.TrackedRepos()
	_, err := s.db.WriteDB().ExecContext(ctx, "UPDATE forge_repos SET last_sync_started_at=NULL,last_sync_completed_at=NULL WHERE id=?", repos[101].RepoID)
	require.NoError(t, err)
	budget := NewSyncBudget(2500)
	budget.Spend(budget.spare())
	s.updateHosts(func(h *providerHostState) { h.budgets = map[string]*SyncBudget{"github.com": budget} })
	s.TriggerRunForAdded(ctx, repos[101:])
	require.Eventually(t, func() bool { return !s.Syncing() }, 5*time.Second, 10*time.Millisecond)
	require.True(t, read.Load())
}
