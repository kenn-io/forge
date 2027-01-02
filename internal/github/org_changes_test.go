package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/security"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func orgTestRepos(t *testing.T, n int, serverURL string, client Client) *Syncer {
	t.Helper()
	d := openTestDB(t)
	ctx := t.Context()
	var repos []RepoRef
	for i := range n {
		name := fmt.Sprintf("repo%03d", i)
		identity := verifiedGitHubRepoIdentity("github.com", "acme", name)
		id, err := reposeed.Seed(ctx, d, identity)
		require.NoError(t, err)
		at := time.Now().UTC().Add(-7 * time.Hour)
		require.NoError(t, d.UpdateRepoSyncStarted(ctx, id, at))
		require.NoError(t, d.UpdateRepoSyncCompleted(ctx, id, time.Now().UTC().Add(-time.Minute), ""))
		repos = append(repos, RepoRef{Owner: "acme", Name: name, PlatformHost: "github.com", RepoID: id, Key: identity.Key})
	}
	_, err := d.WriteDB().ExecContext(ctx, "UPDATE forge_repos SET is_private=0")
	require.NoError(t, err)
	s := NewSyncer(map[string]Client{"github.com": client}, d, nil, repos, 5*time.Minute, nil, nil)
	t.Cleanup(s.Stop)
	if serverURL != "" {
		g := NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(serverURL, http.DefaultClient), nil)
		g.httpClient, g.endpoint = http.DefaultClient, serverURL
		s.SetFetchers(map[string]*GraphQLFetcher{"github.com": g})
	}
	return s
}

type orgRequest struct {
	Query     string
	Variables struct{ Query, Owner, Cursor string }
}

func orgServer(t *testing.T, answer func(orgRequest) string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(orgHandler(t, answer))
	t.Cleanup(server.Close)
	return server
}

func orgHandler(t *testing.T, answer func(orgRequest) string) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req orgRequest
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) {
			return
		}
		response := answer(req)
		if response == "" && strings.Contains(req.Query, "fragment summary") {
			response = repoAnswers(req, nil)
		}
		if response == "" {
			if req.Variables.Query != "" {
				response = `{"search":{"issueCount":0,"nodes":[]}}`
			} else {
				response = `{"repositoryOwner":{"repositories":{"nodes":[]}}}`
			}
		}
		fmt.Fprintf(w, `{"data":%s}`, response)
	})
}

func orgRun(t *testing.T, s *Syncer) []string {
	t.Helper()
	var names []string
	s.SetOnSyncCompleted(func(results []RepoSyncResult) {
		for _, r := range results {
			names = append(names, r.Name)
		}
	})
	s.runOnce(t.Context(), true, nil, nil)
	return names
}

func TestOrgChangesQuiet(t *testing.T) {
	for _, tc := range []struct {
		name  string
		n     int
		reads int
	}{
		{"small owner", 100, 100},
		{"large owner", 101, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var searches atomic.Int32
			server := orgServer(t, func(req orgRequest) string {
				if req.Variables.Query != "" {
					searches.Add(1)
				}
				return ""
			})
			client := &mockClient{}
			s := orgTestRepos(t, tc.n, server.URL, client)
			got := orgRun(t, s)
			require.Len(t, got, tc.reads)
			if tc.n == 101 {
				require.Equal(t, int32(1), searches.Load())
				require.Empty(t, s.Status().LastError)
				return
			}
			require.Zero(t, searches.Load())
		})
	}
}

func TestOrgChangesSearchWindows(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	node := func(id int, at time.Time) string {
		return fmt.Sprintf(`{"repository":{"databaseId":%d},"updatedAt":%q}`, id, at.Format(time.RFC3339))
	}
	for _, scenario := range []string{"boundary", "stuck", "short"} {
		t.Run(scenario, func(t *testing.T) {
			var pages atomic.Int32
			server := orgServer(t, func(req orgRequest) string {
				if req.Variables.Query == "" {
					if req.Variables.Cursor == "" {
						return `{"repositoryOwner":{"repositories":{"nodes":[{"databaseId":3,"pushedAt":null}],"pageInfo":{"hasNextPage":true,"endCursor":"next"}}}}`
					}
					return fmt.Sprintf(`{"repositoryOwner":{"repositories":{"nodes":[{"databaseId":4,"pushedAt":%q},{"databaseId":5,"pushedAt":%q}],"pageInfo":{"hasNextPage":true}}}}`, now.Format(time.RFC3339), now.Add(-2*time.Hour).Format(time.RFC3339))
				}
				if scenario == "short" {
					return `{"search":{"issueCount":1,"nodes":[null]}}`
				}
				page := pages.Add(1)
				boundary := now.Add(-time.Minute)
				if strings.Contains(req.Variables.Query, "..") && scenario == "boundary" {
					assert.Contains(t, req.Variables.Query, ".."+boundary.Format(time.RFC3339)+" sort:")
					return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, node(1, boundary), node(2, boundary))
				}
				row := node(1, now)
				last := row
				if page == 10 && scenario == "boundary" {
					last = node(1, boundary)
				}
				return fmt.Sprintf(`{"search":{"issueCount":1001,"nodes":[%s],"pageInfo":{"hasNextPage":%t,"endCursor":"%d"}}}`, strings.Repeat(row+",", 99)+last, page%10 != 0, page)
			})
			g := NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, server.Client()), nil)
			changes, err := g.fetchOrgChanges(t.Context(), "acme", now.Add(-time.Hour))
			switch scenario {
			case "short":
				require.ErrorContains(t, err, "0 of 1")
				return
			case "stuck":
				require.ErrorContains(t, err, "did not advance")
				return
			}
			require.NoError(t, err)
			require.Equal(t, map[int64]time.Time{1: now, 2: now.Add(-time.Minute), 4: now}, changes)
			require.Equal(t, int32(11), pages.Load())
		})
	}
}

