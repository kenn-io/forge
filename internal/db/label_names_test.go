package db

import (
	"slices"
	"strconv"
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

// assertItemLabels checks the stored labels of issues and pull requests by
// number, and that filtering by each name returns exactly the items showing it.
func assertItemLabels(t *testing.T, d *DB, want map[int][]string) {
	t.Helper()
	byName := map[string][]int{}
	for number, names := range want {
		issue, err := d.GetIssue(t.Context(), "github", "github.com", "acme", "widget", number)
		require.NoError(t, err)
		require.NotNil(t, issue)
		assert.Equal(t, names, labelNames(issue.Labels), "issue %d", number)
		mr, err := d.GetMergeRequest(t.Context(), "github", "github.com", "acme", "widget", number+100)
		require.NoError(t, err)
		require.NotNil(t, mr)
		assert.Equal(t, names, labelNames(mr.Labels), "pull request %d", number+100)
		for _, name := range names {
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
	for i := range labels {
		labels[i].UpdatedAt = now
	}
	issueID := insertTestIssueWithOptions(t, d, testIssue(repoID, number))
	require.NoError(t, d.ReplaceIssueLabels(t.Context(), repoID, issueID, slices.Clone(labels)))
	mrID := insertTestMR(t, d, repoID, number+100, "labels", now)
	require.NoError(t, d.ReplaceMergeRequestLabels(t.Context(), repoID, mrID, slices.Clone(labels)))
}

func TestReplaceRepoLabelCatalogReusesNames(t *testing.T) {
	t.Parallel()
	alpha, beta, gamma := providerLabel(11, "alpha"), providerLabel(12, "beta"), providerLabel(13, "gamma")
	for _, tt := range []struct {
		name     string
		before   []Label
		assigned map[int][]Label
		after    []Label
		want     map[int][]string
	}{
		{
			name: "name freed by a rename", before: []Label{alpha, beta},
			assigned: map[int][]Label{7: {alpha}, 8: {beta}},
			after:    []Label{providerLabel(11, "beta"), providerLabel(12, "gamma")},
			want:     map[int][]string{7: {"beta"}, 8: {"gamma"}},
		},
		{
			name: "swap", before: []Label{alpha, beta},
			assigned: map[int][]Label{7: {alpha}, 8: {beta}, 9: {alpha, beta}},
			after:    []Label{providerLabel(11, "beta"), providerLabel(12, "alpha")},
			want:     map[int][]string{7: {"beta"}, 8: {"alpha"}, 9: {"alpha", "beta"}},
		},
		{
			name: "cycle of three", before: []Label{alpha, beta, gamma},
			assigned: map[int][]Label{7: {alpha}, 8: {beta}, 9: {gamma}},
			after:    []Label{providerLabel(11, "beta"), providerLabel(12, "gamma"), providerLabel(13, "alpha")},
			want:     map[int][]string{7: {"beta"}, 8: {"gamma"}, 9: {"alpha"}},
		},
		{
			name: "rows known only by external id", before: nil,
			assigned: map[int][]Label{
				7: {{PlatformExternalID: "LA_11", Name: "alpha"}},
				8: {{PlatformExternalID: "LA_12", Name: "beta"}},
			},
			after: []Label{providerLabel(11, "beta"), providerLabel(12, "gamma")},
			want:  map[int][]string{7: {"beta"}, 8: {"gamma"}},
		},
		{
			name: "new label takes the name a listed label gave up", before: []Label{alpha},
			assigned: map[int][]Label{7: {alpha}},
			after:    []Label{providerLabel(11, "beta"), providerLabel(13, "alpha")},
			want:     map[int][]string{7: {"beta"}},
		},
		{
			name: "renamed to the name of an unlisted label", before: []Label{alpha, beta},
			assigned: map[int][]Label{7: {alpha}, 8: {beta}, 9: {alpha, beta}},
			after:    []Label{providerLabel(11, "beta")},
			want:     map[int][]string{7: {"beta"}, 8: {"beta"}, 9: {"beta"}},
		},
		{
			name: "deleted label created again keeps its items", before: []Label{alpha},
			assigned: map[int][]Label{7: {alpha}},
			after:    []Label{providerLabel(12, "alpha")},
			want:     map[int][]string{7: {"alpha"}},
		},
		{
			name: "label known only by name", before: []Label{alpha},
			assigned: map[int][]Label{7: {alpha}, 8: {{Name: "beta"}}},
			after:    []Label{providerLabel(11, "beta")},
			want:     map[int][]string{7: {"beta"}, 8: {"beta"}},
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
					assignTestLabel(t, d, repoID, number, slices.Clone(labels)...)
				}
				after := slices.Clone(tt.after)
				if reversed {
					slices.Reverse(after)
				}

				// The second refresh repeats the first one's answer.
				for i := range 2 {
					require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, slices.Clone(after), now.Add(time.Duration(i+1)*time.Minute)))
					catalog, _, err := d.ListRepoLabelCatalog(t.Context(), repoID)
					require.NoError(err)
					got := map[int64]string{}
					for _, label := range catalog {
						got[label.PlatformID] = label.Name
					}
					want := map[int64]string{}
					for _, label := range after {
						want[label.PlatformID] = label.Name
					}
					assert.Equal(t, want, got)
					var temporary int
					require.NoError(d.ReadDB().QueryRowContext(t.Context(),
						`SELECT count(*) FROM forge_labels WHERE instr(name, char(31))`).Scan(&temporary))
					assert.Zero(t, temporary, "temporary names left")
					assertItemLabels(t, d, tt.want)
				}
			})
		}
	}
}

