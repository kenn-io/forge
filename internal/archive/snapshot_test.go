package archive

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/archive/snapshot"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

func TestSnapshotReadsConfiguredCachedWork(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	now := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	ref := archiveServiceRef(platform.KindGitHub, "github.test", "project")
	repoID := archiveServiceSeedRepo(t, database, ref)
	other := archiveServiceRef(platform.KindGitHub, "github.test", "not-configured")
	otherID := archiveServiceSeedRepo(t, database, other)
	provider := newArchiveServiceProvider(ref.Platform, ref.Host)
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref}, nil, now)
	requireEnsureConfigured(t, service, []platform.RepoRef{ref})
	mrID, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, Number: 7, Title: "Release repair", Author: "author", AuthorAssociation: new("MEMBER"), State: db.MergeRequestStateOpen, IsDraft: true, Body: strings.Repeat("x", 8191) + "e\u0301 and more", CreatedAt: now.Add(-90 * 24 * time.Hour), UpdatedAt: now, Additions: 42, AdditionsKnown: true})
	require.NoError(err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: otherID, Number: 8, Title: "Outside scope", State: db.MergeRequestStateOpen, CreatedAt: now, UpdatedAt: now})
	require.NoError(err)
	err = database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: mrID, EventType: "review", Author: "reviewer", AuthorAssociation: new("CONTRIBUTOR"), Body: strings.Repeat("界", 3000), Summary: "CHANGES_REQUESTED", DedupeKey: "review-1", CreatedAt: now}})
	require.NoError(err)
	for i, created := range []time.Time{now.Add(-7 * 24 * time.Hour), now.Add(-time.Hour), now, now.Add(-8 * 24 * time.Hour)} {
		_, err = database.UpsertIssue(t.Context(), &db.Issue{RepoID: repoID, PlatformID: int64(i + 1), Number: i + 1, Title: "Issue", AuthorAssociation: new("FIRST_TIMER"), State: "open", CreatedAt: created, UpdatedAt: now})
		require.NoError(err)
	}
	before := len(provider.calls)
	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-7 * 24 * time.Hour), End: now})
	require.NoError(err)
	assert.Len(provider.calls, before)
	require.Len(result.Repositories, 1)
	wantProviderID, ok := ref.Key.ID()
	require.True(ok)
	assert.Equal(wantProviderID, result.Repositories[0].ProviderID)
	require.Len(result.PullRequests, 1)
	pr := result.PullRequests[0]
	assert.True(pr.Draft)
	assert.Equal(new("MEMBER"), pr.AuthorAssociation)
	assert.Equal(strings.Repeat("x", 8191), pr.Body, "the accented letter does not fit")
	assert.True(pr.BodyTruncated)
	require.NotNil(pr.Additions)
	assert.Equal(42, *pr.Additions)
	assert.Nil(pr.Deletions, "zero values lack persisted availability metadata")
	require.Len(pr.Reviews, 1)
	assert.Equal("reviewer", pr.Reviews[0].Author)
	assert.Equal(new("CONTRIBUTOR"), pr.Reviews[0].AuthorAssociation)
	assert.Equal(strings.Repeat("界", 682), pr.Reviews[0].Body)
	assert.True(pr.Reviews[0].BodyTruncated)
	require.Len(result.Issues, 2)
	assert.Equal(new("FIRST_TIMER"), result.Issues[0].AuthorAssociation)
	assert.Equal(now, result.ObservedAt)
}

func TestSnapshotMergeStatusObservedAtIsTheOldestObservedTime(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	now := archiveTestTime()
	ref := archiveServiceRef(platform.KindGitHub, "github.test", "project")
	repoID := archiveServiceSeedRepo(t, database, ref)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(ref.Platform, ref.Host))
	require.NoError(err)
	service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref}, nil, now)

	ci := now.Add(-3 * time.Hour)
	review := now.Add(-2 * time.Hour)
	mergeable := now.Add(-1 * time.Hour)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 1, Number: 1, Title: "All observed", State: db.MergeRequestStateOpen,
		CreatedAt: now, UpdatedAt: now,
		CIObservedAt: &ci, ReviewDecisionObservedAt: &review, MergeableStateObservedAt: &mergeable,
	})
	require.NoError(err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 2, Number: 2, Title: "Mergeable time unknown", State: db.MergeRequestStateOpen,
		CreatedAt: now, UpdatedAt: now,
		CIObservedAt: &ci, ReviewDecisionObservedAt: &review,
	})
	require.NoError(err)

	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.NoError(err)
	require.Len(result.PullRequests, 2)

	allObserved := result.PullRequests[0]
	require.NotNil(allObserved.MergeStatusObservedAt)
	assert.True(ci.Equal(*allObserved.MergeStatusObservedAt), "the oldest of the three GitHub times")
	assert.NotContains(allObserved.Gaps, "merge_status_observation_time_unknown")

	oneUnknown := result.PullRequests[1]
	assert.Nil(oneUnknown.MergeStatusObservedAt)
	assert.Contains(oneUnknown.Gaps, "merge_status_observation_time_unknown")
}

func TestSnapshotMergeStatusObservedAtIgnoresReviewDecisionOffGitHub(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	now := archiveTestTime()
	ref := archiveServiceRef(platform.KindGitLab, "gitlab.test", "project")
	repoID := archiveServiceSeedRepo(t, database, ref)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(ref.Platform, ref.Host))
	require.NoError(err)
	service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref}, nil, now)

	ci := now.Add(-2 * time.Hour)
	mergeable := now.Add(-1 * time.Hour)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, Number: 1, Title: "GitLab PR", State: db.MergeRequestStateOpen,
		CreatedAt: now, UpdatedAt: now,
		CIObservedAt: &ci, MergeableStateObservedAt: &mergeable,
	})
	require.NoError(err)

	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.NoError(err)
	require.Len(result.PullRequests, 1)
	pull := result.PullRequests[0]
	require.NotNil(pull.MergeStatusObservedAt, "GitLab never reports a review decision, so it must not count")
	assert.True(ci.Equal(*pull.MergeStatusObservedAt), "the older of CI and mergeable times")
	assert.NotContains(pull.Gaps, "merge_status_observation_time_unknown")
}

func TestMinObservedAtOnEmptyInputIsNilNotZeroTime(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	assert.Nil(minObservedAt(nil))
	assert.Nil(minObservedAt([]*time.Time{}))
}

