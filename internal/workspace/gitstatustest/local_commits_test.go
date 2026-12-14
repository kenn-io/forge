package gitstatustest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/workspace"
)

// localCommitsFixture is a repository with a remote, whose workspaces are
// linked worktrees of its local clone.
type localCommitsFixture struct {
	database *db.DB
	manager  *workspace.Manager
	repo     string
	project  *db.Project
}

func newLocalCommitsFixture(t *testing.T) localCommitsFixture {
	t.Helper()
	require := require.New(t)
	repo := gitfixture.DivergenceWorktree(t)
	database := dbtest.Open(t)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{
		DisplayName: "widget", LocalPath: repo,
	})
	require.NoError(err)
	root := t.TempDir()
	coordinator, err := workspace.NewRepositoryCoordinator(root)
	require.NoError(err)
	return localCommitsFixture{
		database: database,
		manager:  workspace.NewManager(database, root, coordinator),
		repo:     repo,
		project:  project,
	}
}

func (f localCommitsFixture) workspace(t *testing.T, branch string) *workspace.Workspace {
	t.Helper()
	path := filepath.Join(t.TempDir(), branch)
	gitfixture.Run(t, f.repo, "worktree", "add", path, "-b", branch, "main")
	ws := &workspace.Workspace{
		ID: branch, ProjectID: f.project.ID, RepoName: "widget",
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey(branch),
		GitHeadRef: branch, WorkspaceBranch: branch, WorktreePath: path, Status: "ready",
	}
	require.NoError(t, f.database.InsertWorkspace(t.Context(), ws))
	return ws
}

func commitFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644))
		gitfixture.Run(t, dir, "add", name)
		gitfixture.Run(t, dir, "commit", "-m", name)
	}
}

func (f localCommitsFixture) count(t *testing.T, skipDirty bool, ids ...string) int {
	t.Helper()
	count, err := f.manager.LocalOnlyCommits(t.Context(), ids, skipDirty)
	require.NoError(t, err)
	return count
}

func TestLocalOnlyCommitsCountsCommitsHeldNowhereElse(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	assert.Equal(t, 0, f.count(t, false, ws.ID), "a new branch holds nothing of its own")

	commitFiles(t, ws.WorktreePath, "one", "two")

	assert.Equal(t, 2, f.count(t, false, ws.ID))
	assert.Equal(t, 0, f.count(t, false, "unknown"))
}

func TestLocalOnlyCommitsIgnoresCommitsHeldElsewhere(t *testing.T) {
	tests := []struct {
		name string
		hold []string
	}{
		{name: "pushed", hold: []string{"push", "origin", "agent"}},
		{name: "another branch", hold: []string{"branch", "keep", "agent"}},
		{name: "tag", hold: []string{"tag", "v0.1", "agent"}},
		{name: "repository browser tag", hold: []string{"update-ref", "refs/kenn-forge/repo-browser/tags/v0.1", "agent"}},
		{name: "stash", hold: []string{"update-ref", "refs/stash", "agent"}},
		{name: "fork pull request head", hold: []string{"update-ref", "refs/pull/7/head", "agent"}},
		{name: "merge request head", hold: []string{"update-ref", "refs/merge-requests/7/head", "agent"}},
		{name: "Bitbucket pull request head", hold: []string{"update-ref", "refs/pull-requests/7/from", "agent"}},
		{
			name: "fetched Bitbucket pull request head",
			hold: []string{"update-ref", "refs/forge/bitbucket/pull-requests/7/head", "agent"},
		},
		{name: "another detached checkout", hold: []string{"worktree", "add", "--detach", "other", "agent"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newLocalCommitsFixture(t)
			ws := f.workspace(t, "agent")
			commitFiles(t, ws.WorktreePath, "one")
			gitfixture.Run(t, f.repo, tt.hold...)

			assert.Equal(t, 0, f.count(t, false, ws.ID))
		})
	}
}

func TestLocalOnlyCommitsCountsOnlyDescendantsOfBackup(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	commitFiles(t, ws.WorktreePath, "one")
	gitfixture.Run(t, f.repo, "update-ref", "refs/kenn-forge/base-backups/agent", "agent")
	commitFiles(t, ws.WorktreePath, "two")

	assert.Equal(t, 1, f.count(t, false, ws.ID))
}