func TestOrgChangesDaily(t *testing.T) {
	for _, tc := range []struct {
		interval    time.Duration
		smallBudget bool
		first, next []string
	}{
		{5 * time.Minute, true, []string{"repo000"}, nil},
		{30 * time.Minute, true, []string{"repo000", "repo001"}, nil},
		{time.Hour, false, []string{"repo000", "repo001", "repo002", "repo003", "repo004"}, []string{"repo005", "repo006", "repo007", "repo008", "repo009"}},
	} {
		t.Run(tc.interval.String(), func(t *testing.T) {
			server := orgServer(t, func(orgRequest) string { return "" })
			s := orgTestRepos(t, 101, server.URL, &mockClient{})
			s.interval = tc.interval
			_, err := s.db.WriteDB().ExecContext(t.Context(), "UPDATE forge_repos SET last_sync_started_at=?", time.Now().Add(-25*time.Hour))
			require.NoError(t, err)
			if tc.smallBudget {
				budget := NewSyncBudgetWithEssentialReserve(50)
				budget.setPaceLead(s.interval)
				budget.now = func() time.Time { return budget.windowStart.Add(s.interval) }
				s.updateHosts(func(h *providerHostState) { h.budgets = map[string]*SyncBudget{"github.com": budget} })
			} else {
				budget := NewSyncBudget(2500)
				budget.now = func() time.Time { return budget.windowStart }
				budget.Spend(budget.spare())
				s.updateHosts(func(h *providerHostState) { h.budgets = map[string]*SyncBudget{"github.com": budget} })
				require.Empty(t, orgRun(t, s))
				s.updateHosts(func(h *providerHostState) { h.budgets = testBudget(2500) })
			}
			require.ElementsMatch(t, tc.first, orgRun(t, s))
			if tc.next != nil {
				require.ElementsMatch(t, tc.next, orgRun(t, s))
			}
		})
	}
}

func TestOrgChangesRefreshAfterMatchingCheck(t *testing.T) {
	ctx := t.Context()
	server := orgServer(t, func(orgRequest) string { return "" })
	client := &partialFailureMock{}
	s := orgTestRepos(t, 101, server.URL, client)
	repo := s.TrackedRepos()[0]
	at := time.Now().UTC().Add(-time.Hour)
	require.NoError(t, s.db.UpdateRepoIssueSyncTimes(ctx, repo.RepoID, at, nil))
	require.Empty(t, orgRun(t, s))
	require.Empty(t, s.Status().LastError)

	// A batch count can't replace the next full list: an issue can disappear after the check.
	require.NoError(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false))
	require.True(t, client.issuesCached)
}

func TestOrgChangesArchivedLast(t *testing.T) {
	var live, archived atomic.Bool
	client := &mockClient{listOpenPRsFn: func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
		if name == "live" {
			live.Store(true)
		}
		return nil, nil
	}, getRepositoryFn: func(_ context.Context, owner, name string) (*gh.Repository, error) {
		if name == "archived" {
			archived.Store(true)
			assert.True(t, live.Load())
		}
		return &gh.Repository{ID: new(testRepoID(owner, name)), Owner: &gh.User{Login: &owner}, Name: &name, Archived: new(name != "live")}, nil
	}}
	repos := []RepoRef{
		{Owner: "acme", Name: "archived", Archived: true},
		{Owner: "acme", Name: "live"},
	}
	for i := range 99 {
		repos = append(repos, RepoRef{Owner: "acme", Name: fmt.Sprintf("frozen%d", i), Archived: true})
	}
	s := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil, repos, time.Minute, nil, nil)
	t.Cleanup(s.Stop)
	require.Equal(t, []string{"live"}, orgRun(t, s))
	require.True(t, archived.Load())
}

func TestOrgChangesRepoRetry(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write string
		scan  security.ScanResult
		retry bool
	}{
		{name: "lookup", retry: true},
		{name: "list", retry: true},
		{name: "overview write", write: "INSERT ON forge_repo_overviews", retry: true},
		{name: "labels write", write: "UPDATE OF label_catalog_synced_at ON forge_repos", retry: true},
		{name: "security write", write: "INSERT ON forge_repo_security_scans", scan: security.ScanResult{Status: security.StatusOK}, retry: true},
		{name: "release denied"},
		{name: "labels unavailable", retry: true},
		{name: "security offline", scan: security.ScanResult{Status: security.StatusError, Err: errors.New("offline")}, retry: true},
		{name: "security budget", scan: security.ScanResult{Status: security.StatusError, Err: platform.ErrSyncBudgetExhausted}, retry: true},
		{name: "security denied", scan: security.ScanResult{Status: security.StatusPermissionDenied}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			server := orgServer(t, func(orgRequest) string { return "" })
			client := &labelCatalogTestClient{mockClient: &mockClient{}}
			s := orgTestRepos(t, 101, server.URL, client)
			repo := s.TrackedRepos()[90]
			result := tc.scan
			if tc.write != "" {
				_, err := s.db.WriteDB().ExecContext(ctx, "CREATE TRIGGER reject_write BEFORE "+tc.write+" BEGIN SELECT RAISE(ABORT, 'reject write'); END")
				require.NoError(t, err)
			}
			switch tc.name {
			case "lookup":
				client.getRepositoryFn = func(context.Context, string, string) (*gh.Repository, error) { return nil, mockNotFound() }
			case "list":
				client.listOpenPRsFn = func(context.Context, string, string) ([]*gh.PullRequest, error) { return nil, errors.New("offline") }
			case "release denied":
				client.listReleasesErr = &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden}, Message: "Resource not accessible"}
			case "labels unavailable":
				client.listRepoLabelsFn = func(context.Context, string, string) ([]*gh.Label, error) {
					return nil, errors.New("labels unavailable")
				}
			}
			if result.Status != "" {
				require.NoError(t, s.RegisterSecurityScanner(security.FuncScanner{
					Desc:   security.Descriptor{ID: "alerts", Name: "Alerts", Kind: platform.SecurityAlertKindDependency, Source: security.SourceProvider},
					ScanFn: func(context.Context, security.Target) security.ScanResult { return result },
				}))
			}
			err := s.syncRepo(ctx, repo)
			if tc.name == "lookup" || tc.name == "list" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			client.getRepositoryFn = nil
			client.listOpenPRsFn = nil
			if tc.write != "" {
				_, err := s.db.WriteDB().ExecContext(ctx, "DROP TRIGGER reject_write")
				require.NoError(t, err)
			}
			client.listRepoLabelsFn = nil
			result = security.ScanResult{Status: security.StatusOK}
			if tc.retry {
				require.Equal(t, []string{repo.Name}, orgRun(t, s))
			}
			require.Empty(t, orgRun(t, s))
		})
	}
}

