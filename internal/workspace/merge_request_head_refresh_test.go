package workspace

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	"go.kenn.io/forge/platform"
)

const forkRefreshPRNumber = 245

type ForkPullRefFixture struct {
	DB        *db.DB
	Manager   *Manager
	Workspace *Workspace
	repoID    int64
	remote    string
	Fork      string
	cloneDir  string
	Branch    string
	pullRef   string
	spec      WorkspaceLaunchSpec
}

// newForkPullRefFixture creates a ready workspace for a fork PR in a managed
// clone, with separate bare repositories for the base and the fork.
func NewForkPullRefFixture(t *testing.T) *ForkPullRefFixture {
	t.Helper()
	require := require.New(t)
	d := openTestDB(t)
	cloneBaseDir := gitfixture.ScratchDir(t)
	const (
		host   = "github.com"
		owner  = "acme"
		name   = "widget"
		branch = "fork/thing"
	)
	repoID := reposeed.GitHubRepo(t, d, host, owner, name)
	remote, _ := setupRemoteForForkPRWorktreeTest(t, branch, forkRefreshPRNumber)
	fork := filepath.Join(gitfixture.ScratchDir(t), "fork.git")
	runWorkspaceTestGit(t, gitfixture.ScratchDir(t), "clone", "--bare", remote, fork)
	const forkURL = "https://github.com/contributor/widget.git"
	reposeed.PullRequestFrom(t, d, repoID, forkRefreshPRNumber, branch, forkURL)
	clones := gitclone.New(cloneBaseDir, nil)
	cloneDir, err := clones.ClonePathForContext(
		gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: platform.RepositoryIDKey(reposeed.GitHubRepoID(owner, name))}),
		"github", host, owner, name,
	)
	require.NoError(err)
	require.NoError(os.MkdirAll(filepath.Dir(cloneDir), 0o755))
	runWorkspaceTestGit(t, cloneBaseDir, "clone", "--bare", remote, cloneDir)
	runWorkspaceTestGit(t, cloneDir, "remote", "set-url", "origin", "https://github.com/acme/widget.git")
	for _, url := range []string{"https://github.com/acme/widget.git", "https://github.com/acme/renamed.git"} {
		runWorkspaceTestGit(t, cloneDir, "config", "--add", "url."+remote+".insteadOf", url)
	}
	runWorkspaceTestGit(t, cloneDir, "config", "--add", "url."+fork+".insteadOf", forkURL)
	runWorkspaceTestGit(t, cloneDir, "update-ref", "-d", "refs/heads/"+branch)
	tmuxScript, _ := writeRecorderScript(t)

	mgr := newTestManager(t, d, gitfixture.ScratchDir(t))
	mgr.SetClones(clones)
	mgr.SetTmuxCommand([]string{tmuxScript})
	spec, err := databaseLaunchSpecResolver{db: d}.ResolveWorkspaceLaunchSpec(
		t.Context(), providerplane.WorkspaceLaunchRequest{
			Repository: providerplane.RepositoryRoute{
				Provider: "github", PlatformHost: host, Owner: owner, Name: name,
			},
			ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: forkRefreshPRNumber,
		},
	)
	require.NoError(err)
	spec.Pull.HeadRepoKind = "fork"
	spec.Pull.HeadRepoCloneURL = forkURL
	ws, err := mgr.CreateFromLaunchSpec(t.Context(), spec)
	require.NoError(err)
	require.NoError(mgr.Setup(t.Context(), ws))
	_, hasUpstream, err := worktreegit.UpstreamDivergence(t.Context(), ws.WorktreePath)
	require.NoError(err)
	require.False(hasUpstream, "a fork head must stay untracked")
	runWorkspaceTestGit(t, ws.WorktreePath, "config", "user.email", "test@test.com")
	runWorkspaceTestGit(t, ws.WorktreePath, "config", "user.name", "Test")
	return &ForkPullRefFixture{
		DB: d, Manager: mgr, Workspace: ws, repoID: repoID, remote: remote, Fork: fork,
		cloneDir: cloneDir, Branch: branch, spec: spec,
		pullRef: "refs/pull/" + strconv.Itoa(forkRefreshPRNumber) + "/head",
	}
}

