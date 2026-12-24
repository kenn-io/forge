package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/gitfake"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/internal/workspace/worktreediff"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	"go.kenn.io/forge/platform"
)

// branchSyncTestManager builds a Manager with no clone manager configured, so
// PushWorktreeBranch and PullWorktreeBranch fall back to plain git against the
// worktree's existing remote. The networked-runner path is exercised
// separately by TestPushWorktreeBranchUsesAuthenticatedRunnerAndMutationAuth.
func branchSyncTestManager(t *testing.T) *Manager {
	t.Helper()
	return newWorkspaceTestManager(t, nil, t.TempDir())
}

func TestBranchSyncFetchRecoversManagedCloneLock(t *testing.T) {
	t.Parallel()
	base := gitfixture.DivergenceWorktree(t)
	remote := filepath.Join(filepath.Dir(base), "remote.git")
	clones := gitclone.New(t.TempDir(), nil)
	t.Cleanup(clones.Wait)
	cloneCtx := gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: platform.RepositoryIDKey(1009)})
	clone, err := clones.ClonePathForContext(cloneCtx, "github", "github.com", "acme", "widget")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(clone), 0o755))
	runWorkspaceTestGit(t, base, "clone", "--bare", remote, clone)
	runWorkspaceTestGit(t, clone, "config", "remote.origin.url", "https://github.com/acme/widget.git")
	runWorkspaceTestGit(t, clone, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	runWorkspaceTestGit(t, clone, "config", "url."+remote+".insteadOf", "https://github.com/acme/widget.git")
	work := filepath.Join(t.TempDir(), "work")
	runWorkspaceTestGit(t, clone, "worktree", "add", "-b", "branch-sync-test", work, "feature")
	runWorkspaceTestGit(t, work, "config", "branch.branch-sync-test.remote", "origin")
	runWorkspaceTestGit(t, work, "config", "branch.branch-sync-test.merge", "refs/heads/feature")
	database := openTestDB(t)
	spec := launchSpecForTest()
	seedLaunchSpecRepository(t, database, spec)
	ws := &db.Workspace{
		ID: "ws-branch-sync-lock", Platform: spec.Repository.Provider, PlatformHost: spec.Repository.PlatformHost,
		RepoOwner: spec.Repository.Owner, RepoName: spec.Repository.Name, ItemType: spec.ItemType,
		ItemNumber: spec.ItemNumber, ItemKey: spec.ItemKey, GitHeadRef: spec.GitHeadRef,
		WorkspaceBranch: "branch-sync-test", WorktreePath: work, TmuxSession: "forge-ws-branch-sync-lock", Status: "ready",
	}
	require.NoError(t, database.InsertWorkspace(t.Context(), ws))
	require.NoError(t, database.PutWorkspaceLaunchSpec(t.Context(), ws.ID, spec))
	mgr := newWorkspaceTestManager(t, database, t.TempDir())
	mgr.SetNow(func() time.Time { return spec.IssuedAt })
	mgr.SetClones(clones)
	lock := filepath.Join(clone, "refs", "remotes", "origin", "feature.lock")
	require.NoError(t, os.MkdirAll(filepath.Dir(lock), 0o755))
	require.NoError(t, os.WriteFile(lock, nil, 0o644))
	old := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(lock, old, old))
	err = mgr.PullWorktreeBranch(t.Context(), ws.ID, ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName, work)
	require.ErrorIs(t, err, ErrWorktreeInSync)
	assert.NoFileExists(t, lock)
}

func TestBranchSyncFetchLeavesLocalRepositoryLock(t *testing.T) {
	t.Parallel()
	work := gitfixture.DivergenceWorktree(t)
	clones := gitclone.New(t.TempDir(), nil)
	t.Cleanup(clones.Wait)
	mgr := branchSyncTestManager(t)
	mgr.SetClones(clones)
	ws := &Workspace{Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget", WorktreePath: work}
	run := func(ctx context.Context, dir, _ string, args ...string) (string, error) {
		return worktreegit.CombinedOutput(ctx, dir, args...)
	}
	runWorkspaceTestGit(t, work, "update-ref", "refs/remotes/origin/feature", "main")
	lock := filepath.Join(work, ".git", "refs", "remotes", "origin", "feature.lock")
	require.NoError(t, os.MkdirAll(filepath.Dir(lock), 0o755))
	require.NoError(t, os.WriteFile(lock, nil, 0o644))
	old := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(lock, old, old))
	err := pullWorktreeBranch(t.Context(), mgr.branchSyncFetchRecovery(run, ws), work)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refs/remotes/origin/feature")
	assert.True(t, strings.Contains(err.Error(), "File exists") || strings.Contains(err.Error(), "reference already exists"))
	assert.FileExists(t, lock)
}

func TestPushWorktreeBranchPushesAheadCommitsAndRunsHooks(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	work := gitfixture.DivergenceWorktree(t)
	marker := filepath.Join(filepath.Dir(work), "pre-push-ran")
	hook := filepath.Join(work, ".git", "hooks", "pre-push")
	require.NoError(gitfixture.WriteExecutable(
		hook,
		[]byte("#!/bin/sh\nprintf ran > "+marker+"\n"),
	))
	require.NoError(os.WriteFile(
		filepath.Join(work, "f.txt"), []byte("ahead\n"), 0o644,
	))
	runWorkspaceTestGit(t, work, "add", ".")
	runWorkspaceTestGit(t, work, "commit", "-m", "ahead")

	require.NoError(branchSyncTestManager(t).PushWorktreeBranch(t.Context(), "", "github", "", "", "", work))

	div, ok, err := worktreegit.UpstreamDivergence(t.Context(), work)
	require.NoError(err)
	require.True(ok)
	assert.Equal(worktreegit.Divergence{}, div)
	assert.FileExists(marker)
}