func TestSnapshotExportsOwnershipAndActivity(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	now := archiveTestTime()
	ref := archiveServiceRef(platform.KindGitHub, "github.test", "project")
	repoID := archiveServiceSeedRepo(t, database, ref)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(ref.Platform, ref.Host))
	require.NoError(err)
	service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref}, nil, now)

	lastActivity := now.Add(-time.Minute)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 1, Number: 1, Title: "Never reported", State: db.MergeRequestStateOpen,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: lastActivity,
	})
	require.NoError(err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 2, Number: 2, Title: "Confirmed empty", State: db.MergeRequestStateOpen,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: lastActivity,
		AssigneesJSON: "[]", ReviewersJSON: "[]",
	})
	require.NoError(err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 3, Number: 3, Title: "Has owners", State: db.MergeRequestStateOpen,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: lastActivity,
		AssigneesJSON: `["alice"]`, ReviewersJSON: `["bob"]`,
	})
	require.NoError(err)
	closedAt := now.Add(-24 * time.Hour)
	issueID, err := database.UpsertIssue(t.Context(), &db.Issue{
		RepoID: repoID, PlatformID: 4, Number: 4, Title: "Closed issue", State: "closed",
		CreatedAt: now.Add(-time.Minute), UpdatedAt: now, LastActivityAt: lastActivity, ClosedAt: &closedAt,
		AssigneesJSON: `["carol"]`,
	})
	require.NoError(err)
	require.NoError(database.ReplaceIssueLabels(t.Context(), repoID, issueID, []db.Label{
		{PlatformID: 12, Name: "bug", UpdatedAt: now}, {PlatformID: 50, Name: "bug", UpdatedAt: now},
	}))

	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.NoError(err)
	require.Len(result.PullRequests, 3)
	require.Len(result.Issues, 1)

	neverReported := result.PullRequests[0]
	assert.Nil(neverReported.Assignees)
	assert.Nil(neverReported.RequestedReviewers)
	require.NotNil(neverReported.LastActivityAt)
	assert.True(lastActivity.Equal(*neverReported.LastActivityAt))
	assert.Nil(neverReported.ClosedAt, "pull requests in scope are always open")

	confirmedEmpty := result.PullRequests[1]
	assert.Equal([]string{}, confirmedEmpty.Assignees)
	assert.Equal([]string{}, confirmedEmpty.RequestedReviewers)

	hasOwners := result.PullRequests[2]
	assert.Equal([]string{"alice"}, hasOwners.Assignees)
	assert.Equal([]string{"bob"}, hasOwners.RequestedReviewers)

	issue := result.Issues[0]
	assert.Equal([]string{"carol"}, issue.Assignees)
	assert.Equal([]string{"bug"}, issue.Labels, "two labels with one name export the name once")
	require.NotNil(issue.LastActivityAt)
	assert.True(lastActivity.Equal(*issue.LastActivityAt))
	require.NotNil(issue.ClosedAt)
	assert.True(closedAt.Equal(*issue.ClosedAt))
}

func TestSnapshotOmitsClosedAtForOpenPullRequests(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := dbtest.Open(t)
	now := archiveTestTime()
	ref := archiveServiceRef(platform.KindGitHub, "github.test", "project")
	repoID := archiveServiceSeedRepo(t, database, ref)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(ref.Platform, ref.Host))
	require.NoError(err)
	service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref}, nil, now)
	// A reopened pull request can still carry its earlier close time.
	earlierClose := now.Add(-24 * time.Hour)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 1, Number: 1, Title: "Reopened", State: db.MergeRequestStateOpen,
		CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now, LastActivityAt: now, ClosedAt: &earlierClose,
	})
	require.NoError(err)

	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.NoError(err)
	require.Len(result.PullRequests, 1)
	assert.Nil(t, result.PullRequests[0].ClosedAt)
}

func TestSnapshotOpenIssueScope(t *testing.T) {
	t.Parallel()
	for _, kind := range []platform.Kind{platform.KindGitHub, platform.KindGitLab, platform.KindForgejo, platform.KindGitea} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			database := dbtest.Open(t)
			now := archiveTestTime()
			ref := archiveServiceRef(kind, "provider.test", "project")
			repoID := archiveServiceSeedRepo(t, database, ref)
			provider := newArchiveServiceProvider(kind, ref.Host)
			registry, err := platform.NewRegistry(provider)
			require.NoError(err)
			service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref}, nil, now)
			_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, Number: 1, Title: "Open fix", State: db.MergeRequestStateOpen, CreatedAt: now.Add(-90 * 24 * time.Hour), UpdatedAt: now})
			require.NoError(err)
			for _, item := range []struct {
				number  int
				state   string
				created time.Time
			}{{2, "open", now.Add(-90 * 24 * time.Hour)}, {3, "closed", now.Add(-time.Minute)}, {4, "closed", now.Add(-90 * 24 * time.Hour)}} {
				id, err := database.UpsertIssue(t.Context(), &db.Issue{RepoID: repoID, PlatformID: int64(item.number), Number: item.number, Title: "Cached issue", State: item.state, CreatedAt: item.created, UpdatedAt: now})
				require.NoError(err)
				if item.number == 4 {
					require.NoError(database.UpsertIssueEvents(t.Context(), []db.IssueEvent{{IssueID: id, EventType: "cross_referenced", DedupeKey: "reference-1", CreatedAt: now, MetadataJSON: `{"source_type":"PullRequest","source_owner":"owner","source_repo":"project","source_number":1,"source_url":"https://provider.test/owner/project/pull/1"}`}}))
				}
			}
			options := SnapshotOptions{Start: now.Add(-time.Hour), End: now, Repositories: []platform.RepoRef{ref}}
			window, err := service.Snapshot(t.Context(), options)
			require.NoError(err)
			require.Len(window.Issues, 2)
			assert.Equal([]int{3, 4}, []int{window.Issues[0].Number, window.Issues[1].Number})
			options.IssueScope = "open"
			open, err := service.Snapshot(t.Context(), options)
			require.NoError(err)
			assert.Equal("open", open.IssueScope)
			require.Len(open.Issues, 2)
			assert.Equal([]int{2, 4}, []int{open.Issues[0].Number, open.Issues[1].Number})
			require.Len(open.Relations, 1)
			assert.Equal(open.Issues[1].ID, open.Relations[0].TargetID)
			assert.Empty(provider.calls)
			options.IssueScope = "unsupported"
			_, err = service.Snapshot(t.Context(), options)
			require.Error(err)
		})
	}
}

func TestSnapshotOpenIssueScopeKeepsExportLimit(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	now := archiveTestTime()
	ref := archiveServiceRef(platform.KindGitHub, "provider.test", "project")
	repoID := archiveServiceSeedRepo(t, database, ref)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(ref.Platform, ref.Host))
	require.NoError(err)
	service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref}, nil, now)
	service.SetSnapshotLimitsForTesting(4, 0)
	_, err = database.WriteDB().ExecContext(t.Context(), `
 WITH RECURSIVE sequence(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM sequence WHERE n<5)
 INSERT INTO forge_issues(repo_id,platform_id,number,title,state,created_at,updated_at,last_activity_at)
 SELECT ?, n, n, 'Old open issue', 'open', ?, ?, ? FROM sequence`, repoID, now.Add(-30*24*time.Hour), now, now)
	require.NoError(err)
	options := SnapshotOptions{Start: now.Add(-time.Hour), End: now}
	window, err := service.Snapshot(t.Context(), options)
	require.NoError(err)
	assert.Empty(window.Issues)
	options.IssueScope = "open"
	result, err := service.Snapshot(t.Context(), options)
	require.ErrorIs(err, snapshot.ErrTooLarge)
	assert.Empty(result.Issues, "oversized exports fail instead of silently dropping issues")
}

