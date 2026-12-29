package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitlab"
)

func bulkRefreshTestNode(number int, at time.Time, issue bool) map[string]any {
	node := testGQLIssueNodes(number)[0]
	if !issue {
		node = testGQLPRNodes(number)[0]
		node["headRefOid"], node["baseRefOid"] = "abc123def456", "base123"
		node["mergeable"] = "CONFLICTING"
	}
	node["title"], node["createdAt"], node["updatedAt"] = "Updated item", at, at
	return node
}

func TestRunOnceBulkRefreshTargets(t *testing.T) {
	t.Parallel()
	for _, issue := range []bool{false, true} {
		for _, mode := range []string{"changed", "unchanged", "stale", "cold", "recovery", "closed", "empty", "transferred", "added", "restarted"} {
			added := mode == "added" || mode == "restarted"
			if (mode == "transferred" || added) && !issue {
				continue
			}
			t.Run(fmt.Sprintf("issue=%t/%s", issue, mode), func(t *testing.T) {
				t.Parallel()
				assert := assert.New(t)
				require := require.New(t)
				ctx := t.Context()
				d := openTestDB(t)
				repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com", Key: platform.RepositoryIDKey(testRepoID("owner", "repo"))}
				repoID, err := reposeed.Seed(ctx, d, db.RepoIdentity{Platform: "github", PlatformHost: repo.PlatformHost, Key: repo.Key, Owner: repo.Owner, Name: repo.Name})
				require.NoError(err)
				now := time.Now().UTC().Truncate(time.Second)
				old := now.Add(-2 * time.Hour)
				mc := &detailTrackingClient{}
				count := 12
				if added {
					count = largeRepoBulkGraphQLThreshold
				}
				if mode == "empty" {
					count = 1
				}
				for number := 1; number <= count; number++ {
					updated := old
					if number == 1 && (mode == "changed" || mode == "closed") {
						updated = now
					}
					if mode != "empty" {
						if issue {
							listed := buildOpenIssue(number, updated)
							listed.NodeID = new(fmt.Sprintf("NODE_%d", number))
							mc.openIssues = append(mc.openIssues, listed)
						} else {
							if mode == "cold" {
								updated = now
							}
							listed := buildOpenPR(number, updated)
							if mode == "changed" && number == 2 {
								listed.RequestedTeams = []*gh.Team{{Slug: new("core")}, {Slug: new("docs")}}
							}
							if mode == "cold" && number == 1 {
								listed.RequestedTeams = []*gh.Team{{Slug: new("core")}}
							}
							listed.NodeID, listed.Base.SHA = new(fmt.Sprintf("NODE_%d", number)), new("base123")
							mc.openPRs = append(mc.openPRs, listed)
						}
					}
					if mode == "cold" || added || (mode == "transferred" && number == 1) {
						continue
					}
					fetched := now
					if mode == "stale" && number == 1 {
						fetched = old
					}
					if issue {
						_, err = d.UpsertIssue(ctx, &db.Issue{RepoID: repoID, Number: number, PlatformID: int64(number * 1000), Title: "Stored issue", State: "open", CreatedAt: old, UpdatedAt: old, LastActivityAt: now, DetailFetchedAt: &fetched})
					} else {
						_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{RepoID: repoID, Number: number, PlatformID: int64(number * 1000), Title: "Stored PR", State: "open", CreatedAt: old, UpdatedAt: old, LastActivityAt: old, PlatformHeadSHA: "abc123def456", PlatformBaseSHA: "base123", MergeableState: "clean", DetailFetchedAt: &fetched})
					}
					require.NoError(err)
				}
				var commentPolls []int
				mc.listIssueCommentsIfChangedFn = func(_ context.Context, _, _ string, number int) ([]*gh.IssueComment, error) {
					commentPolls = append(commentPolls, number)
					return nil, notModifiedErr()
				}
				if mode == "closed" {
					if issue {
						_, err = d.UpsertIssue(ctx, &db.Issue{RepoID: repoID, Number: 13, PlatformID: 13000, Title: "Closed issue", State: "open", CreatedAt: old, UpdatedAt: old, LastActivityAt: old})
					} else {
						_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{RepoID: repoID, Number: 13, PlatformID: 13000, Title: "Closed PR", State: "open", CreatedAt: old, UpdatedAt: old, LastActivityAt: old})
					}
					require.NoError(err)
				}
				closedNumber := 13
				if mode == "empty" {
					closedNumber = 1
				}
				mc.singlePR = buildOpenPR(closedNumber, now)
				mc.singlePR.State = new("closed")
				mc.singlePR.ClosedAt = makeTimestamp(now)
				mc.getIssueFn = func(_ context.Context, _, _ string, number int) (*gh.Issue, error) {
					assert.Equal(closedNumber, number)
					closed := buildOpenIssue(number, now)
					closed.State, closed.ClosedAt = new("closed"), makeTimestamp(now)
					return closed, nil
				}
				if issue {
					mc.listOpenPRsErr = notModifiedErr()
				} else {
					mc.listOpenIssuesErr = notModifiedErr()
				}
				var queries []string
				var selected [][]string
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var request struct {
						Query     string
						Variables struct {
							IDs      []string `json:"ids"`
							PageSize int      `json:"pageSize"`
							Cursor   *string  `json:"cursor"`
						}
					}
					if err := json.NewDecoder(r.Body).Decode(&request); !assert.NoError(err) {
						return
					}
					if !strings.Contains(request.Query, "nodes(ids:") && !strings.Contains(request.Query, "pullRequests(first:") && !strings.Contains(request.Query, "issues(first:") {
						field := "pullRequest"
						if strings.Contains(request.Query, "issue(number:") {
							field = "issue"
						}
						assert.NoError(json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{field: nil}}}))
						return
					}
					queries = append(queries, request.Query)
					if !issue && mode == "changed" {
						row, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 2)
						if !assert.NoError(err) {
							return
						}
						row.RequestedTeamsJSON = "[]"
						_, err = d.UpsertMergeRequest(ctx, row)
						assert.NoError(err)
					}
					ids := request.Variables.IDs
					var nodes []any
					if ids != nil {
						selected = append(selected, ids)
						for _, id := range ids {
							number, err := strconv.Atoi(strings.TrimPrefix(id, "NODE_"))
							assert.NoError(err)
							node := bulkRefreshTestNode(number, now, issue)
							if issue {
								repositoryID := testRepoID("owner", "repo")
								if mode == "transferred" {
									repositoryID = testRepoID("owner", "other")
									node["number"] = 2
								}
								node["repository"] = map[string]any{"databaseId": repositoryID}
							}
							nodes = append(nodes, node)
						}
						assert.NoError(json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"nodes": nodes}}))
						return
					}
					start := 0
					if request.Variables.Cursor != nil {
						start, _ = strconv.Atoi(*request.Variables.Cursor)
					}
					total := count
					if mode == "empty" {
						total = 0
					}
					end := min(start+request.Variables.PageSize, total)
					for number := start + 1; number <= end; number++ {
						nodes = append(nodes, bulkRefreshTestNode(number, now, issue))
					}
					connection := "pullRequests"
					if issue {
						connection = "issues"
					}
					assert.NoError(json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{connection: map[string]any{"nodes": nodes, "totalCount": total, "pageInfo": map[string]any{"hasNextPage": end < total, "endCursor": strconv.Itoa(end)}}}}}))
				}))
				t.Cleanup(server.Close)
				newSyncer := func() *Syncer {
					s := NewSyncer(map[string]Client{"github.com": mc}, d, nil, []RepoRef{repo}, time.Minute, nil, testBudget(10000))
					s.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, server.Client()), nil)})
					return s
				}
				syncer := newSyncer()
				if added {
					require.NoError(syncer.readAddedRepo(ctx, repo))
					listed, err := d.ListIssues(ctx, db.ListIssuesOpts{AllowedRepoIDs: []int64{repoID}, State: "open"})
					require.NoError(err)
					require.Len(listed, count)
					if mode == "restarted" {
						syncer.Stop()
						syncer = newSyncer()
					}
				}
				t.Cleanup(syncer.Stop)
				if mode == "recovery" {
					scope := failMR
					if issue {
						scope = failIssues
					}
					syncer.markRepoFailed(repo, scope)
				}
				syncer.RunOnce(ctx)
				if mode == "unchanged" {
					assert.ElementsMatch([]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, commentPolls, "unread items still refresh comments")
				}
				if mode == "changed" {
					assert.ElementsMatch([]int{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, commentPolls, "only unread items refresh comments separately")
				}
				switch {
				case added:
					assert.Empty(commentPolls)
					require.NotEmpty(queries)
					assert.Contains(queries[0], "issues(first:")
					assert.Empty(selected)
				case mode == "empty" && !issue:
					require.Len(queries, 1)
					assert.Empty(selected)
					assert.Contains(queries[0], "repository(")
				case mode == "cold" || mode == "recovery" || (mode == "closed" && !issue):
					require.Len(queries, 2)
					assert.Empty(selected)
					assert.Contains(queries[0], "repository(")
				case mode == "unchanged" || mode == "empty":
					assert.Empty(queries)
				default:
					assert.Equal([][]string{{"NODE_1"}}, selected)
					require.Len(queries, 1)
					assert.Contains(queries[0], "nodes(ids: $ids)")
				}
				if issue {
					rows, err := d.ListIssues(ctx, db.ListIssuesOpts{AllowedRepoIDs: []int64{repoID}, State: "open"})
					require.NoError(err)
					if mode == "empty" {
						count = 0
					}
					if mode == "transferred" {
						assert.Len(rows, count-1)
						row, err := d.GetIssueByRepoIDAndNumber(ctx, repoID, 2)
						require.NoError(err)
						assert.Equal("Stored issue", row.Title)
						assert.Equal(int64(2000), row.PlatformID)
					} else {
						assert.Len(rows, count)
					}
					if mode == "changed" {
						row, err := d.GetIssueByRepoIDAndNumber(ctx, repoID, 1)
						require.NoError(err)
						assert.Equal("Updated item", row.Title)
					}
				} else {
					rows, err := d.ListMergeRequests(ctx, db.ListMergeRequestsOpts{RepoID: repoID, State: "open", ProviderState: true})
					require.NoError(err)
					if mode == "empty" {
						count = 0
					}
					assert.Len(rows, count)
					if mode == "changed" {
						row, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
						require.NoError(err)
						assert.Equal("Updated item", row.Title)
						row, err = d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 2)
						require.NoError(err)
						assert.Equal("Stored PR", row.Title)
						assert.Equal([]string{}, row.RequestedTeams)
					}
					if mode == "closed" {
						row, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 2)
						require.NoError(err)
						assert.Equal("dirty", row.MergeableState)
					}
					if mode == "cold" {
						row, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
						require.NoError(err)
						require.Equal([]string{"core"}, row.RequestedTeams)
						for _, want := range [][]string{{}, {"core"}} {
							mc.openPRs[0].RequestedTeams = make([]*gh.Team, len(want))
							for i, slug := range want {
								mc.openPRs[0].RequestedTeams[i] = &gh.Team{Slug: new(slug)}
							}
							syncer.RunOnce(ctx)
							require.Len(queries, 2, "team changes should not fetch details")
							row, err = d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
							require.NoError(err)
							assert.Equal(want, row.RequestedTeams)
						}
					}
					if mode != "closed" && mode != "empty" {
						assert.Zero(mc.getPRCalls.Load())
					}
				}
			})
		}
	}
}

