package ghshim

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
)

func TestReadServesDiffStatsOnlyWithTheirHead(t *testing.T) {
	type counts struct{ files, additions, deletions int }
	type snapshot struct {
		head   string
		counts *counts
		want   string // empty when the shim must delegate to gh
	}
	const statsOfA = `{"additions":6,"changedFiles":2,"deletions":2,"headRefOid":"a"}`
	for _, tc := range []struct {
		name      string
		snapshots []snapshot
	}{
		{
			name: "new head without counts",
			snapshots: []snapshot{
				{head: "a"},
				{head: "a", counts: &counts{2, 6, 2}, want: statsOfA},
				{head: "a", want: statsOfA},
				{head: "b"},
				{head: "b"},
				{head: "b", counts: &counts{5, 15, 5}, want: `{"additions":15,"changedFiles":5,"deletions":5,"headRefOid":"b"}`},
			},
		},
		{
			name: "head restored without counts",
			snapshots: []snapshot{
				{head: "a", counts: &counts{2, 6, 2}, want: statsOfA},
				{head: "b"},
				{head: "a", want: statsOfA},
			},
		},
		{
			name: "new head with unchanged counts",
			snapshots: []snapshot{
				{head: "b", counts: &counts{2, 6, 2}, want: `{"additions":6,"changedFiles":2,"deletions":2,"headRefOid":"b"}`},
				{head: "a", counts: &counts{2, 6, 2}, want: statsOfA},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			database := dbtest.Open(t)
			repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget"})
			require.NoError(err)
			created := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
			require.NoError(database.UpdateRepoSyncCompleted(t.Context(), repoID, created, ""))
			repo, err := database.GetRepoByID(t.Context(), repoID)
			require.NoError(err)
			require.NotNil(repo)

			for i, step := range tc.snapshots {
				at := created.Add(time.Duration(i) * time.Minute)
				pr := &db.MergeRequest{
					RepoID: repoID, PlatformID: 100, Number: 7, Title: "Example", State: db.MergeRequestStateOpen,
					PlatformHeadSHA: step.head, CreatedAt: created, UpdatedAt: at, LastActivityAt: at,
				}
				if step.counts != nil {
					pr.Additions, pr.AdditionsKnown = step.counts.additions, true
					pr.Deletions, pr.DeletionsKnown = step.counts.deletions, true
					pr.FilesChanged = &step.counts.files
				}
				_, accepted, err := database.UpsertMergeRequestSnapshot(t.Context(), pr)
				require.NoError(err)
				require.True(accepted)

				fields := []string{"headRefOid", "changedFiles", "additions", "deletions"}
				view, viewErr := Read(t.Context(), database, *repo, Query{Command: "view", Number: 7, Fields: fields})
				list, listErr := Read(t.Context(), database, *repo, Query{Command: "list", State: "open", Limit: 30, Fields: fields})
				if step.want != "" {
					require.NoError(viewErr, "snapshot %d", i)
					require.JSONEq(step.want, string(view))
					require.NoError(listErr, "snapshot %d", i)
					require.JSONEq("["+step.want+"]", string(list))
					continue
				}
				require.Error(viewErr, "snapshot %d returned %s", i, view)
				require.Error(listErr, "snapshot %d returned %s", i, list)
				for _, field := range fields[1:] {
					alone, err := Read(t.Context(), database, *repo, Query{Command: "view", Number: 7, Fields: []string{field}})
					require.Error(err, "snapshot %d returned %s", i, alone)
				}
			}
		})
	}
}
