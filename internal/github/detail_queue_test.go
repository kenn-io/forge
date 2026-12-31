package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestDetailQueueChangeBeforeStarredFirstRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := orgTestRepos(t, 1, "", &mockClient{})
	repos := s.TrackedRepos()
	id := repos[0].RepoID
	_, err := s.db.UpsertIssue(ctx, &db.Issue{
		RepoID: id, PlatformID: 1, Number: 1, State: "open", UpdatedAt: testNow,
	})
	require.NoError(t, err)
	require.NoError(t, s.db.SetStarred(ctx, db.ItemTypeIssue, id, 1))
	_, err = s.db.UpsertIssue(ctx, &db.Issue{
		RepoID: id, PlatformID: 2, Number: 2, State: "open",
		UpdatedAt: testNow.Add(-9 * time.Hour), DetailFetchedAt: new(testNow.Add(-10 * time.Hour)),
	})
	require.NoError(t, err)
	queue := BuildQueue(s.buildDetailQueueItems(ctx, repos), testNow)
	require.Len(t, queue, 2)
	assert.Equal(t, 2, queue[0].Number)
}

func TestDetailQueueIgnoresUntrackedOpenItems(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	d := dbtest.Open(t)
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	tracked := RepoRef{Owner: "acme", Name: "selected", PlatformHost: "github.com"}
	trackedID, err := reposeed.Seed(ctx, d, verifiedDBRepoIdentity(platformRepoRef(tracked)))
	require.NoError(err)
	untrackedID, err := reposeed.Seed(ctx, d, verifiedGitHubRepoIdentity("github.com", "acme", "legacy"))
	require.NoError(err)

	for number := 1; number <= 2; number++ {
		_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{
			RepoID: trackedID, PlatformID: int64(number), Number: number,
			State: "open", Title: "Tracked PR", HeadBranch: "feature", BaseBranch: "main",
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		})
		require.NoError(err)
		_, err = d.UpsertIssue(ctx, &db.Issue{
			RepoID: trackedID, PlatformID: int64(number + 10), Number: number,
			State: "open", Title: "Tracked issue",
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		})
		require.NoError(err)
	}
	syncer := NewSyncer(nil, d, nil, []RepoRef{tracked}, time.Minute, nil, nil)
	baselineItems := syncer.buildDetailQueueItems(ctx, syncer.TrackedRepos())
	require.Len(baselineItems, 4)

	for number := 1; number <= 5; number++ {
		_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{
			RepoID: untrackedID, PlatformID: int64(number + 100), Number: number,
			State: "open", Title: "Untracked PR", HeadBranch: "feature", BaseBranch: "main",
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		})
		require.NoError(err)
		_, err = d.UpsertIssue(ctx, &db.Issue{
			RepoID: untrackedID, PlatformID: int64(number + 10000), Number: number,
			State: "open", Title: "Untracked issue",
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		})
		require.NoError(err)
	}

	assert.ElementsMatch(baselineItems, syncer.buildDetailQueueItems(ctx, syncer.TrackedRepos()))
	assert.Len(syncer.overdueDetails(ctx, nil), 4)
}