func TestPushWorktreeBranchCreatesMissingRemoteBranch(t *testing.T) {
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	// Managed base checkouts can fetch only main; the push must still track feature.
	runWorkspaceTestGit(t, work, "config", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
	remote := filepath.Join(filepath.Dir(work), "remote.git")
	runWorkspaceTestGit(t, filepath.Dir(work), "--git-dir", remote, "branch", "-D", "feature")
	runWorkspaceTestGit(t, work, "update-ref", "-d", "refs/remotes/origin/feature")
	require.NoError(os.WriteFile(
		filepath.Join(work, "f.txt"), []byte("first fork commit\n"), 0o644,
	))
	runWorkspaceTestGit(t, work, "add", ".")
	runWorkspaceTestGit(t, work, "commit", "-m", "first fork commit")
	realGit, err := exec.LookPath("git")
	require.NoError(err)
	fakeDir := t.TempDir()
	require.NoError(gitfixture.WriteExecutable(filepath.Join(fakeDir, "git"), []byte(`#!/bin/sh
set -eu
if [ "${1:-}" = "ls-remote" ]; then
	echo "remote: informational diagnostic" >&2
fi
exec "${KENN_FORGE_TEST_REAL_GIT:?}" "$@"
`)))
	t.Setenv("KENN_FORGE_TEST_REAL_GIT", realGit)
	t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	require.NoError(branchSyncTestManager(t).PushWorktreeBranch(
		t.Context(), "", "github", "", "", "", work,
	))

	remoteCommit := strings.TrimSpace(string(runWorkspaceTestGit(
		t, filepath.Dir(work), "--git-dir", remote, "rev-parse", "refs/heads/feature",
	)))
	localCommit := strings.TrimSpace(string(runWorkspaceTestGit(t, work, "rev-parse", "HEAD")))
	require.Equal(localCommit, remoteCommit)
	require.Equal(localCommit, gitfixture.SHA(t, work, "refs/remotes/origin/feature"))
}

func TestPushWorktreeBranchRecreatesRemoteBranchWithStaleTrackingRef(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	remote := filepath.Join(filepath.Dir(work), "remote.git")
	runWorkspaceTestGit(t, filepath.Dir(work), "--git-dir", remote, "branch", "-D", "feature")
	require.NoError(os.WriteFile(
		filepath.Join(work, "f.txt"), []byte("recreated branch\n"), 0o644,
	))
	runWorkspaceTestGit(t, work, "add", ".")
	runWorkspaceTestGit(t, work, "commit", "-m", "recreated branch")

	require.NoError(branchSyncTestManager(t).PushWorktreeBranch(
		t.Context(), "", "github", "", "", "", work,
	))

	remoteCommit := strings.TrimSpace(string(runWorkspaceTestGit(
		t, filepath.Dir(work), "--git-dir", remote, "rev-parse", "refs/heads/feature",
	)))
	localCommit := strings.TrimSpace(string(runWorkspaceTestGit(t, work, "rev-parse", "HEAD")))
	require.Equal(localCommit, remoteCommit)
}

func TestPushWorktreeBranchDoesNotOverwriteUntrackedRemoteBranch(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	require.NoError(os.WriteFile(filepath.Join(work, "f.txt"), []byte("local\n"), 0o644))
	runWorkspaceTestGit(t, work, "add", ".")
	runWorkspaceTestGit(t, work, "commit", "-m", "local")

	other := filepath.Join(filepath.Dir(work), "other")
	remote := filepath.Join(filepath.Dir(work), "remote.git")
	runWorkspaceTestGit(t, filepath.Dir(work), "clone", remote, other)
	runWorkspaceTestGit(t, other, "config", "user.email", "o@test.com")
	runWorkspaceTestGit(t, other, "config", "user.name", "Other")
	runWorkspaceTestGit(t, other, "checkout", "-b", "feature", "origin/feature")
	require.NoError(os.WriteFile(filepath.Join(other, "f.txt"), []byte("remote\n"), 0o644))
	runWorkspaceTestGit(t, other, "add", ".")
	runWorkspaceTestGit(t, other, "commit", "-m", "remote")
	runWorkspaceTestGit(t, other, "push", "origin", "feature")
	remoteCommit := runWorkspaceTestGit(
		t, filepath.Dir(work), "--git-dir", remote, "rev-parse", "refs/heads/feature",
	)
	runWorkspaceTestGit(t, work, "update-ref", "-d", "refs/remotes/origin/feature")

	err := branchSyncTestManager(t).PushWorktreeBranch(
		t.Context(), "", "github", "", "", "", work,
	)

	require.Error(err)
	require.Equal(remoteCommit, runWorkspaceTestGit(
		t, filepath.Dir(work), "--git-dir", remote, "rev-parse", "refs/heads/feature",
	))
}

func TestPullWorktreeBranchFastForwardsBehindBranch(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	work := gitfixture.DivergenceWorktree(t)
	other := filepath.Join(filepath.Dir(work), "other")
	remote := filepath.Join(filepath.Dir(work), "remote.git")
	runWorkspaceTestGit(t, filepath.Dir(work), "clone", remote, other)
	runWorkspaceTestGit(t, other, "config", "user.email", "o@test.com")
	runWorkspaceTestGit(t, other, "config", "user.name", "Other")
	runWorkspaceTestGit(t, other, "checkout", "-b", "feature", "origin/feature")
	require.NoError(os.WriteFile(
		filepath.Join(other, "f.txt"), []byte("remote-extra\n"), 0o644,
	))
	runWorkspaceTestGit(t, other, "add", ".")
	runWorkspaceTestGit(t, other, "commit", "-m", "remote extra")
	runWorkspaceTestGit(t, other, "push", "origin", "feature")

	require.NoError(branchSyncTestManager(t).PullWorktreeBranch(t.Context(), "", "github", "", "", "", work))

	contents, err := os.ReadFile(filepath.Join(work, "f.txt"))
	require.NoError(err)
	assert.Equal("remote-extra\n", string(contents))
	div, ok, err := worktreegit.UpstreamDivergence(t.Context(), work)
	require.NoError(err)
	require.True(ok)
	assert.Equal(worktreegit.Divergence{}, div)
}

func TestWorktreeBranchSyncWithMainOnlyFetchMapping(t *testing.T) {
	commit := func(t *testing.T, dir, message string) string {
		t.Helper()
		runWorkspaceTestGit(
			t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com",
			"commit", "--allow-empty", "-m", message,
		)
		return gitfixture.SHA(t, dir, "HEAD")
	}
	// The remote's feature is one commit ahead of the worktree, whose
	// remote-tracking ref is a different, stale commit.
	setup := func(t *testing.T, remote, branch string) (work, remoteDir, remoteHead string) {
		t.Helper()
		work = gitfixture.DivergenceWorktree(t)
		remoteDir = filepath.Join(filepath.Dir(work), "remote.git")
		other := filepath.Join(filepath.Dir(work), "other")
		runWorkspaceTestGit(t, filepath.Dir(work), "clone", "--branch", "feature", remoteDir, other)
		remoteHead = commit(t, other, "remote change")
		runWorkspaceTestGit(t, other, "push", "origin", "feature")
		if remote != "origin" {
			// origin keeps its own feature branch at another commit.
			fork := filepath.Join(filepath.Dir(work), remote+".git")
			runWorkspaceTestGit(t, filepath.Dir(work), "clone", "--bare", remoteDir, fork)
			runWorkspaceTestGit(t, remoteDir, "update-ref", "refs/heads/feature", "refs/heads/main")
			runWorkspaceTestGit(t, work, "remote", "add", remote, fork)
			remoteDir = fork
		}
		if branch != "feature" {
			// The remote also has a branch with the local branch's name.
			runWorkspaceTestGit(t, remoteDir, "update-ref", "refs/heads/"+branch, "refs/heads/main")
			runWorkspaceTestGit(t, work, "branch", "-m", branch)
		}
		runWorkspaceTestGit(t, work, "config", "branch."+branch+".remote", remote)
		runWorkspaceTestGit(t, work, "config", "branch."+branch+".merge", "refs/heads/feature")
		runWorkspaceTestGit(t, work, "config", "remote."+remote+".fetch", "+refs/heads/main:refs/remotes/"+remote+"/main")
		runWorkspaceTestGit(t, work, "update-ref", "refs/remotes/"+remote+"/feature", "main")
		return work, remoteDir, remoteHead
	}
	pull := func(t *testing.T, work string) error {
		t.Helper()
		return branchSyncTestManager(t).PullWorktreeBranch(t.Context(), "", "github", "", "", "", work)
	}
	push := func(t *testing.T, work string) error {
		t.Helper()
		return branchSyncTestManager(t).PushWorktreeBranch(t.Context(), "", "github", "", "", "", work)
	}

	for _, tt := range []struct{ name, remote, branch string }{
		{"same branch name", "origin", "feature"},
		{"upstream has another name", "origin", "local-name"},
		{"fork remote", "fork", "feature"},
	} {
		t.Run("pull fast-forwards/"+tt.name, func(t *testing.T) {
			require := require.New(t)
			work, _, remoteHead := setup(t, tt.remote, tt.branch)
			config := string(runWorkspaceTestGit(t, work, "config", "--local", "--list"))

			require.NoError(pull(t, work))

			require.Equal(remoteHead, gitfixture.SHA(t, work, "HEAD"))
			require.Equal(config, string(runWorkspaceTestGit(t, work, "config", "--local", "--list")))
			require.ErrorIs(pull(t, work), ErrWorktreeInSync)
		})
	}

	t.Run("pull refuses diverged branch", func(t *testing.T) {
		work, _, _ := setup(t, "origin", "feature")
		local := commit(t, work, "local change")

		require.ErrorIs(t, pull(t, work), ErrWorktreeDiverged)

		require.Equal(t, local, gitfixture.SHA(t, work, "HEAD"))
	})

	t.Run("pull refuses branch deleted on the remote", func(t *testing.T) {
		work, remoteDir, _ := setup(t, "origin", "feature")
		runWorkspaceTestGit(t, remoteDir, "update-ref", "-d", "refs/heads/feature")
		runWorkspaceTestGit(t, work, "reset", "--hard", "main")
		stale := commit(t, work, "stale tracking commit")
		runWorkspaceTestGit(t, work, "update-ref", "refs/remotes/origin/feature", stale)
		runWorkspaceTestGit(t, work, "reset", "--hard", "main")

		require.Error(t, pull(t, work))

		require.Equal(t, gitfixture.SHA(t, work, "main"), gitfixture.SHA(t, work, "HEAD"))
	})

	// after runs a change once the named network command has finished.
	after := func(command string, change func()) networkedBranchGit {
		return func(ctx context.Context, dir, _ string, args ...string) (string, error) {
			out, err := worktreegit.CombinedOutput(ctx, dir, args...)
			if args[0] == command {
				change()
			}
			return out, err
		}
	}
	// aheadWithBackup leaves feature one commit ahead of the remote. `git branch
	// -c` copies the upstream settings, so backup tracks the same remote branch
	// while holding a different commit.
	aheadWithBackup := func(t *testing.T) (work, remoteDir string) {
		t.Helper()
		work, remoteDir, remoteHead := setup(t, "origin", "feature")
		runWorkspaceTestGit(t, work, "fetch", "origin", "feature")
		runWorkspaceTestGit(t, work, "reset", "--hard", remoteHead)
		runWorkspaceTestGit(t, work, "branch", "-c", "backup")
		commit(t, work, "feature change")
		runWorkspaceTestGit(t, work, "checkout", "backup")
		commit(t, work, "backup change")
		runWorkspaceTestGit(t, work, "checkout", "feature")
		return work, remoteDir
	}

	t.Run("pull refuses a copied branch checked out during the fetch", func(t *testing.T) {
		require := require.New(t)
		work, _, _ := setup(t, "origin", "feature")
		runWorkspaceTestGit(t, work, "branch", "-c", "backup")
		runWorkspaceTestGit(t, work, "update-ref", "refs/heads/backup", "main")
		feature := gitfixture.SHA(t, work, "feature")

		require.ErrorIs(pullWorktreeBranch(t.Context(), after("fetch", func() {
			runWorkspaceTestGit(t, work, "checkout", "backup")
		}), work), ErrWorktreeMoved)

		require.Equal(gitfixture.SHA(t, work, "main"), gitfixture.SHA(t, work, "backup"))
		require.Equal(feature, gitfixture.SHA(t, work, "feature"))
	})

	t.Run("pull refuses a branch reset during the fetch", func(t *testing.T) {
		work, _, _ := setup(t, "origin", "feature")

		require.ErrorIs(t, pullWorktreeBranch(t.Context(), after("fetch", func() {
			runWorkspaceTestGit(t, work, "reset", "--hard", "main")
		}), work), ErrWorktreeMoved)

		require.Equal(t, gitfixture.SHA(t, work, "main"), gitfixture.SHA(t, work, "HEAD"))
	})

	for _, step := range []struct {
		name, command string
		remoteExists  bool
	}{
		{"during the fetch", "fetch", true},
		{"before the remote branch exists", "ls-remote", false},
	} {
		for _, change := range []struct {
			name string
			run  func(t *testing.T, work string)
		}{
			{"a copied branch checked out ", func(t *testing.T, work string) {
				t.Helper()
				runWorkspaceTestGit(t, work, "checkout", "backup")
			}},
			{"a commit added to the branch ", func(t *testing.T, work string) {
				t.Helper()
				commit(t, work, "late change")
			}},
		} {
			t.Run("push refuses "+change.name+step.name, func(t *testing.T) {
				require := require.New(t)
				work, remoteDir := aheadWithBackup(t)
				if !step.remoteExists {
					runWorkspaceTestGit(t, remoteDir, "update-ref", "-d", "refs/heads/feature")
				}
				before := string(runWorkspaceTestGit(t, remoteDir, "for-each-ref"))

				require.ErrorIs(pushWorktreeBranch(t.Context(), after(step.command, func() {
					change.run(t, work)
				}), work), ErrWorktreeMoved)

				require.Equal(before, string(runWorkspaceTestGit(t, remoteDir, "for-each-ref")))
			})
		}
	}

	t.Run("push refuses a copied branch checked out during the dirty check", func(t *testing.T) {
		require := require.New(t)
		work, remoteDir := aheadWithBackup(t)
		before := string(runWorkspaceTestGit(t, remoteDir, "for-each-ref"))
		realGit, err := exec.LookPath("git")
		require.NoError(err)
		fakeDir := t.TempDir()
		require.NoError(gitfixture.WriteExecutable(filepath.Join(fakeDir, "git"), []byte(`#!/bin/sh
"${KENN_FORGE_TEST_REAL_GIT:?}" "$@" || exit
if [ "${1:-}" = "-C" ] && [ "${3:-}" = "status" ]; then
	"$KENN_FORGE_TEST_REAL_GIT" -C "$2" checkout --quiet backup
fi
`)))
		t.Setenv("KENN_FORGE_TEST_REAL_GIT", realGit)
		t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		err = push(t, work)

		require.Equal("backup", strings.TrimSpace(string(runWorkspaceTestGit(t, work, "branch", "--show-current"))))
		require.ErrorIs(err, ErrWorktreeMoved)
		require.Equal(before, string(runWorkspaceTestGit(t, remoteDir, "for-each-ref")))
	})

	t.Run("sync works when a negative refspec excludes the branch", func(t *testing.T) {
		require := require.New(t)
		work, remoteDir, remoteHead := setup(t, "origin", "feature")
		runWorkspaceTestGit(t, work, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
		runWorkspaceTestGit(t, work, "config", "--add", "remote.origin.fetch", "^refs/heads/feature")

		require.NoError(pull(t, work))
		require.Equal(remoteHead, gitfixture.SHA(t, work, "HEAD"))

		local := commit(t, work, "local change")
		require.NoError(push(t, work))
		require.Equal(local, gitfixture.SHA(t, remoteDir, "refs/heads/feature"))
		require.Equal(local, gitfixture.SHA(t, work, "refs/remotes/origin/feature"))

		runWorkspaceTestGit(t, remoteDir, "update-ref", "-d", "refs/heads/feature")
		runWorkspaceTestGit(t, work, "update-ref", "-d", "refs/remotes/origin/feature")
		require.NoError(push(t, work))
		require.Equal(local, gitfixture.SHA(t, work, "refs/remotes/origin/feature"))
	})

	t.Run("push keeps a tracking ref that a fetch moved meanwhile", func(t *testing.T) {
		require := require.New(t)
		work, remoteDir := aheadWithBackup(t)
		newer := gitfixture.SHA(t, work, "backup")

		require.NoError(pushWorktreeBranch(t.Context(), after("push", func() {
			runWorkspaceTestGit(t, work, "update-ref", "refs/remotes/origin/feature", newer)
		}), work))

		require.Equal(gitfixture.SHA(t, work, "feature"), gitfixture.SHA(t, remoteDir, "refs/heads/feature"))
		require.Equal(newer, gitfixture.SHA(t, work, "refs/remotes/origin/feature"))
	})

	t.Run("pushed diff and unpushed commits use the stored ref", func(t *testing.T) {
		require := require.New(t)
		work, _ := aheadWithBackup(t)
		stored := gitfixture.SHA(t, work, "HEAD~1")
		runWorkspaceTestGit(t, work, "update-ref", "refs/remotes/origin/feature", stored)

		snapshot, ok, err := worktreediff.ResolveSnapshotSpec(t.Context(), worktreediff.SnapshotSpec{WorktreePath: work, Base: worktreediff.BasePushed})
		require.NoError(err)
		require.True(ok)
		require.Equal(stored, snapshot.BaseOID)

		unpushed, ok, err := worktreegit.UnpushedSHAs(t.Context(), work)
		require.NoError(err)
		require.True(ok)
		require.Equal(map[string]struct{}{gitfixture.SHA(t, work, "HEAD"): {}}, unpushed)
	})

	t.Run("counts do not depend on the language of Git", func(t *testing.T) {
		require := require.New(t)
		work, _ := aheadWithBackup(t)
		runWorkspaceTestGit(t, work, "update-ref", "refs/remotes/origin/feature", "HEAD~1")
		// Hosts without this locale or Git's translations still print English.
		t.Setenv("LC_ALL", "en_US.UTF-8")
		t.Setenv("LANGUAGE", "de")

		div, ok, err := worktreegit.UpstreamDivergence(t.Context(), work)

		require.NoError(err)
		require.True(ok)
		require.Equal(worktreegit.Divergence{Ahead: 1}, div)
	})

	t.Run("push refuses a pull request ref as upstream", func(t *testing.T) {
		require := require.New(t)
		work, remoteDir, _ := setup(t, "origin", "feature")
		runWorkspaceTestGit(t, work, "config", "branch.feature.merge", "refs/pull/7/head")
		before := string(runWorkspaceTestGit(t, remoteDir, "for-each-ref"))

		require.ErrorIs(push(t, work), worktreegit.ErrNoUpstream)

		require.Equal(before, string(runWorkspaceTestGit(t, remoteDir, "for-each-ref")))
	})

	t.Run("pull accepts a newer commit from an overlapping pull", func(t *testing.T) {
		require := require.New(t)
		work, _, _ := setup(t, "origin", "feature")
		other := filepath.Join(filepath.Dir(work), "other")
		var newest string
		run := func(ctx context.Context, dir, _ string, args ...string) (string, error) {
			out, err := worktreegit.CombinedOutput(ctx, dir, args...)
			newest = commit(t, other, "newer remote change")
			runWorkspaceTestGit(t, other, "push", "origin", "feature")
			require.NoError(pull(t, work))
			return out, err
		}

		require.ErrorIs(pullWorktreeBranch(t.Context(), run, work), ErrWorktreeInSync)

		require.Equal(newest, gitfixture.SHA(t, work, "HEAD"))
	})

	t.Run("push sends ahead commits", func(t *testing.T) {
		require := require.New(t)
		work, remoteDir, remoteHead := setup(t, "origin", "feature")
		runWorkspaceTestGit(t, work, "fetch", "origin", "feature")
		runWorkspaceTestGit(t, work, "reset", "--hard", remoteHead)
		local := commit(t, work, "local change")

		require.NoError(push(t, work))

		require.Equal(local, gitfixture.SHA(t, remoteDir, "refs/heads/feature"))
		require.ErrorIs(push(t, work), ErrWorktreeInSync)
	})

	t.Run("push refuses branch behind the remote", func(t *testing.T) {
		work, remoteDir, remoteHead := setup(t, "origin", "feature")

		require.ErrorIs(t, push(t, work), ErrWorktreeDiverged)

		require.Equal(t, remoteHead, gitfixture.SHA(t, remoteDir, "refs/heads/feature"))
	})
}

func TestPushWorktreeBranchRejectsDivergedBranch(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	require.NoError(os.WriteFile(
		filepath.Join(work, "f.txt"), []byte("local\n"), 0o644,
	))
	runWorkspaceTestGit(t, work, "add", ".")
	runWorkspaceTestGit(t, work, "commit", "-m", "local")

	other := filepath.Join(filepath.Dir(work), "other")
	remote := filepath.Join(filepath.Dir(work), "remote.git")
	runWorkspaceTestGit(t, filepath.Dir(work), "clone", remote, other)
	runWorkspaceTestGit(t, other, "config", "user.email", "o@test.com")
	runWorkspaceTestGit(t, other, "config", "user.name", "Other")
	runWorkspaceTestGit(t, other, "checkout", "-b", "feature", "origin/feature")
	require.NoError(os.WriteFile(
		filepath.Join(other, "f.txt"), []byte("remote\n"), 0o644,
	))
	runWorkspaceTestGit(t, other, "add", ".")
	runWorkspaceTestGit(t, other, "commit", "-m", "remote")
	runWorkspaceTestGit(t, other, "push", "origin", "feature")

	err := branchSyncTestManager(t).PushWorktreeBranch(t.Context(), "", "github", "", "", "", work)

	require.Error(err)
	assert.New(t).ErrorIs(err, ErrWorktreeDiverged)
}

func TestPushWorktreeBranchRejectsLocalUpstream(t *testing.T) {
	t.Parallel()
	work := gitfixture.DivergenceWorktree(t)
	runWorkspaceTestGit(t, work, "config", "branch.feature.remote", ".")

	err := branchSyncTestManager(t).PushWorktreeBranch(
		t.Context(), "", "github", "github.com", "acme", "widgets", work,
	)

	require.Error(t, err)
	require.ErrorIs(t, err, worktreegit.ErrNoUpstream)
	assert.ErrorContains(t, err, "unsupported remote .")
}

func TestWorktreeBranchSyncUsesNonOriginRemote(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	work := gitfixture.DivergenceWorktree(t)
	remote := filepath.Join(filepath.Dir(work), "remote.git")
	runWorkspaceTestGit(t, work, "remote", "rename", "origin", "upstream")
	runWorkspaceTestGit(t, work, "update-ref", "-d", "refs/remotes/upstream/feature")
	missing, err := WorktreeBranchUpstreamMissing(t.Context(), work)
	require.NoError(err)
	assert.True(missing, "a missing non-origin tracking ref must be visible")

	mgr := branchSyncTestManager(t)
	mgr.SetClones(gitclone.New(t.TempDir(), nil))
	require.NoError(os.WriteFile(filepath.Join(work, "f.txt"), []byte("local change\n"), 0o644))
	runWorkspaceTestGit(t, work, "add", ".")
	runWorkspaceTestGit(t, work, "commit", "-m", "local change")
	require.NoError(mgr.PushWorktreeBranch(t.Context(), "", "github", "github.com", "acme", "widgets", work))
	assert.Equal(gitfixture.SHA(t, work, "HEAD"), gitfixture.SHA(t, remote, "refs/heads/feature"))
	missing, err = WorktreeBranchUpstreamMissing(t.Context(), work)
	require.NoError(err)
	assert.False(missing, "push must refresh the selected remote's tracking ref")

	other := filepath.Join(filepath.Dir(work), "other")
	runWorkspaceTestGit(t, filepath.Dir(work), "clone", remote, other)
	runWorkspaceTestGit(t, other, "config", "user.email", "other@example.com")
	runWorkspaceTestGit(t, other, "config", "user.name", "Other")
	runWorkspaceTestGit(t, other, "checkout", "-b", "feature", "origin/feature")
	require.NoError(os.WriteFile(filepath.Join(other, "f.txt"), []byte("remote change\n"), 0o644))
	runWorkspaceTestGit(t, other, "add", ".")
	runWorkspaceTestGit(t, other, "commit", "-m", "remote change")
	runWorkspaceTestGit(t, other, "push", "origin", "feature")

	require.NoError(mgr.PullWorktreeBranch(t.Context(), "", "github", "github.com", "acme", "widgets", work))
	contents, err := os.ReadFile(filepath.Join(work, "f.txt"))
	require.NoError(err)
	assert.Equal("remote change\n", string(contents))
	div, ok, err := worktreegit.UpstreamDivergence(t.Context(), work)
	require.NoError(err)
	require.True(ok)
	assert.Equal(worktreegit.Divergence{}, div)
}

func TestProjectWorkspaceBranchSyncWithCloneManager(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	remote := filepath.Join(filepath.Dir(work), "remote.git")
	database := openTestDB(t)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "site", LocalPath: work, DefaultBranch: "main"})
	require.NoError(err)
	ws := &db.Workspace{
		ID: "local-sync", ProjectID: project.ID, RepoName: "site", ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey: db.AdHocWorkspaceItemKey("feature"), GitHeadRef: "feature", WorktreePath: work, Status: "ready", CreatedAt: time.Now().UTC(),
	}
	require.NoError(database.InsertWorkspace(t.Context(), ws))
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	clones := gitclone.New(t.TempDir(), nil)
	t.Cleanup(clones.Wait)
	manager.SetClones(clones)
	require.NoError(os.WriteFile(filepath.Join(work, "f.txt"), []byte("local change\n"), 0o644))
	runWorkspaceTestGit(t, work, "add", ".")
	runWorkspaceTestGit(t, work, "commit", "-m", "local change")
	require.NoError(manager.PushWorktreeBranch(t.Context(), ws.ID, "", "", "", "site", work))
	require.Equal(gitfixture.SHA(t, work, "HEAD"), gitfixture.SHA(t, remote, "refs/heads/feature"))

	other := filepath.Join(filepath.Dir(work), "other")
	runWorkspaceTestGit(t, filepath.Dir(work), "clone", "--branch", "feature", remote, other)
	runWorkspaceTestGit(t, other, "config", "user.email", "other@example.com")
	runWorkspaceTestGit(t, other, "config", "user.name", "Other")
	require.NoError(os.WriteFile(filepath.Join(other, "f.txt"), []byte("remote change\n"), 0o644))
	runWorkspaceTestGit(t, other, "add", ".")
	runWorkspaceTestGit(t, other, "commit", "-m", "remote change")
	runWorkspaceTestGit(t, other, "push", "origin", "feature")
	require.NoError(manager.PullWorktreeBranch(t.Context(), ws.ID, "", "", "", "site", work))
	require.Equal(gitfixture.SHA(t, other, "HEAD"), gitfixture.SHA(t, work, "HEAD"))
}

