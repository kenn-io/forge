package github

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
)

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
