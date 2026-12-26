package gitstatustest

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/platform"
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

func TestLocalOnlyCommitsCountsCommitSharedWithWorkspaceBeingDeleted(t *testing.T) {
	require := require.New(t)
	f := newLocalCommitsFixture(t)
	leaving := f.workspace(t, "leaving")
	commitFiles(t, leaving.WorktreePath, "shared")
	ws := f.workspace(t, "agent")
	gitfixture.Run(t, ws.WorktreePath, "reset", "--hard", "leaving")
	require.Equal(0, f.count(t, false, ws.ID), "the other workspace keeps the shared commit")

	started, err := f.database.BeginWorkspaceDeletion(t.Context(), leaving.ID)
	require.NoError(err)
	require.True(started)
	require.Equal(1, f.count(t, false, ws.ID), "the other workspace is going away")
	gitfixture.Run(t, f.repo, "worktree", "remove", leaving.WorktreePath)
	require.Equal(1, f.count(t, false, ws.ID), "its branch goes right after its checkout")
	gitfixture.Run(t, f.repo, "worktree", "add", leaving.WorktreePath, "leaving")

	require.NoError(f.database.FailWorkspaceDeletion(t.Context(), leaving.ID, "refused"))
	require.Equal(0, f.count(t, false, ws.ID), "a refused delete keeps the other workspace")

	leaving.ID, leaving.ItemKey = "attached", db.AdHocWorkspaceItemKey("attached")
	require.NoError(f.database.DeleteWorkspace(t.Context(), "leaving"))
	leaving.Status, leaving.ExternalWorktree = "deleting", true
	require.NoError(f.database.InsertWorkspace(t.Context(), leaving))
	require.Equal(0, f.count(t, false, ws.ID), "deleting a workspace on an external checkout keeps the checkout")
}

// A workspace for a project and one for a provider repository can share a Git
// directory without sharing any stored identity.
func TestLocalOnlyCommitsCountsCommitSharedWithDeleteOfAnotherKind(t *testing.T) {
	require := require.New(t)
	f := newLocalCommitsFixture(t)
	leaving := f.workspace(t, "leaving")
	commitFiles(t, leaving.WorktreePath, "shared")
	ws := f.workspace(t, "agent")
	gitfixture.Run(t, ws.WorktreePath, "reset", "--hard", "leaving")
	require.NoError(f.database.DeleteWorkspace(t.Context(), leaving.ID))
	leaving.ProjectID, leaving.Platform, leaving.PlatformHost = "", "github", "github.com"
	leaving.RepoOwner = "acme"
	leaving.RepoID = reposeed.GitHubRepo(t, f.database, "github.com", "acme", "widget")
	require.NoError(f.database.InsertWorkspace(t.Context(), leaving))

	started, err := f.database.BeginWorkspaceDeletion(t.Context(), leaving.ID)
	require.NoError(err)
	require.True(started)
	require.Equal(1, f.count(t, false, ws.ID))
	gitfixture.Run(t, f.repo, "worktree", "remove", leaving.WorktreePath)
	require.Equal(1, f.count(t, false, ws.ID), "its branch goes right after its checkout")
}

func TestLocalOnlyCommitsIgnoresDeletesInOtherRepositories(t *testing.T) {
	require := require.New(t)
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	gitfixture.Run(t, ws.WorktreePath, "checkout", "--detach")
	commitFiles(t, ws.WorktreePath, "one")
	gitfixture.Run(t, f.repo, "branch", "same-name", gitfixture.SHA(t, ws.WorktreePath, "HEAD"))

	other := f
	other.repo = gitfixture.DivergenceWorktree(t)
	var err error
	other.project, err = f.database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "other", LocalPath: other.repo})
	require.NoError(err)
	leaving := other.workspace(t, "same-name")
	started, err := f.database.BeginWorkspaceDeletion(t.Context(), leaving.ID)
	require.NoError(err)
	require.True(started)

	require.Equal(0, f.count(t, false, ws.ID), "this repository's own branch keeps the commit")
	_, err = f.manager.DeleteWithOptions(t.Context(), ws.ID, workspace.DeleteOptions{KeepCommits: true}, nil)
	require.NoError(err)
}