func TestSnapshotDistinguishesUnknownHeadRepository(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, head string
		kind       platform.Kind
		clone      string
		stale      bool
		want       *bool
	}{
		{name: "same", head: "https://github.test/owner/project.git", want: new(true)},
		{name: "fork", head: "https://github.test/contributor/project.git", want: new(false)},
		{name: "same without git suffix", head: "https://github.test/owner/project", want: new(true)},
		{name: "same with other casing", head: "https://GitHub.test/Owner/Project.git", want: new(true)},
		{name: "another port", head: "https://github.test:8443/owner/project.git", want: new(false)},
		{name: "malformed", head: "https://github.test/%zz/project.git"},
		{name: "no repository path", head: "https://github.test/project.git"},
		{name: "data center behind another address", kind: platform.KindBitbucket, clone: "https://code.test/scm/owner/project.git", head: "https://code.test/scm/OWNER/project.git", want: new(true)},
		{name: "data center fork behind another address", kind: platform.KindBitbucket, clone: "https://code.test/scm/owner/project.git", head: "https://code.test/scm/~contributor/project.git", want: new(false)},
		{name: "missing"},
		{name: "stale", head: "https://github.test/owner/project.git", stale: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			database := dbtest.Open(t)
			now := archiveTestTime()
			ref := archiveServiceRef(cmp.Or(test.kind, platform.KindGitHub), "github.test", "project")
			ref.CloneURL = cmp.Or(test.clone, "https://github.test/owner/project.git")
			repoID := archiveServiceSeedRepo(t, database, ref)
			_, err := database.WriteDB().ExecContext(t.Context(), `UPDATE forge_repos SET clone_url=? WHERE id=?`, ref.CloneURL, repoID)
			require.NoError(err)
			registry, err := platform.NewRegistry(newArchiveServiceProvider(ref.Platform, ref.Host))
			require.NoError(err)
			service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref}, nil, now)
			mrID, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, Number: 1, Title: "Cached work", State: db.MergeRequestStateOpen, HeadRepoCloneURL: test.head, CreatedAt: now, UpdatedAt: now})
			require.NoError(err)
			if test.stale {
				_, err = database.WriteDB().ExecContext(t.Context(), `UPDATE forge_merge_requests SET head_repo_identity_stale=1 WHERE id=?`, mrID)
				require.NoError(err)
			}
			result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
			require.NoError(err)
			require.Len(result.PullRequests, 1)
			assert.Equal(t, test.want, result.PullRequests[0].HeadInSameRepository)
		})
	}
}

func TestSnapshotRetainsStableIdentityAndOneReadView(t *testing.T) {
	t.Parallel()
	for _, kind := range []platform.Kind{platform.KindGitHub, platform.KindGitLab, platform.KindForgejo, platform.KindGitea} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			database := dbtest.Open(t)
			now := archiveTestTime()
			ref := archiveServiceRef(kind, "provider.test", "before")
			repoID := archiveServiceSeedRepo(t, database, ref)
			registry, err := platform.NewRegistry(newArchiveServiceProvider(kind, ref.Host))
			require.NoError(err)
			service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref}, nil, now)
			requireEnsureConfigured(t, service, []platform.RepoRef{ref})
			_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, Number: 1, Title: "Cached", State: db.MergeRequestStateOpen, CreatedAt: now, UpdatedAt: now})
			require.NoError(err)
			issueID, err := database.UpsertIssue(t.Context(), &db.Issue{RepoID: repoID, PlatformID: 3, Number: 3, Title: "Older linked issue", State: "open", CreatedAt: now.Add(-30 * 24 * time.Hour), UpdatedAt: now})
			require.NoError(err)
			require.NoError(database.UpsertIssueEvents(t.Context(), []db.IssueEvent{{IssueID: issueID, EventType: "cross_referenced", DedupeKey: "reference-1", CreatedAt: now, MetadataJSON: `{"source_type":"PullRequest","source_owner":"owner","source_repo":"before","source_number":1,"source_url":"https://provider.test/owner/before/pull/1"}`}}))
			first, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
			require.NoError(err)
			require.Len(first.PullRequests, 1)
			require.Len(first.Relations, 1)
			renamed := ref
			renamed.Name = "after"
			renamed.RepoPath = "owner/after"
			entry, err := database.ObserveRepository(t.Context(), platformdb.DBRepoIdentity(renamed))
			require.NoError(err)
			assert.Equal(repoID, entry.Repository.ID)
			second, err := service.snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now}, func() error {
				_, writeErr := database.UpsertIssue(t.Context(), &db.Issue{RepoID: repoID, Number: 2, Title: "Concurrent", State: "open", CreatedAt: now.Add(-time.Minute), UpdatedAt: now})
				return writeErr
			})
			require.NoError(err)
			require.Len(second.PullRequests, 1)
			assert.Equal(first.PullRequests[0].ID, second.PullRequests[0].ID)
			assert.Equal("owner/after", second.Repositories[0].Path)
			require.Len(second.Issues, 1, "retain the old linked issue, excluding the concurrent write")
			assert.Equal(3, second.Issues[0].Number)
			assert.Equal(first.Relations, second.Relations, "renames must preserve references")
			third, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
			require.NoError(err)
			assert.Len(third.Issues, 2)

			replacement := ref
			refID, ok := ref.Key.ID()
			require.True(ok)
			replacement.Key = platform.RepositoryIDKey(refID + 1)
			entry, err = database.ObserveRepository(t.Context(), platformdb.DBRepoIdentity(replacement))
			require.NoError(err)
			_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: entry.Repository.ID, Number: 1, Title: "Different repository", State: db.MergeRequestStateOpen, CreatedAt: now, UpdatedAt: now})
			require.NoError(err)
			fourth, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
			require.NoError(err)
			assert.Equal(first.Relations, fourth.Relations,
				"a reference keeps the repository that held its route when observed, even after the route is reused")
			require.Len(fourth.PullRequests, 1)
			assert.NotContains(fourth.PullRequests[0].Gaps, "unresolved_issue_reference")
			bothService := newArchiveTestService(t, database, registry, []platform.RepoRef{ref, replacement}, nil, now)
			both, err := bothService.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
			require.NoError(err)
			assert.Equal(first.Relations, both.Relations,
				"the route's new repository never gains the old repository's references")
			require.Len(both.PullRequests, 2)
			for _, pull := range both.PullRequests {
				assert.NotContains(pull.Gaps, "unresolved_issue_reference")
			}
			require.NoError(database.UpsertIssueEvents(t.Context(), []db.IssueEvent{{IssueID: issueID, EventType: "cross_referenced", DedupeKey: "reference-1", CreatedAt: now, MetadataJSON: `{"source_type":"PullRequest","source_owner":"owner","source_repo":"after","source_number":1,"source_url":"https://provider.test/owner/after/pull/1"}`}}))
			refreshed, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
			require.NoError(err)
			require.Len(refreshed.Relations, 1, "one event must remain one link after a renamed reference is refreshed")
			assert.Equal("https://provider.test/owner/after/pull/1", refreshed.Relations[0].URL)
			assert.NotContains(refreshed.PullRequests[0].Gaps, "unresolved_issue_reference")
		})
	}
}

