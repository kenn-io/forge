package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	managed "go.kenn.io/kit/git/managed"
	"go.kenn.io/kwt/worktree"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
)

// BenchmarkHotWorktree compares the complete local add seam, including pool
// validation, branch creation and workspace ownership. Preparation is excluded
// from the foreground timing, as it is in production.
func BenchmarkHotWorktree(b *testing.B) {
	ctx := b.Context()
	root := b.TempDir()
	source := filepath.Join(root, "source")
	require.NoError(b, os.Mkdir(source, 0o700))
	git := func(dir string, args ...string) {
		b.Helper()
		require.NoError(b, runGitWithoutHooks(ctx, dir, args...))
	}
	git(source, "init", "--initial-branch=main")
	git(source, "config", "user.name", "Fixture")
	git(source, "config", "user.email", "fixture@example.com")
	for n := range 10000 {
		dir := filepath.Join(source, fmt.Sprintf("dir-%03d", n/100))
		require.NoError(b, os.MkdirAll(dir, 0o700))
		require.NoError(b, os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%05d.txt", n)),
			[]byte(strings.Repeat(fmt.Sprintf("synthetic file %d\n", n), 10)), 0o600))
	}
	git(source, "add", ".")
	git(source, "commit", "-m", "baseline")
	git(source, "tag", "baseline")
	for n := range 10 {
		require.NoError(b, os.WriteFile(filepath.Join(source, "dir-000", fmt.Sprintf("file-%05d.txt", n)), []byte("changed\n"), 0o600))
	}
	git(source, "commit", "-am", "ten changed files")
	clone := filepath.Join(root, "clone.git")
	git(root, "clone", "--bare", "--no-hardlinks", source, clone)
	git(clone, "config", "extensions.worktreeConfig", "true")
	for _, target := range []string{"baseline", "main"} {
		for _, hot := range []bool{false, true} {
			b.Run(fmt.Sprintf("target=%s/hot=%t", target, hot), func(b *testing.B) {
				manager := newWorkspaceTestManager(b, nil, b.TempDir())
				ws := &Workspace{ID: "benchmark", WorktreePath: filepath.Join(b.TempDir(), "workspace")}
				for b.Loop() {
					b.StopTimer()
					if hot {
						require.NoError(b, manager.prepareHotWorktree(b.Context(), clone, ws.WorktreePath, "baseline"))
					}
					b.StartTimer()
					err := manager.withRepoLockForGitDir(b.Context(), clone, func(scope *worktree.Scope) error {
						_, err := createWorkspaceCheckout(b.Context(), scope, ws, managed.CreateWorktreeOptions{Branch: "workspace", BaseRef: target, Mode: managed.CheckoutNewBranch}, nil)
						return err
					})
					b.StopTimer()
					require.NoError(b, err)
					git(clone, "worktree", "remove", ws.WorktreePath)
					git(clone, "branch", "-D", "workspace")
					b.StartTimer()
				}
			})
		}
	}
}

func TestHotWorktreeClaimAndRefill(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	clone := setupBareCloneForWorkspaceGitTest(t)
	manager := newWorkspaceTestManager(t, nil, t.TempDir())
	ws := &Workspace{ID: "first", WorktreePath: filepath.Join(t.TempDir(), "first")}
	hot := hotWorktreePath(clone, ws.WorktreePath)
	alias := filepath.Join(t.TempDir(), "clone-alias")
	if err := os.Symlink(clone, alias); err != nil {
		t.Skipf("symlink fixture unavailable: %v", err)
	}
	require.NoError(manager.prepareHotWorktree(ctx, alias, ws.WorktreePath, "HEAD"))
	before, err := os.Stat(filepath.Join(hot, "base.txt"))
	require.NoError(err)
	// A new manager can use a spare left by the previous process.
	manager = newWorkspaceTestManager(t, nil, manager.worktreeDir)
	require.NoError(manager.withRepoLockForGitDir(ctx, clone, func(scope *worktree.Scope) error {
		_, err := createWorkspaceCheckout(ctx, scope, ws, managed.CreateWorktreeOptions{Branch: "feature/first", BaseRef: "HEAD", Mode: managed.CheckoutNewBranch}, nil)
		return err
	}))
	after, err := os.Stat(filepath.Join(ws.WorktreePath, "base.txt"))
	require.NoError(err)
	assert.True(os.SameFile(before, after), "claim should move the prepared files")
	assert.Equal("feature/first", strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "branch", "--show-current"))))
	owned, err := manager.workspaceRegistrationMatches(ctx, clone, ws.WorktreePath, ws.ID)
	require.NoError(err)
	assert.True(owned)
	assert.NoDirExists(hot)

	require.NoError(manager.prepareHotWorktree(ctx, clone, ws.WorktreePath, "HEAD"))
	assert.FileExists(filepath.Join(hot, "base.txt"))
	// Replenishment must not change the workspace already handed to the user.
	still, err := os.Stat(filepath.Join(ws.WorktreePath, "base.txt"))
	require.NoError(err)
	assert.True(os.SameFile(after, still))
}

