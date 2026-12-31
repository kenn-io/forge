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
	recent := now.AddDate(0, 0, -7).Add(12 * time.Hour)
	older := now.AddDate(0, -10, 0)
	expired := now.AddDate(0, -13, 0)
	var nodes []string
	for i := range 501 {
		nodes = append(nodes, closedNode("Issue", i+1, recent))
	}
	server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
		from, to := closedRange(t, req)
		require.True(t, from.After(expired))
		if !recent.Before(from) && !recent.After(to) {
			if to.Sub(from) > 24*time.Hour {
				return fmt.Sprintf(`{"search":{"issueCount":%d}}`, int(to.Sub(from)/(24*time.Hour))*500)
			}
			start, _ := strconv.Atoi(req.Variables.Cursor)
			end := min(start+50, len(nodes))
			return fmt.Sprintf(`{"search":{"issueCount":501,"nodes":[%s],"pageInfo":{"hasNextPage":%t,"endCursor":"%d"}}}`, strings.Join(nodes[start:end], ","), end < len(nodes), end)
		}
		if !older.Before(from) && !older.After(to) {
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[%s]}}`, closedNode("Issue", 503, older))
		}
		return ""
	}))
	s := orgTestRepos(t, 1, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return now })
	closedQuota(s, now, "host")
	var issues []db.Issue
	for range 12 {
		require.True(t, s.loadClosedItems(ctx))
		var err error
		issues, err = s.db.ListIssues(ctx, db.ListIssuesOpts{State: "closed", Search: "Example", Limit: 600})
		require.NoError(t, err)
		if len(issues) > 0 {
			break
		}
	}
	require.Len(t, issues, 501)
	next := NewSyncer(map[string]Client{"github.com": &mockClient{}}, s.db, nil, s.TrackedRepos(), s.interval, nil, nil)
	t.Cleanup(next.Stop)
	next.SetClock(s.now)
	next.SetFetchers(s.hosts().fetchers)
	closedQuota(next, now, "host")
	require.True(t, next.loadClosedItems(ctx))
	require.False(t, next.loadClosedItems(ctx))
	late, err := s.db.GetIssueByRepoIDAndNumber(ctx, s.repos[0].RepoID, 503)
	require.NoError(t, err)
	require.NotNil(t, late)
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
	require.False(t, s.loadClosedItems(t.Context()))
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
		if to.Sub(from) > 48*time.Hour {
			return `{"search":{"issueCount":1250}}`
		}
		ranges = append(ranges, [2]time.Time{from, to})
		if to.Equal(now) {
			return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, closedNode("Issue", 1, now.Add(-time.Hour)), closedNode("PullRequest", 2, now.Add(-time.Hour)))
		}
		issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, s.repos[0].RepoID, 1)
		require.NoError(t, err)
		require.NotNil(t, issue, "publish the newest closures before searching older ones")
		due, err := s.db.DueClosedItems(ctx, oldest, now)
		require.NoError(t, err)
		require.Len(t, due, 2)
		require.True(t, due[0].Through.Equal(start))
		require.True(t, due[1].Through.Equal(now.Add(-6*time.Hour)))
		return ""
	}))
	s = orgTestRepos(t, 2, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return now })
	closedQuota(s, now, "host")
	for i, at := range []time.Time{start, now.Add(-6 * time.Hour)} {
		require.NoError(t, s.db.ExtendClosedItems(ctx, map[int64]string{s.repos[i].RepoID: "acme/" + s.repos[i].Name}, oldest, oldest, at))
	}
	require.True(t, s.loadClosedItems(ctx))
	require.Len(t, ranges, 2)
	require.Equal(t, now, ranges[0][1])
	require.Equal(t, 73*time.Hour*500/1250, ranges[0][1].Sub(ranges[0][0]))
	require.Equal(t, ranges[0][0], ranges[1][1])
	require.Equal(t, start.Add(-time.Hour), ranges[1][0])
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
	for _, mode := range []string{"last", "unknown", "error"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Second)
			at := now.AddDate(0, -6, 0)
			server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
				if strings.Contains(req.Variables.Query, "repo:other/") {
					return ""
				}
				node := closedNode("PullRequest", 1, at)
				switch mode {
				case "error":
					return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[%s]}},"errors":[{"message":"partial result"}]`, node)
				case "unknown":
					return fmt.Sprintf(`{"search":{"issueCount":2,"nodes":[%s,%s]}}`, node, closedRepoNode("Issue", "other", 2, at))
				default:
					if req.Variables.Cursor != "" {
						return fmt.Sprintf(`{"search":{"issueCount":52,"nodes":[%s]}}`, closedNode("Issue", 51, at))
					}
					items := []string{node}
					for i := 2; i <= 50; i++ {
						items = append(items, closedNode("Issue", i, at))
					}
					return fmt.Sprintf(`{"search":{"issueCount":52,"nodes":[%s],"pageInfo":{"hasNextPage":true,"endCursor":"50"}}}`, strings.Join(items, ","))
				}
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