func TestPullWorktreeBranchRejectsDirtyWorktree(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	require.NoError(os.WriteFile(
		filepath.Join(work, "dirty.txt"), []byte("dirty\n"), 0o644,
	))

	err := branchSyncTestManager(t).PullWorktreeBranch(t.Context(), "", "github", "", "", "", work)

	require.Error(err)
	assert.New(t).ErrorIs(err, ErrWorktreeDirty)
}

// TestPushWorktreeBranchUsesAuthenticatedRunnerAndMutationAuth proves that
// when clone management is configured the networked branch-sync steps route
// through the host's authenticated git runner so a provider credential is
// always injected, and that the push specifically resolves the user's own PAT
// chain (mutation auth) while the fetches resolve the read-preferred GitHub App
// installation token. A fake git on PATH stands in for an authenticated
// remote: it rejects any push or fetch that arrives without a credential and
// records which token each networked operation carried.
func TestPushWorktreeBranchUsesAuthenticatedRunnerAndMutationAuth(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	work := gitfixture.DivergenceWorktree(t)
	runWorkspaceTestGit(t, work, "remote", "rename", "origin", "upstream")
	runWorkspaceTestGit(t, work, "remote", "add", "origin", "https://example.invalid/other/repo.git")
	require.NoError(os.WriteFile(
		filepath.Join(work, "f.txt"), []byte("ahead\n"), 0o644,
	))
	runWorkspaceTestGit(t, work, "add", ".")
	runWorkspaceTestGit(t, work, "commit", "-m", "ahead")

	realGit, err := exec.LookPath("git")
	require.NoError(err)
	fakeDir := t.TempDir()
	capturePath := filepath.Join(fakeDir, "credentials.txt")
	require.NoError(gitfixture.WriteExecutable(filepath.Join(fakeDir, "git"), []byte(`#!/bin/sh
set -eu
`+gitfake.CredentialHelperRunner+`
real="${KENN_FORGE_TEST_REAL_GIT:?}"
capture="${KENN_FORGE_TEST_GIT_CAPTURE:?}"
op="${1:-}"
if [ "$op" = "-c" ]; then
	op="${3:-}"
fi
case "$op" in
push|fetch|ls-remote)
	helper=""
	i=0
	count="${GIT_CONFIG_COUNT:-0}"
	while [ "$i" -lt "$count" ]; do
		eval "key=\${GIT_CONFIG_KEY_$i:-}"
		eval "value=\${GIT_CONFIG_VALUE_$i:-}"
		if [ "$key" = "credential.helper" ]; then
			helper="$value"
		fi
		i=$((i + 1))
	done
	if [ -z "$helper" ]; then
		echo "fatal: Authentication failed: no credential helper" >&2
		exit 128
	fi
	password="$(run_credential_helper "$helper" get | sed -n 's/^password=//p')"
	if [ -z "$password" ]; then
		echo "fatal: Authentication failed: empty credential" >&2
		exit 128
	fi
	printf '%s:%s\n' "$op" "$password" >> "$capture"
	;;
esac
exec "$real" "$@"
`)))
	t.Setenv("KENN_FORGE_TEST_REAL_GIT", realGit)
	t.Setenv("KENN_FORGE_TEST_GIT_CAPTURE", capturePath)
	t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	const patEnv = "KENN_FORGE_TEST_BRANCH_SYNC_PAT"
	t.Setenv(patEnv, "pat-token")
	source := tokenauth.NewManagedSource(
		tokenauth.Descriptor{
			Key: tokenauth.Key{Platform: "github", Host: "github.com"},
			Candidates: []tokenauth.Candidate{
				{
					Kind:           tokenauth.SourceKindGitHubApp,
					Host:           "github.com",
					AppID:          1,
					InstallationID: 123,
				},
				{Kind: tokenauth.SourceKindEnv, EnvName: patEnv},
			},
		},
		tokenauth.Options{
			GitHubApp: func(context.Context, tokenauth.Candidate) (string, time.Time, error) {
				return "app-token", time.Now().Add(time.Hour), nil
			},
		},
	)
	mgr := newWorkspaceTestManager(t, nil, t.TempDir())
	mgr.SetClones(gitclone.New(
		t.TempDir(), gitclone.HostSources{"github.com": source},
	))

	require.NoError(mgr.PushWorktreeBranch(t.Context(), "", "github", "github.com", "acme", "widgets", work))

	data, err := os.ReadFile(capturePath)
	require.NoError(err)
	ops := strings.Split(strings.TrimSpace(string(data)), "\n")
	// Each network command resolves credentials, so avoid another fetch after push.
	// Reads prefer the App; the push must stay on the user's mutation credential.
	assert.Equal([]string{"ls-remote:app-token", "fetch:app-token", "push:pat-token"}, ops)

	div, ok, err := worktreegit.UpstreamDivergence(t.Context(), work)
	require.NoError(err)
	require.True(ok)
	assert.Equal(worktreegit.Divergence{}, div)
}