func TestSnapshotPreflightsReviewVolume(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	now := archiveTestTime()
	ref := archiveServiceRef(platform.KindGitHub, "github.test", "large")
	repoID := archiveServiceSeedRepo(t, database, ref)
	small := archiveServiceRef(platform.KindGitHub, "github.test", "small")
	smallID := archiveServiceSeedRepo(t, database, small)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(ref.Platform, ref.Host))
	require.NoError(err)
	service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref, small}, nil, now)
	service.SetSnapshotLimitsForTesting(10, 16384)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: smallID, Number: 2, Title: "Small repository", State: db.MergeRequestStateOpen, CreatedAt: now, UpdatedAt: now})
	require.NoError(err)
	mrID, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, Number: 1, Title: "Long review history", State: db.MergeRequestStateOpen, CreatedAt: now, UpdatedAt: now})
	require.NoError(err)
	_, err = database.WriteDB().ExecContext(t.Context(), `
		WITH RECURSIVE sequence(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM sequence WHERE n<8)
		INSERT INTO forge_mr_events (merge_request_id,event_type,dedupe_key,created_at)
		SELECT ?, 'review', 'review-' || n, ? FROM sequence`, mrID, now)
	require.NoError(err)
	boundary, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.NoError(err, "two PRs plus 8 reviews fit the 10-record limit")
	require.Len(boundary.PullRequests, 2)
	assert.Equal(8, len(boundary.PullRequests[0].Reviews)+len(boundary.PullRequests[1].Reviews))
	require.NoError(database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: mrID, EventType: "review", DedupeKey: "one-over", CreatedAt: now}}))
	_, err = service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.ErrorIs(err, snapshot.ErrTooLarge)
	scoped, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, Repositories: []platform.RepoRef{small}})
	require.NoError(err)
	require.Len(scoped.Repositories, 1)
	require.Len(scoped.PullRequests, 1)
	assert.Equal("Small repository", scoped.PullRequests[0].Title)

	// Fewer records can still exceed the text budget through untruncated metadata.
	_, err = database.WriteDB().ExecContext(t.Context(), `DELETE FROM forge_mr_events WHERE merge_request_id=? AND id % 2=0`, mrID)
	require.NoError(err)
	_, err = database.WriteDB().ExecContext(t.Context(), `UPDATE forge_mr_events SET direct_url=? WHERE merge_request_id=?`, strings.Repeat("u", 8192), mrID)
	require.NoError(err)
	_, err = service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.ErrorIs(err, snapshot.ErrTooLarge)
}

func TestSnapshotResponseByteBoundary(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	now := archiveTestTime()
	ref := archiveServiceRef(platform.KindGitHub, "github.test", "project")
	repoID := archiveServiceSeedRepo(t, database, ref)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(ref.Platform, ref.Host))
	require.NoError(err)
	service := newArchiveTestService(t, database, registry, []platform.RepoRef{ref}, nil, now)
	const maxBytes = 64 << 10
	service.SetSnapshotLimitsForTesting(0, maxBytes)
	mrID, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, Number: 1, Title: "x", State: db.MergeRequestStateOpen, CreatedAt: now, UpdatedAt: now})
	require.NoError(err)
	opts := SnapshotOptions{Start: now.Add(-time.Hour), End: now}
	baseline, err := service.Snapshot(t.Context(), opts)
	require.NoError(err)
	encoded, err := json.Marshal(baseline)
	require.NoError(err)
	// Pad an untruncated ASCII field to the response budget, including JSON overhead.
	title := strings.Repeat("x", maxBytes-len(encoded)+1)
	_, err = database.WriteDB().ExecContext(t.Context(), `UPDATE forge_merge_requests SET title=? WHERE id=?`, title, mrID)
	require.NoError(err)
	boundary, err := service.Snapshot(t.Context(), opts)
	require.NoError(err)
	encoded, err = json.Marshal(boundary)
	require.NoError(err)
	assert.Len(encoded, maxBytes)
	require.Len(boundary.PullRequests, 1)
	assert.Equal(title, boundary.PullRequests[0].Title)

	_, err = database.WriteDB().ExecContext(t.Context(), `UPDATE forge_merge_requests SET title=title || 'x' WHERE id=?`, mrID)
	require.NoError(err)
	_, err = service.Snapshot(t.Context(), opts)
	require.ErrorIs(err, snapshot.ErrTooLarge, "one byte above the response budget must fail")
}

func TestSnapshotCurrentCloser(t *testing.T) {
	database, service, repoID, now := newPullScopeSnapshotFixture(t)
	closedAt := now.Add(-time.Minute)
	id, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, State: db.MergeRequestStateClosed, CreatedAt: now.Add(-time.Hour), UpdatedAt: now, ClosedAt: &closedAt, DetailFetchedAt: &now})
	require.NoError(t, err)
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{
		{MergeRequestID: id, EventType: "closed", Author: "old-closer", DedupeKey: "old-close", CreatedAt: now.Add(-3 * time.Minute)},
		{MergeRequestID: id, EventType: "closed", Author: "current-closer", DedupeKey: "current-close", CreatedAt: closedAt},
	}))
	opts := SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"}
	result, err := service.Snapshot(t.Context(), opts)
	require.NoError(t, err)
	require.Equal(t, new("current-closer"), result.PullRequests[0].ClosedBy)
	_, err = database.WriteDB().ExecContext(t.Context(), `DELETE FROM forge_mr_events WHERE merge_request_id=? AND dedupe_key='current-close'`, id)
	require.NoError(t, err)
	result, err = service.Snapshot(t.Context(), opts)
	require.NoError(t, err)
	require.Nil(t, result.PullRequests[0].ClosedBy)
	require.Contains(t, result.PullRequests[0].Gaps, "closer_unknown")
	closed := now.Add(-time.Minute)
	mergedID, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 2, Number: 2, State: db.MergeRequestStateMerged, ClosedAt: &closed, MergedAt: &closed, CreatedAt: now.Add(-time.Hour), UpdatedAt: now})
	require.NoError(t, err)
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{
		{MergeRequestID: mergedID, EventType: "merged", Author: "merger", DedupeKey: "merged", CreatedAt: closed},
		{MergeRequestID: mergedID, EventType: "closed", Author: "closer", DedupeKey: "closed", CreatedAt: closed},
	}))
	result, err = service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 2)
	assert.Equal(t, new("merger"), result.PullRequests[1].ClosedBy)
}

func TestSnapshotRecentlyClosedPullRequests(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database, service, repoID, now := newPullScopeSnapshotFixture(t)
	closed := now.Add(-30 * 24 * time.Hour)
	old := closed.Add(-time.Second)
	original, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Title: "Original", Author: "contributor", State: db.MergeRequestStateClosed, CreatedAt: old, UpdatedAt: now, ClosedAt: &closed})
	require.NoError(err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 2, Number: 2, Title: "Rebuild", Author: "bot", State: db.MergeRequestStateMerged, CreatedAt: old.Add(-20 * 24 * time.Hour), UpdatedAt: now, MergedAt: new(now.Add(-45 * 24 * time.Hour))})
	require.NoError(err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 3, Number: 3, Title: "Old", State: db.MergeRequestStateClosed, CreatedAt: old, UpdatedAt: now, ClosedAt: &old})
	require.NoError(err)
	mergedAt := now.Add(-time.Hour)
	merged, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 4, Number: 4, Title: "Merged", State: db.MergeRequestStateMerged, CreatedAt: old, UpdatedAt: now, MergedAt: &mergedAt})
	require.NoError(err)
	require.NoError(database.UpsertMREvents(t.Context(), []db.MREvent{
		{MergeRequestID: original, EventType: "cross_referenced", MetadataJSON: `{"source_type":"PullRequest","source_owner":"owner","source_repo":"project","source_number":2,"source_url":"https://github.test/pull/2","is_cross_repository":false}`, DedupeKey: "reference", CreatedAt: now},
		{MergeRequestID: merged, EventType: "issue_comment", Body: "Unknown author", DedupeKey: "empty-author", CreatedAt: now},
	}))
	options := SnapshotOptions{Start: now.Add(-time.Hour), End: now}
	normal, err := service.Snapshot(t.Context(), options)
	require.NoError(err)
	require.Empty(normal.PullRequests)
	require.Empty(normal.Relations)
	options.PullRequestScope = "recently_closed"
	result, err := service.Snapshot(t.Context(), options)
	require.NoError(err)
	require.Equal("recently_closed", result.PullRequestScope)
	require.Len(result.PullRequests, 2)
	require.Equal(&mergedAt, result.PullRequests[1].ClosedAt)
	require.Empty(result.PullRequests[1].Comments)
	require.Contains(result.PullRequests[1].Gaps, "comment_author_association_unknown")
	require.Equal(db.MergeRequestStateClosed, db.MergeRequestState(result.PullRequests[0].State))
	require.Equal(&closed, result.PullRequests[0].ClosedAt)
	require.Len(result.Relations, 1)
	require.Equal(strings.TrimSuffix(result.PullRequests[0].ID, ":1")+":2", result.Relations[0].SourceID)
	require.Equal(result.PullRequests[0].ID, result.Relations[0].TargetID)
	require.Equal("https://github.test/pull/2", result.Relations[0].URL)
}

