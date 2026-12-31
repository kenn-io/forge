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
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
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
	s.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(serverURL, http.DefaultClient), nil)})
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
	for _, n := range []int{100, 101} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			var searches atomic.Int32
			server := orgServer(t, func(req orgRequest) string {
				if req.Variables.Query != "" {
					searches.Add(1)
				}
				return ""
			})
			s := orgTestRepos(t, n, server.URL, &mockClient{})
			got := orgRun(t, s)
			if n == 100 {
				require.Len(t, got, n)
				require.Zero(t, searches.Load())
				return
			}
			require.Equal(t, []string{"repo000"}, got)
			require.Equal(t, []string{"repo001"}, orgRun(t, s))
			require.Equal(t, int32(2), searches.Load())
			require.Empty(t, s.Status().LastError)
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
				if strings.Contains(req.Variables.Query, "..") && !stuck {
					return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, node(1, now), node(2, now.Add(-time.Minute)))
				}
				row := node(1, now)
				return fmt.Sprintf(`{"search":{"issueCount":1001,"nodes":[%s],"pageInfo":{"hasNextPage":%t,"endCursor":"%d"}}}`, strings.Repeat(row+",", 99)+row, page%10 != 0, page)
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

func TestOrgChangesAfterWeekAway(t *testing.T) {
	server := orgServer(t, func(req orgRequest) string {
		assert.Empty(t, req.Variables.Query, "a week of changes needs a direct read")
		return ""
	})
	s := orgTestRepos(t, 101, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return time.Now().Add(7 * 24 * time.Hour) })
	require.Len(t, orgRun(t, s), 101)
}

func TestOrgChangesSmallOwnerLookupFailure(t *testing.T) {
	ctx := t.Context()
	client := &mockClient{getRepositoryFn: func(context.Context, string, string) (*gh.Repository, error) { return nil, mockNotFound() }}
	s := orgTestRepos(t, 100, "", client)
	repo := s.TrackedRepos()[0]
	require.Error(t, s.syncRepo(ctx, repo))
	row, err := s.db.GetRepoByID(ctx, repo.RepoID)
	require.NoError(t, err)
	require.Empty(t, row.LastSyncError)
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
			return `{"search":{"issueCount":2,"nodes":[]}}`
		case 1:
			return `null,"errors":[{"message":"unavailable"}]`
		case 2:
			return ""
		case 3:
			assert.Contains(t, req.Variables.Query, now.Add(-5*time.Minute).Format(time.RFC3339))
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
		require.NotEmpty(t, s.Status().LastError)
	}
	pass.Store(2)
	require.NotContains(t, orgRun(t, s), repo.Name)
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
		ctx := t.Context()
		server := newMemoryServer(t, orgHandler(t, func(orgRequest) string { return "" }))
		client := &mockClient{}
		s := orgTestRepos(t, 101, server.URL, client)
		repos := s.TrackedRepos()
		now := time.Now().UTC()

		// An incremental read must not put off finding a deleted issue.
		old := now.Add(-10 * time.Hour)
		require.NoError(t, s.db.UpdateRepoIssueSyncTimes(ctx, repos[90].RepoID, old, &old))
		require.NoError(t, s.db.UpdateRepoSyncStarted(ctx, repos[90].RepoID, now))
		require.NoError(t, s.db.UpdateRepoSyncCompleted(ctx, repos[90].RepoID, now, ""))
		_, err := s.db.UpsertIssue(ctx, &db.Issue{RepoID: repos[90].RepoID, PlatformID: 1, Number: 1, State: "open", CreatedAt: old, UpdatedAt: old})
		require.NoError(t, err)
		client.getIssueFn = func(context.Context, string, string, int) (*gh.Issue, error) { return nil, mockNotFound() }
		require.Equal(t, []string{repos[90].Name}, orgRun(t, s))
		count, err := s.db.CountOpenIssuesForRepo(ctx, repos[90].RepoID)
		require.NoError(t, err)
		require.Zero(t, count)
		client.getRepositoryFn = func(_ context.Context, owner, name string) (*gh.Repository, error) {
			if name == "repo000" {
				return nil, mockNotFound()
			}
			return &gh.Repository{ID: new(testRepoID(owner, name)), Owner: &gh.User{Login: &owner}, Name: &name}, nil
		}
		seen := map[string]int{}
		for range 100 {
			time.Sleep(s.interval)
			for _, name := range orgRun(t, s) {
				seen[name]++
			}
		}
		require.Len(t, seen, 100)
		require.Equal(t, 1, seen["repo000"])
		time.Sleep(24*time.Hour - 100*s.interval)
		catchUp := orgRun(t, s)
		require.Len(t, catchUp, 88)
		require.Contains(t, catchUp, "repo090")
		require.NotContains(t, catchUp, "repo000")
		time.Sleep(s.interval)
		require.Equal(t, []string{"repo000"}, orgRun(t, s))
	})
}

