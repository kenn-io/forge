package workspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	"go.kenn.io/forge/platform"
)

// gitCredentialFixture is a same-repository pull request workspace built from
// Forge's own copy of github.com/acme/widget, or from a local checkout of it
// when localCheckout is set. It returns the repository the worktree belongs to.
func gitCredentialFixture(
	t *testing.T, localCheckout bool, change func(*db.Workspace),
) (*Manager, *db.Workspace, string) {
	t.Helper()
	spec := launchSpecForTest()
	base := setupLocalWorktreeBaseForWorkspaceGitTest(t, spec.GitHeadRef)
	clones := gitclone.New(gitfixture.ScratchDir(t), gitclone.HostSources{
		"github.com": serverfake.StaticTestTokenSource("host-token"),
	})
	t.Cleanup(clones.Wait)
	if !localCheckout {
		cloneCtx := gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: spec.Repository.Key})
		bare, err := clones.ClonePathForContext(cloneCtx, "github", "github.com", "acme", "widget")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(bare), 0o755))
		runWorkspaceTestGit(t, base, "clone", "--bare", base, bare)
		runWorkspaceTestGit(t, bare, "remote", "set-url", "origin", "https://github.com/acme/widget.git")
		base = bare
	}
	worktree := filepath.Join(gitfixture.ScratchDir(t), "work")
	runWorkspaceTestGit(t, base, "worktree", "add", "-b", "pr-work", worktree, "HEAD")
	ws := &db.Workspace{
		ID: "ws-git-credential", Platform: spec.Repository.Provider, PlatformHost: spec.Repository.PlatformHost,
		RepoOwner: spec.Repository.Owner, RepoName: spec.Repository.Name, ItemType: spec.ItemType,
		ItemNumber: spec.ItemNumber, ItemKey: spec.ItemKey, GitHeadRef: spec.GitHeadRef,
		WorkspaceBranch: "pr-work", WorktreePath: worktree, TmuxSession: "forge-ws-git-credential", Status: "ready",
	}
	if change != nil {
		change(ws)
	}
	if ws.MRHeadRepo != nil {
		spec.Pull.HeadRepoKind, spec.Pull.HeadRepoCloneURL = "fork", *ws.MRHeadRepo
	}
	if ws.ItemType == db.WorkspaceItemTypeIssue {
		spec.ItemType, spec.Pull = ws.ItemType, nil
	}
	database := openTestDB(t)
	seedLaunchSpecRepository(t, database, spec)
	require.NoError(t, database.InsertWorkspace(t.Context(), ws))
	require.NoError(t, database.PutWorkspaceLaunchSpec(t.Context(), ws.ID, spec))
	mgr := newWorkspaceTestManager(t, database, t.TempDir())
	mgr.SetNow(func() time.Time { return spec.IssuedAt })
	mgr.SetClones(clones)
	mgr.SetGitCredentialHelper("/opt/kenn-forge", "/etc/forge.toml", "/var/forge")
	return mgr, ws, base
}