func TestSnapshotReferenceFromRecentSourceKeepsRootWindow(t *testing.T) {
	database, service, repoID, now := newPullScopeSnapshotFixture(t)
	old := now.Add(-45 * 24 * time.Hour)
	original, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, State: db.MergeRequestStateClosed, CreatedAt: old, UpdatedAt: now, ClosedAt: &old})
	require.NoError(t, err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 2, Number: 2, State: db.MergeRequestStateOpen, CreatedAt: old, UpdatedAt: now})
	require.NoError(t, err)
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: original, EventType: "cross_referenced", MetadataJSON: `{"source_type":"PullRequest","source_number":2,"source_url":"https://github.test/pull/2","is_cross_repository":false}`, DedupeKey: "reference", CreatedAt: now}}))
	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: old, End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 1)
	require.Len(t, result.Relations, 1)
	assert.Equal(t, result.PullRequests[0].ID, result.Relations[0].SourceID)
	assert.Equal(t, strings.TrimSuffix(result.PullRequests[0].ID, ":2")+":1", result.Relations[0].TargetID)
}

func newPullScopeSnapshotFixture(tb testing.TB) (*db.DB, *Service, int64, time.Time) {
	tb.Helper()
	now := archiveTestTime()
	database := dbtest.Open(tb)
	ref := archiveServiceRef(platform.KindGitHub, "github.test", "project")
	repoID := archiveServiceSeedRepo(tb, database, ref)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(ref.Platform, ref.Host))
	require.NoError(tb, err)
	return database, newArchiveTestService(tb, database, registry, []platform.RepoRef{ref}, nil, now), repoID, now
}

func TestSnapshotContributorBodyClassification(t *testing.T) {
	database, service, repoID, now := newPullScopeSnapshotFixture(t)
	body := strings.Repeat("x", 8200) + " footer"
	for i, fixture := range []struct {
		author      string
		association *string
		account     *string
	}{
		{"contributor", new("CONTRIBUTOR"), new("user")},
		{"author", nil, new("bot")},
		{"author", new("CONTRIBUTOR"), nil},
	} {
		_, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: int64(i + 1), Number: i + 1, Author: fixture.author, AuthorAssociation: fixture.association, AuthorAccountType: fixture.account, Body: body, State: db.MergeRequestStateOpen, CreatedAt: now.Add(-time.Hour), UpdatedAt: now})
		require.NoError(t, err)
	}
	normal, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.NoError(t, err)
	require.Len(t, normal.PullRequests, 3)
	assert.Equal(t, "author", normal.PullRequests[1].Author)
	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 3)
	assert.Equal(t, body, result.PullRequests[0].Body)
	assert.False(t, result.PullRequests[0].BodyTruncated)
	assert.Equal(t, "author[bot]", result.PullRequests[1].Author)
	assert.NotContains(t, result.PullRequests[1].Gaps, "contributor_classification_unknown")
	assert.True(t, result.PullRequests[1].BodyTruncated)
	assert.True(t, result.PullRequests[2].BodyTruncated)
	assert.Contains(t, result.PullRequests[2].Gaps, "contributor_classification_unknown")
}

func TestSnapshotStaleDetailMarksActivityIncomplete(t *testing.T) {
	database, service, repoID, now := newPullScopeSnapshotFixture(t)
	stale := now.Add(-time.Hour)
	for i, fetched := range []*time.Time{&stale, &now, nil} {
		_, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: int64(i + 1), Number: i + 1, Author: "author", State: db.MergeRequestStateOpen, CreatedAt: stale, UpdatedAt: now, DetailFetchedAt: fetched})
		require.NoError(t, err)
	}
	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: stale, End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 3)
	assert.Contains(t, result.PullRequests[0].Gaps, "activity_incomplete")
	assert.NotContains(t, result.PullRequests[1].Gaps, "activity_incomplete")
	assert.Contains(t, result.PullRequests[2].Gaps, "activity_incomplete")
}

func TestSnapshotCrossRepositoryReferenceFromRoot(t *testing.T) {
	database := dbtest.Open(t)
	now := archiveTestTime()
	first := archiveServiceRef(platform.KindGitHub, "github.test", "project-a")
	second := archiveServiceRef(platform.KindGitHub, "github.test", "project-b")
	first.Key = platform.RepositoryIDKey(101)
	second.Key = platform.RepositoryIDKey(202)
	firstID := archiveServiceSeedRepo(t, database, first)
	secondID := archiveServiceSeedRepo(t, database, second)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(first.Platform, first.Host))
	require.NoError(t, err)
	service := newArchiveTestService(t, database, registry, []platform.RepoRef{first, second}, nil, now)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: firstID, PlatformID: 1, Number: 1, State: db.MergeRequestStateOpen, CreatedAt: now.Add(-time.Hour), UpdatedAt: now})
	require.NoError(t, err)
	old := now.Add(-24 * time.Hour)
	target, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: secondID, PlatformID: 2, Number: 2, State: db.MergeRequestStateClosed, ClosedAt: &old, CreatedAt: old, UpdatedAt: now})
	require.NoError(t, err)
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: target, EventType: "cross_referenced", DedupeKey: "ref", CreatedAt: now, MetadataJSON: `{"source_type":"PullRequest","source_number":1,"source_repo_id":101,"source_owner":"old-owner","source_repo":"old-name","is_cross_repository":true}`}}))
	for _, refs := range [][]platform.RepoRef{{first}, {second}, nil} {
		result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed", Repositories: refs})
		require.NoError(t, err)
		require.Len(t, result.Relations, 1)
		assert.Equal(t, "github:github.test:101:pull_request:1", result.Relations[0].SourceID)
		assert.Equal(t, "github:github.test:202:pull_request:2", result.Relations[0].TargetID)
	}
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{
		{MergeRequestID: target, EventType: "cross_referenced", DedupeKey: "uncached", CreatedAt: now, MetadataJSON: `{"source_type":"PullRequest","source_number":3,"source_repo_id":9876543210,"source_url":"https://github.test/other/repo/pull/3","is_cross_repository":true}`},
		{MergeRequestID: target, EventType: "cross_referenced", DedupeKey: "unknown", CreatedAt: now, MetadataJSON: `{"source_type":"PullRequest","source_number":4,"is_cross_repository":true}`},
	}))
	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed", Repositories: []platform.RepoRef{second}})
	require.NoError(t, err)
	require.Len(t, result.Relations, 2)
	assert.Equal(t, "github:github.test:9876543210:pull_request:3", result.Relations[0].SourceID)
	assert.Equal(t, "github:github.test:202:pull_request:2", result.Relations[0].TargetID)
	require.Len(t, result.PullRequests, 1)
	assert.Contains(t, result.PullRequests[0].Gaps, "reference_identity_unknown")
}

