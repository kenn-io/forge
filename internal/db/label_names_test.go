package db

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func providerLabel(id int64, name string) Label {
	return Label{PlatformID: id, PlatformExternalID: "LA_" + strconv.FormatInt(id, 10), Name: name}
}

func labelNames(labels []Label) []string {
	names := make([]string, 0, len(labels))
	for _, label := range labels {
		names = append(names, label.Name)
	}
	return names
}

// assertItemLabels checks the label names of issues, and of the pull requests
// numbered 100 higher, and that filtering by a name lists each item once.
func assertItemLabels(t *testing.T, d *DB, want map[int]string) {
	t.Helper()
	byName := map[string][]int{}
	for number, joined := range want {
		names := strings.Split(joined, ",")
		issue, err := d.GetIssue(t.Context(), "github", "github.com", "acme", "widget", number)
		require.NoError(t, err)
		require.NotNil(t, issue)
		assert.Equal(t, names, labelNames(issue.Labels), "issue %d", number)
		mr, err := d.GetMergeRequest(t.Context(), "github", "github.com", "acme", "widget", number+100)
		require.NoError(t, err)
		require.NotNil(t, mr)
		assert.Equal(t, names, labelNames(mr.Labels), "pull request %d", number+100)
		for _, name := range slices.Compact(names) {
			byName[name] = append(byName[name], number)
		}
	}
	for name, numbers := range byName {
		var issueNumbers, mrNumbers []int
		issues, err := d.ListIssues(t.Context(), ListIssuesOpts{Labels: []string{name}})
		require.NoError(t, err)
		for _, issue := range issues {
			issueNumbers = append(issueNumbers, issue.Number)
		}
		mrs, err := d.ListMergeRequests(t.Context(), ListMergeRequestsOpts{Labels: []string{name}})
		require.NoError(t, err)
		for _, mr := range mrs {
			mrNumbers = append(mrNumbers, mr.Number-100)
		}
		assert.ElementsMatch(t, numbers, issueNumbers, "issues filtered by %q", name)
		assert.ElementsMatch(t, numbers, mrNumbers, "pull requests filtered by %q", name)
	}
}

func assignTestLabel(t *testing.T, d *DB, repoID int64, number int, labels ...Label) {
	t.Helper()
	now := baseTime()
	labels = slices.Clone(labels)
	for i := range labels {
		labels[i].UpdatedAt = now
	}
	issueID := insertTestIssueWithOptions(t, d, testIssue(repoID, number))
	require.NoError(t, d.ReplaceIssueLabels(t.Context(), repoID, issueID, labels))
	mrID := insertTestMR(t, d, repoID, number+100, "labels", now)
	require.NoError(t, d.ReplaceMergeRequestLabels(t.Context(), repoID, mrID, labels))
}

func issueProviderIDs(t *testing.T, d *DB, number int) []int64 {
	t.Helper()
	issue, err := d.GetIssue(t.Context(), "github", "github.com", "acme", "widget", number)
	require.NoError(t, err)
	require.NotNil(t, issue)
	ids := make([]int64, 0, len(issue.Labels))
	for _, label := range issue.Labels {
		ids = append(ids, label.PlatformID)
	}
	return ids
}

