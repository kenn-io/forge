package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kballard/go-shellquote"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	managed "go.kenn.io/kit/git/managed"
	"go.kenn.io/kwt/worktree"
)

func TestDeleteRecordedSameRepositorySymlinkPreservesGitArtifacts(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name         string
		dirty, force bool
	}{
		{name: "clean"},
		{name: "dirty refusal", dirty: true},
		{name: "forced dirty", dirty: true, force: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			root := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/topic")
			path := filepath.Join(t.TempDir(), "target")
			runWorkspaceTestGit(t, root, "worktree", "add", path, "-b", "kenn-forge/pr-42", "HEAD")
			alias := filepath.Join(t.TempDir(), "recorded")
			if err := os.Symlink(path, alias); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if tt.dirty {
				require.NoError(os.WriteFile(filepath.Join(path, "notes.txt"), []byte("keep"), 0o600))
			}
			database := openTestDB(t)
			ws := &Workspace{
				ID: "ws-recorded-symlink", Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypePullRequest,
				ItemNumber: 42, GitHeadRef: "feature/topic", WorkspaceBranch: "kenn-forge/pr-42",
				WorktreePath: alias, Status: "ready",
			}
			require.NoError(database.InsertWorkspace(t.Context(), ws))
			manager := newTestManager(t, database, t.TempDir())
			manager.SetWorktreeBasePathResolver(staticBaseResolver(root))
			registrations := string(runWorkspaceTestGit(t, root, "worktree", "list", "--porcelain"))
			refs := string(runWorkspaceTestGit(t, root, "show-ref"))
			admitted := false
			dirty, err := manager.Delete(t.Context(), ws.ID, tt.force, func(context.Context) error { admitted = true; return nil })
			require.NoError(err)
			stored, err := database.GetWorkspace(t.Context(), ws.ID)
			require.NoError(err)
			if tt.dirty && !tt.force {
				require.NotEmpty(dirty)
				require.False(admitted)
				require.NotNil(stored)
			} else {
				require.Empty(dirty)
				require.True(admitted)
				require.Nil(stored)
			}
			link, err := os.Readlink(alias)
			require.NoError(err)
			require.Equal(path, link)
			require.Equal(registrations, string(runWorkspaceTestGit(t, root, "worktree", "list", "--porcelain")))
			require.Equal(refs, string(runWorkspaceTestGit(t, root, "show-ref")))
			quarantines, err := filepath.Glob(alias + ".orphaned-*")
			require.NoError(err)
			require.Empty(quarantines)
		})
	}
}

func TestExistingWorkspaceBranchStatesSurviveDeletion(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, branch, status     string
		keepCheckout, keepBranch bool
	}{
		{name: "owned", branch: "kenn-forge/issue-7", status: "ready"},
		{name: "borrowed", status: "ready", keepBranch: true},
		{name: "failed setup", branch: "__kenn_forge_unknown__", status: "error"},
		{name: "pending adoption", branch: "__kenn_forge_recovery_pending__..state", status: "error", keepCheckout: true, keepBranch: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			root := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/topic")
			path := filepath.Join(t.TempDir(), "issue-7")
			runWorkspaceTestGit(t, root, "worktree", "add", path, "-b", "kenn-forge/issue-7", "HEAD")
			registration := strings.TrimSpace(string(runWorkspaceTestGit(t, path, "rev-parse", "--absolute-git-dir")))
			// Upgraded installations carry this marker. Deletion takes its authority
			// from the live registration, so it does not read the marker; rollback
			// does (TestRollbackReadsPreKwtOwnershipMarker).
			require.NoError(os.WriteFile(filepath.Join(registration, "kenn-forge-workspace-id"), []byte("legacy-workspace\n"), 0o600))
			database := openTestDB(t)
			ws := &Workspace{
				ID: "legacy-workspace", Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeIssue,
				ItemNumber: 7, GitHeadRef: "kenn-forge/issue-7", WorkspaceBranch: tt.branch,
				WorktreePath: path, Status: tt.status,
			}
			require.NoError(database.InsertWorkspace(t.Context(), ws))
			manager := newTestManager(t, database, t.TempDir())
			manager.SetWorktreeBasePathResolver(staticBaseResolver(root))
			dirty, err := manager.Delete(t.Context(), ws.ID, true, nil)
			require.NoError(err)
			require.Empty(dirty)
			stored, err := database.GetWorkspace(t.Context(), ws.ID)
			require.NoError(err)
			require.Nil(stored)
			if tt.keepCheckout {
				require.DirExists(path)
			} else {
				require.NoDirExists(path)
			}
			branches := string(runWorkspaceTestGit(t, root, "branch", "--list", "kenn-forge/issue-7"))
			require.Equal(tt.keepBranch, strings.TrimSpace(branches) != "")
		})
	}
}

