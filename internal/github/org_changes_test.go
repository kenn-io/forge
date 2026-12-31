package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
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
	s := NewSyncer(map[string]Client{"github.com": client}, d, nil, repos, 5*time.Minute, nil, nil)
	t.Cleanup(s.Stop)
	if serverURL != "" {
		s.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(serverURL, http.DefaultClient), nil)})
	}
	return s
}

type orgRequest struct {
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
		name string
		n    int
		away time.Duration
	}{
		{"small owner", 100, 0},
		{"large owner", 101, 0},
		{"week away", 101, 7 * 24 * time.Hour},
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
			s.SetClock(func() time.Time { return time.Now().Add(tc.away) })
			got := orgRun(t, s)
			if tc.n == 101 && tc.away == 0 {
				require.Empty(t, got)
				require.Equal(t, int32(1), searches.Load())
				require.Empty(t, s.Status().LastError)
				return
			}
			require.Len(t, got, tc.n)
			require.Zero(t, searches.Load())
		})
	}
}

func TestOrgChangesSearchWindows(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	node := func(id int, at time.Time) string {
		return fmt.Sprintf(`{"repository":{"databaseId":%d},"updatedAt":%q}`, id, at.Format(time.RFC3339))
	}
	for _, stuck := range []bool{false, true} {
		t.Run(strconv.FormatBool(stuck), func(t *testing.T) {
			var pages atomic.Int32
			server := orgServer(t, func(req orgRequest) string {
				if req.Variables.Query == "" {
					if req.Variables.Cursor == "" {
						return `{"repositoryOwner":{"repositories":{"nodes":[{"databaseId":3,"pushedAt":null}],"pageInfo":{"hasNextPage":true,"endCursor":"next"}}}}`
					}
					return fmt.Sprintf(`{"repositoryOwner":{"repositories":{"nodes":[{"databaseId":4,"pushedAt":%q},{"databaseId":5,"pushedAt":%q}],"pageInfo":{"hasNextPage":true}}}}`, now.Format(time.RFC3339), now.Add(-2*time.Hour).Format(time.RFC3339))
				}
				page := pages.Add(1)
				boundary := now.Add(-time.Minute)
				if strings.Contains(req.Variables.Query, "..") && !stuck {
					assert.Contains(t, req.Variables.Query, ".."+boundary.Format(time.RFC3339)+" sort:")
					return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, node(1, boundary), node(2, boundary))
				}
				row := node(1, now)
				last := row
				if page == 10 && !stuck {
					last = node(1, boundary)
				}
				return fmt.Sprintf(`{"search":{"issueCount":1001,"nodes":[%s],"pageInfo":{"hasNextPage":%t,"endCursor":"%d"}}}`, strings.Repeat(row+",", 99)+last, page%10 != 0, page)
			})
			g := NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, server.Client()), nil)
			changes, err := g.fetchOrgChanges(t.Context(), "acme", now.Add(-time.Hour))
			if stuck {
				require.ErrorContains(t, err, "did not advance")
				return
			}
			require.NoError(t, err)
			require.Equal(t, map[int64]time.Time{1: now, 2: now.Add(-time.Minute), 4: now}, changes)
			require.Equal(t, int32(11), pages.Load())
		})
	}
}