// A provider ID identifies a label, whatever names it and other labels have.
func TestReplaceRepoLabelCatalogKeepsItemsOnTheirLabel(t *testing.T) {
	t.Parallel()
	type refresh struct {
		catalog []Label
		want    map[int]string
	}
	alpha, beta, gamma := providerLabel(11, "alpha"), providerLabel(12, "beta"), providerLabel(13, "gamma")
	for _, tt := range []struct {
		name      string
		before    []Label
		assigned  map[int][]Label
		refreshes []refresh
	}{
		{
			name: "name freed by a rename", before: []Label{alpha, beta},
			assigned: map[int][]Label{7: {alpha}, 8: {beta}},
			refreshes: []refresh{
				{[]Label{providerLabel(11, "beta"), providerLabel(12, "gamma")}, map[int]string{7: "beta", 8: "gamma"}},
				{[]Label{providerLabel(11, "release"), providerLabel(12, "gamma")}, map[int]string{7: "release", 8: "gamma"}},
			},
		},
		{
			name: "swap", before: []Label{alpha, beta},
			assigned: map[int][]Label{7: {alpha}, 8: {beta}, 9: {alpha, beta}},
			refreshes: []refresh{
				{[]Label{providerLabel(11, "beta"), providerLabel(12, "alpha")}, map[int]string{7: "beta", 8: "alpha", 9: "alpha,beta"}},
			},
		},
		{
			name: "cycle of three", before: []Label{alpha, beta, gamma},
			assigned: map[int][]Label{7: {alpha}, 8: {beta}, 9: {gamma}},
			refreshes: []refresh{
				{[]Label{providerLabel(11, "beta"), providerLabel(12, "gamma"), providerLabel(13, "alpha")}, map[int]string{7: "beta", 8: "gamma", 9: "alpha"}},
			},
		},
		{
			// Gitea and Forgejo leave organization labels out of the list.
			name: "repository label takes the name of an unlisted organization label", before: []Label{providerLabel(11, "triage")},
			assigned: map[int][]Label{7: {providerLabel(11, "triage")}, 8: {providerLabel(50, "priority")}},
			refreshes: []refresh{
				{[]Label{providerLabel(11, "priority")}, map[int]string{7: "priority", 8: "priority"}},
				{[]Label{providerLabel(11, "urgent")}, map[int]string{7: "urgent", 8: "priority"}},
			},
		},
		{
			// GitLab lists group and project labels, and its items name labels without IDs.
			name: "listed group and project labels share a name", before: []Label{providerLabel(11, "bug"), providerLabel(12, "feature")},
			assigned: map[int][]Label{7: {{Name: "bug"}}, 8: {{Name: "feature"}}},
			refreshes: []refresh{
				{[]Label{providerLabel(11, "bug"), providerLabel(12, "bug")}, map[int]string{7: "bug", 8: "bug"}},
				{[]Label{providerLabel(11, "bug"), providerLabel(12, "defect")}, map[int]string{7: "bug", 8: "defect"}},
			},
		},
		{
			name: "renamed to the name of a deleted label", before: []Label{alpha, beta},
			assigned: map[int][]Label{7: {alpha}, 8: {beta}},
			refreshes: []refresh{
				{[]Label{providerLabel(11, "beta")}, map[int]string{7: "beta", 8: "beta"}},
				{[]Label{providerLabel(11, "release")}, map[int]string{7: "release", 8: "beta"}},
			},
		},
		{
			name: "deleted label created again", before: []Label{alpha},
			assigned: map[int][]Label{7: {alpha}},
			refreshes: []refresh{
				{nil, map[int]string{7: "alpha"}},
				{[]Label{providerLabel(12, "alpha")}, map[int]string{7: "alpha"}},
				{[]Label{providerLabel(12, "release")}, map[int]string{7: "alpha"}},
			},
		},
		{
			name:     "rows known only by external id",
			assigned: map[int][]Label{7: {{PlatformExternalID: "LA_11", Name: "alpha"}}, 8: {{PlatformExternalID: "LA_12", Name: "beta"}}},
			refreshes: []refresh{
				{[]Label{providerLabel(11, "beta"), providerLabel(12, "gamma")}, map[int]string{7: "beta", 8: "gamma"}},
			},
		},
		{
			name: "label known only by name", before: []Label{alpha},
			assigned: map[int][]Label{7: {alpha}, 8: {{Name: "beta"}}},
			refreshes: []refresh{
				{[]Label{alpha, beta}, map[int]string{7: "alpha", 8: "beta"}},
				{[]Label{alpha, providerLabel(12, "release")}, map[int]string{7: "alpha", 8: "release"}},
			},
		},
	} {
		for _, reversed := range []bool{false, true} {
			t.Run(tt.name+" reversed="+strconv.FormatBool(reversed), func(t *testing.T) {
				t.Parallel()
				require := require.New(t)
				d := openTestDB(t)
				repoID := insertTestRepo(t, d, "acme", "widget")
				now := baseTime()
				require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, slices.Clone(tt.before), now))
				for number, labels := range tt.assigned {
					assignTestLabel(t, d, repoID, number, labels...)
				}
				for _, step := range tt.refreshes {
					catalog := slices.Clone(step.catalog)
					if reversed {
						slices.Reverse(catalog)
					}
					want := labelNames(catalog)
					slices.Sort(want)
					// The second refresh repeats the first one's answer.
					for range 2 {
						now = now.Add(time.Minute)
						require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, slices.Clone(catalog), now))
						stored, _, err := d.ListRepoLabelCatalog(t.Context(), repoID)
						require.NoError(err)
						assert.Equal(t, slices.Compact(slices.Clone(want)), labelNames(stored))
						assertItemLabels(t, d, step.want)
					}
				}
			})
		}
	}
}