// Setup rollback removes a checkout only when its ownership marker names the
// workspace. Markers written by Forge before kwt must keep that authority, and
// a marker naming another workspace must keep its checkout and branch.
func TestRollbackReadsPreKwtOwnershipMarker(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		marker  string
		removed bool
	}{
		{marker: "ws-pre-kwt\n", removed: true},
		{marker: "another-workspace\n"},
	} {
		t.Run(strings.TrimSpace(tt.marker), func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			cloneDir := setupBareCloneForWorkspaceGitTest(t)
			branch := syntheticPRWorktreeBranch(49)
			ws := &Workspace{ID: "ws-pre-kwt", ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 49, WorktreePath: filepath.Join(t.TempDir(), "worktree")}
			runWorkspaceTestGit(t, cloneDir, "worktree", "add", ws.WorktreePath, "-b", branch, "main")
			registration := strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "rev-parse", "--absolute-git-dir")))
			// The bytes pre-kwt Forge wrote, not the new library's writer.
			require.NoError(os.WriteFile(filepath.Join(registration, "kenn-forge-workspace-id"), []byte(tt.marker), 0o600))
			mgr := newTestManager(t, openTestDB(t), t.TempDir())

			mgr.rollbackWorktree(t.Context(), cloneDir, ws, branch)

			_, exists, err := worktreegit.RefSHA(t.Context(), cloneDir, "refs/heads/"+branch)
			require.NoError(err)
			if tt.removed {
				require.NoDirExists(ws.WorktreePath)
				require.False(exists)
				return
			}
			require.DirExists(ws.WorktreePath)
			require.True(exists)
		})
	}
}

func addTestWorktree(m *Manager, ctx context.Context, dir workspaceGitDir, ws *Workspace, opts workspaceGitFetchOptions) (branch string, err error) {
	err = m.withRepoLockForGitDir(ctx, dir.path, func(scope *worktree.Scope) error {
		branch, err = m.addWorktreeLocked(ctx, scope, dir, ws, opts)
		return err
	})
	return branch, err
}

func addTestPreferredWorktree(m *Manager, ctx context.Context, dir workspaceGitDir, ws *Workspace) (branch string, err error) {
	err = m.withRepoLockForGitDir(ctx, dir.path, func(scope *worktree.Scope) error {
		branch, err = m.addPreferredWorktree(ctx, scope, dir, ws)
		return err
	})
	return branch, err
}

func refreshTestWorktree(m *Manager, ctx context.Context, dir, remote string, ws *Workspace, spec *WorkspaceLaunchSpec, managed bool) (fetched bool, err error) {
	err = m.withRepoLockForGitDir(ctx, dir, func(scope *worktree.Scope) error {
		fetched, err = m.refreshExistingWorkspaceWorktree(ctx, scope, dir, remote, ws, spec, managed)
		return err
	})
	return fetched, err
}

func createTestWorkspace(m *Manager, ctx context.Context, dir string, ws *Workspace, opts managed.CreateWorktreeOptions) (result worktree.CreateResult, err error) {
	err = m.withRepoLockForGitDir(ctx, dir, func(scope *worktree.Scope) error {
		result, err = createWorkspaceCheckout(ctx, scope, ws, opts, nil)
		return err
	})
	return result, err
}

func writeTestWorkspaceIdentity(t *testing.T, ctx context.Context, gitDir string, ws *Workspace) error {
	t.Helper()
	manager := newTestManager(t, nil, t.TempDir())
	repo, err := manager.openRepositoryWorktrees(ctx, gitDir)
	if err != nil {
		return err
	}
	_, err = repo.EnsureIdentity(ctx, ws.WorktreePath, workspaceIdentity(ws))
	return err
}

func gitDirTracksWorktreePath(
	ctx context.Context, gitDir, worktreePath string,
) (bool, error) {
	if strings.TrimSpace(worktreePath) == "" {
		return false, nil
	}
	want, err := canonicalWorktreeListPath(worktreePath)
	if err != nil {
		return false, fmt.Errorf("resolve workspace path: %w", err)
	}
	out, err := worktreegit.CombinedOutput(
		ctx, gitDir, "worktree", "list", "--porcelain",
	)
	if err != nil {
		return false, err
	}
	for line := range strings.SplitSeq(out, "\n") {
		path, ok := strings.CutPrefix(line, "worktree ")
		if !ok {
			continue
		}
		got, err := canonicalWorktreeListPath(strings.TrimSpace(path))
		if err != nil {
			return false, fmt.Errorf("resolve tracked worktree path: %w", err)
		}
		if got == want {
			return true, nil
		}
	}
	return false, nil
}

