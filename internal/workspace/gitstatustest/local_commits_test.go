package gitstatustest

import (
	"cmp"
	"context"
	"errors"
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
		gitfixture.Run(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", name)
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
	require.NoError(t, os.RemoveAll(ws.WorktreePath))
	assert.Equal(t, 1, f.count(t, false, ws.ID), "the delete would remove the branch")

	other := filepath.Join(t.TempDir(), "other")
	gitfixture.Run(t, f.repo, "worktree", "add", "--force", other, "agent")

	assert.Equal(t, 0, f.count(t, false, ws.ID), "Git keeps a branch another checkout has out")
}

func TestLocalOnlyCommitsBranchCheckedOutInPrunableWorktree(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	commitFiles(t, ws.WorktreePath, "one")
	other := filepath.Join(t.TempDir(), "other")
	gitfixture.Run(t, f.repo, "worktree", "add", "--force", other, "agent")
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

// The delete checks again and goes ahead if that works, so leaving the workspace
// out here would discard its commits without a warning.
func TestLocalOnlyCommitsReportsFailedDirtyCheck(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	commitFiles(t, ws.WorktreePath, "one")
	index := strings.TrimSpace(string(gitfixture.Run(t, ws.WorktreePath, "rev-parse", "--path-format=absolute", "--git-path", "index")))
	require.NoError(t, os.WriteFile(index, []byte("broken"), 0o600))

	_, err := f.manager.LocalOnlyCommits(t.Context(), []string{ws.ID}, true)

	require.ErrorContains(t, err, "check workspace agent for uncommitted changes")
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
		{name: "confirmed delete", arrange: branchAhead, opts: workspace.DeleteOptions{DiscardCommits: true}},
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

// submoduleOrigin creates a source repository for submodule tests.
func submoduleOrigin(t *testing.T) string {
	t.Helper()
	dir := gitfixture.ScratchDir(t)
	gitfixture.InitRepository(t, dir)
	return dir
}

// workspaceWithShallowSubmodule adds a workspace whose submodule "lib" is a
// shallow clone of a commit behind its origin's branch.
func (f localCommitsFixture) workspaceWithShallowSubmodule(t *testing.T) *workspace.Workspace {
	t.Helper()
	lib := submoduleOrigin(t)
	pinnedSHA := gitfixture.SHA(t, lib, "HEAD")
	commitFiles(t, lib, "newer")

	gitfixture.Run(t, f.repo, "checkout", "main")
	gitfixture.Run(t, f.repo, "-c", "protocol.file.allow=always", "submodule", "add", "file://"+lib, "lib")
	gitfixture.Run(t, filepath.Join(f.repo, "lib"), "checkout", pinnedSHA)
	gitfixture.Run(t, f.repo, "config", "-f", ".gitmodules", "submodule.lib.shallow", "true")
	gitfixture.Run(t, f.repo, "add", "lib", ".gitmodules")
	gitfixture.Run(t, f.repo, "commit", "-m", "pin shallow lib behind tip")
	gitfixture.Run(t, f.repo, "push", "origin", "main")

	ws := f.workspace(t, "agent")
	gitfixture.Run(t, ws.WorktreePath, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recommend-shallow")
	return ws
}

// addSubmodule adds origin as a submodule at subPath on f.repo's main
// branch and pushes main to the fixture's remote so the parent repo stays clean.
func (f localCommitsFixture) addSubmodule(t *testing.T, origin, subPath string) {
	t.Helper()
	gitfixture.Run(t, f.repo, "checkout", "main")
	gitfixture.Run(t, f.repo, "-c", "protocol.file.allow=always", "submodule", "add", origin, subPath)
	gitfixture.Run(t, f.repo, "commit", "-m", "add "+subPath)
	gitfixture.Run(t, f.repo, "push", "origin", "main")
}

func initWorkspaceSubmodules(t *testing.T, worktreePath string) {
	t.Helper()
	gitfixture.Run(t, worktreePath, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive")
}

func TestLocalOnlyCommitsSubmodules(t *testing.T) {
	t.Run("unpushed branch after submodule update", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)
		subDir := filepath.Join(ws.WorktreePath, "lib")

		assert := assert.New(t)
		assert.Equal(0, f.count(t, false, ws.ID), "clean initialized submodule has no local commits")

		gitfixture.Run(t, subDir, "checkout", "-b", "wip")
		commitFiles(t, subDir, "one", "two")
		gitfixture.Run(t, ws.WorktreePath, "submodule", "update")
		require.Empty(t, string(gitfixture.Run(t, ws.WorktreePath, "status", "--porcelain=v1", "--ignore-submodules=none")))

		assert.Equal(2, f.count(t, false, ws.ID))
		assert.Equal(2, f.count(t, true, ws.ID), "clean worktree is not skipped by skipDirty")

		// Pushing the submodule branch makes its commits safe.
		gitfixture.Run(t, subDir, "push", "origin", "wip")
		assert.Equal(0, f.count(t, false, ws.ID))

		// Additional commits on top of the pushed branch are counted without the pushed ones.
		gitfixture.Run(t, subDir, "checkout", "wip")
		commitFiles(t, subDir, "three")
		gitfixture.Run(t, ws.WorktreePath, "submodule", "update")
		assert.Equal(1, f.count(t, false, ws.ID))

		// Parent and submodule commits total together.
		commitFiles(t, ws.WorktreePath, "parent-commit")
		assert.Equal(2, f.count(t, false, ws.ID))
	})

	t.Run("detached HEAD commit in submodule", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)
		subDir := filepath.Join(ws.WorktreePath, "lib")

		// Commit directly on the detached HEAD and record the gitlink on the
		// pushed parent branch so the checkout is clean while the submodule
		// commit still exists nowhere else.
		commitFiles(t, subDir, "detached-only")
		gitfixture.Run(t, ws.WorktreePath, "add", "lib")
		gitfixture.Run(t, ws.WorktreePath, "commit", "-m", "bump lib")
		gitfixture.Run(t, ws.WorktreePath, "push", "origin", "agent")

		assert.Equal(t, 1, f.count(t, false, ws.ID))
		assert.Equal(t, 1, f.count(t, true, ws.ID))
	})

	t.Run("submodule with a worktree of its own", func(t *testing.T) {
		require := require.New(t)
		f := newLocalCommitsFixture(t)
		f.addSubmodule(t, submoduleOrigin(t), "lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)
		inner := filepath.Join(t.TempDir(), "inner")
		gitfixture.Run(t, filepath.Join(ws.WorktreePath, "lib"), "worktree", "add", "--detach", inner)
		// Git still stores the commit after the folder is gone.
		commitFiles(t, inner, "one")
		require.NoError(os.RemoveAll(inner))
		const reason = "submodule lib has a worktree of its own"

		_, err := f.manager.LocalOnlyCommits(t.Context(), []string{ws.ID}, false)
		require.ErrorContains(err, reason)
		for _, keepCommits := range []bool{true, false} {
			blockers, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, workspace.DeleteOptions{KeepCommits: keepCommits}, nil)
			require.NoError(err)
			require.Len(blockers, 1)
			require.Contains(blockers[0], reason)
			require.DirExists(ws.WorktreePath)
		}

		blockers, err := f.manager.Delete(t.Context(), ws.ID, true, nil)
		require.NoError(err)
		require.Empty(blockers)
		require.NoDirExists(ws.WorktreePath)
	})

	// Git writes the remote's address to FETCH_HEAD after insteadOf rewrites, and
	// without its user or suffix.
	t.Run("commit fetched by ID", func(t *testing.T) {
		for _, tt := range []struct {
			remote, fetched string
			want            int
		}{
			{"https://user:secret@example.com/org/lib.git/", "https://example.com/org/lib", 0},
			{"git@example.com:org/lib.git", "example.com:org/lib", 0},
			{"git@example.com:org/lib.git", "example.com:org/other", 1},
			{"short:org/lib.git", "https://mirror.example.com/org/lib", 0},
		} {
			f := newLocalCommitsFixture(t)
			f.addSubmodule(t, submoduleOrigin(t), "lib")
			ws := f.workspace(t, "agent")
			initWorkspaceSubmodules(t, ws.WorktreePath)
			subDir := filepath.Join(ws.WorktreePath, "lib")
			commitFiles(t, subDir, "pinned")
			gitfixture.Run(t, subDir, "remote", "set-url", "origin", tt.remote)
			gitfixture.Run(t, subDir, "config", "url.https://mirror.example.com/.insteadOf", "short:")
			sha := gitfixture.SHA(t, subDir, "HEAD")
			fetchHead := strings.TrimSpace(string(gitfixture.Run(t, subDir, "rev-parse", "--path-format=absolute", "--git-path", "FETCH_HEAD")))
			require.NoError(t, os.WriteFile(fetchHead, []byte(sha+"\t\t'"+sha+"' of "+tt.fetched+"\n"), 0o600))

			assert.Equal(t, tt.want, f.count(t, false, ws.ID), "%s from %s", tt.remote, tt.fetched)
		}
	})

	t.Run("submodule pinned to upstream tag without remote branch", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		gitfixture.Run(t, lib, "checkout", "-b", "release")
		commitFiles(t, lib, "tagged")
		gitfixture.Run(t, lib, "tag", "v1.0")
		taggedSHA := gitfixture.SHA(t, lib, "HEAD")
		gitfixture.Run(t, lib, "checkout", "main")
		gitfixture.Run(t, lib, "branch", "-D", "release")

		gitfixture.Run(t, f.repo, "checkout", "main")
		gitfixture.Run(t, f.repo, "-c", "protocol.file.allow=always", "submodule", "add", lib, "lib")
		gitfixture.Run(t, filepath.Join(f.repo, "lib"), "checkout", taggedSHA)
		gitfixture.Run(t, f.repo, "add", "lib")
		gitfixture.Run(t, f.repo, "commit", "-m", "pin lib to v1.0")
		gitfixture.Run(t, f.repo, "push", "origin", "main")

		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)

		assert.Equal(t, 0, f.count(t, false, ws.ID))
	})

	t.Run("nested submodule unpushed branch", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		sub2 := submoduleOrigin(t)
		lib := submoduleOrigin(t)
		gitfixture.Run(t, lib, "-c", "protocol.file.allow=always", "submodule", "add", sub2, "nested/sub2")
		gitfixture.Run(t, lib, "commit", "-m", "add sub2")

		f.addSubmodule(t, lib, "deps/lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)

		nestedDir := filepath.Join(ws.WorktreePath, "deps", "lib", "nested", "sub2")
		gitfixture.Run(t, nestedDir, "checkout", "-b", "nested-wip")
		commitFiles(t, nestedDir, "nested-one")
		gitfixture.Run(t, ws.WorktreePath, "submodule", "update", "--recursive")

		assert.Equal(t, 1, f.count(t, false, ws.ID))
	})

	t.Run("deinited submodule keeps gitdir with unpushed branch", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)

		subDir := filepath.Join(ws.WorktreePath, "lib")
		gitfixture.Run(t, subDir, "checkout", "-b", "wip")
		commitFiles(t, subDir, "one")
		gitfixture.Run(t, ws.WorktreePath, "submodule", "deinit", "--force", "lib")

		assert.Equal(t, 1, f.count(t, false, ws.ID))
	})

	t.Run("missing checkout folder still counts submodule branch", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)

		subDir := filepath.Join(ws.WorktreePath, "lib")
		gitfixture.Run(t, subDir, "checkout", "-b", "wip")
		commitFiles(t, subDir, "one")
		gitfixture.Run(t, ws.WorktreePath, "submodule", "update")
		require.NoError(t, os.RemoveAll(ws.WorktreePath))

		assert.Equal(t, 1, f.count(t, false, ws.ID))
	})

	t.Run("embedded submodule git directory inside checkout", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		subDir := filepath.Join(ws.WorktreePath, "lib")
		require.NoError(t, os.RemoveAll(subDir))
		gitfixture.Run(t, ws.WorktreePath, "clone", lib, subDir)
		gitfixture.Run(t, subDir, "checkout", "-b", "wip")
		commitFiles(t, subDir, "one")
		gitfixture.Run(t, subDir, "checkout", "--detach", "origin/main")

		assert.Equal(t, 1, f.count(t, false, ws.ID))
	})

	t.Run("submodule backed by shared common modules dir is not counted", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		// Point the worktree's submodule to the main repo's shared .git/modules/lib,
		// which deleting the worktree does not remove.
		sharedMod := filepath.Join(f.repo, ".git", "modules", "lib")
		mainLib := filepath.Join(f.repo, "lib")
		gitfixture.Run(t, mainLib, "checkout", "-b", "shared-wip")
		commitFiles(t, mainLib, "shared-one")
		gitfixture.Run(t, f.repo, "submodule", "update")
		subDir := filepath.Join(ws.WorktreePath, "lib")
		require.NoError(t, os.WriteFile(filepath.Join(subDir, ".git"), []byte("gitdir: "+sharedMod+"\n"), 0o600))

		assert.Equal(t, 0, f.count(t, false, ws.ID))
	})

	t.Run("skipDirty skips workspace with dirty submodule", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)

		subDir := filepath.Join(ws.WorktreePath, "lib")
		gitfixture.Run(t, subDir, "checkout", "-b", "wip")
		commitFiles(t, subDir, "one")

		// Submodule HEAD differs from recorded gitlink, so unforced delete keeps it.
		assert.Equal(t, 0, f.count(t, true, ws.ID))
		assert.Equal(t, 1, f.count(t, false, ws.ID))
	})

	t.Run("corrupt submodule fails closed", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)

		subGitDir := strings.TrimSpace(string(gitfixture.Run(t, filepath.Join(ws.WorktreePath, "lib"), "rev-parse", "--path-format=absolute", "--git-dir")))
		require.NoError(t, os.WriteFile(filepath.Join(subGitDir, "packed-refs"), []byte("broken\n"), 0o644))

		_, err := f.manager.LocalOnlyCommits(t.Context(), []string{ws.ID}, false)
		require.Error(t, err)
	})

	t.Run("locally tagged unpushed branch is still counted", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)
		subDir := filepath.Join(ws.WorktreePath, "lib")

		gitfixture.Run(t, subDir, "checkout", "-b", "wip")
		commitFiles(t, subDir, "one")
		gitfixture.Run(t, subDir, "tag", "local-backup")
		gitfixture.Run(t, ws.WorktreePath, "submodule", "update")

		assert.Equal(t, 1, f.count(t, false, ws.ID))
	})

	t.Run("submodule stashes are counted", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)
		subDir := filepath.Join(ws.WorktreePath, "lib")
		gitfixture.Run(t, subDir, "config", "user.name", "Test")
		gitfixture.Run(t, subDir, "config", "user.email", "test@example.com")

		assert := assert.New(t)
		stashEdit(t, subDir)
		assert.Equal(1, f.count(t, false, ws.ID))
		assert.Equal(1, f.count(t, true, ws.ID))

		require.NoError(t, os.WriteFile(filepath.Join(subDir, "tracked.txt"), []byte("edit-2\n"), 0o644))
		gitfixture.Run(t, subDir, "stash")
		assert.Equal(2, f.count(t, false, ws.ID))

		gitfixture.Run(t, subDir, "stash", "clear")
		assert.Equal(0, f.count(t, false, ws.ID))
	})

	t.Run("shallow submodule pinned behind tip is not counted", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		ws := f.workspaceWithShallowSubmodule(t)

		assert := assert.New(t)
		assert.Equal(0, f.count(t, false, ws.ID))

		// An actual local commit on top of the shallow base is still counted.
		subDir := filepath.Join(ws.WorktreePath, "lib")
		gitfixture.Run(t, subDir, "checkout", "-b", "wip")
		commitFiles(t, subDir, "local-on-shallow")
		gitfixture.Run(t, ws.WorktreePath, "submodule", "update")
		assert.Equal(1, f.count(t, false, ws.ID))
	})

	t.Run("SHA-pinned submodule force-pushed away upstream is not counted", func(t *testing.T) {
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		gitfixture.Run(t, lib, "config", "uploadpack.allowAnySHA1InWant", "true")
		commitFiles(t, lib, "pinned")
		pinnedSHA := gitfixture.SHA(t, lib, "HEAD")

		gitfixture.Run(t, f.repo, "checkout", "main")
		gitfixture.Run(t, f.repo, "-c", "protocol.file.allow=always", "submodule", "add", "file://"+lib, "lib")
		gitfixture.Run(t, f.repo, "commit", "-m", "pin lib")
		gitfixture.Run(t, f.repo, "push", "origin", "main")

		// Force-push upstream main back to the initial commit and add a divergent commit,
		// so pinnedSHA is no longer reachable from any remote branch.
		gitfixture.Run(t, lib, "reset", "--hard", "HEAD~1")
		commitFiles(t, lib, "divergent")

		ws := f.workspace(t, "agent")
		gitfixture.Run(t, ws.WorktreePath, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
		require.Equal(t, pinnedSHA, gitfixture.SHA(t, filepath.Join(ws.WorktreePath, "lib"), "HEAD"))

		assert.Equal(t, 0, f.count(t, false, ws.ID))
	})

	t.Run("local fetch into FETCH_HEAD does not hide unpushed submodule commits", func(t *testing.T) {
		for _, tt := range []struct {
			name  string
			extra func(*testing.T, string)
		}{
			{
				name: "pull from local tracked branch",
				extra: func(t *testing.T, subDir string) {
					t.Helper()
					gitfixture.Run(t, subDir, "checkout", "--track", "-b", "wip2", "wip")
					gitfixture.Run(t, subDir, "pull")
				},
			},
			{
				name: "fetch from dot",
				extra: func(t *testing.T, subDir string) {
					t.Helper()
					gitfixture.Run(t, subDir, "fetch", ".")
				},
			},
			{
				name: "fetch from submodule own path",
				extra: func(t *testing.T, subDir string) {
					t.Helper()
					gitfixture.Run(t, subDir, "fetch", subDir, "wip")
				},
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				require := require.New(t)
				f := newLocalCommitsFixture(t)
				lib := submoduleOrigin(t)
				f.addSubmodule(t, lib, "lib")
				ws := f.workspace(t, "agent")
				initWorkspaceSubmodules(t, ws.WorktreePath)
				subDir := filepath.Join(ws.WorktreePath, "lib")

				gitfixture.Run(t, subDir, "checkout", "-b", "wip")
				commitFiles(t, subDir, "one", "two")
				tt.extra(t, subDir)
				gitfixture.Run(t, ws.WorktreePath, "submodule", "update")

				assert.Equal(t, 2, f.count(t, false, ws.ID))
				blockers, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, workspace.DeleteOptions{KeepCommits: true}, nil)
				require.ErrorContains(err, "submodule lib has 2 unpushed commits that only this workspace holds")
				require.Empty(blockers)
				require.DirExists(ws.WorktreePath)
			})
		}
	})

	t.Run("damaged leftover submodule returns dirty blocker and allows force delete", func(t *testing.T) {
		require := require.New(t)
		f := newLocalCommitsFixture(t)
		lib := submoduleOrigin(t)
		f.addSubmodule(t, lib, "lib")
		ws := f.workspace(t, "agent")
		initWorkspaceSubmodules(t, ws.WorktreePath)

		subGitDir := strings.TrimSpace(string(gitfixture.Run(t, filepath.Join(ws.WorktreePath, "lib"), "rev-parse", "--path-format=absolute", "--git-dir")))
		gitfixture.Run(t, ws.WorktreePath, "submodule", "deinit", "--force", "lib")
		require.NoError(os.Remove(filepath.Join(subGitDir, "HEAD")))

		_, err := f.manager.LocalOnlyCommits(t.Context(), []string{ws.ID}, false)
		require.Error(err)

		blockers, err := f.manager.Delete(t.Context(), ws.ID, false, nil)
		require.NoError(err)
		require.NotEmpty(blockers)
		require.Contains(blockers[0], "ref check failed")
		require.DirExists(ws.WorktreePath)

		blockers, err = f.manager.Delete(t.Context(), ws.ID, true, nil)
		require.NoError(err)
		require.Empty(blockers)
		require.NoDirExists(ws.WorktreePath)
	})
}