func TestReplaceRepoLabelCatalogKeepsNewerName(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	now := baseTime()
	newer := providerLabel(11, "alpha")
	newer.CatalogPresent, newer.CatalogSeenAt, newer.UpdatedAt = true, new(now.Add(time.Hour)), now.Add(time.Hour)
	require.NoError(d.UpsertLabels(t.Context(), repoID, []Label{newer}))
	assignTestLabel(t, d, repoID, 7, providerLabel(11, "alpha"))

	require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, []Label{providerLabel(12, "alpha"), providerLabel(11, "beta")}, now))

	assertItemLabels(t, d, map[int]string{7: "alpha"})
	assert.Equal(t, []int64{11}, issueProviderIDs(t, d, 7))
}

func TestItemKeepsTwoLabelsWithOneName(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	now := baseTime()
	repoBug, orgBug := providerLabel(12, "bug"), providerLabel(50, "bug")
	require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, []Label{repoBug}, now))

	assignTestLabel(t, d, repoID, 7, repoBug)
	assignTestLabel(t, d, repoID, 8, orgBug)
	assignTestLabel(t, d, repoID, 9, repoBug, orgBug)
	assertItemLabels(t, d, map[int]string{7: "bug", 8: "bug", 9: "bug,bug"})

	require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, []Label{providerLabel(12, "defect")}, now.Add(time.Minute)))
	assertItemLabels(t, d, map[int]string{7: "defect", 8: "bug", 9: "bug,defect"})
}

// A name that two listed labels share does not say which one an item has.
func TestLabelKnownOnlyByNameStaysOffAmbiguousLabels(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	now := baseTime()
	shared := []Label{providerLabel(11, "bug"), providerLabel(12, "bug")}
	assignTestLabel(t, d, repoID, 7, Label{Name: "bug"})
	require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, slices.Clone(shared), now))
	assignTestLabel(t, d, repoID, 8, Label{Name: "bug"})

	require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, []Label{providerLabel(11, "group"), providerLabel(12, "project")}, now.Add(time.Minute)))

	assertItemLabels(t, d, map[int]string{7: "bug", 8: "bug"})
}

func TestReplaceRepoLabelCatalogRejectsConflictingIDs(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	now := baseTime()
	catalog := []Label{providerLabel(11, "alpha"), providerLabel(12, "beta")}
	require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, slices.Clone(catalog), now))
	assignTestLabel(t, d, repoID, 7, catalog[0])
	assignTestLabel(t, d, repoID, 8, catalog[1])

	err := d.ReplaceRepoLabelCatalog(t.Context(), repoID, []Label{
		providerLabel(13, "alpha"),
		{PlatformID: 12, PlatformExternalID: "LA_11", Name: "beta"},
	}, now.Add(time.Minute))

	require.ErrorContains(err, "matches different rows by external id and platform id")
	stored, freshness, err := d.ListRepoLabelCatalog(t.Context(), repoID)
	require.NoError(err)
	assert.Equal(t, []string{"alpha", "beta"}, labelNames(stored))
	require.NotNil(freshness.SyncedAt)
	assert.Equal(t, now, *freshness.SyncedAt)
	assertItemLabels(t, d, map[int]string{7: "alpha", 8: "beta"})
}

func TestDuplicateRepositoryMergeKeepsLabelsWithOneName(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	keptID := insertPendingGitHubRepository(t, d, "MDEwOlJlcG9zaXRvcnkxMDAx", "acme", "widget")
	duplicateID := insertPendingGitHubRepository(t, d, "R_kgDNA-k", "acme", "widget")
	require.NoError(d.CompleteGitHubRepositoryConversion(ctx, keptID, 1001))
	assignTestLabel(t, d, keptID, 7, providerLabel(11, "bug"))
	issueID := insertTestIssueWithOptions(t, d, testIssue(duplicateID, 8))
	label := providerLabel(12, "bug")
	label.UpdatedAt = baseTime()
	require.NoError(d.ReplaceIssueLabels(ctx, duplicateID, issueID, []Label{label}))

	require.NoError(d.CompleteGitHubRepositoryConversion(ctx, duplicateID, 1001))

	labels, err := d.loadLabelsForIssues(ctx, []int64{issueID})
	require.NoError(err)
	require.Len(labels[issueID], 1)
	assert.Equal(t, int64(12), labels[issueID][0].PlatformID)
}