func worktreeGitDir(ctx context.Context, path string) (string, error) {
	out, err := worktreegit.CombinedOutput(ctx, path, "rev-parse", "--path-format=absolute", "--git-dir")
	return strings.TrimSpace(out), err
}

// Git can record worktree registrations with relative paths. Deleting a
// workspace whose checkout is already gone must still prune that
// registration and its branch.
func TestDeleteMissingCheckoutPrunesRelativeRegistration(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	root := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/topic")
	runWorkspaceTestGit(t, root, "config", "worktree.useRelativePaths", "true")
	path := filepath.Join(t.TempDir(), "issue-7")
	runWorkspaceTestGit(t, root, "worktree", "add", path, "-b", "kenn-forge/issue-7", "HEAD")
	registration := strings.TrimSpace(string(runWorkspaceTestGit(t, path, "rev-parse", "--absolute-git-dir")))
	backlink, err := os.ReadFile(filepath.Join(registration, "gitdir"))
	require.NoError(err)
	if filepath.IsAbs(strings.TrimSpace(string(backlink))) {
		t.Skip("installed Git does not write relative worktree paths")
	}
	require.NoError(os.RemoveAll(path))
	database := openTestDB(t)
	ws := &Workspace{
		ID: "ws-relative", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeIssue,
		ItemNumber: 7, GitHeadRef: "kenn-forge/issue-7", WorkspaceBranch: "kenn-forge/issue-7",
		WorktreePath: path, Status: "ready",
	}
	require.NoError(database.InsertWorkspace(t.Context(), ws))
	manager := newTestManager(t, database, t.TempDir())
	manager.SetWorktreeBasePathResolver(staticBaseResolver(root))

	_, err = manager.Delete(t.Context(), ws.ID, true, nil)

	require.NoError(err)
	require.NoDirExists(registration)
	require.NotContains(string(runWorkspaceTestGit(t, root, "worktree", "list", "--porcelain")), path)
	require.Empty(strings.TrimSpace(string(runWorkspaceTestGit(t, root, "branch", "--list", "kenn-forge/issue-7"))))
}

// Git refuses to remove a worktree it has locked. The delete fails, keeps the
// checkout and a worktree inside it, and tells the user how to release the lock.
func TestDeleteLockedWorkspaceExplainsTheLock(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	root := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/topic")
	path := filepath.Join(t.TempDir(), "Work Trees", "issue-7")
	runWorkspaceTestGit(t, root, "worktree", "add", path, "-b", "kenn-forge/issue-7", "HEAD")
	inner := filepath.Join(path, ".agent", "side-task")
	runWorkspaceTestGit(t, root, "worktree", "add", inner, "-b", "side-task", "HEAD")
	unsaved := filepath.Join(inner, "unsaved.txt")
	require.NoError(os.WriteFile(unsaved, []byte("only copy"), 0o600))
	runWorkspaceTestGit(t, root, "worktree", "lock", "--reason", "removable media", path)
	database := openTestDB(t)
	ws := &Workspace{
		ID: "ws-locked", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeIssue,
		ItemNumber: 7, GitHeadRef: "kenn-forge/issue-7", WorkspaceBranch: "kenn-forge/issue-7",
		WorktreePath: path, Status: "ready",
	}
	require.NoError(database.InsertWorkspace(t.Context(), ws))
	manager := newTestManager(t, database, t.TempDir())
	manager.SetWorktreeBasePathResolver(staticBaseResolver(root))

	_, err := manager.Delete(t.Context(), ws.ID, true, nil)

	// The suggested command must work when pasted into a shell.
	require.ErrorContains(err, "git worktree unlock '"+path+"'")
	require.FileExists(unsaved)

	runWorkspaceTestGit(t, root, "worktree", "unlock", path)
	_, err = manager.Delete(t.Context(), ws.ID, true, nil)

	require.NoError(err)
	require.NoDirExists(path)
}