func TestOrgChangesRetry(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second).Add(4 * time.Minute)
	var pass atomic.Int32
	server := orgServer(t, func(req orgRequest) string {
		if req.Variables.Query == "" {
			return ""
		}
		switch pass.Load() {
		case 0:
			return `{"search":{"issueCount":1,"nodes":[null]}}`
		case 1:
			return `null,"errors":[{"message":"unavailable"}]`
		case 2:
			return ""
		case 3:
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"repository":{"databaseId":%d},"updatedAt":%q}]}}`, testRepoID("acme", "repo090"), now.Add(-2*time.Minute).Format(time.RFC3339))
		}
		return ""
	})
	client := &mockClient{listOpenPRsFn: func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
		if name == "repo090" && pass.Load() == 3 {
			return nil, errors.New("offline")
		}
		return nil, nil
	}}
	s := orgTestRepos(t, 101, server.URL, client)
	s.SetClock(func() time.Time { return now })
	repo := s.TrackedRepos()[90]
	for i := range 2 {
		pass.Store(int32(i))
		require.Len(t, orgRun(t, s), 101)
		require.Empty(t, s.Status().LastError)
	}
	pass.Store(2)
	client.getRepositoryFn = func(context.Context, string, string) (*gh.Repository, error) { return nil, mockNotFound() }
	require.Error(t, s.syncRepo(t.Context(), repo))
	client.getRepositoryFn = nil
	require.Equal(t, []string{repo.Name}, orgRun(t, s))
	require.Empty(t, s.Status().LastError)
	pass.Store(3)
	require.Equal(t, []string{repo.Name}, orgRun(t, s))
	pass.Store(4)
	restarted := NewSyncer(map[string]Client{"github.com": client}, s.db, nil, s.TrackedRepos(), s.interval, nil, nil)
	t.Cleanup(restarted.Stop)
	restarted.SetFetchers(s.hosts().fetchers)
	require.Contains(t, orgRun(t, restarted), repo.Name)
	require.NotContains(t, orgRun(t, restarted), repo.Name)
}

func TestOrgChangesDaily(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := newMemoryServer(t, orgHandler(t, func(orgRequest) string { return "" }))
		s := orgTestRepos(t, 101, server.URL, &mockClient{})
		last := map[string]time.Time{}
		for _, repo := range s.TrackedRepos() {
			last[repo.Name] = time.Now().Add(-7 * time.Hour)
		}
		for range 2 * 24 * time.Hour / s.interval {
			time.Sleep(s.interval)
			names := orgRun(t, s)
			require.Less(t, len(names), 10)
			for _, name := range names {
				last[name] = time.Now()
			}
			for name, at := range last {
				require.LessOrEqual(t, time.Since(at), 24*time.Hour, name)
			}
		}
	})
}

func TestOrgChangesQuietChecks(t *testing.T) {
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
		return &gh.Repository{ID: new(testRepoID(owner, name)), Owner: &gh.User{Login: &owner}, Name: &name, Archived: new(owner == "acme" && name != "live")}, nil
	}}
	repos := []RepoRef{
		{Owner: "acme", Name: "archived", Archived: true},
		{Owner: "small", Name: "thawed", Archived: true},
		{Owner: "acme", Name: "live"},
	}
	for i := range 99 {
		repos = append(repos, RepoRef{Owner: "acme", Name: fmt.Sprintf("frozen%d", i), Archived: true})
	}
	s := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil, repos, time.Minute, nil, nil)
	t.Cleanup(s.Stop)
	require.Equal(t, []string{"thawed", "live"}, orgRun(t, s))
	require.True(t, archived.Load())
}

func TestOrgChangesStoreRetry(t *testing.T) {
	ctx := t.Context()
	server := orgServer(t, func(orgRequest) string { return "" })
	f := setupSyncBranchActivityFixture(t, "main")
	t.Cleanup(f.Syncer.Stop)
	syncActivityCommitAndPush(t, f.Work, "first", "first", "first", "main")
	client := &mockClient{getRepositoryFn: func(_ context.Context, owner, name string) (*gh.Repository, error) {
		return &gh.Repository{ID: new(testRepoID(owner, name)), Owner: &gh.User{Login: &owner}, Name: &name, CloneURL: &f.Remote, DefaultBranch: new("main")}, nil
	}}
	s := orgTestRepos(t, 101, server.URL, client)
	s.clones = gitclone.New(t.TempDir(), nil)
	t.Cleanup(s.clones.Wait)
	repos := s.TrackedRepos()[90:92]
	_, err := s.db.WriteDB().ExecContext(ctx, "CREATE TRIGGER reject_write BEFORE INSERT ON forge_branch_tips BEGIN SELECT RAISE(ABORT, 'reject write'); END")
	require.NoError(t, err)
	for _, repo := range repos {
		require.NoError(t, s.syncRepo(ctx, repo))
	}
	_, err = s.db.WriteDB().ExecContext(ctx, "DROP TRIGGER reject_write")
	require.NoError(t, err)
	// Both retries must enter the worker pool before either finishes.
	var arrived atomic.Int32
	release := make(chan struct{})
	get := client.getRepositoryFn
	client.getRepositoryFn = func(ctx context.Context, owner, name string) (*gh.Repository, error) {
		if arrived.Add(1) == 2 {
			close(release)
		}
		select {
		case <-release:
		case <-time.After(5 * time.Second):
			t.Error("Git retries ran serially")
		}
		return get(ctx, owner, name)
	}
	require.ElementsMatch(t, []string{repos[0].Name, repos[1].Name}, orgRun(t, s))
	for _, repo := range repos {
		tip, err := s.db.GetBranchTip(ctx, repo.RepoID, "main")
		require.NoError(t, err)
		require.NotNil(t, tip)
	}
}

func TestOrgChangesRepoRetry(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write string
		scan  security.ScanResult
		retry bool
	}{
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
			require.NoError(t, s.syncRepo(ctx, repo))
			if tc.write != "" {
				_, err := s.db.WriteDB().ExecContext(ctx, "DROP TRIGGER reject_write")
				require.NoError(t, err)
			}
			client.listRepoLabelsFn = nil
			result = security.ScanResult{Status: security.StatusOK}
			if tc.retry {
				require.Equal(t, []string{repo.Name}, orgRun(t, s))
				require.Equal(t, int32(2), client.calls.Load())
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
	syncActivityGitRun(t, f.Work, "tag", "v1.0.0")
	syncActivityGitRun(t, f.Work, "push", "origin", "--tags")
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
	client.listTags = []*gh.RepositoryTag{{Name: new("v1.0.0")}}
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
	assert.Equal(t, []string{repo.Name}, orgRun(t, s), "retry through the repository workers")
	require.NoError(t, os.Rename(f.Remote+".offline", f.Remote))
	orgRun(t, s)
	tip, err := s.db.GetBranchTip(ctx, repo.RepoID, "main")
	require.NoError(t, err)
	require.NotNil(t, tip)
	require.Equal(t, sha, tip.TipSHA)
	summaries, err := s.db.ListRepoSummaries(ctx)
	require.NoError(t, err)
	for _, summary := range summaries {
		if summary.Repo.ID == repo.RepoID {
			require.NotNil(t, summary.Overview.CommitsSinceRelease)
			require.Equal(t, 1, *summary.Overview.CommitsSinceRelease)
			require.Len(t, summary.Overview.CommitTimeline, 1)
			require.Equal(t, sha, summary.Overview.CommitTimeline[0].SHA)
			return
		}
	}
	t.Fatal("missing repository summary")
}

// While the second page loads, an edit can move an unseen row onto page one.
func TestOrgChangesMovedResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now().UTC()
		var nextPass bool
		server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
			if req.Variables.Query == "" {
				return ""
			}
			if nextPass {
				assert.Contains(t, req.Variables.Query, start.Add(-time.Hour-5*time.Minute).Format(time.RFC3339))
				return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"updatedAt":%q,"repository":{"databaseId":%d}}]}}`, start.Add(time.Second).Format(time.RFC3339), testRepoID("acme", "repo090"))
			}
			more := req.Variables.Cursor == ""
			if more {
				// The edit moves to page one before the next page arrives.
				time.Sleep(6 * time.Minute)
			}
			return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[{"updatedAt":%q,"repository":{"databaseId":1}}],"pageInfo":{"hasNextPage":%t,"endCursor":"second"}}}`, start.Add(-time.Hour).Format(time.RFC3339), more)
		}))
		s := orgTestRepos(t, 101, server.URL, &mockClient{})
		require.Empty(t, orgRun(t, s))
		nextPass = true
		require.Equal(t, []string{"repo090"}, orgRun(t, s))
	})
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
	synctest.Test(t, func(t *testing.T) {
		start := time.Now().UTC()
		opened := start.Add(time.Minute)
		server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
			if req.Variables.Query == "" {
				return ""
			}
			_, after, _ := strings.Cut(req.Variables.Query, "updated:>=")
			since, err := time.Parse(time.RFC3339, strings.Fields(after)[0])
			if err != nil {
				assert.Failf(t, "invalid updated cutoff", "%v", err)
				return ""
			}
			if opened.Before(since) {
				return ""
			}
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"updatedAt":%q,"repository":{"databaseId":%d}}]}}`, opened.Format(time.RFC3339), testRepoID("acme", "repo000"))
		}))
		client := &mockClient{listOpenPRsFn: func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
			if name == "repo000" {
				// The list snapshot predates a PR opened while the response is in flight.
				time.Sleep(2 * time.Hour)
			}
			return nil, nil
		}}
		s := orgTestRepos(t, 101, server.URL, client)
		for _, repo := range s.TrackedRepos() {
			require.NoError(t, s.syncRepo(t.Context(), repo))
		}
		require.Equal(t, []string{"repo000"}, orgRun(t, s))
	})
}