func TestOrgChangesQuietChecks(t *testing.T) {
	h := newDrainFreshnessHarness(t)
	repos := h.syncer.TrackedRepos()
	drain := func() {
		h.syncer.drainDetailQueue(WithSyncBudget(t.Context()), map[string]bool{h.bucket: true}, repos, repos...)
	}
	drain()
	require.Zero(t, h.gql.probes.Load())
	require.NoError(t, h.syncer.db.UpdateMRDetailFetchedByRepoID(t.Context(), h.repoID, 7, true))
	drain()
	require.NotZero(t, h.gql.probedPRs.Load())
}

func TestOrgChangesArchivedLast(t *testing.T) {
	var live atomic.Bool
	client := &mockClient{listOpenPRsFn: func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
		if name == "live" {
			live.Store(true)
		}
		return nil, nil
	}, getRepositoryFn: func(_ context.Context, owner, name string) (*gh.Repository, error) {
		if name == "archived" {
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
	client.getRepositoryFn = nil
	var got []RepoSyncResult
	s.SetOnSyncCompleted(func(results []RepoSyncResult) { got = results })
	s.runOnce(t.Context(), true, nil, repos[:1])
	require.Len(t, got, 1)
	require.Equal(t, "archived", got[0].Name)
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
	repo := s.TrackedRepos()[90]
	ctx := t.Context()
	require.NoError(t, s.syncRepo(ctx, repo))
	_, err := s.db.WriteDB().ExecContext(ctx, "UPDATE forge_repos SET last_sync_started_at=?,last_sync_completed_at=?", now.Add(-4*time.Minute), now.Add(-4*time.Minute))
	require.NoError(t, err)
	sha := syncActivityCommitAndPush(t, f.Work, "next", "next", "next", "main")
	pushed.Store(true)
	require.NoError(t, os.Rename(f.Remote, f.Remote+".offline"))
	require.Equal(t, []string{repo.Name}, orgRun(t, s))
	require.NoError(t, os.Rename(f.Remote+".offline", f.Remote))
	pushed.Store(false)
	require.Equal(t, []string{repo.Name}, orgRun(t, s))
	tip, err := s.db.GetBranchTip(ctx, repo.RepoID, "main")
	require.NoError(t, err)
	require.NotNil(t, tip)
	require.Equal(t, sha, tip.TipSHA)
	commits := syncActivityBranchCommits(t, s.db)
	var shas []string
	for _, commit := range commits {
		shas = append(shas, commit.CommitSHA)
	}
	require.Contains(t, shas, sha)
	require.Empty(t, orgRun(t, s))
}

// While the second page loads, an edit can move an unseen row onto page one.
func TestOrgChangesMovedResult(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Second)
	var nextPass atomic.Bool
	server := orgServer(t, func(req orgRequest) string {
		if req.Variables.Query == "" {
			return ""
		}
		if nextPass.Load() {
			assert.Contains(t, req.Variables.Query, start.Add(-5*time.Minute).Format(time.RFC3339))
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[{"updatedAt":%q,"repository":{"databaseId":%d}}]}}`, start.Add(time.Second).Format(time.RFC3339), testRepoID("acme", "repo090"))
		}
		more := req.Variables.Cursor == ""
		return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[{"updatedAt":%q,"repository":{"databaseId":1}}],"pageInfo":{"hasNextPage":%t,"endCursor":"second"}}}`, start.Add(-time.Hour).Format(time.RFC3339), more)
	})
	s := orgTestRepos(t, 101, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return start })
	require.Equal(t, []string{"repo000"}, orgRun(t, s))
	nextPass.Store(true)
	require.Equal(t, []string{"repo090", "repo001"}, orgRun(t, s))
}

func TestOrgChangesDisabledIssues(t *testing.T) {
	ctx := t.Context()
	s, repo := issueIndex(t, openTestDB(t), &mockClient{})
	now := time.Now().UTC()
	old := now.Add(-24 * time.Hour)
	require.NoError(t, s.db.UpdateRepoIssueSyncTimes(ctx, repo.RepoID, old, &old))
	s.SetClock(func() time.Time { return now })
	s.featureCooldowns.deferUntil(repo, platform.RepositoryFeatureIssues, now.Add(time.Hour))
	require.NoError(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false))
	through, full, err := s.db.RepoIssueSyncTimes(ctx, repo.RepoID)
	require.NoError(t, err)
	require.Equal(t, old, through)
	require.Equal(t, now, full)
}

func TestOrgChangesSameUserDifferentTokens(t *testing.T) {
	for _, known := range []bool{true, false} {
		t.Run("credentialKeys="+strconv.FormatBool(known), func(t *testing.T) {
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
				if !known {
					credential = ""
				}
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
		})
	}
}