// An editor or agent can finish saving a file while a delete stops sessions.
// A normal delete must refuse then too, and must succeed once the edit is gone.
func TestDeleteChecksForEditsSavedDuringShutdown(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name          string
		duringKill    bool
		force, remove bool
	}{
		{name: "while runtimes stop"},
		{name: "while the terminal is killed", duringKill: true},
		{name: "forced", force: true, remove: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			root := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/topic")
			path := filepath.Join(t.TempDir(), "issue-7")
			runWorkspaceTestGit(t, root, "worktree", "add", path, "-b", "kenn-forge/issue-7", "HEAD")
			edited := filepath.Join(path, "base.txt")
			database := openTestDB(t)
			ws := &Workspace{
				ID: "ws-late-edit", Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeIssue,
				ItemNumber: 7, GitHeadRef: "kenn-forge/issue-7", WorkspaceBranch: "kenn-forge/issue-7",
				WorktreePath: path, TmuxSession: "forge-late-edit", Status: "ready",
			}
			require.NoError(database.InsertWorkspace(t.Context(), ws))
			manager := newTestManager(t, database, t.TempDir())
			manager.SetWorktreeBasePathResolver(staticBaseResolver(root))
			stopRuntimes := func(context.Context) error {
				return os.WriteFile(edited, []byte("saved late\n"), 0o600)
			}
			if tt.duringKill {
				stopRuntimes = nil
				script := filepath.Join(t.TempDir(), "fake-tmux")
				require.NoError(gitfixture.WriteExecutable(script, []byte("#!/bin/sh\necho 'saved late' > "+shellquote.Join(edited)+"\n")))
				manager.SetTmuxCommand([]string{script})
			}

			dirty, err := manager.Delete(t.Context(), ws.ID, tt.force, stopRuntimes)

			require.NoError(err)
			stored, err := database.GetWorkspace(t.Context(), ws.ID)
			require.NoError(err)
			if tt.remove {
				require.Empty(dirty)
				require.Nil(stored)
				require.NoDirExists(path)
				return
			}
			require.Equal([]string{"base.txt"}, dirty)
			require.NotNil(stored)
			content, err := os.ReadFile(edited)
			require.NoError(err)
			require.Equal("saved late\n", string(content))
			require.Equal("kenn-forge/issue-7\n", string(runWorkspaceTestGit(t, path, "branch", "--show-current")))

			manager.SetTmuxCommand([]string{"true"})
			runWorkspaceTestGit(t, path, "restore", "base.txt")
			dirty, err = manager.Delete(t.Context(), ws.ID, false, nil)
			require.NoError(err)
			require.Empty(dirty)
			require.NoDirExists(path)
		})
	}
}

// A repository can hide submodule edits from everyday status output. Deleting
// the workspace would still discard them, so they block a normal delete.
func TestDeleteRefusesSubmoduleEditsHiddenByIgnoreSetting(t *testing.T) {
	t.Parallel()
	for _, ignore := range []string{"dirty", "all"} {
		t.Run(ignore, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			root := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/topic")
			lib := gitfixture.ScratchDir(t)
			gitfixture.InitRepository(t, lib)
			runWorkspaceTestGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", lib, "lib")
			runWorkspaceTestGit(t, root, "config", "-f", ".gitmodules", "submodule.lib.ignore", ignore)
			runWorkspaceTestGit(t, root, "add", ".gitmodules")
			runWorkspaceTestGit(t, root, "commit", "-m", "Add lib")
			path := filepath.Join(t.TempDir(), "issue-7")
			runWorkspaceTestGit(t, root, "worktree", "add", path, "-b", "kenn-forge/issue-7", "HEAD")
			runWorkspaceTestGit(t, path, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
			edited := filepath.Join(path, "lib", "tracked.txt")
			require.NoError(os.WriteFile(edited, []byte("edited\n"), 0o600))
			database := openTestDB(t)
			ws := &Workspace{
				ID: "ws-submodule", Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeIssue,
				ItemNumber: 7, GitHeadRef: "kenn-forge/issue-7", WorkspaceBranch: "kenn-forge/issue-7",
				WorktreePath: path, Status: "ready",
			}
			require.NoError(database.InsertWorkspace(t.Context(), ws))
			manager := newTestManager(t, database, t.TempDir())
			manager.SetWorktreeBasePathResolver(staticBaseResolver(root))

			dirty, err := manager.Delete(t.Context(), ws.ID, false, nil)

			require.NoError(err)
			require.Equal([]string{"lib"}, dirty)
			require.FileExists(edited)
			// Branch sync leaves submodule files alone, so it keeps honoring the setting.
			require.NoError(ensureBranchSyncClean(t.Context(), path))

			// An initialized submodule without edits does not block the delete.
			runWorkspaceTestGit(t, filepath.Join(path, "lib"), "restore", "tracked.txt")
			dirty, err = manager.Delete(t.Context(), ws.ID, false, nil)
			require.NoError(err)
			require.Empty(dirty)
			require.NoDirExists(path)
		})
	}
}