func BenchmarkBuildDetailQueueItems(b *testing.B) {
	ctx := b.Context()
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	tracked := RepoRef{Owner: "acme", Name: "selected", PlatformHost: "github.com"}

	setup := func(b *testing.B, untrackedCount int) *Syncer {
		b.Helper()
		d := dbtest.Open(b)
		trackedID, err := reposeed.Seed(ctx, d, verifiedDBRepoIdentity(platformRepoRef(tracked)))
		require.NoError(b, err)
		untrackedID, err := reposeed.Seed(ctx, d, verifiedGitHubRepoIdentity("github.com", "acme", "legacy"))
		require.NoError(b, err)
		for number := 1; number <= 2; number++ {
			_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{
				RepoID: trackedID, PlatformID: int64(number), Number: number,
				State: "open", Title: "Tracked PR", HeadBranch: "feature", BaseBranch: "main",
				CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
			})
			require.NoError(b, err)
			_, err = d.UpsertIssue(ctx, &db.Issue{
				RepoID: trackedID, PlatformID: int64(number + 10), Number: number,
				State: "open", Title: "Tracked issue",
				CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
			})
			require.NoError(b, err)
		}
		if untrackedCount > 0 {
			_, err = d.WriteDB().ExecContext(ctx, `
				WITH RECURSIVE sequence(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM sequence WHERE n<?)
				INSERT INTO forge_merge_requests(
					repo_id, platform_id, number, state, title, head_branch, base_branch,
					created_at, updated_at, last_activity_at
				)
				SELECT ?, n + 100, n, 'open', 'Untracked PR', 'feature', 'main', ?, ?, ? FROM sequence`,
				untrackedCount, untrackedID, now, now, now)
			require.NoError(b, err)
			_, err = d.WriteDB().ExecContext(ctx, `
				WITH RECURSIVE sequence(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM sequence WHERE n<?)
				INSERT INTO forge_issues(
					repo_id, platform_id, number, state, title,
					created_at, updated_at, last_activity_at
				)
				SELECT ?, n + 10000, n, 'open', 'Untracked issue', ?, ?, ? FROM sequence`,
				untrackedCount, untrackedID, now, now, now)
			require.NoError(b, err)
		}
		return NewSyncer(nil, d, nil, []RepoRef{tracked}, time.Minute, nil, nil)
	}

	for _, tc := range []struct {
		name           string
		untrackedCount int
	}{
		{name: "tracked_only", untrackedCount: 0},
		{name: "with_2000_untracked_open_items", untrackedCount: 2000},
	} {
		b.Run(tc.name, func(b *testing.B) {
			syncer := setup(b, tc.untrackedCount)
			repos := syncer.TrackedRepos()
			b.ReportAllocs()
			for b.Loop() {
				items := syncer.buildDetailQueueItems(ctx, repos)
				if len(items) != 4 {
					require.FailNowf(b, "unexpected tracked queue item count", "got %d", len(items))
				}
			}
		})
	}
}

// TestDetailQueueConflictedPullRequestIgnoresUnreportedRequiredChecks pins
// why a pull request with merge conflicts is re-read. GitHub runs no pull
// request workflows on it, so a required check that never reported stays
// expected until the author pushes; it must not make the pull request due on
// every pass. A check that is still running can finish without the pull
// request changing, so it keeps the pull request due.
func TestDetailQueueConflictedPullRequestIgnoresUnreportedRequiredChecks(t *testing.T) {
	t.Parallel()
	const (
		unreported = `[{"name":"CI gate","status":"expected","required":true,"origin":"required_rule"},` +
			`{"name":"lint","status":"completed","conclusion":"success"}]`
		running = `[{"name":"CI gate","status":"expected","required":true,"origin":"required_rule"},` +
			`{"name":"lint","status":"in_progress"}]`
	)
	cases := []struct {
		name           string
		mergeableState string
		checks         string
		wantPending    bool
	}{
		{"conflicted with only unreported required checks", "dirty", unreported, false},
		{"conflicted with a running check", "dirty", running, true},
		{"mergeable with unreported required checks", "clean", unreported, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			ctx := t.Context()
			d := dbtest.Open(t)
			now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
			repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
			repoID, err := reposeed.Seed(ctx, d, verifiedDBRepoIdentity(platformRepoRef(repo)))
			require.NoError(err)
			fetched := now
			_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{
				RepoID: repoID, PlatformID: 1, Number: 1,
				State: "open", Title: "Feature", HeadBranch: "feature", BaseBranch: "main",
				CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
				MergeableState: tc.mergeableState, CIStatus: "pending",
				CIChecksJSON: tc.checks, CIHadPending: true, CIObservedAt: &fetched, DetailFetchedAt: &fetched,
			})
			require.NoError(err)
			syncer := NewSyncer(nil, d, nil, []RepoRef{repo}, time.Minute, nil, nil)

			items := syncer.buildDetailQueueItems(ctx, syncer.TrackedRepos())

			require.Len(items, 1)
			require.Equal(tc.wantPending, items[0].CIHadPending)
		})
	}
}