func TestBulkRefreshTargets(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, mode := range []string{"fresh", "changed", "head", "base", "stored-not-listed", "unknown", "missing", "no-detail", "expired", "force"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			listed := []platform.MergeRequest{
				{Number: 1, PlatformExternalID: "PR_1", UpdatedAt: now, State: "open", HeadSHA: "head", BaseSHA: "base"},
				{Number: 2, PlatformExternalID: "PR_2", UpdatedAt: now, State: "open", HeadSHA: "head", BaseSHA: "base"},
			}
			stored := []db.MergeRequest{
				{Number: 1, LastActivityAt: now, State: "open", PlatformHeadSHA: "head", PlatformBaseSHA: "base", MergeableState: "clean", DetailFetchedAt: &now},
				{Number: 2, LastActivityAt: now, State: "open", PlatformHeadSHA: "head", PlatformBaseSHA: "base", MergeableState: "clean", DetailFetchedAt: &now},
			}
			switch mode {
			case "changed":
				stored[0].LastActivityAt = now.Add(-time.Minute)
			case "head":
				listed[0].HeadSHA = "new"
			case "base":
				listed[0].BaseSHA = "new"
			case "stored-not-listed":
				stored = append(stored, db.MergeRequest{Number: 3, State: "open"})
			case "unknown":
				stored[0].MergeableState = "unknown"
			case "missing":
				stored = stored[1:]
			case "no-detail":
				stored[0].DetailFetchedAt = nil
			case "expired":
				stored[0].DetailFetchedAt = new(now.Add(-30*time.Minute - time.Second))
			}
			ids, unread, full := bulkPRRefreshTargets(listed, stored, mode == "force", now)
			switch mode {
			case "fresh":
				assert.Empty(t, ids)
				assert.Equal(t, stored, unread)
				assert.False(t, full)
			case "force", "stored-not-listed":
				assert.True(t, full)
				assert.Empty(t, unread)
				assert.Empty(t, ids)
			default:
				assert.Equal(t, []string{"PR_1"}, ids)
				assert.Equal(t, stored[len(stored)-1:], unread)
				assert.False(t, full)
			}
		})
	}
}