func TestOrgChangesBoundarySecond(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute + 500*time.Millisecond)
	server := orgServer(t, func(req orgRequest) string {
		if req.Variables.Query != "" {
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"updatedAt":%q,"repository":{"databaseId":%d}}]}}`, at.Add(-5*time.Minute).Format(time.RFC3339), testRepoID("acme", "repo000"))
		}
		return fmt.Sprintf(`{"repositoryOwner":{"repositories":{"nodes":[{"databaseId":%d,"pushedAt":%q}]}}}`, testRepoID("acme", "repo001"), at.Add(-time.Hour-5*time.Minute).Format(time.RFC3339))
	})
	s := orgTestRepos(t, 101, server.URL, &mockClient{})
	ctx := t.Context()
	_, err := s.db.WriteDB().ExecContext(ctx, "UPDATE forge_repos SET last_sync_completed_at=?", at)
	require.NoError(t, err)
	require.NoError(t, s.db.UpdateRepoSyncStarted(ctx, s.TrackedRepos()[0].RepoID, at))
	require.ElementsMatch(t, []string{"repo000", "repo001"}, orgRun(t, s))
}

func TestOrgChangesPushRetry(t *testing.T) {
	f := setupSyncBranchActivityFixture(t, "main")
	t.Cleanup(f.Syncer.Stop)
	syncActivityCommitAndPush(t, f.Work, "first", "first", "first", "main")
	now := time.Now().UTC().Truncate(time.Second)
	var pushed atomic.Bool
	server := orgServer(t, func(req orgRequest) string {
		if req.Variables.Owner != "" && pushed.Load() {
			return fmt.Sprintf(`{"repositoryOwner":{"repositories":{"nodes":[{"databaseId":%d,"pushedAt":%q}]}}}`, testRepoID("acme", "repo090"), now.Add(-2*time.Minute).Format(time.RFC3339))
		}
		return ""
	})
	client := &mockClient{getRepositoryFn: func(_ context.Context, owner, name string) (*gh.Repository, error) {
		return &gh.Repository{ID: new(testRepoID(owner, name)), Owner: &gh.User{Login: &owner}, Name: &name, CloneURL: &f.Remote, DefaultBranch: new("main")}, nil
	}}
	s := orgTestRepos(t, 101, server.URL, client)
	s.clones = gitclone.New(t.TempDir(), nil)
	t.Cleanup(s.clones.Wait)
	repo := s.TrackedRepos()[90]
	ctx := t.Context()
	require.NoError(t, s.syncRepo(ctx, repo))
	_, err := s.db.WriteDB().ExecContext(ctx, "UPDATE forge_repos SET last_sync_started_at=?,last_sync_completed_at=?", now.Add(-4*time.Minute), now.Add(-4*time.Minute))
	require.NoError(t, err)
	sha := syncActivityCommitAndPush(t, f.Work, "next", "next", "next", "main")
	pushed.Store(true)
	require.NoError(t, os.Rename(f.Remote, f.Remote+".offline"))
	require.Equal(t, []string{repo.Name}, orgRun(t, s))
	pushed.Store(false)
	require.NoError(t, os.Rename(f.Remote+".offline", f.Remote))
	_, err = s.db.WriteDB().ExecContext(ctx, "CREATE TRIGGER reject_write BEFORE INSERT ON forge_branch_tips BEGIN SELECT RAISE(ABORT, 'reject write'); END")
	require.NoError(t, err)
	require.Equal(t, []string{repo.Name}, orgRun(t, s))
	_, err = s.db.WriteDB().ExecContext(ctx, "DROP TRIGGER reject_write")
	require.NoError(t, err)
	require.Equal(t, []string{repo.Name}, orgRun(t, s))
	tip, err := s.db.GetBranchTip(ctx, repo.RepoID, "main")
	require.NoError(t, err)
	require.NotNil(t, tip)
	require.Equal(t, sha, tip.TipSHA)
}

func TestOrgChangesSameUserDifferentTokens(t *testing.T) {
	now := time.Now().UTC()
	narrow := orgServer(t, func(orgRequest) string { return "" })
	owner := orgServer(t, func(req orgRequest) string {
		if req.Variables.Query == "" {
			return ""
		}
		return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"repository":{"databaseId":%d},"updatedAt":%q}]}}`, testRepoID("acme", "repo090"), now.Format(time.RFC3339))
	})
	client := &mockClient{}
	s := orgTestRepos(t, 101, narrow.URL, client)
	// Keep the daily sweep from finding the edit by accident.
	_, err := s.db.WriteDB().ExecContext(t.Context(), "UPDATE forge_repos SET last_sync_started_at = ?", now.Add(-4*time.Minute))
	require.NoError(t, err)
	identity := IdentityKey{Host: "github.com", Principal: "user:123"}
	route := func(name, credential string, server *httptest.Server) *Route {
		return &Route{
			Key:           RouteKey{Host: identity.Host, Owner: "acme", Name: name},
			CredentialKey: credential, ReadIdentity: identity, Client: client,
			Fetcher: NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, server.Client()), nil),
		}
	}
	router, err := NewHostRouter(identity.Host, route("repo000", "single", narrow), route("", "owner", owner))
	require.NoError(t, err)
	s.SetGitHubRouters(map[string]*HostRouter{identity.Host: router})
	require.Equal(t, []string{"repo090"}, orgRun(t, s))
}