// lateDeleteFixture is a ready workspace on its own branch in a repository that
// also has an initialized submodule named lib.
func lateDeleteFixture(t *testing.T) (*Manager, *Workspace, string) {
	t.Helper()
	root := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/topic")
	lib := gitfixture.ScratchDir(t)
	gitfixture.InitRepository(t, lib)
	runWorkspaceTestGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", lib, "lib")
	runWorkspaceTestGit(t, root, "commit", "-m", "Add lib")
	path := filepath.Join(t.TempDir(), "issue-7")
	runWorkspaceTestGit(t, root, "worktree", "add", path, "-b", "kenn-forge/issue-7", "HEAD")
	runWorkspaceTestGit(t, path, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	database := openTestDB(t)
	ws := &Workspace{
		ID: "ws-late", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeIssue,
		ItemNumber: 7, GitHeadRef: "kenn-forge/issue-7", WorkspaceBranch: "kenn-forge/issue-7",
		WorktreePath: path, Status: "ready",
	}
	require.NoError(t, database.InsertWorkspace(t.Context(), ws))
	manager := newTestManager(t, database, t.TempDir())
	manager.SetWorktreeBasePathResolver(staticBaseResolver(root))
	return manager, ws, root
}

// An agent can commit as it shuts down. The checkout is clean afterwards, but
// deleting its branch would leave no ref to the commit. Clean late commits
// return a fresh LocalOnlyCommitsError so the caller confirms the new commits
// instead of escalating to a force delete; moved refs that are no longer on
// HEAD still refuse with a dirty-ref blocker.
func TestDeleteKeepsCommitsMadeDuringShutdown(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name              string
		after             []string
		force             bool
		reason            string
		expectLocalCommit bool
		detachedStart     bool
	}{
		{name: "on the branch", expectLocalCommit: true},
		{name: "on a detached HEAD", detachedStart: true, expectLocalCommit: true},
		{name: "with HEAD moved back", after: []string{"checkout", "--detach", "HEAD~1"}, reason: "refs/heads/kenn-forge/issue-7 moved to "},
		{name: "forced", force: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			manager, ws, _ := lateDeleteFixture(t)
			if tt.detachedStart {
				runWorkspaceTestGit(t, ws.WorktreePath, "checkout", "--detach")
			}
			var commit string
			commitLate := func(context.Context) error {
				runWorkspaceTestGit(t, ws.WorktreePath, "commit", "--allow-empty", "-m", "Save on exit")
				commit = strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "rev-parse", "HEAD")))
				if tt.after != nil {
					runWorkspaceTestGit(t, ws.WorktreePath, tt.after...)
				}
				return nil
			}

			dirty, err := manager.Delete(t.Context(), ws.ID, tt.force, commitLate)

			if tt.force {
				require.NoError(err)
				require.Empty(dirty)
				require.NoDirExists(ws.WorktreePath)
				return
			}
			if tt.expectLocalCommit {
				localErr, ok := errors.AsType[*LocalOnlyCommitsError](err)
				require.True(ok, "want *LocalOnlyCommitsError, got %T (%v)", err, err)
				require.Equal(1, localErr.Count)
				require.NotEmpty(localErr.DiscardToken)
				require.Empty(dirty)
				require.DirExists(ws.WorktreePath)
				stored, getErr := manager.Get(t.Context(), ws.ID)
				require.NoError(getErr)
				require.NotNil(stored)

				dirty, err = manager.DeleteWithOptions(t.Context(), ws.ID, DeleteOptions{
					DiscardCommits: true,
					DiscardToken:   localErr.DiscardToken,
				}, nil)
				require.NoError(err)
				require.Empty(dirty)
				require.NoDirExists(ws.WorktreePath)
				return
			}

			require.NoError(err)
			require.Len(dirty, 1)
			require.Contains(dirty[0], tt.reason+commit[:7])
			require.DirExists(ws.WorktreePath)
			stored, err := manager.Get(t.Context(), ws.ID)
			require.NoError(err)
			require.NotNil(stored)

			dirty, err = manager.DeleteWithOptions(t.Context(), ws.ID, DeleteOptions{DiscardCommits: true}, nil)
			require.NoError(err)
			require.Empty(dirty)
			require.NoDirExists(ws.WorktreePath)
		})
	}

	t.Run("commit and untracked file during shutdown preserves both warnings", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		manager, ws, _ := lateDeleteFixture(t)
		var commit string
		dirty, err := manager.Delete(t.Context(), ws.ID, false, func(context.Context) error {
			runWorkspaceTestGit(t, ws.WorktreePath, "commit", "--allow-empty", "-m", "Save on exit")
			commit = strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "rev-parse", "HEAD")))
			return os.WriteFile(filepath.Join(ws.WorktreePath, "late.txt"), []byte("keep\n"), 0o600)
		})

		require.NoError(err)
		require.Len(dirty, 2)
		require.Contains(dirty, "late.txt")
		require.True(
			strings.Contains(dirty[0], "HEAD moved to "+commit[:7]) ||
				strings.Contains(dirty[1], "HEAD moved to "+commit[:7]),
			"dirty blockers must preserve the moved-ref warning alongside dirty files: %v", dirty,
		)
		require.DirExists(ws.WorktreePath)
	})
}