func TestSnapshotActionRoleEvidence(t *testing.T) {
	database, service, repoID, now := newPullScopeSnapshotFixture(t)
	id, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Author: "author", State: db.MergeRequestStateOpen, CreatedAt: now.Add(-time.Hour), UpdatedAt: now})
	require.NoError(t, err)
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{
		{MergeRequestID: id, EventType: "issue_comment", Author: "maintainer", AuthorAssociation: new("MEMBER"), MetadataJSON: `{"actor_account_type":"user"}`, DedupeKey: "human", CreatedAt: now.Add(-3 * time.Minute)},
		{MergeRequestID: id, EventType: "issue_comment", Author: "author", AuthorAssociation: new("CONTRIBUTOR"), MetadataJSON: `{"actor_account_type":"user"}`, DedupeKey: "author", CreatedAt: now.Add(-time.Minute)},
	}))
	assignment := platformgithub.NormalizeTimelineEvent(platform.RepoRef{}, 1, platformgithub.PullRequestTimelineEvent{NodeID: "assignment", EventType: "assigned", Actor: "maintainer", ActorAccountType: "User", Assignee: "maintainer", CreatedAt: now})
	require.NotNil(t, assignment)
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: id, EventType: assignment.EventType, Author: assignment.Author, AuthorAssociation: assignment.AuthorAssociation, MetadataJSON: assignment.MetadataJSON, DedupeKey: assignment.DedupeKey, CreatedAt: assignment.CreatedAt}}))
	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 1)
	assert.Equal(t, &snapshot.SnapshotAction{Kind: "comment", Actor: "author", OccurredAt: now.Add(-time.Minute)}, result.PullRequests[0].LastAuthorAction)
	assert.Equal(t, &snapshot.SnapshotAction{Kind: "assigned", Actor: "maintainer", OccurredAt: now}, result.PullRequests[0].LastMaintainerAction)
	assert.NotContains(t, result.PullRequests[0].Gaps, "actor_role_unknown")
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: id, EventType: "assigned", Author: "unknown", MetadataJSON: `{"actor_account_type":"user"}`, DedupeKey: "unknown", CreatedAt: now.Add(time.Minute)}}))
	result, err = service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 1)
	assert.Contains(t, result.PullRequests[0].Gaps, "actor_role_unknown")
}

func TestSnapshotPushRoleEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, actor, kind, authorRole string
		unlinked                      bool
	}{
		{"maintainer commit", "maintainer", "commit", "CONTRIBUTOR", false},
		{"maintainer force push", "maintainer", "force_push", "CONTRIBUTOR", false},
		{"author commit", "author", "commit", "CONTRIBUTOR", false},
		{"unclassified author commit", "author", "commit", "", false},
		{"unlinked author signature", "author", "commit", "CONTRIBUTOR", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, service, repoID, now := newPullScopeSnapshotFixture(t)
			id, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Author: "author", AuthorAssociation: &tc.authorRole, AuthorAccountType: new("user"), PlatformHeadSHA: "head", State: db.MergeRequestStateOpen, CreatedAt: now.Add(-time.Hour), UpdatedAt: now})
			require.NoError(t, err)
			require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: id, EventType: "issue_comment", Author: "maintainer", AuthorAssociation: new("MEMBER"), MetadataJSON: `{"actor_account_type":"user"}`, DedupeKey: "comment", CreatedAt: now.Add(-time.Minute)}}))
			var action platform.MergeRequestEvent
			if tc.kind == "commit" {
				commit := &gh.RepositoryCommit{SHA: new("head"), Commit: &gh.Commit{Committer: &gh.CommitAuthor{Name: &tc.actor, Date: &gh.Timestamp{Time: now}}}}
				if !tc.unlinked {
					commit.Committer = &gh.User{Login: &tc.actor, Type: new("User")}
				}
				action = platformgithub.NormalizeCommitEvent(platform.RepoRef{}, 1, commit)
			} else {
				action = *platformgithub.NormalizeTimelineEvent(platform.RepoRef{}, 1, platformgithub.PullRequestTimelineEvent{NodeID: "push", EventType: "force_push", Actor: tc.actor, ActorAccountType: "User", CreatedAt: now})
			}
			require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: id, EventType: action.EventType, Author: action.Author, AuthorAssociation: action.AuthorAssociation, Summary: action.Summary, MetadataJSON: action.MetadataJSON, DedupeKey: action.DedupeKey, CreatedAt: action.CreatedAt}}))
			result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
			require.NoError(t, err)
			require.Len(t, result.PullRequests, 1)
			want := &snapshot.SnapshotAction{Kind: "push", Actor: tc.actor, OccurredAt: now}
			if tc.kind == "force_push" {
				want.Kind = "force_push"
			}
			if tc.unlinked {
				assert.Nil(t, result.PullRequests[0].LastAuthorAction)
			} else if tc.actor == "author" {
				assert.Equal(t, want, result.PullRequests[0].LastAuthorAction)
			} else {
				assert.Equal(t, want, result.PullRequests[0].LastMaintainerAction)
			}
			assert.Equal(t, tc.unlinked || tc.authorRole == "", slices.Contains(result.PullRequests[0].Gaps, "actor_role_unknown"))
		})
	}
}

func TestDefaultSnapshotWithOpenAndClosedPullComments(t *testing.T) {
	t.Parallel()
	database, service, repoID, now := newPullScopeSnapshotFixture(t)
	// The three open pulls fit this cap; their 18 comments would not, so the
	// default scope must leave comments out of the preflight count.
	service.SetSnapshotLimitsForTesting(5, 0)
	var events []db.MREvent
	closedAt := now.Add(-time.Minute)
	for i := range 6 {
		state := db.MergeRequestStateOpen
		var closed *time.Time
		if i >= 3 {
			state = db.MergeRequestStateClosed
			closed = &closedAt
		}
		id, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: int64(i + 1), Number: i + 1, Author: "author", State: state, ClosedAt: closed, CreatedAt: now.Add(-time.Hour), UpdatedAt: now})
		require.NoError(t, err)
		for j := range 3 {
			events = append(events, db.MREvent{MergeRequestID: id, EventType: "issue_comment", Author: "maintainer", AuthorAssociation: new("MEMBER"), MetadataJSON: `{"actor_account_type":"user"}`, DedupeKey: fmt.Sprintf("comment-%d", j), CreatedAt: now})
		}
	}
	require.NoError(t, database.UpsertMREvents(t.Context(), events))

	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.NoError(t, err)
	assert.Len(t, result.PullRequests, 3)
}

func BenchmarkDefaultSnapshotWithOpenAndClosedPullComments(b *testing.B) {
	database, service, repoID, now := newPullScopeSnapshotFixture(b)
	events := make([]db.MREvent, 0, 31000)
	closedAt := now.Add(-time.Minute)
	for i := range 1500 {
		state := db.MergeRequestStateOpen
		var closed *time.Time
		if i >= 750 {
			state = db.MergeRequestStateClosed
			closed = &closedAt
		}
		id, err := database.UpsertMergeRequest(b.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: int64(i + 1), Number: i + 1, Author: "author", State: state, ClosedAt: closed, CreatedAt: now.Add(-time.Hour), UpdatedAt: now})
		require.NoError(b, err)
		count := 20
		if i < 1000 {
			count++
		}
		for j := range count {
			events = append(events, db.MREvent{MergeRequestID: id, EventType: "issue_comment", Author: "maintainer", AuthorAssociation: new("MEMBER"), MetadataJSON: `{"actor_account_type":"user"}`, DedupeKey: fmt.Sprintf("comment-%d", j), CreatedAt: now})
		}
	}
	require.NoError(b, database.UpsertMREvents(b.Context(), events))

	opts := SnapshotOptions{Start: now.Add(-time.Hour), End: now}
	for b.Loop() {
		result, err := service.Snapshot(b.Context(), opts)
		require.NoError(b, err)
		require.Len(b, result.PullRequests, 750)
	}
}