func TestOrgChangesDuringSlowRead(t *testing.T) {
	for _, read := range []string{"search", "repository"} {
		t.Run(read, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now().UTC()
				name := "repo090"
				first := true
				server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
					if req.Variables.Query == "" {
						return ""
					}
					if first {
						time.Sleep(6 * time.Minute)
						return ""
					}
					assert.Contains(t, req.Variables.Query, start.Add(-time.Hour-5*time.Minute).Format(time.RFC3339))
					return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"updatedAt":%q,"repository":{"databaseId":%d}}]}}`, start.Add(time.Minute).Format(time.RFC3339), testRepoID("acme", name))
				}))
				client := &mockClient{}
				s := orgTestRepos(t, 101, server.URL, client)
				if read == "search" {
					require.Empty(t, orgRun(t, s))
				} else {
					name = "repo000"
					client.listOpenPRsFn = func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
						if name == "repo000" {
							time.Sleep(2 * time.Hour)
						}
						return nil, nil
					}
					for _, repo := range s.TrackedRepos() {
						require.NoError(t, s.syncRepo(t.Context(), repo))
					}
					client.listOpenPRsFn = nil
				}
				first = false
				require.Equal(t, []string{name}, orgRun(t, s))
			})
		})
	}
}

// One repo awaiting a retry must not widen the organization-wide search.
func TestOrgChangesOwedRepoDoesNotWidenSearch(t *testing.T) {
	var since atomic.Value
	server := orgServer(t, func(req orgRequest) string {
		if _, tail, ok := strings.Cut(req.Variables.Query, "updated:>="); ok {
			since.Store(strings.Fields(tail)[0])
		}
		return ""
	})
	s := orgTestRepos(t, 101, server.URL, &mockClient{})
	s.updateHosts(func(state *providerHostState) {
		state.budgets = map[string]*SyncBudget{"github.com": NewSyncBudget(2500)}
	})
	completed := time.Now().UTC().Add(-30 * time.Minute).Truncate(time.Second)
	require.NoError(t, s.db.UpdateRepoSyncCompleted(t.Context(), s.TrackedRepos()[1].RepoID, completed, ""))
	id := s.TrackedRepos()[0].RepoID
	require.NoError(t, s.db.UpdateRepoSyncCompleted(t.Context(), id, completed.Add(-72*time.Hour), ""))
	require.NoError(t, s.db.UpdateRepoSyncStarted(t.Context(), id, time.Now().Add(-time.Minute)))
	orgRun(t, s)
	at, err := time.Parse(time.RFC3339, since.Load().(string))
	require.NoError(t, err)
	require.Equal(t, completed.Add(-s.interval-time.Hour), at)
}

var repoAliases = regexp.MustCompile(`(r[0-9]+):repository\(owner:"acme",name:"(repo[0-9]+)"`)

func repoAnswers(req orgRequest, edit func(int, map[string]any)) string {
	data := map[string]any{}
	for _, match := range repoAliases.FindAllStringSubmatch(req.Query, -1) {
		name := match[2]
		n, _ := strconv.Atoi(name[4:])
		row := map[string]any{"databaseId": testRepoID("acme", name), "nameWithOwner": "acme/" + name, "isArchived": false, "issues": map[string]int{"totalCount": 0}, "pullRequests": map[string]int{"totalCount": 0}, "latestRelease": nil}
		if strings.Contains(req.Query, "visibility") {
			row["visibility"] = "PUBLIC"
		}
		if edit != nil {
			edit(n, row)
		}
		data[match[1]] = row
	}
	b, _ := json.Marshal(data)
	return string(b)
}

func TestOrgChangesByName(t *testing.T) {
	ctx := t.Context()
	at := time.Now().UTC().Add(-time.Hour)
	server := orgServer(t, func(req orgRequest) string {
		if !strings.Contains(req.Query, "fragment summary") {
			return ""
		}
		return repoAnswers(req, func(i int, row map[string]any) {
			switch i {
			case 0:
				row["nameWithOwner"] = "acme/renamed"
			case 1:
				row["databaseId"] = 1
			case 2:
				row["isArchived"] = true
			case 3:
				row["latestRelease"] = map[string]string{"tagName": "v2", "publishedAt": at.Format(time.RFC3339)}
			case 4:
				row["pullRequests"] = map[string]int{"totalCount": 1}
			}
		})
	})
	client := &mockClient{getIssueFn: func(context.Context, string, string, int) (*gh.Issue, error) { return nil, mockNotFound() }}
	s := orgTestRepos(t, 101, server.URL, client)
	repos := s.TrackedRepos()
	repos[7].Archived = true
	s.SetRepos(repos)
	require.NoError(t, s.db.UpsertRepoOverview(ctx, repos[3].RepoID, db.RepoOverview{}))
	require.NoError(t, s.db.UpsertRepoOverview(ctx, repos[5].RepoID, db.RepoOverview{LatestRelease: &db.RepoRelease{TagName: "gone", PublishedAt: &at}}))
	issue, err := NormalizeIssue(repos[6].RepoID, buildOpenIssue(1, at))
	require.NoError(t, err)
	_, err = s.db.UpsertIssue(ctx, issue)
	require.NoError(t, err)
	require.NoError(t, s.db.UpdateRepoIssueSyncTimes(ctx, repos[6].RepoID, at, &at))
	s.interval = 6 * time.Hour
	s.updateHosts(func(h *providerHostState) { h.budgets = map[string]*SyncBudget{"github.com": NewSyncBudget(100)} })
	s.SetClock(func() time.Time { return time.Now().Add(18 * time.Hour) })
	// Check the formerly archived repository by ID after the listing.
	require.ElementsMatch(t, []string{"repo000", "repo001", "repo002", "repo003", "repo004", "repo005", "repo006"}, orgRun(t, s))
	row, err := s.db.GetRepoByID(ctx, repos[7].RepoID)
	require.NoError(t, err)
	require.True(t, row.LastSyncStartedAt.After(*row.LastSyncCompletedAt))
}

func TestOrgChangesPartialChecks(t *testing.T) {
	for _, mode := range []string{"entry", "no path", "persistent"} {
		t.Run(mode, func(t *testing.T) {
			var calls [][]string
			server := orgServer(t, func(req orgRequest) string {
				if !strings.Contains(req.Query, "fragment summary") {
					return ""
				}
				var names, problems, missing []string
				for _, m := range repoAliases.FindAllStringSubmatch(req.Query, -1) {
					names = append(names, m[2])
					if mode == "persistent" {
						missing = append(missing, fmt.Sprintf(`%q:null`, m[1]))
						problems = append(problems, fmt.Sprintf(`{"type":"FORBIDDEN","path":[%q],"message":"unavailable"}`, m[1]))
					}
				}
				calls = append(calls, names)
				if mode == "persistent" {
					return "{" + strings.Join(missing, ",") + `},"errors":[` + strings.Join(problems, ",") + "]"
				}
				if len(calls) > 1 {
					return ""
				}
				if mode == "entry" {
					return repoAnswers(req, nil) + `,"errors":[{"type":"NOT_FOUND","path":["r1"]},{"type":"FORBIDDEN","path":["r2","issues"]}]`
				}
				return repoAnswers(req, nil) + `,"errors":[{"message":"unavailable"}]`
			})
			s := orgTestRepos(t, 101, server.URL, &mockClient{})
			s.SetParallelism(1)
			s.updateHosts(func(h *providerHostState) { h.budgets = map[string]*SyncBudget{"github.com": NewSyncBudget(2500)} })
			s.interval = 6 * time.Hour
			if mode == "persistent" {
				s.interval = 5 * time.Minute
			}
			got := orgRun(t, s)
			switch mode {
			case "entry":
				require.Equal(t, []string{"repo000"}, got)
				require.Len(t, calls, 3)
				orgRun(t, s)
				require.Len(t, calls, 4)
				require.Equal(t, []string{"repo001"}, calls[3])
			case "no path":
				require.Empty(t, got)
				require.Len(t, calls, 3)
				orgRun(t, s)
				require.Len(t, calls, 4)
				require.Equal(t, calls[0], calls[3])
			default:
				require.Empty(t, got)
				next := NewSyncer(map[string]Client{"github.com": &mockClient{}}, s.db, nil, s.TrackedRepos(), s.interval, nil, nil)
				t.Cleanup(next.Stop)
				next.SetFetchers(s.hosts().fetchers)
				orgRun(t, next)
				orgRun(t, next)
				require.Len(t, calls, 3)
				require.Equal(t, "repo050", calls[1][0])
				require.Equal(t, "repo100", calls[2][0])
			}
		})
	}
}

func TestOrgChangesArchivedPrivacy(t *testing.T) {
	server := orgServer(t, func(req orgRequest) string {
		if !strings.Contains(req.Query, "fragment summary") {
			return ""
		}
		return repoAnswers(req, func(i int, row map[string]any) {
			row["isArchived"] = true
			if _, ok := row["visibility"]; ok && i == 0 {
				row["visibility"] = "PRIVATE"
			}
		})
	})
	client := &mockClient{getRepositoryFn: func(_ context.Context, owner, name string) (*gh.Repository, error) {
		assert.Equal(t, "repo000", name)
		return &gh.Repository{ID: new(testRepoID(owner, name)), Owner: &gh.User{Login: &owner}, Name: &name, Archived: new(true), Visibility: new("private")}, nil
	}}
	s := orgTestRepos(t, 101, server.URL, client)
	repos := s.TrackedRepos()
	for i := range repos {
		repos[i].Archived = true
	}
	s.SetRepos(repos)
	s.interval = 6 * time.Hour
	orgRun(t, s)
	row, err := s.db.GetRepoByID(t.Context(), repos[0].RepoID)
	require.NoError(t, err)
	require.NotNil(t, row.Private)
	require.True(t, *row.Private)
}

func TestOrgChangesArchiveOnly(t *testing.T) {
	ctx := t.Context()
	var lists, reads, checks atomic.Int32
	var closed atomic.Bool
	now := time.Now().UTC()
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Query, "fragment summary") {
			checks.Add(1)
			return repoAnswers(req, func(i int, row map[string]any) {
				row["isArchived"] = true
				if i == 0 && !closed.Load() {
					row["issues"] = map[string]int{"totalCount": 1}
				}
			})
		}
		if strings.Contains(req.Variables.Query, "is:open") && strings.Contains(req.Variables.Query, "repo000 ") {
			if lists.Add(1) == 1 {
				return `null,"errors":[{"message":"unavailable"}]`
			}
			if !closed.Load() {
				return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[%s]}}`, openNode("Issue", "repo000", 1, now))
			}
		}
		return ""
	})
	client := &mockClient{getRepositoryFn: func(_ context.Context, o, n string) (*gh.Repository, error) {
		return &gh.Repository{ID: new(testRepoID(o, n)), Owner: &gh.User{Login: &o}, Name: &n, Archived: new(true)}, nil
	}, getIssueFn: func(context.Context, string, string, int) (*gh.Issue, error) {
		if reads.Add(1) == 1 {
			return nil, platform.ErrSyncBudgetExhausted
		}
		issue := buildOpenIssue(1, now)
		if closed.Load() {
			issue.State = new("closed")
			issue.ClosedAt = makeTimestamp(now)
		}
		return issue, nil
	}}
	s := newOrgRepos(t, 101, server.URL, client)
	repos := s.TrackedRepos()
	for i := range repos {
		repos[i].Archived = true
	}
	s.SetRepos(repos)
	s.updateHosts(func(h *providerHostState) {
		h.rateTrackers = map[string]*RateTracker{"github.com": NewRateTracker(s.db, "github.com", "host", "core")}
	})
	id := repos[0].RepoID
	// The initial identity read omitted privacy. The batch reports it
	// without needing another listing or another read of the open issue.
	_, err := s.db.WriteDB().ExecContext(ctx, "UPDATE forge_repos SET is_private=NULL WHERE id=?", id)
	require.NoError(t, err)
	stored, err := NormalizeIssue(id, buildOpenIssue(1, now))
	require.NoError(t, err)
	_, err = s.db.UpsertIssue(ctx, stored)
	require.NoError(t, err)
	s.RunOnce(ctx)
	require.NotEmpty(t, s.nextSyncAfter)
	require.EqualValues(t, 1, reads.Load())
	row, err := s.db.GetRepoByID(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, row.LastSyncStartedAt)
	require.Nil(t, row.LastSyncCompletedAt)
	orgRun(t, s)
	require.EqualValues(t, 2, reads.Load())
	orgRun(t, s)
	require.Positive(t, checks.Load())
	require.EqualValues(t, 2, lists.Load())
	require.EqualValues(t, 2, reads.Load())
	row, err = s.db.GetRepoByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, new(false), row.Private)
	closed.Store(true)
	s.interval = 6 * time.Hour
	s.SetClock(func() time.Time { return now.Add(13 * time.Hour) })
	orgRun(t, s)
	issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, id, 1)
	require.NoError(t, err)
	require.Equal(t, "closed", issue.State)
}

