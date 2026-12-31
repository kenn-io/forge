package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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
)

func issueIndex(t *testing.T, d *db.DB, client Client) (*Syncer, RepoRef) {
	t.Helper()
	identity := verifiedGitHubRepoIdentity("github.com", "owner", "repo")
	id, err := reposeed.Seed(t.Context(), d, identity)
	require.NoError(t, err)
	repo := RepoRef{Owner: identity.Owner, Name: identity.Name, PlatformHost: identity.PlatformHost, Key: identity.Key, RepoID: id}
	s := NewSyncer(map[string]Client{"github.com": client}, d, nil, []RepoRef{repo}, time.Minute, nil, testBudget(10000))
	t.Cleanup(s.Stop)
	return s, repo
}

func TestChangedIssuesAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	var calls, unchanged atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/graphql"):
			fmt.Fprint(w, `{"data":{"repository":{"issue":{"timelineItems":{"nodes":[],"pageInfo":{"hasNextPage":false}}}}}}`)
		case strings.HasSuffix(r.URL.Path, "/comments"), strings.HasSuffix(r.URL.Path, "/pulls"):
			fmt.Fprint(w, "[]")
		case strings.HasSuffix(r.URL.Path, "/issues"):
			q := r.URL.Query()
			calls.Add(1)
			if q.Get("state") == "open" {
				assert.Empty(t, q.Get("since"))
				page, _ := strconv.Atoi(q.Get("page"))
				page = max(page, 1)
				if page < 3 {
					w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=%d>; rel="next"`, r.Host, r.URL.Path, page+1))
				}
				assert.NoError(t, json.NewEncoder(w).Encode([]*gh.Issue{buildOpenIssue(page, now)}))
				return
			}
			assert.Equal(t, "all", q.Get("state"))
			assert.Equal(t, "updated", q.Get("sort"))
			row := buildOpenIssue(1, now)
			switch q.Get("since") {
			case "":
			case now.Add(-time.Second).Format(time.RFC3339):
				row.Title = new("edited")
				row.UpdatedAt = makeTimestamp(now.Add(time.Minute))
			case now.Add(time.Minute - time.Second).Format(time.RFC3339), now.Add(2*time.Minute - time.Second).Format(time.RFC3339):
				row = buildOpenIssue(301, now.Add(2*time.Minute))
				row.PullRequestLinks = &gh.PullRequestLinks{URL: new("https://api.github.com/repos/owner/repo/pulls/301")}
				w.Header().Set("ETag", `"pr"`)
				if r.Header.Get("If-None-Match") == `"pr"` {
					unchanged.Add(1)
					w.WriteHeader(http.StatusNotModified)
					return
				}
			default:
				assert.Failf(t, "unexpected since", "%s", q.Get("since"))
			}
			assert.NoError(t, json.NewEncoder(w).Encode([]*gh.Issue{row}))
		default:
			assert.Failf(t, "unexpected lookup", "%s", r.URL)
		}
	}))
	t.Cleanup(server.Close)
	start := func() (*Syncer, RepoRef) {
		c, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
		require.NoError(t, err)
		return issueIndex(t, d, c)
	}
	s, repo := start()
	require.NoError(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false))
	require.Equal(t, int32(4), calls.Swap(0))
	s, repo = start()
	require.NoError(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false))
	require.Equal(t, int32(1), calls.Load())
	row, err := d.GetIssueByRepoIDAndNumber(ctx, repo.RepoID, 1)
	require.NoError(t, err)
	require.Equal(t, "edited", row.Title)
	require.NoError(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false))
	through, _, err := d.RepoIssueSyncTimes(ctx, repo.RepoID)
	require.NoError(t, err)
	assert.True(t, through.Equal(now.Add(2*time.Minute)))
	// The first read at the new URL seeds its validator.
	for range 2 {
		require.NoError(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false))
	}
	assert.Equal(t, int32(1), unchanged.Load())
	numbers, err := d.GetPreviouslyOpenIssueNumbers(ctx, repo.RepoID, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int{1, 2, 3}, numbers)
}

func TestChangedIssues(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"close", "reopen", "retry"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			d := openTestDB(t)
			now := time.Now().UTC().Truncate(time.Second)
			mc := &mockClient{listOpenPRsErr: notModifiedErr(), openIssues: []*gh.Issue{buildOpenIssue(1, now), buildOpenIssue(2, now)}}
			changed := buildOpenIssue(2, now.Add(time.Minute))
			if mode == "close" || mode == "reopen" {
				changed.State = new("closed")
				changed.ClosedAt = changed.UpdatedAt
			}
			mc.getIssueFn = func(_ context.Context, _, _ string, n int) (*gh.Issue, error) {
				assert.Failf(t, "unexpected lookup of listed issue", "#%d", n)
				return nil, &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden}}
			}
			var seen []time.Time
			mc.listIssuesPageFn = func(ctx context.Context, _, _, state string, page int, since time.Time) ([]*gh.Issue, bool, error) {
				require.True(t, IsEssentialSyncBudgetContext(ctx))
				if since.IsZero() {
					return mc.openIssues, false, nil
				}
				seen = append(seen, since)
				return []*gh.Issue{changed}, false, nil
			}
			s, repo := issueIndex(t, d, mc)
			run := func() error { return s.indexSyncRepo(ctx, repo, repo.RepoID, false) }
			require.NoError(t, run())
			if mode == "retry" {
				mc.comments = []*gh.IssueComment{{ID: new(int64(7)), Body: new("new comment"), User: &gh.User{Login: new("alice")}, CreatedAt: changed.UpdatedAt, UpdatedAt: changed.UpdatedAt}}
				mc.listIssueCommentsErr = errors.New("unavailable")
				require.Error(t, run())
				mc.listIssueCommentsErr = nil
			}
			require.NoError(t, run())
			if mode == "retry" {
				require.Len(t, seen, 2)
				assert.Equal(t, seen[0], seen[1])
			}
			if mode == "reopen" {
				changed = buildOpenIssue(2, now.Add(2*time.Minute))
				require.NoError(t, run())
			}
			row, err := d.GetIssueByRepoIDAndNumber(ctx, repo.RepoID, 2)
			require.NoError(t, err)
			require.NotNil(t, row)
			assert.Equal(t, changed.GetState(), row.State)
			through, _, err := d.RepoIssueSyncTimes(ctx, repo.RepoID)
			require.NoError(t, err)
			assert.True(t, through.Equal(changed.GetUpdatedAt().Time))
			if len(mc.comments) > 0 {
				events, err := d.ListIssueEvents(ctx, row.ID)
				require.NoError(t, err)
				require.Len(t, events, 1)
				assert.Equal(t, "new comment", events[0].Body)
			}
			other, err := d.GetIssueByRepoIDAndNumber(ctx, repo.RepoID, 1)
			require.NoError(t, err)
			assert.Equal(t, "open", other.State)
		})
	}
}

func TestChangedIssuesAdvanceAfterFullListWithFailedComments(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	mc := &mockClient{openIssues: []*gh.Issue{buildOpenIssue(1, now)}}
	var since time.Time
	mc.listIssuesPageFn = func(_ context.Context, _, _, _ string, _ int, from time.Time) ([]*gh.Issue, bool, error) {
		since = from
		var rows []*gh.Issue
		for _, issue := range mc.openIssues {
			if issue.GetUpdatedAt().After(from) {
				rows = append(rows, issue)
			}
		}
		return rows, false, nil
	}
	s, repo := issueIndex(t, openTestDB(t), mc)
	s.SetClock(func() time.Time { return now })
	run := func() error { return s.indexSyncRepo(t.Context(), repo, repo.RepoID, false) }
	require.NoError(t, run())

	unavailable := errors.New("comments unavailable")
	mc.listIssueCommentsFn = func(_ context.Context, _, _ string, number int) ([]*gh.IssueComment, error) {
		if number == 1 {
			return nil, unavailable
		}
		return nil, nil
	}
	now = now.Add(issueFullReadInterval)
	mc.openIssues = []*gh.Issue{buildOpenIssue(2, now), buildOpenIssue(1, now.Add(-time.Minute))}
	require.ErrorIs(t, run(), unavailable)
	require.NoError(t, run())
	assert.Equal(t, now.Add(-time.Second), since)
}

func TestChangedIssuesReconcileRemovals(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	d := openTestDB(t)
	mc := &mockClient{openIssues: []*gh.Issue{buildOpenIssue(1, now)}}
	mc.listIssuesPageFn = func(context.Context, string, string, string, int, time.Time) ([]*gh.Issue, bool, error) {
		return mc.openIssues, false, nil
	}
	mc.getIssueFn = func(context.Context, string, string, int) (*gh.Issue, error) {
		return nil, mockNotFound()
	}
	s, repo := issueIndex(t, d, mc)
	s.SetClock(func() time.Time { return now })
	check := func(want int) {
		t.Helper()
		require.NoError(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false))
		numbers, err := d.GetPreviouslyOpenIssueNumbers(ctx, repo.RepoID, nil)
		require.NoError(t, err)
		assert.Len(t, numbers, want)
	}
	check(1)
	mc.openIssues = nil
	now = now.Add(6*time.Hour - time.Minute)
	check(1)
	now = now.Add(time.Minute)
	check(0)
}

func TestChangedIssuesGraphQL(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	changed := buildOpenIssue(1, now)
	changed.NodeID = new("NODE_1")
	// Issue 2 is absent from the partial list and must not trigger a closure lookup.
	mc := &mockClient{listOpenPRsErr: notModifiedErr(), openIssues: []*gh.Issue{changed, buildOpenIssue(2, now)}}
	mc.getIssueFn = func(_ context.Context, _, _ string, n int) (*gh.Issue, error) {
		require.Failf(t, "unexpected closure lookup", "issue %d", n)
		return nil, nil
	}
	mc.listIssuesPageFn = func(context.Context, string, string, string, int, time.Time) ([]*gh.Issue, bool, error) {
		return []*gh.Issue{changed}, false, nil
	}
	s, repo := issueIndex(t, d, mc)
	require.NoError(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false))
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Variables struct{ IDs []string } }
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		assert.Equal(t, []string{"NODE_1"}, request.Variables.IDs)
		node := bulkRefreshTestNode(1, now, true)
		node["repository"] = map[string]any{"databaseId": testRepoID("owner", "repo")}
		node["title"] = fmt.Sprintf("edit %d", calls.Add(1))
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"nodes": []any{node}}}))
	}))
	t.Cleanup(srv.Close)
	s.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(srv.URL, srv.Client()), nil)})
	for i := 1; i <= 2; i++ {
		if i == 2 {
			s.markRepoFailed(repo, failIssues)
		}
		require.NoError(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false))
		row, err := d.GetIssueByRepoIDAndNumber(ctx, repo.RepoID, 1)
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("edit %d", i), row.Title)
	}
}

func issueBudgetServer(t *testing.T, start time.Time, large *atomic.Bool) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/issues"):
			q := r.URL.Query()
			issue := buildOpenIssue(1, start)
			if !large.Load() {
				w.Header().Set("ETag", `"issues"`)
				if r.Header.Get("If-None-Match") == `"issues"` {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			} else {
				issue = buildOpenIssue(10, start.Add(time.Hour))
				if q.Get("state") == "open" {
					page, _ := strconv.Atoi(q.Get("page"))
					page = max(page, 1)
					if page < 10 {
						w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=%d>; rel="next"`, r.Host, r.URL.Path, page+1))
					}
					issue = buildOpenIssue(11-page, start.Add(time.Hour))
				} else if q.Has("since") {
					assert.Equal(t, start.Add(-time.Second).Format(time.RFC3339), q.Get("since"))
				}
			}
			assert.NoError(t, json.NewEncoder(w).Encode([]*gh.Issue{issue}))
		case strings.HasSuffix(r.URL.Path, "/graphql"):
			fmt.Fprint(w, `{"data":{"repository":{"issue":{"timelineItems":{"nodes":[],"pageInfo":{"hasNextPage":false}}}}}}`)
		default:
			fmt.Fprint(w, "[]")
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestIssueFullReadAfterBudgetReset(t *testing.T) {
	t.Parallel()
	ctx := WithSyncBudget(t.Context())
	d := openTestDB(t)
	url := issueBudgetServer(t, time.Now().UTC().Truncate(time.Second), new(atomic.Bool))
	budget := NewSyncBudget(6)
	_, ok := budget.TrySpend(4) // Only the pull list and newest issue page fit.
	require.True(t, ok)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, budget, WithBaseURLForTesting(url))
	require.NoError(t, err)
	s, repo := issueIndex(t, d, client)
	require.ErrorIs(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false), platform.ErrSyncBudgetExhausted)
	budget.Reset()
	require.NoError(t, s.indexSyncRepo(ctx, repo, repo.RepoID, false))
	saved, err := d.GetIssueByRepoIDAndNumber(ctx, repo.RepoID, 1)
	require.NoError(t, err)
	require.NotNil(t, saved)
}

func TestChangedIssuesResumeAfterFullReadExceedsBudget(t *testing.T) {
	t.Parallel()
	ctx := WithSyncBudget(t.Context())
	d := openTestDB(t)
	start := time.Now().UTC().Truncate(time.Second)
	now := start
	var large atomic.Bool
	url := issueBudgetServer(t, start, &large)
	budget := NewSyncBudget(6)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, budget, WithBaseURLForTesting(url))
	require.NoError(t, err)
	s, repo := issueIndex(t, d, client)
	s.SetClock(func() time.Time { return now })
	run := func() error {
		budget.Reset()
		return s.indexSyncRepo(ctx, repo, repo.RepoID, false)
	}
	require.NoError(t, run())
	large.Store(true)
	now = start.Add(6 * time.Hour)
	require.ErrorIs(t, run(), platform.ErrSyncBudgetExhausted)
	now = now.Add(5 * time.Minute)
	require.NoError(t, run())
	saved, err := d.GetIssueByRepoIDAndNumber(ctx, repo.RepoID, 10)
	require.NoError(t, err)
	require.NotNil(t, saved)
	now = start.Add(12 * time.Hour)
	require.ErrorIs(t, run(), platform.ErrSyncBudgetExhausted)
}
