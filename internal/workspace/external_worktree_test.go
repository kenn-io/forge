package workspace

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/platform"
)

func externalWorkspaceFixture(t *testing.T) (*Manager, *db.DB, *Workspace, string) {
	t.Helper()
	worktree := gitfixture.PushedWorktree(t)
	runWorkspaceTestGit(t, worktree, "checkout", "-b", "feature/seven")
	return externalWorkspaceOn(t, worktree, nil)
}

// linkedExternalWorkspaceFixture adopts a checkout linked to the local
// repository Forge makes its own worktrees from. Deleting a Forge workspace
// removes such a checkout, so only the external-checkout guard keeps it.
func linkedExternalWorkspaceFixture(t *testing.T) (*Manager, *db.DB, *Workspace, string) {
	t.Helper()
	base := gitfixture.PushedWorktree(t)
	runWorkspaceTestGit(t, base, "remote", "set-url", "origin", "https://github.com/acme/widget.git")
	linked := filepath.Join(t.TempDir(), "linked")
	runWorkspaceTestGit(t, base, "worktree", "add", "-b", "feature/seven", linked)
	return externalWorkspaceOn(t, linked, staticBaseResolver(base))
}

func externalWorkspaceOn(
	t *testing.T, worktree string, localRepo WorktreeBasePathResolver,
) (*Manager, *db.DB, *Workspace, string) {
	t.Helper()
	database := openTestDB(t)
	gitfixture.CommitFile(t, worktree, "seven.txt")
	root, err := filepath.EvalSymlinks(worktree)
	require.NoError(t, err)
	manager := newTestManager(t, database, t.TempDir())
	if localRepo != nil {
		manager.SetWorktreeBasePathResolver(localRepo)
	}
	tmuxScript, _ := writeRecorderScript(t)
	manager.SetTmuxCommand([]string{tmuxScript})
	spec := launchSpecForTest()
	spec.IssuedAt = time.Now().UTC()
	spec.SourceVisibleUntil = spec.IssuedAt.Add(WorkspaceLaunchSpecVisibilityLease)
	seedLaunchSpecRepository(t, database, spec)
	ws, err := manager.CreateExternalFromLaunchSpec(t.Context(), spec, root, "feature/seven")
	require.NoError(t, err)
	return manager, database, ws, root
}

func TestSetupOnExternalWorktreeLeavesTheCheckoutAlone(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	manager, database, ws, root := externalWorkspaceFixture(t)
	require.NoError(os.WriteFile(filepath.Join(root, "unsaved.txt"), []byte("wip\n"), 0o644))
	head := runWorkspaceTestGit(t, root, "rev-parse", "HEAD")
	config := runWorkspaceTestGit(t, root, "config", "--list", "--local")

	require.NoError(manager.Setup(t.Context(), ws))

	stored, err := database.GetWorkspace(t.Context(), ws.ID)
	require.NoError(err)
	assert.Equal("ready", stored.Status)
	assert.True(stored.ExternalWorktree)
	assert.Equal(root, stored.WorktreePath)
	assert.Equal("feature/seven", stored.WorkspaceBranch)
	assert.FileExists(filepath.Join(root, "unsaved.txt"))
	assert.Equal(head, runWorkspaceTestGit(t, root, "rev-parse", "HEAD"))
	assert.Equal(string(config), string(runWorkspaceTestGit(t, root, "config", "--list", "--local")), "setup configured the external checkout")
}

func TestSetupOnExternalWorktreeFailsWhenItMovedBranch(t *testing.T) {
	t.Parallel()
	manager, database, ws, root := externalWorkspaceFixture(t)
	runWorkspaceTestGit(t, root, "checkout", "-b", "feature/other")

	require.ErrorContains(t, manager.Setup(t.Context(), ws), "feature/other")

	stored, err := database.GetWorkspace(t.Context(), ws.ID)
	require.NoError(t, err)
	assert.Equal(t, "error", stored.Status)
}

func TestDeleteLeavesAnExternalWorktreeAndBranch(t *testing.T) {
	t.Parallel()
	for name, force := range map[string]bool{"without force": false, "with force": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			manager, database, ws, root := linkedExternalWorkspaceFixture(t)
			require.NoError(manager.Setup(t.Context(), ws))
			require.NoError(os.WriteFile(filepath.Join(root, "unsaved.txt"), []byte("wip\n"), 0o644))

			dirty, err := manager.Delete(t.Context(), ws.ID, force, nil)

			require.NoError(err)
			assert.Empty(dirty, "uncommitted work blocks nothing, since none is removed")
			assert.FileExists(filepath.Join(root, "unsaved.txt"))
			assert.FileExists(filepath.Join(root, "seven.txt"))
			assert.Equal("feature/seven\n", string(runWorkspaceTestGit(t, root, "branch", "--show-current")))
			stored, err := database.GetWorkspace(t.Context(), ws.ID)
			require.NoError(err)
			assert.Nil(stored)
		})
	}
}

// Forge did not create an external worktree, so launching an agent in it writes
// no instruction file and changes no Git exclude.
func TestPrepareAgentLaunchContextLeavesAnExternalWorktreeAlone(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	manager, _, ws, root := externalWorkspaceFixture(t)
	require.NoError(manager.Setup(t.Context(), ws))
	exclude := filepath.Join(root, ".git", "info", "exclude")
	before, err := os.ReadFile(exclude)
	require.NoError(err)

	require.NoError(manager.PrepareAgentLaunchContext(t.Context(), PrepareAgentLaunchContextOptions{
		WorkspaceID: ws.ID, TargetKey: "codex",
	}))

	assert.NoFileExists(filepath.Join(root, "AGENTS.override.md"))
	after, err := os.ReadFile(exclude)
	require.NoError(err)
	assert.Equal(string(before), string(after))
}

// Forge refuses an agent launch in a workspace whose repository it no longer
// tracks, and an adopted workspace is no exception.
func TestPrepareAgentLaunchContextRefusesAnExternalWorktreeOfAnInactiveRepository(t *testing.T) {
	t.Parallel()
	manager, database, ws, _ := externalWorkspaceFixture(t)
	require.NoError(t, manager.Setup(t.Context(), ws))
	spec, err := database.GetWorkspaceLaunchSpec(t.Context(), ws.ID)
	require.NoError(t, err)
	require.NotNil(t, spec)
	_, err = database.DeactivateRepository(t.Context(), platform.RepositoryIdentity{
		Provider: spec.Repository.Provider, PlatformHost: spec.Repository.PlatformHost, Key: spec.Repository.Key,
	})
	require.NoError(t, err)

	err = manager.PrepareAgentLaunchContext(t.Context(), PrepareAgentLaunchContextOptions{
		WorkspaceID: ws.ID, TargetKey: "codex",
	})

	require.ErrorIs(t, err, db.ErrRepositoryIdentityChanged)
}