func TestGitCredentialServesOnlyItsOwnRepository(t *testing.T) {
	fork := "https://github.com/forker/widget.git"
	setOrigin := func(url string) func(*testing.T, *Manager, *Workspace) {
		return func(t *testing.T, _ *Manager, ws *Workspace) {
			t.Helper()
			runWorkspaceTestGit(t, ws.WorktreePath, "remote", "set-url", "--push", "origin", url)
		}
	}
	tests := []struct {
		name     string
		change   func(*db.Workspace)
		prepare  func(*testing.T, *Manager, *Workspace)
		protocol string
		host     string
		served   bool
	}{
		{name: "same repository", protocol: "https", host: "github.com", served: true},
		{name: "fork", change: func(ws *db.Workspace) { ws.MRHeadRepo = &fork }, protocol: "https", host: "github.com"},
		{name: "issue", change: func(ws *db.Workspace) { ws.ItemType = db.WorkspaceItemTypeIssue }, protocol: "https", host: "github.com"},
		{name: "external worktree", change: func(ws *db.Workspace) { ws.ExternalWorktree = true }, protocol: "https", host: "github.com"},
		{name: "wrong host", protocol: "https", host: "example.com"},
		{name: "wrong port", protocol: "https", host: "github.com:8443"},
		{name: "wrong protocol", protocol: "http", host: "github.com"},
		{name: "plain HTTP not allowed", prepare: setOrigin("http://github.com/acme/widget.git"), protocol: "http", host: "github.com"},
		{name: "another repository", prepare: setOrigin("https://github.com/forker/widget.git"), protocol: "https", host: "github.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			mgr, ws, _ := gitCredentialFixture(t, false, tt.change)
			if tt.prepare != nil {
				tt.prepare(t, mgr, ws)
			}

			username, password, err := mgr.GitCredential(t.Context(), ws.ID, tt.protocol, tt.host)

			if tt.served {
				require.NoError(t, err)
				assert.Equal("x-access-token", username)
				assert.Equal("host-token", password)
				return
			}
			require.ErrorIs(t, err, ErrGitCredentialNotServed)
			assert.Empty(password)
		})
	}
}

func TestAgentLaunchAddsGitCredentialHelperToExistingWorkspace(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	mgr, ws, bare := gitCredentialFixture(t, false, nil)
	const key = "credential.https://github.com/acme/widget.git.helper"
	require.NoError(enableWorktreeConfig(t.Context(), bare))
	runWorkspaceTestGit(t, ws.WorktreePath, "config", "--worktree", key, "cache")

	for range 2 {
		require.NoError(mgr.PrepareAgentLaunchContext(t.Context(), PrepareAgentLaunchContextOptions{WorkspaceID: ws.ID}))
	}

	assert.Equal(
		"cache\n!KENN_FORGE_DATA_DIR=/var/forge /opt/kenn-forge git-credential --workspace ws-git-credential --config /etc/forge.toml\n",
		string(runWorkspaceTestGit(t, ws.WorktreePath, "config", "--worktree", "--get-all", key)),
	)
}

// Forge's setting in the user's checkout would fail the checks that retry and
// PR refresh run on it, so such a workspace gets neither setting nor token.
func TestLocalCheckoutWorkspaceGetsNoGitCredential(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	mgr, ws, base := gitCredentialFixture(t, true, nil)
	mgr.SetWorktreeBasePathResolver(func(context.Context, WorktreeBaseRepository) (string, bool, error) {
		return base, true, nil
	})

	require.NoError(mgr.PrepareAgentLaunchContext(t.Context(), PrepareAgentLaunchContextOptions{WorkspaceID: ws.ID}))
	_, password, err := mgr.GitCredential(t.Context(), ws.ID, "https", "github.com")

	require.ErrorIs(err, ErrGitCredentialNotServed)
	assert.Empty(password)
	assert.NotContains(string(runWorkspaceTestGit(t, ws.WorktreePath, "config", "--list")), "git-credential")
	commonDir, err := worktreegit.CommonDir(t.Context(), ws.WorktreePath)
	require.NoError(err)
	provenance, err := mgr.existingWorkspaceWorktreeProvenance(t.Context(), commonDir, ws)
	require.NoError(err)
	assert.True(provenance.reusable)
}

func TestAgentLaunchLeavesForkWorkspaceGitSettingsAlone(t *testing.T) {
	t.Parallel()
	fork := "https://github.com/forker/widget.git"
	mgr, ws, _ := gitCredentialFixture(t, false, func(ws *db.Workspace) { ws.MRHeadRepo = &fork })

	require.NoError(t, mgr.PrepareAgentLaunchContext(t.Context(), PrepareAgentLaunchContextOptions{WorkspaceID: ws.ID}))

	assert.NotContains(t, string(runWorkspaceTestGit(t, ws.WorktreePath, "config", "--list")), "git-credential")
}