// Both deletes were allowed while the other workspace still held the commit, so
// only the check under the repository lock can save it.
func TestDeleteKeepingCommitsDuringAnotherDelete(t *testing.T) {
	require := require.New(t)
	f := newLocalCommitsFixture(t)
	first := f.workspace(t, "first")
	commitFiles(t, first.WorktreePath, "shared")
	tip := gitfixture.SHA(t, first.WorktreePath, "HEAD")
	second := f.workspace(t, "second")
	gitfixture.Run(t, second.WorktreePath, "reset", "--hard", "first")

	blockers, err := f.manager.DeleteWithOptions(t.Context(), second.ID, workspace.DeleteOptions{KeepCommits: true},
		func(ctx context.Context) error {
			started, err := f.database.BeginWorkspaceDeletion(ctx, first.ID)
			require.True(started)
			return err
		})
	require.NoError(err)
	require.Empty(blockers)
	blockers, err = f.manager.Delete(t.Context(), first.ID, false, nil)
	require.NoError(err)
	require.Empty(blockers)

	require.NoDirExists(first.WorktreePath)
	require.NoDirExists(second.WorktreePath)
	require.Equal("refs/heads/second", strings.TrimSpace(string(
		gitfixture.Run(t, f.repo, "for-each-ref", "--format=%(refname)", "--contains", tip))))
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

// Nobody confirms a deletion that follows a merge against the workspace's
// commits, so it must leave each of them on a ref or in the pull request head.
func TestDeleteKeepingCommits(t *testing.T) {
	branchAhead := func(t *testing.T, _ localCommitsFixture, ws *workspace.Workspace) {
		t.Helper()
		commitFiles(t, ws.WorktreePath, "one")
	}
	pullHead := func(sha string) func(*testing.T, localCommitsFixture, *workspace.Workspace) {
		return func(t *testing.T, f localCommitsFixture, ws *workspace.Workspace) {
			t.Helper()
			commitFiles(t, ws.WorktreePath, "one")
			f.storePullHead(t, ws, cmp.Or(sha, gitfixture.SHA(t, ws.WorktreePath, "HEAD")))
		}
	}
	keep := workspace.DeleteOptions{KeepCommits: true}
	for _, tt := range []struct {
		name       string
		arrange    func(*testing.T, localCommitsFixture, *workspace.Workspace)
		opts       workspace.DeleteOptions
		branchKept bool
		refusal    string
	}{
		{name: "no commits of its own", arrange: func(*testing.T, localCommitsFixture, *workspace.Workspace) {}, opts: keep},
		{name: "unpushed commit", arrange: branchAhead, opts: keep, branchKept: true},
		{name: "confirmed delete", arrange: branchAhead},
		{name: "forced delete", arrange: branchAhead, opts: workspace.DeleteOptions{Force: true}},
		{
			name: "pushed commit", opts: keep,
			arrange: func(t *testing.T, _ localCommitsFixture, ws *workspace.Workspace) {
				t.Helper()
				commitFiles(t, ws.WorktreePath, "one")
				gitfixture.Run(t, ws.WorktreePath, "update-ref", "refs/remotes/origin/agent", "HEAD")
			},
		},
		{name: "squash-merged head whose remote branch is gone", arrange: pullHead(""), opts: keep},
		{
			name: "commit on top of the merged head", opts: keep, branchKept: true,
			arrange: func(t *testing.T, f localCommitsFixture, ws *workspace.Workspace) {
				t.Helper()
				pullHead("")(t, f, ws)
				commitFiles(t, ws.WorktreePath, "two")
			},
		},
		{
			name: "pull request head missing locally", opts: keep, branchKept: true,
			arrange: pullHead("1111111111111111111111111111111111111111"),
		},
		{
			name: "history git cannot read", opts: keep, branchKept: true,
			arrange: func(t *testing.T, f localCommitsFixture, ws *workspace.Workspace) {
				t.Helper()
				commitFiles(t, ws.WorktreePath, "one", "two")
				parent := gitfixture.SHA(t, ws.WorktreePath, "HEAD~1")
				require.NoError(t, os.Remove(filepath.Join(f.repo, ".git", "objects", parent[:2], parent[2:])))
			},
		},
		{
			name: "commit on a detached HEAD", opts: keep, branchKept: true,
			refusal: "a detached HEAD in this workspace has commits that no branch holds",
			arrange: func(t *testing.T, _ localCommitsFixture, ws *workspace.Workspace) {
				t.Helper()
				gitfixture.Run(t, ws.WorktreePath, "checkout", "--detach")
				commitFiles(t, ws.WorktreePath, "one")
			},
		},
		{
			// Popping the stash later would drop the last ref to the commit.
			name: "commit under a stash", opts: keep, branchKept: true,
			arrange: func(t *testing.T, _ localCommitsFixture, ws *workspace.Workspace) {
				t.Helper()
				commitFiles(t, ws.WorktreePath, "one")
				stashEdit(t, ws.WorktreePath)
			},
		},
		{
			name: "confirmed delete with a stash",
			arrange: func(t *testing.T, _ localCommitsFixture, ws *workspace.Workspace) {
				t.Helper()
				stashEdit(t, ws.WorktreePath)
			},
		},
		{
			// The checkout looks clean while Git keeps the edit in its own files.
			name: "paused rebase holding an autostash", opts: keep, branchKept: true,
			refusal: "a rebase is in progress in this workspace",
			arrange: func(t *testing.T, _ localCommitsFixture, ws *workspace.Workspace) {
				t.Helper()
				commitFiles(t, ws.WorktreePath, "one")
				require.NoError(t, os.WriteFile(filepath.Join(ws.WorktreePath, trackedFile(t, ws.WorktreePath)), []byte("edit\n"), 0o644))
				_, _, err := gitsafe.Runner().Run(t.Context(), ws.WorktreePath, nil,
					"rebase", "--autostash", "--exec", "false", "HEAD~1")
				require.Error(t, err)
				require.Empty(t, gitfixture.Run(t, ws.WorktreePath, "status", "--porcelain"))
			},
		},
		{
			name: "merge not committed yet", opts: keep, branchKept: true,
			refusal: "a merge is in progress in this workspace",
			arrange: func(t *testing.T, _ localCommitsFixture, ws *workspace.Workspace) {
				t.Helper()
				gitfixture.Run(t, ws.WorktreePath, "branch", "side", "HEAD")
				gitfixture.Run(t, ws.WorktreePath, "checkout", "side")
				gitfixture.Run(t, ws.WorktreePath, "commit", "--allow-empty", "-m", "side")
				gitfixture.Run(t, ws.WorktreePath, "checkout", "agent")
				gitfixture.Run(t, ws.WorktreePath, "merge", "--no-ff", "--no-commit", "side")
				require.Empty(t, gitfixture.Run(t, ws.WorktreePath, "status", "--porcelain"))
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)
			f := newLocalCommitsFixture(t)
			ws := f.workspace(t, "agent")
			tt.arrange(t, f, ws)
			tip := gitfixture.SHA(t, f.repo, "refs/heads/agent")
			stopped := false

			blockers, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, tt.opts, func(context.Context) error {
				stopped = true
				return nil
			})

			if tt.refusal == "" {
				require.NoError(err)
			} else {
				require.ErrorContains(err, tt.refusal)
			}
			require.Empty(blockers, "nothing is reported as an uncommitted change")
			refs := string(gitfixture.Run(t, f.repo, "for-each-ref", "--format=%(objectname)", "refs/heads/agent"))
			if tt.branchKept {
				require.Equal(tip, strings.TrimSpace(refs))
			} else {
				require.Empty(refs)
			}
			stored, err := f.manager.Get(t.Context(), ws.ID)
			require.NoError(err)
			if tt.refusal == "" {
				require.Nil(stored)
				require.NoDirExists(ws.WorktreePath)
				return
			}
			require.False(stopped, "a refused delete stops no session")
			require.NotNil(stored)
			require.DirExists(ws.WorktreePath)
		})
	}
}