func TestLocalOnlyCommitsCountsSharedCommitOnce(t *testing.T) {
	f := newLocalCommitsFixture(t)
	first := f.workspace(t, "first")
	commitFiles(t, first.WorktreePath, "shared")
	second := f.workspace(t, "second")
	gitfixture.Run(t, second.WorktreePath, "reset", "--hard", "first")
	commitFiles(t, second.WorktreePath, "own")

	assert := assert.New(t)
	assert.Equal(0, f.count(t, false, first.ID), "the second workspace keeps the shared commit")
	assert.Equal(1, f.count(t, false, second.ID))
	assert.Equal(2, f.count(t, false, first.ID, second.ID))

	// A delete without force keeps the dirty workspace and its branch.
	require.NoError(t, os.WriteFile(filepath.Join(second.WorktreePath, "dirty"), nil, 0o644))
	assert.Equal(0, f.count(t, true, first.ID, second.ID))
	assert.Equal(2, f.count(t, false, first.ID, second.ID))
}

func TestLocalOnlyCommitsCountsMissingDetachedCheckoutHead(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	gitfixture.Run(t, ws.WorktreePath, "checkout", "--detach")
	commitFiles(t, ws.WorktreePath, "one")
	assert.Equal(t, 1, f.count(t, false, ws.ID), "with the checkout folder present")
	require.NoError(t, os.RemoveAll(ws.WorktreePath))

	assert.Equal(t, 1, f.count(t, false, ws.ID), "with the checkout folder gone")
}

func TestLocalOnlyCommitsSkipsUnbornCheckout(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	commitFiles(t, ws.WorktreePath, "one")
	gitfixture.Run(t, f.repo, "worktree", "add", "--orphan", filepath.Join(t.TempDir(), "unborn"))

	assert.Equal(t, 1, f.count(t, false, ws.ID))
}

func TestLocalOnlyCommitsBranchCheckedOutElsewhere(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	commitFiles(t, ws.WorktreePath, "one")
	gitfixture.Run(t, ws.WorktreePath, "checkout", "--detach", "main")
	// The folder is gone and its HEAD is on main, so only the branch leads to the commit.
	require.NoError(t, os.RemoveAll(ws.WorktreePath))
	assert.Equal(t, 1, f.count(t, false, ws.ID), "the delete would remove the branch")

	other := filepath.Join(t.TempDir(), "other")
	gitfixture.Run(t, f.repo, "worktree", "add", other, "agent")

	assert.Equal(t, 0, f.count(t, false, ws.ID), "Git keeps a branch another checkout has out")
}

func TestLocalOnlyCommitsBranchCheckedOutInPrunableWorktree(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	commitFiles(t, ws.WorktreePath, "one")
	gitfixture.Run(t, ws.WorktreePath, "checkout", "--detach", "main")
	other := filepath.Join(t.TempDir(), "other")
	gitfixture.Run(t, f.repo, "worktree", "add", other, "agent")
	require.NoError(t, os.RemoveAll(other))

	assert.Equal(t, 0, f.count(t, false, ws.ID), "Git keeps a branch a prunable checkout has out")
}

func TestLocalOnlyCommitsExternalCheckoutKeepsItsBranch(t *testing.T) {
	f := newLocalCommitsFixture(t)
	path := filepath.Join(t.TempDir(), "external")
	gitfixture.Run(t, f.repo, "worktree", "add", path, "-b", "external", "main")
	commitFiles(t, path, "one")
	ws := &workspace.Workspace{
		ID: "external", ProjectID: f.project.ID, RepoName: "widget",
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("external"),
		GitHeadRef: "external", WorkspaceBranch: "external", WorktreePath: path,
		Status: "ready", ExternalWorktree: true,
	}
	require.NoError(t, f.database.InsertWorkspace(t.Context(), ws))

	assert.Equal(t, 0, f.count(t, false, ws.ID))
}

func TestLocalOnlyCommitsReportsGitFailure(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	commitFiles(t, ws.WorktreePath, "one")
	require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".git", "packed-refs"), []byte("broken\n"), 0o644))

	_, err := f.manager.LocalOnlyCommits(t.Context(), []string{ws.ID}, false)

	require.Error(t, err)
}