func TestOrgChangesQuietChecks(t *testing.T) {
	t.Run("starred issue and watched pull request", func(t *testing.T) {
		h := newDrainFreshnessHarness(t)
		require.NoError(t, h.syncer.db.SetStarred(t.Context(), "issue", h.repoID, 8))
		h.syncer.SetWatchedMRs([]WatchedMR{{Owner: "acme", Name: "app", Number: 7}})
		repos := h.syncer.TrackedRepos()
		drain := func() {
			h.syncer.drainDetailQueue(WithSyncBudget(t.Context()), map[string]bool{h.bucket: true}, repos, repos...)
		}
		drain()
		require.Zero(t, h.gql.probedPRs.Load())
		require.Zero(t, h.client.issue.conditionalCalls.Load())
		require.NoError(t, h.syncer.db.UpdateMRDetailFetchedByRepoID(t.Context(), h.repoID, 7, true))
		drain()
		require.NotZero(t, h.gql.probedPRs.Load())
	})

	const spare = "read an old unfetched issue with spare quota"
	for _, mode := range []string{"old", "pending", spare, "comment", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			h := newDrainFreshnessHarness(t)
			budget := NewSyncBudget(10000)
			budget.now = func() time.Time { return budget.windowStart }
			h.syncer.updateHosts(func(state *providerHostState) { state.budgets = map[string]*SyncBudget{h.bucket: budget} })
			now := time.Now().UTC()
			old := now.Add(-48 * time.Hour)
			lastRead := old
			if mode == "pending" || mode == spare {
				lastRead = now.Add(-time.Hour)
			}
			_, err := h.syncer.db.WriteDB().ExecContext(t.Context(), "UPDATE forge_merge_requests SET ci_had_pending=?,updated_at=?,detail_fetched_at=?", mode == "pending", old, lastRead)
			require.NoError(t, err)
			if mode != spare {
				_, ok := budget.TrySpendEssential(budget.spare())
				require.True(t, ok)
			}
			var unconditional atomic.Bool
			h.client.getIssueFn = func(_ context.Context, _, _ string, number int) (*gh.Issue, error) {
				unconditional.Store(true)
				issue := buildOpenIssue(number, now)
				issue.ID = new(int64(number))
				return issue, nil
			}
			updated := old
			var fetched *time.Time
			if mode == "comment" || mode == "truncated" {
				updated = now
			}
			if mode == "comment" {
				fetched = &old
			}
			_, err = h.syncer.db.WriteDB().ExecContext(t.Context(), "UPDATE forge_issues SET updated_at=?,detail_fetched_at=?", updated, fetched)
			require.NoError(t, err)
			repos := h.syncer.TrackedRepos()
			h.syncer.drainDetailQueue(WithSyncBudget(t.Context()), map[string]bool{h.bucket: true}, repos, repos...)
			require.Zero(t, h.gql.probedPRs.Load())
			require.Zero(t, h.client.conditionalCalls.Load())
			require.Equal(t, mode == "comment", h.client.issue.conditionalCalls.Load() > 0)
			require.Equal(t, mode == "truncated" || mode == spare, unconditional.Load())
			if mode == spare {
				issue, err := h.syncer.db.GetIssueByRepoIDAndNumber(t.Context(), h.repoID, 8)
				require.NoError(t, err)
				require.NotNil(t, issue.DetailFetchedAt)
			}
		})
	}
}