func TestClosedItemsFailedSync(t *testing.T) {
	ctx := t.Context()
	server := newMemoryServer(t, orgHandler(t, func(orgRequest) string { return "" }))
	s := newOrgRepos(t, 1, server.URL, &mockClient{})
	closedQuota(s, time.Now(), "host")
	r := s.repos[0]
	s.recordAbortedRepoSync(ctx, r, r.RepoID, errors.New("repository unavailable"))
	require.False(t, s.loadClosedItems(ctx))
	require.NoError(t, s.db.UpdateRepoSyncCompleted(ctx, r.RepoID, time.Now().UTC(), ""))
	require.True(t, s.loadClosedItems(ctx))
}

func TestClosedItemsArchivedAfterFailedSync(t *testing.T) {
	ctx := t.Context()
	server := newMemoryServer(t, orgHandler(t, func(orgRequest) string { return "" }))
	s := newOrgRepos(t, 1, server.URL, &mockClient{})
	closedQuota(s, time.Now(), "host")
	r := s.repos[0]
	s.recordAbortedRepoSync(ctx, r, r.RepoID, errors.New("repository unavailable"))
	require.False(t, s.loadClosedItems(ctx))
	r.Archived = true
	s.SetRepos([]RepoRef{r})
	require.True(t, s.loadClosedItems(ctx))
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

func TestClosedItemsSameCreationSecond(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	oldest := now.AddDate(-1, 0, 0)
	through := oldest.Add(24 * time.Hour)
	early, late := oldest.Add(time.Hour), through.Add(-time.Hour)
	const searchCap = 1000
	last := strings.Replace(closedNode("Issue", 1001, late), late.AddDate(-10, 0, 0).Format(time.RFC3339), early.AddDate(-10, 0, 0).Format(time.RFC3339), 1)
	server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
		from, to := closedRange(t, req)
		if from.After(early) {
			return fmt.Sprintf(`{"search":{"issueCount":1,"nodes":[%s]}}`, last)
		}
		count := searchCap
		if !to.Before(late) {
			count++
		}
		start, _ := strconv.Atoi(req.Variables.Cursor)
		var page [50]string
		for i := range page {
			page[i] = closedNode("Issue", start+i+1, early)
		}
		end := start + len(page)
		return fmt.Sprintf(`{"search":{"issueCount":%d,"nodes":[%s],"pageInfo":{"hasNextPage":%t,"endCursor":"%d"}}}`, count, strings.Join(page[:], ","), end < searchCap, end)
	}))
	s := orgTestRepos(t, 1, server.URL, &mockClient{})
	s.SetClock(func() time.Time { return now })
	closedQuota(s, now, "host")
	require.NoError(t, s.db.ExtendClosedItems(ctx, map[int64]string{s.repos[0].RepoID: "acme/repo000"}, oldest, through, now))
	require.True(t, s.loadClosedItems(ctx))
	issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, s.repos[0].RepoID, 1001)
	require.NoError(t, err)
	require.NotNil(t, issue)
	require.True(t, s.loadClosedItems(ctx))
	issues, err := s.db.ListIssues(ctx, db.ListIssuesOpts{State: "closed", Limit: 1100})
	require.NoError(t, err)
	require.Len(t, issues, 1001)
}

func TestClosedItemsWaitForFirstSync(t *testing.T) {
	server := newMemoryServer(t, orgHandler(t, func(req orgRequest) string {
		require.Contains(t, req.Variables.Query, "repo:acme/repo001 ")
		require.NotContains(t, req.Variables.Query, "repo:acme/repo000 ")
		return ""
	}))
	s := newOrgRepos(t, 2, server.URL, &mockClient{})
	s.repos[1].Archived = true
	closedQuota(s, time.Now(), "host")
	require.True(t, s.loadClosedItems(t.Context()))
	require.False(t, s.loadClosedItems(t.Context()))
	empty, err := s.db.EmptyUnreadRepos(t.Context())
	require.NoError(t, err)
	require.True(t, empty[s.repos[1].RepoID])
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
