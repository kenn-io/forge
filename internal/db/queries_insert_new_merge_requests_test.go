package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInsertNewMergeRequestsLeavesStoredRowsAlone(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	insertTestMRWithOptions(t, d, testMR(repoID, 1, func(mr *MergeRequest) { mr.Title = "stored" }))

	inserted, err := d.InsertNewMergeRequests(t.Context(), []*MergeRequest{
		testMR(repoID, 1, func(mr *MergeRequest) { mr.Title = "listed" }),
		testMR(repoID, 2, func(mr *MergeRequest) {
			mr.Title = "new"
			mr.Labels = []Label{{Name: "bug", UpdatedAt: mr.UpdatedAt}}
		}),
	})

	require.NoError(err)
	assert.Equal(t, 1, inserted)
	stored, err := d.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(err)
	assert.Equal(t, "stored", stored.Title)
	added, err := d.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 2)
	require.NoError(err)
	assert.Equal(t, "new", added.Title)
	require.Len(added.Labels, 1)
	assert.Equal(t, "bug", added.Labels[0].Name)
}