func TestOrgChangesSharedBudget(t *testing.T) {
	for _, tc := range []struct {
		name, host, owner string
		want              []string
	}{
		{"two owners sharing a quota", "github.com", "other", []string{"github.com"}},
		{"search unavailable on separate hosts", "gh.example.org", "acme", []string{"github.com", "gh.example.org"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			separate := tc.host != "github.com"
			setup := newOrgRepos
			if separate {
				setup = orgTestRepos
			}
			s := setup(t, 101, "", &mockClient{})
			repos := s.TrackedRepos()
			for _, repo := range repos {
				identity := verifiedGitHubRepoIdentity(tc.host, tc.owner, repo.Name)
				id, err := reposeed.Seed(t.Context(), s.db, identity)
				require.NoError(t, err)
				if separate {
					require.NoError(t, s.db.UpdateRepoSyncCompleted(t.Context(), id, time.Now().UTC().Add(-time.Minute), ""))
				}
				repo.PlatformHost, repo.Owner, repo.RepoID, repo.Key = tc.host, tc.owner, id, identity.Key
				repos = append(repos, repo)
			}
			budgets := testBudget(2500)
			if separate {
				budgets[tc.host] = NewSyncBudget(2500)
			}
			for _, budget := range budgets {
				budget.now = func() time.Time { return budget.windowStart }
				budget.Spend(budget.spare() - 14)
			}
			s.updateHosts(func(h *providerHostState) { h.budgets = budgets })
			read, _, _, _, err := s.splitUnchanged(t.Context(), countGitHubRepos(repos), repos, nil, nil, func(string, RepoRef) bool { return true })
			if separate {
				require.ErrorContains(t, err, "GitHub GraphQL unavailable")
			} else {
				require.NoError(t, err)
			}
			var hosts []string
			for _, repo := range read {
				hosts = append(hosts, repo.PlatformHost)
			}
			require.ElementsMatch(t, tc.want, hosts)
		})
	}
}

