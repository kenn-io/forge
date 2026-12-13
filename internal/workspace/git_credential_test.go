package workspace

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/tokenauth"
)

type gitCredentialToken struct{}

func (gitCredentialToken) Token(context.Context) (string, error) { return "host-token", nil }
func (gitCredentialToken) Invalidate(string)                     {}
func (gitCredentialToken) Descriptor() tokenauth.Descriptor      { return tokenauth.Descriptor{} }

// gitCredentialFixture is a same-repository pull request workspace linked to a
// local checkout of github.com/acme/widget.
func gitCredentialFixture(t *testing.T, change func(*db.Workspace)) (*Manager, *db.Workspace, string) {
	t.Helper()
	spec := launchSpecForTest()
	base := setupLocalWorktreeBaseForWorkspaceGitTest(t, spec.GitHeadRef)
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
	clones := gitclone.New(t.TempDir(), gitclone.HostSources{"github.com": gitCredentialToken{}})
	t.Cleanup(clones.Wait)
	mgr.SetClones(clones)
	mgr.SetGitCredentialHelper("/opt/kenn-forge", "/etc/forge.toml")
	return mgr, ws, base
}

func TestGitCredentialServesOnlyItsOwnRepository(t *testing.T) {
	fork := "https://github.com/forker/widget.git"
	setOrigin := func(url string) func(*testing.T, *Manager, *Workspace) {
		return func(t *testing.T, _ *Manager, ws *Workspace) {
			t.Helper()
			runWorkspaceTestGit(t, ws.WorktreePath, "remote", "set-url", "origin", url)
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
		{name: "execution worker", prepare: func(_ *testing.T, m *Manager, _ *Workspace) {
			m.SetExecutionWorker(config.ExecutionWorker{Enabled: true}, "/opt/kenn-forge")
		}, protocol: "https", host: "github.com"},
		{name: "wrong host", protocol: "https", host: "example.com"},
		{name: "wrong port", protocol: "https", host: "github.com:8443"},
		{name: "wrong protocol", protocol: "http", host: "github.com"},
		{name: "plain HTTP not allowed", prepare: setOrigin("http://github.com/acme/widget.git"), protocol: "http", host: "github.com"},
		{name: "another repository", prepare: setOrigin("https://github.com/forker/widget.git"), protocol: "https", host: "github.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			mgr, ws, _ := gitCredentialFixture(t, tt.change)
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
	require := require.New(t)
	assert := assert.New(t)
	mgr, ws, base := gitCredentialFixture(t, nil)
	const key = "credential.https://github.com/acme/widget.git.helper"
	runWorkspaceTestGit(t, base, "config", "extensions.worktreeConfig", "true")
	runWorkspaceTestGit(t, ws.WorktreePath, "config", "--worktree", key, "cache")

	for range 2 {
		require.NoError(mgr.PrepareAgentLaunchContext(t.Context(), PrepareAgentLaunchContextOptions{WorkspaceID: ws.ID}))
	}

	assert.Equal(
		"cache\n!/opt/kenn-forge git-credential --workspace ws-git-credential --config /etc/forge.toml\n",
		string(runWorkspaceTestGit(t, ws.WorktreePath, "config", "--worktree", "--get-all", key)),
	)
	_, err := ValidateWorktreeBasePath(t.Context(), base, "github", "github.com", "acme", "widget", false)
	require.NoError(err)
}

func TestAgentLaunchLeavesForkWorkspaceGitSettingsAlone(t *testing.T) {
	fork := "https://github.com/forker/widget.git"
	mgr, ws, _ := gitCredentialFixture(t, func(ws *db.Workspace) { ws.MRHeadRepo = &fork })

	require.NoError(t, mgr.PrepareAgentLaunchContext(t.Context(), PrepareAgentLaunchContextOptions{WorkspaceID: ws.ID}))

	assert.NotContains(t, string(runWorkspaceTestGit(t, ws.WorktreePath, "config", "--list")), "git-credential")
}