// GitLab items name labels without IDs. A bare name that two labels could mean
// when it was read must not go to one of them after the other is renamed.
func TestAmbiguousBareNameIsNeverResolvedByALaterRename(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		refreshes [][]Label
	}{
		{name: "the other label keeps the name", refreshes: [][]Label{
			{providerLabel(11, "project"), providerLabel(12, "bug")},
			{providerLabel(11, "project"), providerLabel(12, "group")},
		}},
		{name: "a third label takes the name", refreshes: [][]Label{
			{providerLabel(11, "project"), providerLabel(12, "group"), providerLabel(13, "bug")},
			{providerLabel(11, "project"), providerLabel(12, "group"), providerLabel(13, "release")},
		}},
	} {
		for _, reversed := range []bool{false, true} {
			t.Run(tt.name+" reversed="+strconv.FormatBool(reversed), func(t *testing.T) {
				t.Parallel()
				require := require.New(t)
				d := openTestDB(t)
				repoID := insertTestRepo(t, d, "acme", "widget")
				now := baseTime()
				refresh := func(labels ...Label) {
					labels = slices.Clone(labels)
					if reversed {
						slices.Reverse(labels)
					}
					now = now.Add(time.Minute)
					require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, labels, now))
				}
				refresh(providerLabel(11, "bug"), providerLabel(12, "other"))
				assignTestLabel(t, d, repoID, 7, Label{Name: "bug"})
				refresh(providerLabel(11, "bug"), providerLabel(12, "bug"))
				assignTestLabel(t, d, repoID, 7, Label{Name: "bug"})

				for _, labels := range tt.refreshes {
					refresh(labels...)
					assertItemLabels(t, d, map[int]string{7: "bug"})
				}

				// Reading the item again settles which label it has.
				last := tt.refreshes[len(tt.refreshes)-1]
				assignTestLabel(t, d, repoID, 7, Label{Name: last[0].Name})
				assert.Equal(t, []int64{11}, issueProviderIDs(t, d, 7))
			})
		}
	}
}

func TestReplaceRepoLabelCatalogJoinsHalfIdentifiedRows(t *testing.T) {
	t.Parallel()
	numeric, external := Label{PlatformID: 11, Name: "bug"}, Label{PlatformExternalID: "LA_11", Name: "bug"}
	for _, tt := range []struct {
		name          string
		first, second Label
		wantErr       bool
	}{
		{name: "numeric ID first", first: numeric, second: external},
		{name: "external ID first", first: external, second: numeric},
		{name: "numeric row has another external ID", first: Label{PlatformID: 11, PlatformExternalID: "LA_99", Name: "bug"}, second: external, wantErr: true},
		{name: "external row has another numeric ID", first: numeric, second: Label{PlatformID: 99, PlatformExternalID: "LA_11", Name: "bug"}, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			d := openTestDB(t)
			repoID := insertTestRepo(t, d, "acme", "widget")
			assignTestLabel(t, d, repoID, 7, tt.first)
			assignTestLabel(t, d, repoID, 8, tt.second)
			assignTestLabel(t, d, repoID, 9, tt.first, tt.second)

			err := d.ReplaceRepoLabelCatalog(t.Context(), repoID, []Label{providerLabel(11, "bug")}, baseTime().Add(time.Minute))
			if tt.wantErr {
				require.ErrorContains(err, "matches different rows by external id and platform id")
				assertItemLabels(t, d, map[int]string{7: "bug", 8: "bug", 9: "bug,bug"})
				return
			}
			require.NoError(err)
			assertItemLabels(t, d, map[int]string{7: "bug", 8: "bug", 9: "bug"})
			for _, number := range []int{7, 8, 9} {
				assert.Equal(t, []int64{11}, issueProviderIDs(t, d, number))
			}
		})
	}
}

func TestBareNameJoinsTheSameItemsProviderLabel(t *testing.T) {
	t.Parallel()
	for _, labels := range [][]Label{
		{{Name: "bug"}, providerLabel(11, "bug")},
		{providerLabel(11, "bug"), {Name: "bug"}},
	} {
		d := openTestDB(t)
		repoID := insertTestRepo(t, d, "acme", "widget")
		assignTestLabel(t, d, repoID, 7, labels...)
		assertItemLabels(t, d, map[int]string{7: "bug"})
		assert.Equal(t, []int64{11}, issueProviderIDs(t, d, 7))
	}
}