func TestSnapshotIncludesCachedMemberClosingCommentWithoutAccountType(t *testing.T) {
	for _, tc := range []struct {
		name, author, association, metadata          string
		comment, action, unknown, associationUnknown bool
	}{
		{"author", "contributor", "CONTRIBUTOR", `{"actor_account_type":"user"}`, true, false, false, false},
		{"contributor", "other", "CONTRIBUTOR", `{"actor_account_type":"user"}`, false, false, false, false},
		{"member", "maintainer", "MEMBER", "", true, false, true, false},
		{"owner", "maintainer", "OWNER", "", true, false, true, false},
		{"collaborator", "maintainer", "COLLABORATOR", "", true, false, true, false},
		{"typed bot", "maintainer", "MEMBER", `{"actor_account_type":"bot"}`, false, false, false, false},
		{"suffixed bot", "maintainer[bot]", "MEMBER", "", false, false, false, false},
		{"unknown association", "maintainer", "", "", false, false, true, true},
		{"typed user", "maintainer", "MEMBER", `{"actor_account_type":"user"}`, true, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, service, repoID, now := newPullScopeSnapshotFixture(t)
			closed := now.Add(-time.Hour)
			id, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Author: "contributor", State: db.MergeRequestStateClosed, CreatedAt: now.Add(-60 * 24 * time.Hour), UpdatedAt: now, ClosedAt: &closed})
			require.NoError(t, err)
			require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: id, EventType: "issue_comment", Author: tc.author, AuthorAssociation: &tc.association, MetadataJSON: tc.metadata, Body: "Closing because the replacement covers this change.", DedupeKey: "closing-comment", CreatedAt: closed}}))
			result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
			require.NoError(t, err)
			require.Len(t, result.PullRequests, 1)
			pull := result.PullRequests[0]
			if tc.comment {
				require.Len(t, pull.Comments, 1)
				assert.Equal(t, "Closing because the replacement covers this change.", pull.Comments[0].Body)
			} else {
				assert.Empty(t, pull.Comments)
			}
			assert.Equal(t, tc.action, pull.LastMaintainerAction != nil)
			assert.Equal(t, tc.unknown, slices.Contains(pull.Gaps, "actor_role_unknown"))
			assert.Equal(t, tc.associationUnknown, slices.Contains(pull.Gaps, "comment_author_association_unknown"))
		})
	}
}

func TestSnapshotCachedActorTypes(t *testing.T) {
	for _, kind := range []string{"review", "assigned", "force_push"} {
		for _, account := range []string{"", "user", "bot"} {
			t.Run(kind+"/"+account, func(t *testing.T) {
				database, service, repoID, now := newPullScopeSnapshotFixture(t)
				closed := now.Add(-time.Minute)
				id, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Author: "author", State: db.MergeRequestStateClosed, CreatedAt: now.Add(-time.Hour), UpdatedAt: now, ClosedAt: &closed})
				require.NoError(t, err)
				old := now.Add(-45 * 24 * time.Hour)
				evidenceID, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 2, Number: 2, Author: "other", State: db.MergeRequestStateClosed, CreatedAt: old, UpdatedAt: old, ClosedAt: &old})
				require.NoError(t, err)
				require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: evidenceID, EventType: "issue_comment", Author: "automation", AuthorAssociation: new("MEMBER"), MetadataJSON: `{"actor_account_type":"user"}`, DedupeKey: "role-evidence", CreatedAt: old}}))
				metadata := ""
				if account != "" {
					metadata = `{"actor_account_type":"` + account + `"}`
				}
				var association *string
				if kind == "review" {
					association = new("MEMBER")
				}
				require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: id, EventType: kind, Author: "automation", AuthorAssociation: association, MetadataJSON: metadata, DedupeKey: kind, CreatedAt: now}}))
				result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
				require.NoError(t, err)
				require.Len(t, result.PullRequests, 1)
				pull := result.PullRequests[0]
				if account == "user" {
					assert.Equal(t, &snapshot.SnapshotAction{Kind: kind, Actor: "automation", OccurredAt: now}, pull.LastMaintainerAction)
				} else {
					assert.Nil(t, pull.LastMaintainerAction)
				}
				assert.Equal(t, account == "", slices.Contains(pull.Gaps, "actor_role_unknown"))
			})
		}
	}
}

func TestSnapshotStoredBareBotAuthor(t *testing.T) {
	database, service, repoID, now := newPullScopeSnapshotFixture(t)
	_, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Author: "automation", AuthorAccountType: new("bot"), State: db.MergeRequestStateOpen, CreatedAt: now, UpdatedAt: now})
	require.NoError(t, err)
	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 1)
	assert.Equal(t, "automation", result.PullRequests[0].Author)
	result, err = service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 1)
	assert.Equal(t, "automation[bot]", result.PullRequests[0].Author)
}

func TestSnapshotUnknownAuthorActionBeforeMaintainer(t *testing.T) {
	database, service, repoID, now := newPullScopeSnapshotFixture(t)
	id, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Author: "author", AuthorAccountType: new("user"), AuthorAssociation: new("CONTRIBUTOR"), State: db.MergeRequestStateOpen, CreatedAt: now.Add(-time.Hour), UpdatedAt: now})
	require.NoError(t, err)
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{
		{MergeRequestID: id, EventType: "issue_comment", Author: "author", DedupeKey: "author", CreatedAt: now.Add(-time.Minute)},
		{MergeRequestID: id, EventType: "issue_comment", Author: "maintainer", AuthorAssociation: new("MEMBER"), MetadataJSON: `{"actor_account_type":"user"}`, DedupeKey: "maintainer", CreatedAt: now},
	}))
	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 1)
	assert.Nil(t, result.PullRequests[0].LastAuthorAction)
	assert.Equal(t, &snapshot.SnapshotAction{Kind: "comment", Actor: "maintainer", OccurredAt: now}, result.PullRequests[0].LastMaintainerAction)
	assert.Contains(t, result.PullRequests[0].Gaps, "actor_role_unknown")
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: id, EventType: "issue_comment", Author: "author", MetadataJSON: `{"actor_account_type":"user"}`, DedupeKey: "known-author", CreatedAt: now}}))
	result, err = service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	assert.NotContains(t, result.PullRequests[0].Gaps, "actor_role_unknown")
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: id, EventType: "issue_comment", Author: "author", DedupeKey: "unknown-tie", CreatedAt: now}}))
	result, err = service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	assert.Contains(t, result.PullRequests[0].Gaps, "actor_role_unknown")
}

func TestSnapshotBotLifecycleActor(t *testing.T) {
	for _, state := range []string{"closed", "merged"} {
		t.Run(state, func(t *testing.T) {
			database, service, repoID, now := newPullScopeSnapshotFixture(t)
			terminal := now.Add(-time.Minute)
			mr := &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Author: "author", State: db.MergeRequestState(state), CreatedAt: now.Add(-time.Hour), UpdatedAt: now, ClosedAt: &terminal}
			if state == "merged" {
				mr.MergedAt = &terminal
			}
			id, err := database.UpsertMergeRequest(t.Context(), mr)
			require.NoError(t, err)
			event := platformgithub.NormalizeTimelineEvent(platform.RepoRef{}, 1, platformgithub.PullRequestTimelineEvent{NodeID: "terminal", EventType: state, Actor: "automation", ActorAccountType: "Bot", CreatedAt: terminal})
			require.NotNil(t, event)
			require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{platformdb.DBMREvent(id, *event)}))
			result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
			require.NoError(t, err)
			require.Len(t, result.PullRequests, 1)
			assert.Equal(t, new("automation[bot]"), result.PullRequests[0].ClosedBy)
		})
	}
}