func TestLaunchSpecBranchSyncRefreshesExpiredLeaseBeforeGit(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := openTestDB(t)
	spec := launchSpecForTest()
	seedLaunchSpecRepository(t, database, spec)
	workspace := &db.Workspace{
		ID: "ws-expired-branch-sync", Platform: spec.Repository.Provider,
		PlatformHost: spec.Repository.PlatformHost,
		RepoOwner:    spec.Repository.Owner, RepoName: spec.Repository.Name,
		ItemType: spec.ItemType, ItemNumber: spec.ItemNumber,
		ItemKey: spec.ItemKey, GitHeadRef: spec.GitHeadRef,
		WorkspaceBranch: "kenn-forge/pr-7", WorktreePath: t.TempDir(),
		TmuxSession: "forge-ws-expired-branch-sync", Status: "ready",
	}
	require.NoError(database.InsertWorkspace(t.Context(), workspace))
	require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), workspace.ID, spec))
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetNow(func() time.Time { return spec.SourceVisibleUntil })
	manager.SetLaunchSpecResolver(unavailableLaunchSpecResolver{})

	err := manager.PushWorktreeBranch(
		t.Context(), workspace.ID, workspace.Platform, workspace.PlatformHost,
		workspace.RepoOwner, workspace.RepoName, workspace.WorktreePath,
	)

	require.ErrorIs(err, ErrLaunchSpecRefreshRequired)
	assert.True(t, LaunchSpecErrorRetryable(err))
}

