package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceLookupItem(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	_, err := seedTestRepo(ctx, d, GitHubRepoIdentity("git.example.com", "acme", "widget"))
	require.NoError(err)
	insert := func(id, host, kind string, number int, associated *int) {
		t.Helper()
		require.NoError(d.InsertWorkspace(ctx, &Workspace{
			ID: id, Platform: "github", PlatformHost: host, RepoOwner: "acme", RepoName: "widget",
			ItemType: kind, ItemNumber: number, AssociatedPRNumber: associated,
			GitHeadRef: "feature", WorkspaceBranch: "feature", Status: "ready", ExternalWorktree: id == "b",
			WorktreePath: t.TempDir(), TmuxSession: id,
		}))
	}
	insert("other", "git.example.com", WorkspaceItemTypePullRequest, 42, nil)
	insert("hidden", "github.com", WorkspaceItemTypeIssue, 7, new(42))
	insert("c", "git.example.com", WorkspaceItemTypeIssue, 42, new(42))
	insert("b", "github.com", WorkspaceItemTypeIssue, 42, new(42))
	insert("a", "github.com", WorkspaceItemTypePullRequest, 42, new(42))
	key := WorkspaceSubjectKey{RepoID: repoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 42}
	for _, id := range []string{"b", "hidden", "c"} {
		_, err := d.AddWorkspaceTarget(ctx, WorkspaceTarget{
			WorkspaceID: id, RepoID: repoID, ItemType: key.ItemType, ItemNumber: 42, Hidden: id == "hidden",
		})
		require.NoError(err)
	}
	got, err := d.WorkspacesForItem(ctx, key)
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{
		{WorkspaceID: "a", Status: "ready", Roles: []string{"owner"}},
		{WorkspaceID: "b", Status: "ready", ExternalWorktree: true, Roles: []string{"branch", "tracked"}},
		{WorkspaceID: "c", Status: "ready", Roles: []string{"tracked"}},
	}, got)
	_, err = d.AddWorkspaceTarget(ctx, WorkspaceTarget{WorkspaceID: "a", RepoID: repoID, ItemType: key.ItemType, ItemNumber: 42})
	require.NoError(err)
	got, err = d.WorkspacesForItem(ctx, key)
	require.NoError(err)
	require.Len(got, 3)
	assert.Equal([]string{"owner", "tracked"}, got[0].Roles)

	key.ItemType = WorkspaceItemTypeIssue
	got, err = d.WorkspacesForItem(ctx, key)
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{{WorkspaceID: "b", Status: "ready", ExternalWorktree: true, Roles: []string{"owner"}}}, got)
	key.ItemNumber = 8
	got, err = d.WorkspacesForItem(ctx, key)
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{}, got)
}