func TestOrgChangesSearchFallback(t *testing.T) {
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Variables.Query, "updated:>=") {
			return `{"search":{"issueCount":1,"nodes":[]}}`
		}
		return ""
	})
	s := orgTestRepos(t, 101, server.URL, &mockClient{})
	repos := s.TrackedRepos()
	repos[0].Archived = true
	s.SetRepos(repos)
	budget := NewSyncBudgetWithEssentialReserve(2500)
	budget.now = func() time.Time { return budget.windowStart }
	s.updateHosts(func(h *providerHostState) { h.budgets = map[string]*SyncBudget{"github.com": budget} })
	id := s.TrackedRepos()[100].RepoID
	before, err := s.db.GetRepoByID(t.Context(), id)
	require.NoError(t, err)
	first := orgRun(t, s)
	require.Contains(t, s.Status().LastError, "0 of 1")
	require.False(t, s.TrackedRepos()[0].Archived)
	require.NotEmpty(t, first)
	require.LessOrEqual(t, len(first)*14, budget.spare()+13)
	second := orgRun(t, s)
	require.NotEmpty(t, second)
	for _, name := range second {
		require.NotContains(t, first, name)
	}
	after, err := s.db.GetRepoByID(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, before.LastSyncCompletedAt, after.LastSyncCompletedAt)
}

func TestOrgChangesKeepsRefreshedOverview(t *testing.T) {
	ctx := t.Context()
	published := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)
	server := orgServer(t, func(req orgRequest) string {
		return repoAnswers(req, func(_ int, row map[string]any) {
			row["latestRelease"] = map[string]string{"tagName": "v2", "publishedAt": published.Format(time.RFC3339)}
		})
	})
	client := &mockClient{listReleases: []*gh.RepositoryRelease{
		{TagName: "v2", TargetCommitish: "main", PublishedAt: makeTimestamp(published)},
		{TagName: "v1", PublishedAt: makeTimestamp(published.Add(-24 * time.Hour))},
	}}
	s := orgTestRepos(t, 1, server.URL, client)
	repo := s.TrackedRepos()[0]
	g, err := s.orgFetcher(ctx, repo)
	require.NoError(t, err)
	due, err := s.db.DueRepoChecks(ctx, []int64{repo.RepoID}, time.Now(), 1)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Nil(t, due[0].LatestRelease)

	// A workspace refresh finishes after the batch took its snapshot.
	s.syncRepoOverview(ctx, client, repo, repo.RepoID, false)
	before := storedOverview(t, s.db)
	require.Len(t, before.Releases, 2)
	checked, _, _ := s.checkRepoBatch(ctx, g, due, map[int64]orgCandidate{repo.RepoID: {ref: repo, row: db.Repo{Private: new(false)}}})
	require.Equal(t, []int64{repo.RepoID}, checked)
	require.Equal(t, before, storedOverview(t, s.db))
}

func TestOrgChangesUnseenReleases(t *testing.T) {
	published := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Query, "fragment summary") {
			return repoAnswers(req, func(_ int, row map[string]any) {
				row["releases"] = map[string]any{"nodes": []map[string]time.Time{
					{"publishedAt": published},
				}}
				row["latestRelease"] = map[string]string{"tagName": "v1", "name": "First release", "url": "https://example.com/v1", "publishedAt": published.Format(time.RFC3339)}
			})
		}
		return ""
	})
	s := newOrgRepos(t, 101, server.URL, &mockClient{})
	budget := NewSyncBudget(100)
	budget.now = func() time.Time { return budget.windowStart }
	budget.Spend(budget.spare())
	s.updateHosts(func(h *providerHostState) { h.budgets = map[string]*SyncBudget{"github.com": budget} })
	require.Empty(t, orgRun(t, s))
	_, err := s.db.WriteDB().ExecContext(t.Context(), "UPDATE forge_repos SET issues_full_read_at=NULL")
	require.NoError(t, err)
	require.Empty(t, orgRun(t, s))
	summaries, err := s.db.ListRepoSummaries(t.Context())
	require.NoError(t, err)
	require.Len(t, summaries, 101)
	for _, summary := range summaries {
		if summary.Repo.Name != "repo000" {
			continue
		}
		require.Nil(t, summary.Repo.LastSyncStartedAt)
		release := summary.Overview.LatestRelease
		require.NotNil(t, release)
		require.Equal(t, "v1", release.TagName)
		require.Equal(t, "First release", release.Name)
		require.Equal(t, "https://example.com/v1", release.URL)
		require.Equal(t, &published, release.PublishedAt)
		require.Equal(t, []db.RepoRelease{*release}, summary.Overview.Releases)
		return
	}
	require.FailNow(t, "listed repository missing")
}

func TestOrgChangesArchivedListing(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		t.Run(strconv.FormatBool(reuse), func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Second)
			var reads atomic.Int32
			server := orgServer(t, func(req orgRequest) string {
				if strings.Contains(req.Variables.Query, "repo:acme/repo000 ") {
					name := "repo000"
					if reuse {
						name = "replacement"
					}
					return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, openNode("Issue", name, 1, now), openNode("PullRequest", name, 2, now))
				}
				return ""
			})
			client := &mockClient{getRepositoryFn: func(_ context.Context, o, n string) (*gh.Repository, error) {
				id := testRepoID(o, n)
				if reuse && n == "repo000" {
					n = "renamed"
				}
				return &gh.Repository{ID: &id, Owner: &gh.User{Login: &o}, Name: &n, Archived: new(true)}, nil
			}, getIssueFn: func(context.Context, string, string, int) (*gh.Issue, error) {
				reads.Add(1)
				return buildOpenIssue(1, now), nil
			}}
			s := newOrgRepos(t, 101, server.URL, client)
			repos := s.TrackedRepos()
			repos[0].Archived = true
			s.SetRepos(repos)
			id := repos[0].RepoID
			orgRun(t, s)
			row, err := s.db.GetRepoByID(t.Context(), repos[0].RepoID)
			require.NoError(t, err)
			if reuse {
				require.Equal(t, "renamed", row.Name)
				require.Nil(t, row.LastSyncCompletedAt)
			} else {
				require.NotNil(t, row.LastSyncCompletedAt)
				require.Zero(t, reads.Load())
				issue, err := s.db.GetIssueByRepoIDAndNumber(t.Context(), id, 1)
				require.NoError(t, err)
				pr, err := s.db.GetMergeRequestByRepoIDAndNumber(t.Context(), id, 2)
				require.NoError(t, err)
				assert.Equal(t, "open", issue.State)
				assert.Equal(t, db.MergeRequestStateOpen, pr.State)
			}
		})
	}
}

