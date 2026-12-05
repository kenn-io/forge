package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestGitHubTeamCachePreservesMembersAndCascadesRemovedTeams(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	ctx := t.Context()
	t1 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(20 * time.Minute)

	synced, err := d.GetGitHubOrgTeamsSyncTime(ctx, "github.com", "acme")
	require.NoError(err)
	assert.Nil(synced)

	require.NoError(d.ReplaceGitHubOrgTeams(ctx, "GITHUB.COM", "Acme", []GitHubOrgTeam{
		{Slug: "Payments", Name: "Payments"},
		{Slug: "Legacy", Name: "Legacy"},
	}, t1))

	synced, err = d.GetGitHubOrgTeamsSyncTime(ctx, "github.com", "acme")
	require.NoError(err)
	require.NotNil(synced)
	assert.True(synced.Equal(t1))

	require.NoError(d.ReplaceGitHubTeamMembers(ctx, "github.com", "acme", "payments", []string{"Alice", "alice", "bob"}, t1))
	require.NoError(d.ReplaceGitHubTeamMembers(ctx, "github.com", "acme", "legacy", []string{"charlie"}, t1))

	// Refreshing org teams drops removed teams (cascading their members) while
	// preserving member rosters and members_synced_at on teams that remain.
	require.NoError(d.ReplaceGitHubOrgTeams(ctx, "github.com", "acme", []GitHubOrgTeam{
		{Slug: "payments", Name: "Payments Core"},
	}, t2))

	payments, err := d.GetGitHubOrgTeam(ctx, "github.com", "acme", "payments")
	require.NoError(err)
	require.NotNil(payments)
	assert.Equal("Payments Core", payments.Name)
	require.NotNil(payments.MembersSyncedAt)
	assert.True(payments.MembersSyncedAt.Equal(t1))

	legacy, err := d.GetGitHubOrgTeam(ctx, "github.com", "acme", "legacy")
	require.NoError(err)
	assert.Nil(legacy)

	members, err := d.ListGitHubTeamMembers(ctx, "github.com", "acme", "payments")
	require.NoError(err)
	assert.Equal([]string{"Alice", "bob"}, members)

	legacyMembers, err := d.ListGitHubTeamMembers(ctx, "github.com", "acme", "legacy")
	require.NoError(err)
	assert.Empty(legacyMembers)
}