// The branch is removed only at the commit the delete started from, so a commit
// survives even when the checkout is gone and there is nothing left to refuse.
func TestDeleteKeepsMovedBranchWhenCheckoutVanishes(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	manager, ws, root := lateDeleteFixture(t)
	var commit string

	dirty, err := manager.DeleteWithOptions(t.Context(), ws.ID, DeleteOptions{DiscardCommits: true}, func(context.Context) error {
		runWorkspaceTestGit(t, ws.WorktreePath, "commit", "--allow-empty", "-m", "Save on exit")
		commit = string(runWorkspaceTestGit(t, ws.WorktreePath, "rev-parse", "HEAD"))
		return os.RemoveAll(ws.WorktreePath)
	})

	require.NoError(err)
	require.Empty(dirty)
	require.Equal(commit, string(runWorkspaceTestGit(t, root, "rev-parse", "refs/heads/kenn-forge/issue-7")))
}

// A dirty nested worktree added after the final dirty check must not be
// authorized for removal.
func TestDeleteRefusesNestedWorktreeCreatedAfterFinalDirtyCheck(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	manager, ws, root := lateDeleteFixture(t)
	exclude := filepath.Join(root, ".git", "info", "exclude")
	require.NoError(os.MkdirAll(filepath.Dir(exclude), 0o755))
	require.NoError(os.WriteFile(exclude, []byte(".claude/\n"), 0o644))
	nested := filepath.Join(ws.WorktreePath, ".claude", "worktrees", "late")
	note := filepath.Join(nested, "note.txt")

	manager.beforeLockedWorktreeRemove = func() {
		runWorkspaceTestGit(t, ws.WorktreePath, "worktree", "add", nested, "-b", "nested-late")
		require.NoError(os.WriteFile(note, []byte("keep me\n"), 0o600))
	}

	dirty, err := manager.Delete(t.Context(), ws.ID, false, nil)

	require.NoError(err)
	require.Len(dirty, 1)
	require.FileExists(note)
	require.DirExists(ws.WorktreePath)
}

// Renaming the workspace's branch and recreating its old name at the same
// commit after final inspection must not delete the unrelated branch.
func TestDeleteKeepsReusedBranchCreatedAfterFinalCheck(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		force bool
	}{
		{name: "unforced", force: false},
		{name: "forced", force: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			manager, ws, root := lateDeleteFixture(t)

			manager.beforeLockedWorktreeRemove = func() {
				runWorkspaceTestGit(t, ws.WorktreePath, "branch", "-m", "kept")
				runWorkspaceTestGit(t, root, "branch", "kenn-forge/issue-7", "kept")
			}

			dirty, err := manager.Delete(t.Context(), ws.ID, tt.force, nil)

			require.NoError(err)
			require.NotEmpty(runWorkspaceTestGit(t, root, "branch", "--list", "kenn-forge/issue-7"))
			require.NotEmpty(runWorkspaceTestGit(t, root, "branch", "--list", "kept"))
			if tt.force {
				require.Empty(dirty)
				require.NoDirExists(ws.WorktreePath)
				return
			}
			require.Len(dirty, 1)
			require.DirExists(ws.WorktreePath)
		})
	}
}

// Pruning a registration after its checkout disappeared during shutdown would
// drop its detached HEAD and per-worktree submodule gitdirs, so late commits
// or submodule stashes must still refuse even with DiscardCommits.
func TestDeleteConfirmedRefusesLateWorkWhenCheckoutVanishes(t *testing.T) {
	t.Parallel()
	t.Run("late detached commit", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		manager, ws, _ := lateDeleteFixture(t)
		runWorkspaceTestGit(t, ws.WorktreePath, "checkout", "--detach")
		var commit string

		dirty, err := manager.DeleteWithOptions(t.Context(), ws.ID, DeleteOptions{DiscardCommits: true}, func(context.Context) error {
			runWorkspaceTestGit(t, ws.WorktreePath, "commit", "--allow-empty", "-m", "Save on exit")
			commit = strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "rev-parse", "HEAD")))
			return os.RemoveAll(ws.WorktreePath)
		})

		require.NoError(err)
		require.Len(dirty, 1)
		require.Contains(dirty[0], "HEAD moved to "+commit[:7])
		stored, getErr := manager.Get(t.Context(), ws.ID)
		require.NoError(getErr)
		require.NotNil(stored)
	})

	t.Run("late submodule stash", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		manager, ws, _ := lateDeleteFixture(t)
		subDir := filepath.Join(ws.WorktreePath, "lib")
		var stashSHA string

		dirty, err := manager.DeleteWithOptions(t.Context(), ws.ID, DeleteOptions{DiscardCommits: true}, func(context.Context) error {
			require.NoError(os.WriteFile(filepath.Join(subDir, "tracked.txt"), []byte("late edit\n"), 0o600))
			runWorkspaceTestGit(t, subDir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "stash")
			stashSHA = strings.TrimSpace(string(runWorkspaceTestGit(t, subDir, "rev-parse", "refs/stash")))
			return os.RemoveAll(ws.WorktreePath)
		})

		require.NoError(err)
		require.Len(dirty, 1)
		require.Contains(dirty[0], "submodule lib:refs/stash moved to "+stashSHA[:7])
		stored, getErr := manager.Get(t.Context(), ws.ID)
		require.NoError(getErr)
		require.NotNil(stored)
	})
}