// A PR whose preferred branch is unavailable falls back to Forge's synthetic
// names; those checkouts must still claim a prepared spare.
func TestHotWorktreeClaimedByFallbackCheckout(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, existing, want string
	}{
		{name: "synthetic", want: "kenn-forge/pr-48"},
		{name: "numbered", existing: "kenn-forge/pr-48", want: "kenn-forge/pr-48-2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			ctx := t.Context()
			clone := setupBareCloneForWorkspaceGitTest(t)
			if tt.existing != "" {
				runWorkspaceTestGit(t, clone, "branch", tt.existing, "HEAD")
			}
			manager := newWorkspaceTestManager(t, nil, t.TempDir())
			ws := &Workspace{
				ID: "ws-fallback", ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 48,
				GitHeadRef: "main", WorktreePath: filepath.Join(t.TempDir(), "pr-48"),
			}
			require.NoError(manager.prepareHotWorktree(ctx, clone, ws.WorktreePath, "HEAD"))
			spare, err := os.Stat(filepath.Join(hotWorktreePath(clone, ws.WorktreePath), "base.txt"))
			require.NoError(err)

			var branch string
			require.NoError(manager.withRepoLockForGitDir(ctx, clone, func(scope *worktree.Scope) error {
				branch, err = manager.addFallbackWorktree(ctx, scope, workspaceGitDir{path: clone, remote: originRemoteName}, ws, syntheticPRWorktreeBranch(48), "HEAD")
				return err
			}))

			require.Equal(tt.want, branch)
			require.Equal(tt.want, strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "branch", "--show-current"))))
			claimed, err := os.Stat(filepath.Join(ws.WorktreePath, "base.txt"))
			require.NoError(err)
			require.True(os.SameFile(spare, claimed), "fallback checkout should claim the prepared spare")
		})
	}
}

// Forge before kwt left spares in a managed clone in one of three states:
// registered and locked before its marker, "preparing" before the checkout
// was filled, or "ready". The seed below writes that layout with plain Git,
// including the per-worktree core.bare override managed clones need. After an
// upgrade, each spare must still end up in a workspace instead of blocking or
// being thrown away.
func TestHotWorktreeAdoptsSparesLeftByEarlierForge(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"registered", "preparing", "ready"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			ctx := t.Context()
			clone := setupBareCloneForWorkspaceGitTest(t)
			runWorkspaceTestGit(t, clone, "config", "extensions.worktreeConfig", "true")
			ws := &Workspace{ID: "ws-upgrade", WorktreePath: filepath.Join(t.TempDir(), "workspace")}
			hot := hotWorktreePath(clone, ws.WorktreePath)
			runWorkspaceTestGit(t, clone, "worktree", "add", "--lock", "--reason", hotWorktreeMarkerFile, "--detach", "--no-checkout", hot, "HEAD")
			if state != "registered" {
				admin := strings.TrimSpace(string(runWorkspaceTestGit(t, hot, "-c", "core.bare=false", "rev-parse", "--path-format=absolute", "--git-dir")))
				runWorkspaceTestGit(t, clone, "config", "--file", filepath.Join(admin, "config.worktree"), "core.bare", "false")
				require.NoError(os.WriteFile(filepath.Join(admin, hotWorktreeMarkerFile), []byte("preparing\n"), 0o600))
				runWorkspaceTestGit(t, clone, "worktree", "unlock", hot)
				if state == "ready" {
					runWorkspaceTestGit(t, hot, "-c", "submodule.recurse=false", "reset", "--hard", "HEAD")
					require.NoError(os.WriteFile(filepath.Join(admin, hotWorktreeMarkerFile), []byte("ready\n"), 0o600))
				}
			}
			manager := newWorkspaceTestManager(t, nil, t.TempDir())
			if state != "ready" {
				require.NoError(manager.prepareHotWorktree(ctx, clone, ws.WorktreePath, "HEAD"))
			}
			spare, err := os.Stat(filepath.Join(hot, "base.txt"))
			require.NoError(err)

			require.NoError(manager.withRepoLockForGitDir(ctx, clone, func(scope *worktree.Scope) error {
				_, err := createWorkspaceCheckout(ctx, scope, ws, managed.CreateWorktreeOptions{Branch: "feature/upgrade", BaseRef: "HEAD", Mode: managed.CheckoutNewBranch}, nil)
				return err
			}))

			claimed, err := os.Stat(filepath.Join(ws.WorktreePath, "base.txt"))
			require.NoError(err)
			require.True(os.SameFile(spare, claimed), "the earlier spare should become the workspace")
			require.Equal("feature/upgrade", strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "branch", "--show-current"))))
			require.Empty(runWorkspaceTestGit(t, ws.WorktreePath, "status", "--porcelain"))
		})
	}
}