func TestGitHubTeamSearchFiltersPullsIssuesActivityAndWorkspaces(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	// Two GitHub repos on github.com (different orgs) + one GitLab repo whose
	// author happens to share a login with a GitHub team member.
	acmeRepoID := insertTestRepo(t, d, "acme", "widget")
	otherGHRepoID := insertTestRepo(t, d, "upstream", "lib")
	gitlabEntry, err := d.ObserveRepository(ctx, RepoIdentity{
		Platform:     "gitlab",
		PlatformHost: "gitlab.com",
		Key:          platform.RepositoryIDKey(9001),
		Owner:        "acme",
		Name:         "mirror",
		RepoPath:     "acme/mirror",
	})
	require.NoError(err)
	gitlabRepoID := gitlabEntry.Repository.ID

	require.NoError(d.ReplaceGitHubOrgTeams(ctx, "github.com", "acme", []GitHubOrgTeam{
		{Slug: "payments", Name: "Payments"},
		{Slug: "oncall", Name: "Oncall"},
	}, now))
	require.NoError(d.ReplaceGitHubTeamMembers(ctx, "github.com", "acme", "payments", []string{"Alice", "bob"}, now))
	require.NoError(d.ReplaceGitHubTeamMembers(ctx, "github.com", "acme", "oncall", []string{"alice"}, now))

	mr1ID := insertTestMRWithOptions(t, d, testMR(acmeRepoID, 1, func(mr *MergeRequest) {
		mr.Title = "Fix checkout"
		mr.Author = "alice"
		mr.LastActivityAt = now
	}))
	insertTestMRWithOptions(t, d, testMR(otherGHRepoID, 2, func(mr *MergeRequest) {
		mr.Title = "Fix upstream"
		mr.Author = "Bob"
		mr.LastActivityAt = now.Add(-time.Minute)
	}))
	mr3ID := insertTestMRWithOptions(t, d, testMR(acmeRepoID, 3, func(mr *MergeRequest) {
		mr.Title = "Fix checkout @acme/payments"
		mr.Author = "outsider"
		mr.LastActivityAt = now.Add(-2 * time.Minute)
	}))
	insertTestMRWithOptions(t, d, testMR(gitlabRepoID, 4, func(mr *MergeRequest) {
		mr.Title = "GitLab fix"
		mr.Author = "alice"
		mr.LastActivityAt = now.Add(-3 * time.Minute)
	}))

	// Positive @org/team matches across GitHub repos on the same host, ignoring
	// author case, and excludes non-GitHub providers with colliding logins.
	prs, err := d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "@acme/payments"})
	require.NoError(err)
	require.Len(prs, 2)
	assert.Equal([]int{1, 2}, []int{prs[0].Number, prs[1].Number})

	// Multiple @org/team terms keep AND semantics (intersection of members).
	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "@acme/payments @acme/oncall"})
	require.NoError(err)
	require.Len(prs, 1)
	assert.Equal(1, prs[0].Number)

	// Combining positive and negated teams keeps members of payments not in oncall.
	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "@acme/payments !@acme/oncall"})
	require.NoError(err)
	require.Len(prs, 1)
	assert.Equal(2, prs[0].Number)

	// Negated team excludes only members on that GitHub host (keeps outsider and GitLab).
	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "!@acme/payments"})
	require.NoError(err)
	require.Len(prs, 2)
	assert.Equal([]int{3, 4}, []int{prs[0].Number, prs[1].Number})

	// Quoted "@acme/payments" stays a literal title search.
	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: `"@acme/payments"`})
	require.NoError(err)
	require.Len(prs, 1)
	assert.Equal(3, prs[0].Number)

	// Unknown / partial team slug matches zero rows rather than falling back to literal text.
	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "@acme/pay"})
	require.NoError(err)
	assert.Empty(prs)

	// Bare @org matches all cached GitHub org members across tracked repos on the same host,
	// isolating non-GitHub providers, and supports negation.
	require.NoError(d.ReplaceGitHubOrgMembers(ctx, "github.com", "acme", []string{"Alice", "bob"}, now))
	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "@acme"})
	require.NoError(err)
	require.Len(prs, 2)
	assert.Equal([]int{1, 2}, []int{prs[0].Number, prs[1].Number})

	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "!@acme"})
	require.NoError(err)
	require.Len(prs, 2)
	assert.Equal([]int{3, 4}, []int{prs[0].Number, prs[1].Number})

	// Bare @handle not cached as a GitHub org falls back to matching author login directly,
	// including bot logins with a [bot] suffix.
	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "@outsider"})
	require.NoError(err)
	require.Len(prs, 1)
	assert.Equal(3, prs[0].Number)

	insertTestMRWithOptions(t, d, testMR(acmeRepoID, 6, func(mr *MergeRequest) {
		mr.Title = "Bump deps"
		mr.Author = "dependabot[bot]"
		mr.LastActivityAt = now.Add(-4 * time.Minute)
	}))
	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "@dependabot[bot]"})
	require.NoError(err)
	require.Len(prs, 1)
	assert.Equal(6, prs[0].Number)

	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "!@dependabot[bot]"})
	require.NoError(err)
	for _, pr := range prs {
		assert.NotEqual(6, pr.Number)
	}

	prs, err = d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Search: "@acme !@bob"})
	require.NoError(err)
	require.Len(prs, 1)
	assert.Equal(1, prs[0].Number)

	// Pruning unconfigured org scopes removes dropped orgs while preserving configured ones.
	require.NoError(d.ReplaceGitHubOrgTeams(ctx, "github.com", "dropped", []GitHubOrgTeam{{Slug: "core", Name: "Core"}}, now))
	require.NoError(d.ReplaceGitHubTeamMembers(ctx, "github.com", "dropped", "core", []string{"alice"}, now))
	require.NoError(d.ReplaceGitHubOrgMembers(ctx, "github.com", "dropped", []string{"alice"}, now))
	require.NoError(d.PruneGitHubTeamCache(ctx, []GitHubOrgScope{{PlatformHost: "github.com", Org: "acme"}}))
	droppedMembers, err := d.ListGitHubTeamMembers(ctx, "github.com", "dropped", "core")
	require.NoError(err)
	assert.Empty(droppedMembers)
	droppedOrgMembers, err := d.ListGitHubOrgMembers(ctx, "github.com", "dropped")
	require.NoError(err)
	assert.Empty(droppedOrgMembers)
	keptMembers, err := d.ListGitHubTeamMembers(ctx, "github.com", "acme", "payments")
	require.NoError(err)
	assert.Equal([]string{"Alice", "bob"}, keptMembers)

	// Issues and Activity follow the same team author filter.
	insertTestIssueWithOptions(t, d, testIssue(acmeRepoID, 10, withIssueAuthor("alice"), withIssueTitle("Billing bug")))
	insertTestIssueWithOptions(t, d, testIssue(acmeRepoID, 11, withIssueAuthor("outsider"), withIssueTitle("Other bug")))

	issues, err := d.ListIssues(ctx, ListIssuesOpts{State: "open", Search: "@acme/payments bug"})
	require.NoError(err)
	require.Len(issues, 1)
	assert.Equal(10, issues[0].Number)

	// Activity events & subjects match item_author against team members.
	require.NoError(d.UpsertMREvents(ctx, []MREvent{
		{
			MergeRequestID:     mr1ID,
			PlatformExternalID: "comment-1",
			EventType:          "issue_comment",
			Author:             "outsider",
			Summary:            "commented",
			Body:               "looks good",
			CreatedAt:          now,
		},
		{
			MergeRequestID:     mr3ID,
			PlatformExternalID: "comment-3",
			EventType:          "issue_comment",
			Author:             "alice",
			Summary:            "commented",
			Body:               "looks good",
			CreatedAt:          now,
		},
	}))

	activityItems, err := d.ListActivity(ctx, ListActivityOpts{Search: "@acme/payments", Limit: 50})
	require.NoError(err)
	require.NotEmpty(activityItems)
	seenActivityNumbers := make(map[int]bool)
	for _, item := range activityItems {
		seenActivityNumbers[item.ItemNumber] = true
		assert.Contains([]string{"alice", "Bob"}, item.ItemAuthor, "only PRs/issues authored by team members should appear")
	}
	assert.True(seenActivityNumbers[1], "PR #1 comment by outsider on alice's PR should remain visible")
	assert.False(seenActivityNumbers[3], "PR #3 authored by outsider must be excluded even when alice commented")
	assert.False(seenActivityNumbers[11], "issue #11 authored by outsider must be excluded")

	subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{
		Search: "@acme/payments",
		Limit:  50,
	})
	require.NoError(err)
	subjectNumbers := make([]int, 0, len(subjects))
	for _, s := range subjects {
		subjectNumbers = append(subjectNumbers, s.Subject.Key.ItemNumber)
	}
	assert.ElementsMatch([]int{1, 2, 10}, subjectNumbers)

	// Workspace subject filtering applies the team filter too.
	wsKeys := []WorkspaceSubjectKey{
		{RepoID: acmeRepoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 1},
		{RepoID: acmeRepoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 3},
		{RepoID: acmeRepoID, ItemType: WorkspaceItemTypeIssue, ItemNumber: 10},
		{RepoID: acmeRepoID, ItemType: WorkspaceItemTypeIssue, ItemNumber: 11},
	}
	matchedWS, err := d.ListWorkspaceSubjectsMatchingFilters(ctx, wsKeys, ListActivityOpts{Search: "@acme/payments"})
	require.NoError(err)
	assert.Contains(matchedWS, wsKeys[0])
	assert.NotContains(matchedWS, wsKeys[1])
	assert.Contains(matchedWS, wsKeys[2])
	assert.NotContains(matchedWS, wsKeys[3])

	// Activity events and subjects must isolate github.com and GitHub Enterprise
	// hosts even when the same author login exists on both hosts.
	gheEntry, err := d.ObserveRepository(ctx, RepoIdentity{
		Platform:     "github",
		PlatformHost: "ghe.example.com",
		Key:          platform.RepositoryIDKey(5005),
		Owner:        "acme",
		Name:         "enterprise",
		RepoPath:     "acme/enterprise",
	})
	require.NoError(err)
	insertTestMRWithOptions(t, d, testMR(gheEntry.Repository.ID, 5, func(mr *MergeRequest) {
		mr.Title = "Enterprise change"
		mr.Author = "alice"
		mr.LastActivityAt = now
	}))

	for _, search := range []string{"@acme/payments", "@acme"} {
		events, err := d.ListActivity(ctx, ListActivityOpts{Search: search, Limit: 50})
		require.NoError(err)
		for _, item := range events {
			assert.Equal("github.com", item.PlatformHost, "search %q leaked non-matching host event", search)
		}
		subs, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{Search: search, Limit: 50})
		require.NoError(err)
		for _, sub := range subs {
			assert.Equal("github.com", sub.Subject.PlatformHost, "search %q leaked non-matching host subject", search)
		}
	}
	for _, search := range []string{"!@acme/payments", "!@acme"} {
		events, err := d.ListActivity(ctx, ListActivityOpts{Search: search, Limit: 50})
		require.NoError(err)
		foundGHE := false
		for _, item := range events {
			if item.PlatformHost == "ghe.example.com" && item.ItemNumber == 5 {
				foundGHE = true
			}
			if item.PlatformHost == "github.com" {
				assert.NotContains([]string{"alice", "Bob"}, item.ItemAuthor, "search %q must exclude github.com members", search)
			}
		}
		assert.True(foundGHE, "search %q must keep ghe.example.com PR #5", search)

		subs, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{Search: search, Limit: 50})
		require.NoError(err)
		foundGHESub := false
		for _, sub := range subs {
			if sub.Subject.PlatformHost == "ghe.example.com" && sub.Subject.Key.ItemNumber == 5 {
				foundGHESub = true
			}
		}
		assert.True(foundGHESub, "search %q must keep ghe.example.com subject #5", search)
	}
}