func TestDetailDrainDailyIssueBatches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		count   int
		batches []int
		singles []int
	}{
		{"comments", 12, []int{10, 2}, nil},
		{"interleaved repos", 2, []int{2, 2}, nil},
		{"failed query", 2, []int{2, 2}, []int{1, 2}},
		{"concurrent write", 2, []int{2}, []int{2}},
		{"truncated", 2, []int{2, 1}, []int{1, 2}},
		{"missing first", 2, []int{2}, []int{1}},
		{"no fetcher", 1, nil, []int{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := WithSyncBudget(t.Context())
			d := openTestDB(t)
			now := time.Now().UTC().Truncate(time.Second)
			old := now.Add(-25 * time.Hour)
			names := []string{"repo"}
			if tc.name == "interleaved repos" {
				names = append(names, "other")
			}
			var repos []RepoRef
			repoIDs := make(map[string]int64)
			for _, name := range names {
				identity := verifiedGitHubRepoIdentity("github.com", "owner", name)
				id, err := reposeed.Seed(ctx, d, identity)
				require.NoError(t, err)
				repoIDs[name] = id
				repos = append(repos, RepoRef{Owner: "owner", Name: name, Platform: platform.KindGitHub, PlatformHost: "github.com", Key: identity.Key})
			}

			var singles, comments, batches []int
			client := &mockClient{}
			client.getIssueFn = func(_ context.Context, _, _ string, number int) (*gh.Issue, error) {
				singles = append(singles, number)
				issue := buildOpenIssue(number, now)
				if tc.name == "concurrent write" {
					row, err := d.GetIssueByRepoIDAndNumber(ctx, repoIDs["repo"], number)
					require.NoError(t, err)
					require.NotNil(t, row)
					assert.Equal(t, "Newer title", row.Title)
					issue.Title = new("Newer title")
					issue.UpdatedAt = makeTimestamp(now.Add(time.Minute))
				}
				return issue, nil
			}
			client.listIssueCommentsFn = func(_ context.Context, _, _ string, number int) ([]*gh.IssueComment, error) {
				comments = append(comments, number)
				return nil, nil
			}
			client.listIssueCommentsIfChangedFn = client.listIssueCommentsFn
			budgets := testBudget(1000)
			budget := budgets["github.com"]
			s := NewSyncer(map[string]Client{"github.com": client}, d, nil, repos, time.Minute, nil, budgets)
			t.Cleanup(s.Stop)
			for i, repo := range repos {
				for n := 1; n <= tc.count; n++ {
					fetched := old.Add(time.Duration(2*n+i) * time.Second)
					id, err := d.UpsertIssue(ctx, &db.Issue{
						RepoID: repoIDs[repo.Name], Number: n, PlatformID: int64(n * 1000), PlatformExternalID: fmt.Sprintf("%s:%d", repo.Name, n),
						State: "open", Title: "Stored", CreatedAt: old, UpdatedAt: old, LastActivityAt: old, DetailFetchedAt: &fetched,
					})
					require.NoError(t, err)
					if tc.name == "comments" {
						s.queueIssueCommentSync(repo, repoIDs[repo.Name], n, &fetched)
						if n == 1 {
							require.NoError(t, d.UpsertIssueEvents(ctx, []db.IssueEvent{
								{IssueID: id, PlatformID: new(int64(11)), EventType: "issue_comment", Body: "original", CreatedAt: old, DedupeKey: "issue-comment-11"},
							}))
						}
					}
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct{ Variables struct{ IDs []string } }
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&request)) {
					return
				}
				ids := request.Variables.IDs
				if len(ids) == 0 {
					assert.NotEmpty(t, tc.singles, "unexpected comment visibility query")
					_, _ = w.Write([]byte(`{"data":{"repository":{"issue":{"comments":{"nodes":[],"pageInfo":{"hasNextPage":false}}}}}}`))
					return
				}
				batches = append(batches, len(ids))
				if tc.name == "comments" && len(batches) == 1 {
					// The next batch should accept a write made while this one was in flight.
					row, err := d.GetIssueByRepoIDAndNumber(ctx, repoIDs["repo"], 11)
					if !assert.NoError(t, err) || !assert.NotNil(t, row) {
						return
					}
					row.Title = "Changed before the second batch"
					_, err = d.UpsertIssue(ctx, row)
					assert.NoError(t, err)
				}
				if tc.name == "failed query" {
					_, _ = w.Write([]byte(`{"errors":[{"message":"query failed"}]}`))
					return
				}
				var nodes []any
				name, _, _ := strings.Cut(ids[0], ":")
				for _, id := range ids {
					repo, num, _ := strings.Cut(id, ":")
					assert.Equal(t, name, repo)
					n, err := strconv.Atoi(num)
					assert.NoError(t, err)
					if n == 1 && tc.name == "missing first" {
						nodes = append(nodes, nil)
						continue
					}
					node := bulkRefreshTestNode(n, now, true)
					node["repository"] = map[string]any{"databaseId": testRepoID("owner", repo)}
					node["id"], node["title"] = id, repo
					if n == 1 && tc.name == "comments" {
						node["comments"] = map[string]any{"totalCount": 1, "nodes": []map[string]any{{
							"databaseId": 11, "body": "edited", "createdAt": old, "updatedAt": now, "author": map[string]any{"login": "alice"},
						}}}
					}
					if n == 2 && tc.name == "concurrent write" {
						row, err := d.GetIssueByRepoIDAndNumber(ctx, repoIDs[repo], n)
						if !assert.NoError(t, err) || !assert.NotNil(t, row) {
							return
						}
						row.Title, row.UpdatedAt = "Newer title", now.Add(time.Minute)
						_, err = d.UpsertIssue(ctx, row)
						assert.NoError(t, err)
					}
					if tc.name == "truncated" {
						node["comments"] = map[string]any{"totalCount": 101, "pageInfo": map[string]any{"hasNextPage": true}}
					}
					nodes = append(nodes, node)
				}
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"nodes": nodes}}))
			}))
			t.Cleanup(server.Close)
			if tc.name != "no fetcher" {
				s.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcher(testTokenSource("token"), "github.com", nil, budget, WithGraphQLEndpointForTesting(server.URL))})
			}
			bucket, err := s.bucketKeyForRepo(repos[0], false)
			require.NoError(t, err)
			eligible := map[string]bool{bucket: true}
			cycles := 1
			if tc.name == "truncated" {
				cycles = tc.count
			}
			for range cycles {
				if tc.name == "truncated" || tc.name == "missing first" {
					// One paced request must let the oldest issue finish even if the batch can't save it.
					budget.now = func() time.Time { return budget.windowStart }
					budget.Reset()
					for budget.CanSpendPaced(2) {
						budget.Spend(1)
					}
					require.True(t, budget.CanSpendPaced(1))
				}
				failed := s.drainDetailQueue(ctx, eligible, s.TrackedRepos())
				s.drainPendingCommentSyncs(ctx, eligible)
				assert.Empty(t, failed)
			}
			assert.Equal(t, tc.batches, batches)
			assert.Equal(t, tc.singles, singles)
			if len(tc.singles) == 0 {
				assert.Empty(t, comments)
			}
			for name, repoID := range repoIDs {
				for n := 1; n <= tc.count; n++ {
					row, err := d.GetIssueByRepoIDAndNumber(ctx, repoID, n)
					require.NoError(t, err)
					require.NotNil(t, row)
					require.NotNil(t, row.DetailFetchedAt)
					assert.False(t, row.DetailFetchedAt.Before(now))
					if tc.name == "interleaved repos" {
						assert.Equal(t, name, row.Title)
					}
					if n == 2 && tc.name == "concurrent write" {
						assert.Equal(t, "Newer title", row.Title)
					}
					if n == 1 && tc.name == "comments" {
						events, err := d.ListIssueEvents(ctx, row.ID)
						require.NoError(t, err)
						require.Len(t, events, 1)
						assert.Equal(t, "edited", events[0].Body)
					}
				}
			}
		})
	}
}