func TestBackgroundSyncGraphQLRetryAfter(t *testing.T) {
	t.Run("fallback", testIndexSyncGraphQLRetryAfter)
	t.Run("sync pass", testRunOnceGraphQLWait)
}

func testIndexSyncGraphQLRetryAfter(t *testing.T) {
	for _, issue := range []bool{false, true} {
		t.Run(fmt.Sprintf("issue=%t", issue), func(t *testing.T) {
			ctx := WithSyncBudget(t.Context())
			d := openTestDB(t)
			repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com", Key: platform.RepositoryIDKey(testRepoID("owner", "repo"))}
			repoID, err := reposeed.Seed(ctx, d, db.RepoIdentity{Platform: "github", PlatformHost: repo.PlatformHost, Key: repo.Key, Owner: repo.Owner, Name: repo.Name})
			require.NoError(t, err)
			now := time.Now().UTC()
			mock := &mockClient{listOpenPRsErr: notModifiedErr(), listOpenIssuesErr: notModifiedErr()}
			if issue {
				mock.listOpenIssuesErr = nil
				mock.openIssues = []*gh.Issue{buildOpenIssue(1, now)}
			} else {
				mock.listOpenPRsErr = nil
				mock.openPRs = []*gh.PullRequest{buildOpenPR(1, now)}
			}
			registry := NewQuotaRegistry()
			registry.observeGraphQLWait(quotaTestApp, http.Header{"Retry-After": {"120"}}, http.StatusForbidden)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Fail(t, "GraphQL request reached the server during the wait")
			}))
			t.Cleanup(server.Close)
			fetcher := NewGraphQLFetcher(testTokenSource("token"), "github.com", nil, nil,
				WithGraphQLEndpointForTesting(server.URL), WithGraphQLQuotaAccounting(registry, quotaTestApp))
			syncer := NewSyncer(map[string]Client{"github.com": mock}, d, nil, []RepoRef{repo}, time.Minute, nil, nil)
			syncer.SetFetchers(map[string]*GraphQLFetcher{"github.com": fetcher})
			logs := captureDefaultLogs(t)
			_ = syncer.indexSyncRepo(ctx, repo, repoID, false)
			if issue {
				assert.NotContains(t, logs.String(), "GraphQL issue fetch failed")
			} else {
				assert.NotContains(t, logs.String(), "GraphQL fetch failed")
			}
		})
	}
}