func TestSnapshotAuthorActionWithoutRoleReportsGap(t *testing.T) {
	database, service, repoID, now := newPullScopeSnapshotFixture(t)
	id, err := database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Author: "author", AuthorAccountType: new("user"), State: db.MergeRequestStateOpen, CreatedAt: now.Add(-time.Hour), UpdatedAt: now})
	require.NoError(t, err)
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{MergeRequestID: id, EventType: "issue_comment", Author: "author", MetadataJSON: `{"actor_account_type":"user"}`, DedupeKey: "comment", CreatedAt: now}}))
	result, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, PullRequestScope: "recently_closed"})
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 1)
	assert.Equal(t, &snapshot.SnapshotAction{Kind: "comment", Actor: "author", OccurredAt: now}, result.PullRequests[0].LastAuthorAction)
	assert.Contains(t, result.PullRequests[0].Gaps, "actor_role_unknown")
}

func TestSnapshotCoverageCountsOnlyEachRepositorysArchive(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := dbtest.Open(t)
	now := archiveTestTime()
	first := archiveServiceRef(platform.KindGitHub, "github.test", "first")
	second := archiveServiceRef(platform.KindGitHub, "github.test", "second")
	firstID := archiveServiceSeedRepo(t, database, first)
	secondID := archiveServiceSeedRepo(t, database, second)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(platform.KindGitHub, "github.test"))
	require.NoError(err)
	refs := []platform.RepoRef{first, second}
	service := newArchiveTestService(t, database, registry, refs, nil, now)
	requireEnsureConfigured(t, service, refs)
	_, err = database.WriteDB().ExecContext(t.Context(), `
		INSERT INTO forge_archive_items(repo_id,item_type,item_number,provider_item_id,provider_created_at,provider_updated_at,lifecycle_state)
		VALUES (?1,'issue',1,'f1','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','active'),
			(?1,'issue',2,'f2','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','active'),
			(?1,'merge_request',3,'f3','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','active'),
			(?2,'issue',1,'s1','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','active')`, firstID, secondID)
	require.NoError(err)
	_, err = database.WriteDB().ExecContext(t.Context(), `
		INSERT INTO forge_archive_dataset_progress(repo_id,item_type,item_number,dataset,status,updated_at)
		VALUES (?1,'issue',2,'comments','unsupported','2026-01-01T00:00:00Z'),
			(?2,'issue',1,'comments','unsupported','2026-01-01T00:00:00Z')`, firstID, secondID)
	require.NoError(err)

	scoped, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now, Repositories: []platform.RepoRef{second}})
	require.NoError(err)
	require.Len(scoped.Repositories, 1)
	require.NotNil(scoped.Repositories[0].Coverage)
	assert.Equal(t, 1, scoped.Repositories[0].Coverage.ArchivedItems)
	assert.Equal(t, 1, scoped.Repositories[0].Coverage.UnsupportedItems)

	all, err := service.Snapshot(t.Context(), SnapshotOptions{Start: now.Add(-time.Hour), End: now})
	require.NoError(err)
	require.Len(all.Repositories, 2)
	byPath := map[string]*snapshot.SnapshotCoverage{}
	for _, repo := range all.Repositories {
		byPath[repo.Path] = repo.Coverage
	}
	require.NotNil(byPath["owner/first"])
	require.NotNil(byPath["owner/second"])
	assert.Equal(t, 3, byPath["owner/first"].ArchivedItems)
	assert.Equal(t, 1, byPath["owner/first"].UnsupportedItems)
	assert.Equal(t, 1, byPath["owner/second"].ArchivedItems)
	assert.Equal(t, 1, byPath["owner/second"].UnsupportedItems)
}

func TestSnapshotWaitsForTheExportInFlight(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	_, service, _, now := newPullScopeSnapshotFixture(t)
	options := SnapshotOptions{Start: now.Add(-time.Hour), End: now}
	entered := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		_, err := service.snapshot(t.Context(), options, func() error {
			close(entered)
			<-release
			return nil
		})
		firstDone <- err
	}()
	<-entered

	waiting, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond) //nolint:kennlint // deadlinetest: shows the second export does not start; the first holds the export slot until release
	defer cancel()
	_, err := service.Snapshot(waiting, options)
	require.ErrorIs(err, context.DeadlineExceeded, "a second export must queue while the first holds its read transaction")

	close(release)
	require.NoError(<-firstDone)
	_, err = service.Snapshot(t.Context(), options)
	require.NoError(err, "the export slot is free once the first export finishes")
}

// signalingSource reports each configured-repository lookup, which a
// snapshot makes before it waits for an export slot.
type signalingSource struct {
	refs    []platform.RepoRef
	lookups chan struct{}
}

func (s signalingSource) ConfiguredRepositories(context.Context) ([]platform.RepoRef, error) {
	s.lookups <- struct{}{}
	return s.refs, nil
}

type settableClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *settableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *settableClock) Set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func TestQueuedSnapshotIncludesPullRequestsClosedWhileWaiting(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := dbtest.Open(t)
	requested := archiveTestTime()
	ref := archiveServiceRef(platform.KindGitHub, "github.test", "project")
	repoID := archiveServiceSeedRepo(t, database, ref)
	registry, err := platform.NewRegistry(newArchiveServiceProvider(ref.Platform, ref.Host))
	require.NoError(err)
	clock := &settableClock{now: requested}
	source := signalingSource{refs: []platform.RepoRef{ref}, lookups: make(chan struct{}, 2)}
	service, err := NewService(database, registry, nil, source, nil, clock)
	require.NoError(err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Title: "Closes while queued", State: db.MergeRequestStateOpen, CreatedAt: requested.Add(-time.Hour), UpdatedAt: requested})
	require.NoError(err)
	options := SnapshotOptions{Start: requested.Add(-time.Hour), End: requested, PullRequestScope: "recently_closed"}

	entered := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		_, err := service.snapshot(t.Context(), options, func() error {
			close(entered)
			<-release
			return nil
		})
		firstDone <- err
	}()
	<-source.lookups
	<-entered
	type outcome struct {
		result snapshot.ArchiveSnapshot
		err    error
	}
	queued := make(chan outcome, 1)
	go func() {
		result, err := service.Snapshot(t.Context(), options)
		queued <- outcome{result, err}
	}()
	<-source.lookups

	merged := requested.Add(time.Minute)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Title: "Closes while queued", State: db.MergeRequestStateMerged, CreatedAt: requested.Add(-time.Hour), UpdatedAt: merged, MergedAt: &merged})
	require.NoError(err)
	clock.Set(requested.Add(2 * time.Minute))
	close(release)
	require.NoError(<-firstDone)

	got := <-queued
	require.NoError(got.err)
	require.Equal(requested.Add(2*time.Minute), got.result.ObservedAt)
	require.Len(got.result.PullRequests, 1, "a pull request merged while the export waited stays in the recently closed export")
	require.Equal("merged", got.result.PullRequests[0].State)
}