func trackedFile(t *testing.T, dir string) string {
	t.Helper()
	files := strings.Fields(string(gitfixture.Run(t, dir, "ls-files")))
	require.NotEmpty(t, files)
	return files[0]
}

func stashEdit(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, trackedFile(t, dir)), []byte("edit\n"), 0o644))
	gitfixture.Run(t, dir, "stash")
}

// storePullHead links ws to a merged pull request with the given head.
func (f localCommitsFixture) storePullHead(t *testing.T, ws *workspace.Workspace, sha string) {
	t.Helper()
	repoID, err := reposeed.Seed(t.Context(), f.database, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1),
		Owner: "acme", Name: "widget", RepoPath: "acme/widget",
	})
	require.NoError(t, err)
	now := time.Now().UTC()
	_, err = f.database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 7001, Number: 7, State: "merged", HeadBranch: "agent", BaseBranch: "main",
		PlatformHeadSHA: sha, CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(t, err)
	require.NoError(t, f.database.DeleteWorkspace(t.Context(), ws.ID))
	// The marker proves Forge owns this checkout without a project.
	marker := strings.TrimSpace(string(gitfixture.Run(t, ws.WorktreePath, "rev-parse", "--git-path", "kenn-forge-workspace-id")))
	require.NoError(t, os.WriteFile(marker, []byte(ws.ID+"\n"), 0o600))
	ws.ProjectID = ""
	ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName, ws.RepoID = "github", "github.com", "acme", "widget", repoID
	ws.AssociatedPRNumber = new(7)
	require.NoError(t, f.database.InsertWorkspace(t.Context(), ws))
}
