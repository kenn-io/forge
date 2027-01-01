package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
)

func closedQuota(s *Syncer, now time.Time, principal string) {
	tracker := NewRateTracker(s.db, "github.com", principal, "rest")
	tracker.UpdateFromRate(Rate{Limit: 5000, Remaining: 4999, Reset: now.Add(time.Minute)})
	key := RateBucketKey("github", "github.com", principal)
	s.updateHosts(func(h *providerHostState) {
		h.rateTrackers = map[string]*RateTracker{key: tracker}
		h.budgets = map[string]*SyncBudget{key: NewSyncBudget(2500)}
	})
}

func closedNode(kind string, n int, at time.Time) string {
	return closedRepoNode(kind, "repo000", n, at)
}

func closedRepoNode(kind, name string, n int, at time.Time) string {
	state := fmt.Sprintf(`"CLOSED","closedAt":%q`, at.Format(time.RFC3339))
	if kind == "PullRequest" {
		state = fmt.Sprintf(`"MERGED","mergedAt":%q,"mergedBy":{"login":"sam"},"closedAt":%q`, at.Format(time.RFC3339), at.Format(time.RFC3339))
	}
	return strings.Replace(openNode(kind, name, n, at.AddDate(-10, 0, 0)), `"OPEN"`, state, 1)
}

func closedRange(t *testing.T, req orgRequest) (time.Time, time.Time) {
	t.Helper()
	_, rest, ok := strings.Cut(req.Variables.Query, "is:closed closed:")
	require.True(t, ok)
	a, b, _ := strings.Cut(strings.Fields(rest)[0], "..")
	from, err := time.Parse(time.RFC3339, a)
	require.NoError(t, err)
	to, err := time.Parse(time.RFC3339, b)
	require.NoError(t, err)
	return from, to
}

func TestClosedItemsNewestFirst(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-6 * time.Hour)
	early := now.Add(-18 * time.Hour)
	older := now.AddDate(0, -10, 0)
	expired := now.AddDate(0, -13, 0)
	const searchCap = 1000
	server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
		from, to := closedRange(t, req)
		require.True(t, from.After(expired))
		if !recent.Before(from) && !recent.After(to) {
			if to.Sub(from) > 24*time.Hour {
				return fmt.Sprintf(`{"search":{"issueCount":%d}}`, int(to.Sub(from)/(24*time.Hour))*500)
			}
			if !from.After(early) {
				return `{"search":{"issueCount":1001}}`
			}
			start, _ := strconv.Atoi(req.Variables.Cursor)
			var page [50]string
			for i := range page {
				page[i] = closedNode("Issue", start+i+1, recent)
			}
			end := start + len(page)
			return fmt.Sprintf(`{"search":{"issueCount":1000,"nodes":[%s],"pageInfo":{"hasNextPage":%t,"endCursor":"%d"}}}`, strings.Join(page[:], ","), end < searchCap, end)
		}
		if !older.Before(from) && !early.After(to) {
			return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, closedNode("Issue", 1001, early), closedNode("Issue", 1002, older))
		}
		return ""
	}))
	s := orgTestRepos(t, 1, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return now })
	closedQuota(s, now, "host")
	require.True(t, s.loadClosedItems(ctx))
	issues, err := s.db.ListIssues(ctx, db.ListIssuesOpts{State: "closed", Search: "Example", Limit: 1100})
	require.NoError(t, err)
	require.Len(t, issues, searchCap)
	next := NewSyncer(map[string]Client{"github.com": &mockClient{}}, s.db, nil, s.TrackedRepos(), s.interval, nil, nil)
	t.Cleanup(next.Stop)
	next.SetClock(s.now)
	next.SetFetchers(s.hosts().fetchers)
	closedQuota(next, now, "host")
	require.True(t, next.loadClosedItems(ctx))
	require.False(t, next.loadClosedItems(ctx))
	issues, err = s.db.ListIssues(ctx, db.ListIssuesOpts{State: "closed", Limit: 1100})
	require.NoError(t, err)
	require.Len(t, issues, searchCap+2)
}

func TestClosedItemsBatchOrder(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var sizes []int
	server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
		from, to := closedRange(t, req)
		if from.Equal(now.AddDate(-1, 0, 0)) && to.Equal(now) {
			return `{"search":{"issueCount":1000}}`
		}
		require.Equal(t, now.Sub(now.AddDate(-1, 0, 0))/2, to.Sub(from))
		sizes = append(sizes, strings.Count(req.Variables.Query, "repo:acme/"))
		require.Equal(t, len(sizes) <= 2, to.Equal(now))
		return ""
	}))
	s := orgTestRepos(t, 51, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return now })
	closedQuota(s, now, "host")
	for range 4 {
		require.True(t, s.loadClosedItems(t.Context()))
	}
	require.Equal(t, []int{50, 1, 50, 1}, sizes)
	require.False(t, s.loadClosedItems(t.Context()))
}