// Renaming or deleting the branch puts no commit at risk while HEAD stays put,
// so it does not block a normal delete.
func TestDeleteAllowsBranchGoneDuringShutdown(t *testing.T) {
	t.Parallel()
	for name, steps := range map[string][][]string{
		"renamed": {{"branch", "-m", "kept"}},
		"deleted": {{"checkout", "--detach"}, {"branch", "-D", "kenn-forge/issue-7"}, {"branch", "kept"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			manager, ws, root := lateDeleteFixture(t)

			dirty, err := manager.Delete(t.Context(), ws.ID, false, func(context.Context) error {
				for _, args := range steps {
					runWorkspaceTestGit(t, ws.WorktreePath, args...)
				}
				return nil
			})

			require.NoError(err)
			require.Empty(dirty)
			require.NoDirExists(ws.WorktreePath)
			require.NotEmpty(runWorkspaceTestGit(t, root, "branch", "--list", "kept"))
		})
	}
}

// A repository can hide untracked files from everyday status output. Deleting
// the workspace would still discard them.
func TestDeleteRefusesUntrackedFilesHiddenByConfig(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ dir, want string }{
		"in the worktree": {dir: ".", want: "notes.txt"},
		"in a submodule":  {dir: "lib", want: "lib"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			manager, ws, _ := lateDeleteFixture(t)
			dir := filepath.Join(ws.WorktreePath, tt.dir)
			runWorkspaceTestGit(t, ws.WorktreePath, "config", "status.showUntrackedFiles", "no")
			runWorkspaceTestGit(t, dir, "config", "status.showUntrackedFiles", "no")
			notes := filepath.Join(dir, "notes.txt")
			require.NoError(os.WriteFile(notes, []byte("keep me\n"), 0o600))

			dirty, err := manager.Delete(t.Context(), ws.ID, false, nil)

			require.NoError(err)
			require.Equal([]string{tt.want}, dirty)
			require.FileExists(notes)
			// Branch sync cannot discard the file, so it keeps honoring the setting.
			require.NoError(ensureBranchSyncClean(t.Context(), ws.WorktreePath))
		})
	}
}