func TestLaunchSpecBranchSyncUsesRefreshedRepositoryRoute(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	work := gitfixture.DivergenceWorktree(t)
	database := openTestDB(t)
	original := launchSpecForTest()
	_, err := database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: original.Repository.Provider, PlatformHost: original.Repository.PlatformHost,
			Key:   original.Repository.Key,
			Owner: original.Repository.Owner, Name: original.Repository.Name,
		},
	)
	require.NoError(err)
	workspace := &db.Workspace{
		ID: "ws-renamed-branch-sync", Platform: original.Repository.Provider,
		PlatformHost: original.Repository.PlatformHost,
		RepoOwner:    original.Repository.Owner, RepoName: original.Repository.Name,
		ItemType: original.ItemType, ItemNumber: original.ItemNumber,
		ItemKey: original.ItemKey, GitHeadRef: original.GitHeadRef,
		WorkspaceBranch: "feature", WorktreePath: work,
		TmuxSession: "forge-ws-renamed-branch-sync", Status: "ready",
	}
	require.NoError(database.InsertWorkspace(t.Context(), workspace))
	require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), workspace.ID, original))

	renamed := original
	renamed.Repository.Owner = "acme-renamed"
	renamed.Repository.Name = "widget-renamed"
	renamed.Repository.CloneURL = "https://github.com/acme-renamed/widget-renamed.git"
	renamed.IssuedAt = original.SourceVisibleUntil
	renamed.SourceVisibleUntil = renamed.IssuedAt.Add(WorkspaceLaunchSpecVisibilityLease)
	_, err = database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: renamed.Repository.Provider, PlatformHost: renamed.Repository.PlatformHost,
			Key:   renamed.Repository.Key,
			Owner: renamed.Repository.Owner, Name: renamed.Repository.Name,
		},
	)
	require.NoError(err)
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetNow(func() time.Time { return renamed.IssuedAt })
	manager.SetLaunchSpecResolver(&staticLaunchSpecResolver{spec: renamed})

	err = manager.PushWorktreeBranch(
		t.Context(), workspace.ID, workspace.Platform, workspace.PlatformHost,
		workspace.RepoOwner, workspace.RepoName, workspace.WorktreePath,
	)

	require.ErrorIs(err, ErrWorktreeInSync)
	persisted, readErr := database.GetWorkspace(t.Context(), workspace.ID)
	require.NoError(readErr)
	require.NotNil(persisted)
	assert.Equal(renamed.Repository.Owner, persisted.RepoOwner)
	assert.Equal(renamed.Repository.Name, persisted.RepoName)
}