func TestClosedItemsCatchUp(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(-72 * time.Hour)
	oldest := now.AddDate(-1, 0, 0)
	var s *Syncer
	var ranges [][2]time.Time
	server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
		from, to := closedRange(t, req)
		if to.Equal(now) && to.Sub(from) > 48*time.Hour {
			return `{"search":{"issueCount":1250}}`
		}
		ranges = append(ranges, [2]time.Time{from, to})
		if to.Equal(now) {
			return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, closedNode("Issue", 1, now.Add(-time.Hour)), closedNode("PullRequest", 2, now.Add(-time.Hour)))
		}
		issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, s.repos[0].RepoID, 1)
		require.NoError(t, err)
		require.NotNil(t, issue, "publish the newest closures before searching older ones")
		return ""
	}))
	s = orgTestRepos(t, 2, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return now })
	closedQuota(s, now, "host")
	for i, at := range []time.Time{start, now.Add(-6 * time.Hour)} {
		require.NoError(t, s.db.ExtendClosedItems(ctx, map[int64]string{s.repos[i].RepoID: "acme/" + s.repos[i].Name}, oldest, at))
	}
	require.True(t, s.loadClosedItems(ctx))
	since := now.Add(-73 * time.Hour * 500 / 1250)
	require.Equal(t, [][2]time.Time{{since, now}}, ranges)
	due, err := s.db.DueClosedItems(ctx, oldest, now.Add(-6*time.Hour))
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, s.repos[0].RepoID, due[0].ID)
	require.True(t, due[0].Since.Equal(since))
	require.True(t, due[0].Through.Equal(now))
	require.True(t, s.loadClosedItems(ctx))
	require.Equal(t, [][2]time.Time{{since, now}, {oldest, since}}, ranges)
	require.False(t, s.loadClosedItems(ctx))
	mr, err := s.db.GetMergeRequest(ctx, "github", "github.com", "acme", "repo000", 2)
	require.NoError(t, err)
	require.NotNil(t, mr)
	events, err := s.db.ListMREvents(ctx, mr.ID)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, "sam", events[0].Author)
}