func testRunOnceGraphQLWait(t *testing.T) {
	ctx := t.Context()
	d := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	registry := NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	var calls atomic.Int32
	graphql := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(graphql.Close)
	rest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/pulls") || strings.HasSuffix(r.URL.Path, "/issues") {
			if strings.HasSuffix(r.URL.Path, "/pulls") {
				_ = json.NewEncoder(w).Encode([]*gh.PullRequest{buildOpenPR(1, now)})
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
			return
		}
		for _, name := range []string{"repo-a", "repo-b", "repo-c"} {
			id := testRepoID("owner", name)
			if r.URL.Path == fmt.Sprintf("/api/v3/repositories/%d", id) || r.URL.Path == "/api/v3/repos/owner/"+name {
				_, _ = fmt.Fprintf(w, `{"id":%d,"name":%q,"full_name":%q,"owner":{"login":"owner"},"default_branch":"main"}`, id, name, "owner/"+name)
				return
			}
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(rest.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(rest.URL))
	require.NoError(t, err)
	var repos []RepoRef
	for _, name := range []string{"repo-a", "repo-b", "repo-c"} {
		repo := RepoRef{Owner: "owner", Name: name, PlatformHost: "github.com", Key: platform.RepositoryIDKey(testRepoID("owner", name))}
		_, err := reposeed.Seed(ctx, d, db.RepoIdentity{Platform: "github", PlatformHost: repo.PlatformHost, Key: repo.Key, Owner: repo.Owner, Name: repo.Name})
		require.NoError(t, err)
		repos = append(repos, repo)
	}
	syncer := NewSyncer(map[string]Client{"github.com": client}, d, nil, repos, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.SetParallelism(1)
	syncer.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcher(testTokenSource("token"), "github.com", nil, nil, WithGraphQLEndpointForTesting(graphql.URL), WithGraphQLQuotaAccounting(registry, quotaTestApp))})
	syncer.RunOnce(ctx)
	assert.EqualValues(t, 1, calls.Load())
}