func TestProviderBackedBranchSyncDoesNotFallBackToAnonymousGit(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	require.NoError(os.WriteFile(
		filepath.Join(work, "f.txt"), []byte("ahead\n"), 0o644,
	))
	runWorkspaceTestGit(t, work, "add", ".")
	runWorkspaceTestGit(t, work, "commit", "-m", "ahead")
	database := openTestDB(t)
	spec := launchSpecForTest()
	seedLaunchSpecRepository(t, database, spec)
	workspace := &db.Workspace{
		ID: "ws-required-branch-credential", Platform: spec.Repository.Provider,
		PlatformHost: spec.Repository.PlatformHost,
		RepoOwner:    spec.Repository.Owner, RepoName: spec.Repository.Name,
		ItemType: spec.ItemType, ItemNumber: spec.ItemNumber,
		ItemKey: spec.ItemKey, GitHeadRef: spec.GitHeadRef,
		WorkspaceBranch: "feature", WorktreePath: work,
		TmuxSession: "forge-ws-required-branch-credential", Status: "ready",
	}
	require.NoError(database.InsertWorkspace(t.Context(), workspace))
	require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), workspace.ID, spec))
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetNow(func() time.Time { return spec.IssuedAt })
	manager.SetClones(gitclone.New(t.TempDir(), nil))
	manager.SetRequireProviderCredential(true)

	err := manager.PushWorktreeBranch(
		t.Context(), workspace.ID, workspace.Platform, workspace.PlatformHost,
		workspace.RepoOwner, workspace.RepoName, workspace.WorktreePath,
	)

	require.ErrorIs(err, gitclone.ErrCredentialUnavailable)
}

func TestDirtyFilesKeepsFullPaths(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	// Unstaged edit: porcelain prints " M path" with a leading space.
	require.NoError(os.WriteFile(filepath.Join(work, "f.txt"), []byte("edited\n"), 0o644))
	runWorkspaceTestGit(t, work, "mv", "base.txt", "renamed.txt")
	require.NoError(os.WriteFile(filepath.Join(work, "with space.md"), []byte("x\n"), 0o644))

	files, err := dirtyFiles(t.Context(), work, false)

	require.NoError(err)
	assert.New(t).ElementsMatch(
		[]string{"f.txt", "renamed.txt", "with space.md"}, files,
	)
}