func TestClosedItemsIncomplete(t *testing.T) {
	for _, mode := range []string{"unknown", "error"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Second)
			at := now.AddDate(0, -6, 0)
			server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
				if strings.Contains(req.Variables.Query, "repo:other/") {
					return ""
				}
				node := closedNode("PullRequest", 1, at)
				if mode == "error" {
					return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[%s]}},"errors":[{"message":"partial result"}]`, node)
				}
				return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, node, closedRepoNode("Issue", "other", 2, at))
			}))
			s := orgTestRepos(t, 2, server.URL, &mockClient{})
			s.repos[1].Owner = "other"
			_, renameErr := s.db.ObserveRepository(t.Context(), db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: s.repos[1].Key, Owner: "other", Name: s.repos[1].Name})
			require.NoError(t, renameErr)
			s.SetClock(func() time.Time { return now })
			closedQuota(s, now, "host")
			ctx := t.Context()
			require.True(t, s.loadClosedItems(ctx))
			require.True(t, s.loadClosedItems(ctx))
			require.False(t, s.loadClosedItems(ctx))
			due, err := s.db.DueClosedItems(ctx, now.AddDate(-1, 0, 0), now.Add(-issueFullReadInterval))
			require.NoError(t, err)
			require.Len(t, due, 1)
			require.Nil(t, due[0].Since)
			mr, err := s.db.GetMergeRequest(ctx, "github", "github.com", "acme", "repo000", 1)
			require.NoError(t, err)
			if mode == "unknown" {
				require.NotNil(t, mr)
			} else {
				require.Nil(t, mr)
			}
			now = now.Add(s.interval)
			closedQuota(s, now, "host")
			require.True(t, s.loadClosedItems(ctx))
		})
	}
}

func TestClosedItemsCredentials(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ctx := t.Context()
	client := &mockClient{}
	s := orgTestRepos(t, 2, "", client)
	s.SetClock(func() time.Time { return now })
	var searched []string
	route := func(name, principal string) *Route {
		server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
			require.Equal(t, 1, strings.Count(req.Variables.Query, "repo:"))
			require.Contains(t, req.Variables.Query, "repo:acme/"+name+" ")
			searched = append(searched, name)
			return ""
		}))
		return &Route{Key: RouteKey{Host: "github.com", Owner: "acme", Name: name}, CredentialKey: principal, ReadIdentity: IdentityKey{Host: "github.com", Principal: principal}, Client: client, Fetcher: NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(server.URL, http.DefaultClient), nil)}
	}
	router, err := NewHostRouter("github.com", route("repo000", "user:1"), route("repo001", "user:2"))
	require.NoError(t, err)
	s.SetGitHubRouters(map[string]*HostRouter{"github.com": router})
	identity := verifiedGitHubRepoIdentity("github.example.com", "acme", "repo000")
	identity.Key = s.repos[0].Key
	_, err = reposeed.Seed(ctx, s.db, identity)
	require.NoError(t, err)
	closedQuota(s, now, "user:2")
	require.True(t, s.loadClosedItems(ctx))
	require.False(t, s.loadClosedItems(ctx))
	closedQuota(s, now, "user:1")
	require.True(t, s.loadClosedItems(ctx))
	require.Equal(t, []string{"repo001", "repo000"}, searched)
	due, err := s.db.DueClosedItems(ctx, now.AddDate(-1, 0, 0), now.Add(-issueFullReadInterval))
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, "github.example.com", due[0].Identity.PlatformHost)
}

func TestClosedItemsArchivedFirstOpen(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	closed := now.Add(-time.Hour)
	server := newMemoryServer(t, orgHandler(t, func(orgRequest) string {
		return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, closedNode("Issue", 1, closed), closedNode("PullRequest", 2, closed))
	}))
	var issueReads, prReads int
	client := &mockClient{
		getRepositoryFn: func(_ context.Context, owner, name string) (*gh.Repository, error) {
			return &gh.Repository{ID: new(testRepoID(owner, name)), Name: &name, Owner: &gh.User{Login: &owner}, Archived: new(true)}, nil
		},
		getIssueFn: func(_ context.Context, _, _ string, number int) (*gh.Issue, error) {
			issueReads++
			issue := buildOpenIssue(number, now)
			issue.State = new("closed")
			return issue, nil
		},
		getPullRequestFn: func(_ context.Context, _, _ string, number int) (*gh.PullRequest, error) {
			prReads++
			pr := buildOpenPR(number, now)
			pr.State = new("closed")
			pr.MergedAt = &gh.Timestamp{Time: closed}
			return pr, nil
		},
	}
	s := newOrgRepos(t, 1, server.URL, client)
	s.repos[0].Archived = true
	r := s.repos[0]
	closedQuota(s, now, "host")
	require.True(t, s.loadClosedItems(ctx))
	for range 2 {
		require.NoError(t, s.syncIssueForRepo(ctx, r, 1, nil, IssueSyncOptions{Background: true}))
		require.NoError(t, s.syncMRForRepo(ctx, r, 2, mrDetailPage, nil))
		assert.Equal(t, 1, issueReads)
		assert.Equal(t, 1, prReads)
	}
}

func TestClosedItemsWaitForFirstSync(t *testing.T) {
	ctx := t.Context()
	var searches []string
	server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
		searches = append(searches, req.Variables.Query)
		return ""
	}))
	s := newOrgRepos(t, 4, server.URL, &mockClient{})
	closedQuota(s, time.Now(), "host")
	repos := s.TrackedRepos()
	for _, r := range repos[2:] {
		s.recordAbortedRepoSync(ctx, r, r.RepoID, errors.New("repository unavailable"))
	}
	repos[1].Archived = true
	repos[3].Archived = true
	s.SetRepos(repos)
	require.True(t, s.loadClosedItems(ctx))
	require.False(t, s.loadClosedItems(ctx))
	require.Len(t, searches, 1)
	require.Contains(t, searches[0], "repo:acme/repo001 ")
	require.Contains(t, searches[0], "repo:acme/repo003 ")
	require.NotContains(t, searches[0], "repo:acme/repo000 ")
	require.NotContains(t, searches[0], "repo:acme/repo002 ")
	empty, err := s.db.EmptyUnreadRepos(ctx)
	require.NoError(t, err)
	require.True(t, empty[repos[1].RepoID])

	require.NoError(t, s.db.UpdateRepoSyncCompleted(ctx, repos[2].RepoID, time.Now().UTC(), ""))
	require.True(t, s.loadClosedItems(ctx))
	require.Contains(t, searches[1], "repo:acme/repo002 ")
}

func TestClosedItemsRename(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
		if strings.Contains(req.Variables.Query, "repo:acme/renamed ") {
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[%s]}}`, closedNode("Issue", 1, now.AddDate(0, 0, -7)))
		}
		return ""
	}))
	s := orgTestRepos(t, 1, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return now })
	closedQuota(s, now, "host")
	require.True(t, s.loadClosedItems(ctx))
	require.False(t, s.loadClosedItems(ctx))
	refs := s.TrackedRepos()
	renamed := db.GitHubRepoIdentity("github.com", "acme", "renamed")
	renamed.Key = refs[0].Key
	_, err := s.db.ObserveRepository(ctx, renamed)
	require.NoError(t, err)
	// An old search can finish between catalog observation and tracked publication.
	require.True(t, s.loadClosedItems(ctx))
	refs[0].Name = "renamed"
	s.SetRepos(refs)
	require.True(t, s.loadClosedItems(ctx))
	issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, refs[0].RepoID, 1)
	require.NoError(t, err)
	require.NotNil(t, issue)
	require.False(t, s.loadClosedItems(ctx))
}