func TestDeleteKeepingCommitsProtectsSubmodules(t *testing.T) {
	keep := workspace.DeleteOptions{KeepCommits: true}
	for _, tt := range []struct {
		name    string
		arrange func(*testing.T, *workspace.Workspace, string)
		opts    workspace.DeleteOptions
		refusal string
	}{
		{
			name:    "unpushed submodule branch after submodule update",
			opts:    keep,
			refusal: "submodule lib has 1 unpushed commit that only this workspace holds",
			arrange: func(t *testing.T, ws *workspace.Workspace, subDir string) {
				t.Helper()
				gitfixture.Run(t, subDir, "checkout", "-b", "wip")
				commitFiles(t, subDir, "one")
				gitfixture.Run(t, ws.WorktreePath, "submodule", "update")
			},
		},
		{
			name: "pushed submodule branch",
			opts: keep,
			arrange: func(t *testing.T, ws *workspace.Workspace, subDir string) {
				t.Helper()
				gitfixture.Run(t, subDir, "checkout", "-b", "wip")
				commitFiles(t, subDir, "one")
				gitfixture.Run(t, subDir, "push", "origin", "wip")
				gitfixture.Run(t, ws.WorktreePath, "submodule", "update")
			},
		},
		{
			name: "confirmed delete discards unpushed submodule branch",
			opts: workspace.DeleteOptions{DiscardCommits: true},
			arrange: func(t *testing.T, ws *workspace.Workspace, subDir string) {
				t.Helper()
				gitfixture.Run(t, subDir, "checkout", "-b", "wip")
				commitFiles(t, subDir, "one")
				gitfixture.Run(t, ws.WorktreePath, "submodule", "update")
			},
		},
		{
			name:    "submodule stash blocks KeepCommits delete",
			opts:    keep,
			refusal: "submodule lib has stashed changes that only this workspace holds",
			arrange: func(t *testing.T, _ *workspace.Workspace, subDir string) {
				t.Helper()
				gitfixture.Run(t, subDir, "config", "user.name", "Test")
				gitfixture.Run(t, subDir, "config", "user.email", "test@example.com")
				stashEdit(t, subDir)
			},
		},
		{
			name:    "paused rebase in submodule",
			opts:    keep,
			refusal: "a rebase is in progress in submodule lib",
			arrange: func(t *testing.T, ws *workspace.Workspace, subDir string) {
				t.Helper()
				gitfixture.Run(t, subDir, "config", "user.name", "Test")
				gitfixture.Run(t, subDir, "config", "user.email", "test@example.com")
				gitfixture.Run(t, subDir, "checkout", "-b", "wip")
				commitFiles(t, subDir, "one")
				gitfixture.Run(t, subDir, "push", "origin", "wip")
				require.NoError(t, os.WriteFile(filepath.Join(subDir, "tracked.txt"), []byte("edit\n"), 0o644))
				_, _, err := gitsafe.Runner().Run(t.Context(), subDir, nil,
					"rebase", "--autostash", "--exec", "false", "HEAD~1")
				require.Error(t, err)
				require.Empty(t, string(gitfixture.Run(t, subDir, "status", "--porcelain")))
				// Record the pushed commit in the parent so parent status is clean.
				gitfixture.Run(t, ws.WorktreePath, "add", "lib")
				gitfixture.Run(t, ws.WorktreePath, "commit", "-m", "bump lib")
				gitfixture.Run(t, ws.WorktreePath, "push", "origin", "agent")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)
			f := newLocalCommitsFixture(t)
			lib := submoduleOrigin(t)
			f.addSubmodule(t, lib, "lib")
			ws := f.workspace(t, "agent")
			initWorkspaceSubmodules(t, ws.WorktreePath)
			subDir := filepath.Join(ws.WorktreePath, "lib")
			tt.arrange(t, ws, subDir)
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
			require.Empty(blockers)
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

	t.Run("shallow submodule pinned behind tip deletes cleanly with KeepCommits", func(t *testing.T) {
		require := require.New(t)
		f := newLocalCommitsFixture(t)
		ws := f.workspaceWithShallowSubmodule(t)

		blockers, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, keep, nil)
		require.NoError(err)
		require.Empty(blockers)
		require.NoDirExists(ws.WorktreePath)
	})
}

func TestDeleteRefusesLocalOnlyCommitsWithoutDiscardCommits(t *testing.T) {
	for _, tt := range []struct {
		name      string
		setup     func(*testing.T, localCommitsFixture) *workspace.Workspace
		wantCount int
	}{
		{
			name:      "unpushed commit on checked-out branch",
			wantCount: 1,
			setup: func(t *testing.T, f localCommitsFixture) *workspace.Workspace {
				t.Helper()
				ws := f.workspace(t, "agent")
				commitFiles(t, ws.WorktreePath, "one")
				return ws
			},
		},
		{
			name:      "multiple unpushed commits on checked-out branch",
			wantCount: 2,
			setup: func(t *testing.T, f localCommitsFixture) *workspace.Workspace {
				t.Helper()
				ws := f.workspace(t, "agent")
				commitFiles(t, ws.WorktreePath, "one", "two")
				return ws
			},
		},
		{
			name:      "commit on detached HEAD",
			wantCount: 1,
			setup: func(t *testing.T, f localCommitsFixture) *workspace.Workspace {
				t.Helper()
				ws := f.workspace(t, "agent")
				gitfixture.Run(t, ws.WorktreePath, "checkout", "--detach")
				commitFiles(t, ws.WorktreePath, "detached")
				return ws
			},
		},
		{
			name:      "commit on nested detached worktree",
			wantCount: 1,
			setup: func(t *testing.T, f localCommitsFixture) *workspace.Workspace {
				t.Helper()
				ws := f.workspace(t, "agent")
				inner := f.nestedWorktree(t, ws, "--detach")
				commitFiles(t, inner, "nested")
				return ws
			},
		},
		{
			name:      "unpushed commit in submodule",
			wantCount: 1,
			setup: func(t *testing.T, f localCommitsFixture) *workspace.Workspace {
				t.Helper()
				f.addSubmodule(t, submoduleOrigin(t), "lib")
				ws := f.workspace(t, "agent")
				initWorkspaceSubmodules(t, ws.WorktreePath)
				subDir := filepath.Join(ws.WorktreePath, "lib")
				gitfixture.Run(t, subDir, "checkout", "-b", "wip")
				commitFiles(t, subDir, "sub")
				gitfixture.Run(t, ws.WorktreePath, "submodule", "update")
				return ws
			},
		},
		{
			name:      "stash in submodule",
			wantCount: 1,
			setup: func(t *testing.T, f localCommitsFixture) *workspace.Workspace {
				t.Helper()
				f.addSubmodule(t, submoduleOrigin(t), "lib")
				ws := f.workspace(t, "agent")
				initWorkspaceSubmodules(t, ws.WorktreePath)
				subDir := filepath.Join(ws.WorktreePath, "lib")
				gitfixture.Run(t, subDir, "config", "user.name", "Test")
				gitfixture.Run(t, subDir, "config", "user.email", "test@example.com")
				stashEdit(t, subDir)
				return ws
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)
			f := newLocalCommitsFixture(t)
			ws := tt.setup(t, f)
			stopped := false

			blockers, err := f.manager.Delete(t.Context(), ws.ID, false, func(context.Context) error {
				stopped = true
				return nil
			})

			localErr, ok := errors.AsType[*workspace.LocalOnlyCommitsError](err)
			require.True(ok, "want *LocalOnlyCommitsError, got %T (%v)", err, err)
			require.Equal(tt.wantCount, localErr.Count)
			require.Empty(blockers)
			require.False(stopped, "a refused delete stops no session")
			require.DirExists(ws.WorktreePath)
			stored, getErr := f.manager.Get(t.Context(), ws.ID)
			require.NoError(getErr)
			require.NotNil(stored)

			// Opting in with DiscardCommits deletes the clean workspace.
			blockers, err = f.manager.DeleteWithOptions(t.Context(), ws.ID, workspace.DeleteOptions{DiscardCommits: true}, nil)
			require.NoError(err)
			require.Empty(blockers)
			require.NoDirExists(ws.WorktreePath)
		})
	}

	t.Run("dirty worktree with unpushed commit reports dirty first and blocks DiscardCommits", func(t *testing.T) {
		require := require.New(t)
		f := newLocalCommitsFixture(t)
		ws := f.workspace(t, "agent")
		commitFiles(t, ws.WorktreePath, "one")
		writeNote(t, ws.WorktreePath)

		for _, opts := range []workspace.DeleteOptions{{}, {DiscardCommits: true}} {
			blockers, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, opts, nil)
			require.NoError(err)
			require.Equal([]string{"note.txt"}, blockers)
			require.DirExists(ws.WorktreePath)
		}

		blockers, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, workspace.DeleteOptions{Force: true}, nil)
		require.NoError(err)
		require.Empty(blockers)
		require.NoDirExists(ws.WorktreePath)
	})

	t.Run("pushed commit deletes without DiscardCommits", func(t *testing.T) {
		require := require.New(t)
		f := newLocalCommitsFixture(t)
		ws := f.workspace(t, "agent")
		commitFiles(t, ws.WorktreePath, "one")
		gitfixture.Run(t, ws.WorktreePath, "update-ref", "refs/remotes/origin/agent", "HEAD")

		blockers, err := f.manager.Delete(t.Context(), ws.ID, false, nil)
		require.NoError(err)
		require.Empty(blockers)
		require.NoDirExists(ws.WorktreePath)
	})

	t.Run("concurrent sibling delete caught under repository lock", func(t *testing.T) {
		require := require.New(t)
		f := newLocalCommitsFixture(t)
		first := f.workspace(t, "first")
		commitFiles(t, first.WorktreePath, "shared")
		second := f.workspace(t, "second")
		gitfixture.Run(t, second.WorktreePath, "reset", "--hard", "first")

		blockers, err := f.manager.Delete(t.Context(), second.ID, false, func(ctx context.Context) error {
			started, err := f.database.BeginWorkspaceDeletion(ctx, first.ID)
			require.True(started)
			return err
		})

		localErr, ok := errors.AsType[*workspace.LocalOnlyCommitsError](err)
		require.True(ok, "want *LocalOnlyCommitsError, got %T (%v)", err, err)
		require.Equal(1, localErr.Count)
		require.Empty(blockers)
		require.DirExists(second.WorktreePath)
	})

	t.Run("other ref deleted during shutdown caught under repository lock", func(t *testing.T) {
		require := require.New(t)
		f := newLocalCommitsFixture(t)
		ws := f.workspace(t, "agent")
		commitFiles(t, ws.WorktreePath, "one")
		gitfixture.Run(t, ws.WorktreePath, "branch", "backup", "HEAD")

		blockers, err := f.manager.Delete(t.Context(), ws.ID, false, func(context.Context) error {
			gitfixture.Run(t, f.repo, "branch", "-D", "backup")
			return nil
		})

		localErr, ok := errors.AsType[*workspace.LocalOnlyCommitsError](err)
		require.True(ok, "want *LocalOnlyCommitsError, got %T (%v)", err, err)
		require.Equal(1, localErr.Count)
		require.Empty(blockers)
		require.DirExists(ws.WorktreePath)
	})

	t.Run("commit made during shutdown still refuses when DiscardCommits is true", func(t *testing.T) {
		require := require.New(t)
		f := newLocalCommitsFixture(t)
		ws := f.workspace(t, "agent")
		commitFiles(t, ws.WorktreePath, "one")

		blockers, err := f.manager.DeleteWithOptions(
			t.Context(), ws.ID, workspace.DeleteOptions{DiscardCommits: true},
			func(context.Context) error {
				commitFiles(t, ws.WorktreePath, "late")
				return nil
			},
		)

		require.NoError(err)
		require.Len(blockers, 1)
		require.Contains(blockers[0], "moved to ")
		require.DirExists(ws.WorktreePath)
	})

	t.Run("corrupt git metadata fails closed as dirty blocker", func(t *testing.T) {
		require := require.New(t)
		f := newLocalCommitsFixture(t)
		ws := f.workspace(t, "agent")
		commitFiles(t, ws.WorktreePath, "one")
		require.NoError(os.WriteFile(filepath.Join(f.repo, ".git", "packed-refs"), []byte("broken\n"), 0o644))

		blockers, err := f.manager.Delete(t.Context(), ws.ID, false, nil)
		require.NoError(err)
		require.NotEmpty(blockers)
		require.DirExists(ws.WorktreePath)
	})
}