// Gitea and Forgejo leave organization labels out of the repository's label
// list, so a stored label missing from the catalog can still be on items.
func TestReplaceRepoLabelCatalogKeepsUnlistedOrganizationLabel(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	now := baseTime()
	repoBug, orgBug := providerLabel(12, "bug"), providerLabel(50, "bug")
	require.NoError(t, d.ReplaceRepoLabelCatalog(t.Context(), repoID, []Label{repoBug}, now))
	for i := range 2 {
		assignTestLabel(t, d, repoID, 7, repoBug)
		assignTestLabel(t, d, repoID, 8, orgBug)

		require.NoError(t, d.ReplaceRepoLabelCatalog(t.Context(), repoID, []Label{repoBug}, now.Add(time.Duration(i+1)*time.Minute)))

		assertItemLabels(t, d, map[int][]string{7: {"bug"}, 8: {"bug"}})
	}
}

func TestReplaceRepoLabelCatalogKeepsOneLabelPerName(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	now := baseTime()
	catalog := []Label{providerLabel(11, "bug"), providerLabel(12, "bug")}
	assignTestLabel(t, d, repoID, 7, catalog[0])
	assignTestLabel(t, d, repoID, 8, catalog[1])
	for i := range 2 {
		require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, slices.Clone(catalog), now.Add(time.Duration(i+1)*time.Minute)))
		stored, _, err := d.ListRepoLabelCatalog(t.Context(), repoID)
		require.NoError(err)
		assert.Equal(t, []string{"bug"}, labelNames(stored))
		assertItemLabels(t, d, map[int][]string{7: {"bug"}, 8: {"bug"}})
	}
}

func TestReplaceRepoLabelCatalogRejectsConflictingIDs(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	now := baseTime()
	assignTestLabel(t, d, repoID, 7, providerLabel(11, "alpha"))
	assignTestLabel(t, d, repoID, 8, providerLabel(12, "beta"))
	require.NoError(d.ReplaceRepoLabelCatalog(t.Context(), repoID, []Label{providerLabel(11, "alpha"), providerLabel(12, "beta")}, now))

	err := d.ReplaceRepoLabelCatalog(t.Context(), repoID, []Label{
		providerLabel(13, "alpha"),
		{PlatformID: 12, PlatformExternalID: "LA_11", Name: "beta"},
	}, now.Add(time.Minute))

	require.ErrorContains(err, "matches different rows by external id and platform id")
	catalog, freshness, err := d.ListRepoLabelCatalog(t.Context(), repoID)
	require.NoError(err)
	assert.Equal(t, []string{"alpha", "beta"}, labelNames(catalog))
	require.NotNil(freshness.SyncedAt)
	assert.Equal(t, now, *freshness.SyncedAt)
	assertItemLabels(t, d, map[int][]string{7: {"alpha"}, 8: {"beta"}})
}