func TestOrgChangesCommentAfterPendingChecks(t *testing.T) {
	ctx := t.Context()
	budget := NewSyncBudgetWithEssentialReserve(2500)
	now := budget.windowStart.Add(40 * time.Minute)
	budget.now = func() time.Time { return now }
	// Discovery is below pace after 40 minutes. Pending checks must leave
	// room for comments when a burst of changes arrives next pass.
	_, ok := budget.TrySpendEssential(1350)
	require.True(t, ok)
	old := time.Now().UTC().Add(-48 * time.Hour)
	updated := time.Now().UTC()
	server := orgServer(t, func(req orgRequest) string {
		if strings.Contains(req.Query, "fragment summary") {
			return repoAnswers(req, func(i int, row map[string]any) {
				if i < 40 {
					row["pullRequests"] = map[string]int{"totalCount": 1}
				}
			})
		}
		if req.Variables.Query != "" {
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"repository":{"databaseId":%d},"updatedAt":%q}]}}`, testRepoID("acme", "repo090"), updated.Format(time.RFC3339))
		}
		if strings.Contains(req.Query, "PUSHED_AT") {
			return ""
		}
		return `null,"errors":[{"message":"bulk read unavailable"}]`
	})
	var comments atomic.Int32
	client := &mockClient{
		budget: budget, getPullRequestFn: func(_ context.Context, _, _ string, n int) (*gh.PullRequest, error) { return buildOpenPR(n, old), nil },
		openIssues: []*gh.Issue{buildOpenIssue(1, updated)}, listIssueCommentsFn: func(_ context.Context, _, name string, _ int) ([]*gh.IssueComment, error) {
			if !budget.CanSpend(1) {
				return nil, platform.ErrSyncBudgetExhausted
			}
			if name == "repo090" {
				comments.Add(1)
			}
			return nil, nil
		},
	}
	s := orgTestRepos(t, 101, "", client)
	s.updateHosts(func(h *providerHostState) { h.budgets = map[string]*SyncBudget{"github.com": budget} })
	repos := s.TrackedRepos()
	for _, r := range repos[:40] {
		pr, err := NormalizePR(r.RepoID, buildOpenPR(1, old))
		require.NoError(t, err)
		pr.CIHadPending = true
		_, err = s.db.UpsertMergeRequest(ctx, pr)
		require.NoError(t, err)
	}
	s.drainDetailQueue(WithSyncBudget(ctx), map[string]bool{"github.com": true}, repos, repos...)
	g := NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, http.DefaultClient), nil)
	g.httpClient, g.endpoint = http.DefaultClient, server.URL
	s.SetFetchers(map[string]*GraphQLFetcher{"github.com": g})
	now = now.Add(s.interval)
	_, ok = budget.TrySpendEssential(800)
	require.True(t, ok)
	orgRun(t, s)
	require.EqualValues(t, 1, comments.Load())
}

func TestOrgChangesRotatePendingChecks(t *testing.T) {
	ctx := t.Context()
	budget := NewSyncBudget(1000)
	budget.now = func() time.Time { return budget.windowStart.Add(30 * time.Minute) }
	var reads []int
	now := time.Now().UTC()
	updated := func(n int) time.Time { return now.Add(-48*time.Hour - time.Duration(n)*time.Hour) }
	client := &mockClient{budget: budget, getPullRequestFn: func(_ context.Context, _, _ string, n int) (*gh.PullRequest, error) {
		reads = append(reads, n)
		if n == 2 {
			return nil, errors.New("read failed")
		}
		return buildOpenPR(n, updated(n)), nil
	}}
	s := orgTestRepos(t, 1, "", client)
	s.updateHosts(func(h *providerHostState) { h.budgets = map[string]*SyncBudget{"github.com": budget} })
	repos := s.TrackedRepos()
	for _, n := range []int{1, 2} {
		pr, err := NormalizePR(repos[0].RepoID, buildOpenPR(n, updated(n)))
		require.NoError(t, err)
		fetched := now.Add(-time.Duration(n) * time.Hour)
		pr.DetailFetchedAt, pr.CIHadPending = &fetched, true
		_, err = s.db.UpsertMergeRequest(ctx, pr)
		require.NoError(t, err)
	}
	// PR 1 has the newer edit, but PR 2 has waited longer for a check.
	failed := s.drainDetailQueue(WithSyncBudget(ctx), map[string]bool{"github.com": true}, repos, repos...)
	require.Equal(t, []int{2, 1}, reads)
	require.NotEmpty(t, failed)
}

func TestOrgChangesBackport(t *testing.T) {
	published := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)
	backport := published.Add(23 * time.Hour)
	server := orgServer(t, func(req orgRequest) string {
		if !strings.Contains(req.Query, "fragment summary") {
			return ""
		}
		return repoAnswers(req, func(i int, row map[string]any) {
			if i != 0 {
				return
			}
			row["latestRelease"] = map[string]string{"tagName": "v2", "publishedAt": published.Format(time.RFC3339)}
			if strings.Contains(req.Query, "releases(") {
				row["releases"] = map[string]any{"nodes": []map[string]time.Time{{"publishedAt": backport}, {"publishedAt": published}}}
			}
		})
	})
	client := &mockClient{
		latestRelease: &gh.RepositoryRelease{TagName: "v2", PublishedAt: makeTimestamp(published)},
		listReleases:  []*gh.RepositoryRelease{{TagName: "v1.1", PublishedAt: makeTimestamp(backport)}, {TagName: "v2", PublishedAt: makeTimestamp(published)}},
	}
	s := orgTestRepos(t, 101, server.URL, client)
	repo := s.TrackedRepos()[0]
	latest := db.RepoRelease{TagName: "v2", PublishedAt: &published}
	require.NoError(t, s.db.UpsertRepoOverview(t.Context(), repo.RepoID, db.RepoOverview{LatestRelease: &latest, Releases: []db.RepoRelease{latest}}))
	require.Equal(t, []string{repo.Name}, orgRun(t, s))
	_, err := s.db.WriteDB().ExecContext(t.Context(), "UPDATE forge_repos SET issues_full_read_at=NULL")
	require.NoError(t, err)
	require.Empty(t, orgRun(t, s))
}