func TestManualSyncGraphQLDuringWait(t *testing.T) {
	for _, tc := range []struct {
		name   string
		scoped bool
		queued bool
		mixed  bool
	}{
		{"full", false, false, false},
		{"queued full", false, true, false},
		{"queued scoped with scheduled full", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			d := openTestDB(t)
			now := time.Now().UTC()
			repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com", Key: platform.RepositoryIDKey(testRepoID("owner", "repo"))}
			_, err := reposeed.Seed(ctx, d, db.RepoIdentity{Platform: "github", PlatformHost: repo.PlatformHost, Key: repo.Key, Owner: repo.Owner, Name: repo.Name})
			require.NoError(t, err)
			repos := []RepoRef{repo}
			if tc.mixed {
				other := RepoRef{Owner: "owner", Name: "other", PlatformHost: "github.com", Key: platform.RepositoryIDKey(testRepoID("owner", "other"))}
				_, err := reposeed.Seed(ctx, d, db.RepoIdentity{Platform: "github", PlatformHost: other.PlatformHost, Key: other.Key, Owner: other.Owner, Name: other.Name})
				require.NoError(t, err)
				repos = append(repos, other)
			}
			registry := NewQuotaRegistry()
			registry.observeGraphQLWait(quotaTestApp, http.Header{"Retry-After": {"120"}}, http.StatusForbidden)
			started, release := make(chan struct{}), make(chan struct{})
			var lists atomic.Int32
			mock := &mockClient{listOpenPRsFn: func(context.Context, string, string) ([]*gh.PullRequest, error) {
				count := lists.Add(1)
				if tc.queued && count == 1 {
					close(started)
					<-release
				}
				return []*gh.PullRequest{buildOpenPR(1, now.Add(time.Duration(count)*time.Second))}, nil
			}, listOpenIssuesErr: notModifiedErr()}
			var calls atomic.Int32
			var otherCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Let the handler finish reading before test cleanup can cancel the request.
				defer calls.Add(1)
				var request struct {
					Variables map[string]any `json:"variables"`
				}
				if assert.NoError(t, json.NewDecoder(r.Body).Decode(&request)) && request.Variables["name"] == "other" {
					otherCalls.Add(1)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequests":{"totalCount":0,"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`))
			}))
			t.Cleanup(server.Close)
			syncer := NewSyncer(map[string]Client{"github.com": mock}, d, nil, repos, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)
			completed := make(chan []RepoSyncResult, 2)
			syncer.SetOnSyncCompleted(func(results []RepoSyncResult) { completed <- results })
			syncer.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcher(testTokenSource("token"), "github.com", nil, nil, WithGraphQLEndpointForTesting(server.URL), WithGraphQLQuotaAccounting(registry, quotaTestApp))})
			if tc.queued {
				if tc.mixed {
					go syncer.runOnce(ctx, false, nil, []RepoRef{repo})
				} else {
					go syncer.RunOnce(ctx)
				}
				<-started
			}
			if tc.scoped {
				require.True(t, syncer.TriggerRunForRepos(ctx, []RepoRef{repo}))
			} else {
				require.True(t, syncer.TriggerRun(ctx))
			}
			if tc.queued {
				if tc.mixed {
					syncer.RunOnce(ctx)
				}
				close(release)
			}
			if tc.mixed {
				deadline := time.NewTimer(5 * time.Second)
				defer deadline.Stop()
			waitForFull:
				for {
					select {
					case results := <-completed:
						if len(results) == 2 {
							break waitForFull
						}
					case <-deadline.C:
						require.FailNow(t, "sync did not complete")
					}
				}
				assert.Zero(t, otherCalls.Load())
			}
			assert.Eventually(t, func() bool { return calls.Load() > 0 }, 5*time.Second, 10*time.Millisecond)
		})
	}
}

func TestQueuedRefreshUnarchivesGitLabRepoDuringPause(t *testing.T) {
	database := openTestDB(t)
	tracker := NewPlatformRateTracker(database, "gitlab", "gitlab.example.com", "host", "rest")
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	var selectedLists atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/projects/acme/starter") {
			select {
			case <-entered:
			default:
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
		}
		if strings.HasSuffix(r.URL.Path, "/projects/acme/selected") || strings.HasSuffix(r.URL.Path, "/projects/42") {
			_, _ = w.Write([]byte(`{"id":42,"path":"selected","path_with_namespace":"acme/selected","name":"selected","archived":false}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/projects/acme/selected/merge_requests") || strings.HasSuffix(r.URL.Path, "/projects/42/merge_requests") {
			selectedLists.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/projects/acme/starter") {
			_, _ = w.Write([]byte(`{"id":41,"path":"starter","path_with_namespace":"acme/starter","name":"starter","archived":false}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(server.Close)
	client, err := gitlab.NewClient("gitlab.example.com", testTokenSource("token"), gitlab.WithBaseURLForTesting(server.URL+"/api/v4"), gitlab.WithTransport(WrapGitLabSyncBudgetTransport(http.DefaultTransport, nil, tracker)))
	require.NoError(t, err)
	registry, err := NewProviderRegistry(nil, client)
	require.NoError(t, err)
	repos := []RepoRef{
		{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "acme", Name: "starter", RepoPath: "acme/starter"},
		{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "acme", Name: "selected", RepoPath: "acme/selected", Archived: true},
	}
	bucket := RateBucketKey("gitlab", "gitlab.example.com", "host")
	syncer := NewSyncerWithRegistry(registry, database, nil, repos, time.Hour, map[string]*RateTracker{bucket: tracker}, nil)
	completions := make(chan struct{}, 2)
	syncer.SetOnSyncCompleted(func([]RepoSyncResult) { completions <- struct{}{} })
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }); syncer.Stop() })
	require.True(t, syncer.TriggerRunForRepos(t.Context(), repos[:1]))
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "initial sync did not reach GitLab")
	}
	tracker.Pause(time.Now().Add(time.Hour))
	require.True(t, syncer.TriggerRunForRepos(t.Context(), repos[1:2]))
	releaseOnce.Do(func() { close(release) })
	for range 2 {
		select {
		case <-completions:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "queued sync did not finish")
		}
	}
	syncer.Stop()
	require.Positive(t, selectedLists.Load())
	require.False(t, syncer.TrackedRepos()[1].Archived)
}