// pushFromWorkspace commits in the workspace and pushes to the fork, then
// moves the base repository's pull ref as the provider would. Nothing in the
// push touches the workspace's local pull ref.
func (f *ForkPullRefFixture) PushFromWorkspace(t *testing.T) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(f.Workspace.WorktreePath, "pushed.txt"), []byte("pushed\n"), 0o644))
	runWorkspaceTestGit(t, f.Workspace.WorktreePath, "add", ".")
	runWorkspaceTestGit(t, f.Workspace.WorktreePath, "commit", "-m", "pushed")
	runWorkspaceTestGit(t, f.Workspace.WorktreePath, "push", f.Fork, "HEAD:refs/heads/"+f.Branch)
	f.ProviderMovesPullRef(t)
	return strings.TrimSpace(string(runWorkspaceTestGit(t, f.Workspace.WorktreePath, "rev-parse", "HEAD")))
}

func (f *ForkPullRefFixture) ProviderMovesPullRef(t *testing.T) {
	t.Helper()
	runWorkspaceTestGit(t, f.remote, "fetch", f.Fork, "+refs/heads/"+f.Branch+":"+f.pullRef)
}

// setProviderHead stands in for the provider sync that records the PR's new head.
func (f *ForkPullRefFixture) SetProviderHead(t *testing.T, sha string) {
	t.Helper()
	mr, err := f.DB.GetMergeRequestByRepoIDAndNumber(t.Context(), f.repoID, forkRefreshPRNumber)
	require.NoError(t, err)
	require.NotNil(t, mr)
	mr.PlatformHeadSHA = sha
	_, err = f.DB.UpsertMergeRequest(t.Context(), mr)
	require.NoError(t, err)
}

func (f *ForkPullRefFixture) Divergence(t *testing.T) worktreegit.Divergence {
	t.Helper()
	div, ok, err := worktreegit.DivergenceFromRef(t.Context(), f.Workspace.WorktreePath, f.pullRef)
	require.NoError(t, err)
	require.True(t, ok)
	return div
}

// A daemon that must authenticate provider Git fails the refresh closed when
// its credential route is gone, rather than fetching anonymously.
func TestRefreshWorkspaceMergeRequestHeadRefRequiresConfiguredCredential(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	f := NewForkPullRefFixture(t)
	f.PushFromWorkspace(t)
	f.Manager.SetRequireProviderCredential(true)

	err := f.Manager.RefreshWorkspaceMergeRequestHeadRef(t.Context(), f.Workspace)

	require.ErrorIs(err, gitclone.ErrCredentialUnavailable)
	require.Equal(worktreegit.Divergence{Ahead: 1}, f.Divergence(t))
}

// A repository rename leaves the managed clone's origin on the old route.
// The refresh must retarget it like workspace reuse does, or every fetch
// fails the origin identity check.
func TestRefreshWorkspaceMergeRequestHeadRefRetargetsRenamedOrigin(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	f := NewForkPullRefFixture(t)
	f.PushFromWorkspace(t)
	const renamedURL = "https://github.com/acme/renamed.git"
	_, err := f.DB.ObserveRepository(t.Context(), db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: f.spec.Repository.Key, Owner: "acme", Name: "renamed",
	})
	require.NoError(err)
	renamed := f.spec
	renamed.Repository.Name = "renamed"
	renamed.Repository.CloneURL = renamedURL
	renamed.IssuedAt = f.spec.IssuedAt.Add(time.Minute)
	renamed.SourceVisibleUntil = renamed.IssuedAt.Add(WorkspaceLaunchSpecVisibilityLease)
	f.Manager.SetLaunchSpecResolver(&staticLaunchSpecResolver{spec: renamed})
	f.Manager.SetNow(func() time.Time { return renamed.IssuedAt })
	ws, err := f.DB.GetWorkspace(t.Context(), f.Workspace.ID)
	require.NoError(err)
	require.NotNil(ws)
	require.Equal("renamed", ws.RepoName)

	require.NoError(f.Manager.RefreshWorkspaceMergeRequestHeadRef(t.Context(), ws))

	assert.Equal(worktreegit.Divergence{}, f.Divergence(t))
	originURLs, err := gitConfigValues(t.Context(), f.cloneDir, "remote.origin.url")
	require.NoError(err)
	assert.Equal([]string{renamedURL}, originURLs)
}