// An agent can commit on a branch inside a submodule and reset the submodule
// back to its recorded commit while sessions are stopping. The checkout looks
// clean, but removing the worktree would discard the submodule's branch.
func TestDeleteKeepsSubmoduleCommitsMadeDuringShutdown(t *testing.T) {
	for _, force := range []bool{false, true} {
		name := "unforced"
		if force {
			name = "forced"
		}
		t.Run(name, func(t *testing.T) {
			require := require.New(t)
			manager, ws, _ := lateDeleteFixture(t)
			subDir := filepath.Join(ws.WorktreePath, "lib")
			var commit string
			commitLate := func(context.Context) error {
				runWorkspaceTestGit(t, subDir, "checkout", "-b", "wip")
				runWorkspaceTestGit(t, subDir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "Save submodule on exit")
				commit = strings.TrimSpace(string(runWorkspaceTestGit(t, subDir, "rev-parse", "HEAD")))
				runWorkspaceTestGit(t, ws.WorktreePath, "submodule", "update")
				return nil
			}

			dirty, err := manager.Delete(t.Context(), ws.ID, force, commitLate)

			if force {
				require.NoError(err)
				require.Empty(dirty)
				require.NoDirExists(ws.WorktreePath)
				return
			}
			localErr, ok := errors.AsType[*LocalOnlyCommitsError](err)
			require.True(ok, "want *LocalOnlyCommitsError, got %T (%v)", err, err)
			require.Equal(1, localErr.Count)
			require.NotEmpty(localErr.DiscardToken)
			require.Empty(dirty)
			require.DirExists(ws.WorktreePath)
			stored, err := manager.Get(t.Context(), ws.ID)
			require.NoError(err)
			require.NotNil(stored)
			_ = commit

			// Once the commit predates the delete, an unconfirmed delete still
			// refuses the unpushed submodule commit, and a confirmed delete goes ahead.
			dirty, err = manager.Delete(t.Context(), ws.ID, false, nil)
			localErr, ok = errors.AsType[*LocalOnlyCommitsError](err)
			require.True(ok, "want *LocalOnlyCommitsError, got %T (%v)", err, err)
			require.Equal(1, localErr.Count)
			require.NotEmpty(localErr.DiscardToken)
			require.Empty(dirty)
			require.DirExists(ws.WorktreePath)

			dirty, err = manager.DeleteWithOptions(t.Context(), ws.ID, DeleteOptions{
				DiscardCommits: true,
				DiscardToken:   localErr.DiscardToken,
			}, nil)
			require.NoError(err)
			require.Empty(dirty)
			require.NoDirExists(ws.WorktreePath)
		})
	}

	t.Run("late stash in submodule during shutdown", func(t *testing.T) {
		require := require.New(t)
		manager, ws, _ := lateDeleteFixture(t)
		subDir := filepath.Join(ws.WorktreePath, "lib")
		stashLate := func(context.Context) error {
			require.NoError(os.WriteFile(filepath.Join(subDir, "tracked.txt"), []byte("late edit\n"), 0o600))
			runWorkspaceTestGit(t, subDir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "stash")
			return nil
		}

		dirty, err := manager.Delete(t.Context(), ws.ID, false, stashLate)

		localErr, ok := errors.AsType[*LocalOnlyCommitsError](err)
		require.True(ok, "want *LocalOnlyCommitsError, got %T (%v)", err, err)
		require.Equal(1, localErr.Count)
		require.NotEmpty(localErr.DiscardToken)
		require.Empty(dirty)
		require.DirExists(ws.WorktreePath)
	})
}

// A leftover per-worktree repository and a clone in the checkout can share a
// label. With the same branch in both, one entry would hide the other's commit.
func TestDeleteTellsSubmodulesWithTheSameLabelApart(t *testing.T) {
	for _, moved := range []string{"leftover", "embedded"} {
		t.Run(moved, func(t *testing.T) {
			require := require.New(t)
			manager, ws, _ := lateDeleteFixture(t)
			subDir := filepath.Join(ws.WorktreePath, "lib")
			leftover := strings.TrimSpace(string(runWorkspaceTestGit(t, subDir, "rev-parse", "--path-format=absolute", "--git-dir")))
			origin := strings.TrimSpace(string(runWorkspaceTestGit(t, subDir, "remote", "get-url", "origin")))
			runWorkspaceTestGit(t, ws.WorktreePath, "submodule", "deinit", "--force", "lib")
			require.NoError(os.RemoveAll(subDir))
			runWorkspaceTestGit(t, ws.WorktreePath, "clone", origin, subDir)
			gitDirs := map[string]string{"leftover": leftover, "embedded": filepath.Join(subDir, ".git")}
			git := func(gitDir string, args ...string) string {
				args = append([]string{"--bare", "--git-dir=" + gitDir, "-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)
				return strings.TrimSpace(string(runWorkspaceTestGit(t, gitDir, args...)))
			}
			for _, gitDir := range gitDirs {
				git(gitDir, "branch", "wip", "HEAD")
			}

			var commit string
			moveLate := func(context.Context) error {
				gitDir := gitDirs[moved]
				commit = git(gitDir, "commit-tree", "HEAD^{tree}", "-p", "wip", "-m", "late")
				git(gitDir, "update-ref", "refs/heads/wip", commit)
				return nil
			}
			dirty, err := manager.DeleteWithOptions(t.Context(), ws.ID, DeleteOptions{DiscardCommits: true}, moveLate)

			require.NoError(err)
			require.Len(dirty, 1)
			require.Contains(dirty[0], "refs/heads/wip moved to "+commit[:7])
			require.DirExists(ws.WorktreePath)

			// An unconfirmed delete also reports the late commit with a fresh scoped token.
			dirty, err = manager.Delete(t.Context(), ws.ID, false, nil)
			localErr, ok := errors.AsType[*LocalOnlyCommitsError](err)
			require.True(ok, "want *LocalOnlyCommitsError, got %T (%v)", err, err)
			require.Equal(1, localErr.Count)
			require.NotEmpty(localErr.DiscardToken)
			require.Empty(dirty)
			require.DirExists(ws.WorktreePath)
		})
	}
}
