package workspace

import (
	"os"
	"path/filepath"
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
	"go.kenn.io/forge/platform"
)

func TestTangledWorkspaceStartsAtSubmittedCommit(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"same_repo", "fork", "unknown", "no source"} {
		for _, branchGone := range []bool{false, true} {
			name := kind + " branch moved"
			if branchGone {
				name = kind + " branch deleted"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				require := require.New(t)
				cloneDir := setupBareCloneForWorkspaceGitTest(t)
				git := func(args ...string) string {
					return strings.TrimSpace(string(runWorkspaceTestGit(t, cloneDir, args...)))
				}
				const branch = "gears"
				tree := git("rev-parse", "main^{tree}")
				submitted := git("commit-tree", tree, "-p", "main", "-m", "submitted")
				later := git("commit-tree", tree, "-p", submitted, "-m", "not submitted")
				remote := git("remote", "get-url", "origin")
				// A knot keeps submitted heads outside every advertised ref.
				git("push", "origin", submitted+":refs/hidden/7")
				runWorkspaceTestGit(t, remote, "config", "transfer.hideRefs", "refs/hidden")
				runWorkspaceTestGit(t, remote, "config", "uploadpack.allowAnySHA1InWant", "true")
				if !branchGone {
					git("push", "origin", later+":refs/heads/"+branch)
					git("update-ref", "refs/remotes/origin/"+branch, later)
				}

				ws := &Workspace{
					ID: "ws-tangled", Platform: "tangled", PlatformHost: "tangled.org",
					RepoOwner: "owner.example", RepoName: "widgets",
					ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 7, GitHeadRef: branch,
					WorkspaceBranch: workspaceBranchUnknown, WorktreePath: filepath.Join(t.TempDir(), "worktree"),
					TmuxSession: "ws-tangled", Status: "creating",
				}
				headRepo := ""
				if kind == "fork" {
					headRepo = "https://tangled.org/contributor.example/widgets"
				}
				if kind != "same_repo" {
					ws.MRHeadRepo = &headRepo
				}
				if kind == "no source" {
					ws.GitHeadRef = PullWorkspaceBranch(7, "")
				}
				spec := &WorkspaceLaunchSpec{Pull: &WorkspaceLaunchPull{
					HeadBranch: branch, HeadRepoKind: kind, HeadRepoCloneURL: headRepo, HeadOID: submitted,
				}}

				_, err := addTestWorktree(newTestManager(t, openTestDB(t), t.TempDir()), t.Context(),
					workspaceGitDir{path: cloneDir, remote: originRemoteName}, ws, workspaceGitFetchOptions{launchSpec: spec})
				require.NoError(err)

				worktreeGit := func(args ...string) string {
					return strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, args...)))
				}
				assert.Equal(t, submitted, worktreeGit("rev-parse", "HEAD"))
				checkedOut := worktreeGit("branch", "--show-current")
				if kind == "no source" {
					require.Equal("kenn-forge/pr-7", checkedOut)
				}
				require.Empty(worktreeGit("config", "--default", "", "--get", "branch."+checkedOut+".remote"),
					"the source branch can hold commits that were never submitted, so it must not be the upstream")
			})
		}
	}
}

func TestTangledHeadRefreshFetchesTheCurrentRound(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	const host, owner, name, branch = "tangled.org", "owner.example", "widgets", "gears"
	d := openTestDB(t)
	key, err := platform.ParseRepositoryDID("did:plc:repowidgets")
	require.NoError(err)
	repoID, err := reposeed.Seed(t.Context(), d, db.RepoIdentity{Platform: "tangled", PlatformHost: host, Key: key, Owner: owner, Name: name})
	require.NoError(err)
	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	_, err = d.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 7, Number: 7, Title: "Add gears", Author: "contributor.example", State: "open",
		HeadBranch: branch, PlatformHeadSHA: strings.Repeat("a", 40), BaseBranch: "main", HeadRepoCloneURL: "https://tangled.org/contributor.example/widgets",
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)

	seedClone := setupBareCloneForWorkspaceGitTest(t)
	git := func(dir string, args ...string) string {
		return strings.TrimSpace(string(runWorkspaceTestGit(t, dir, args...)))
	}
	remote := git(seedClone, "remote", "get-url", "origin")
	tree := git(seedClone, "rev-parse", "main^{tree}")
	first := git(seedClone, "commit-tree", tree, "-p", "main", "-m", "round one")
	second := git(seedClone, "commit-tree", tree, "-p", first, "-m", "round two")
	git(seedClone, "push", "origin", second+":refs/hidden/7")
	git(remote, "config", "transfer.hideRefs", "refs/hidden")
	git(remote, "config", "uploadpack.allowAnySHA1InWant", "true")

	cloneBase := gitfixture.ScratchDir(t)
	clones := gitclone.New(cloneBase, nil)
	cloneDir, err := clones.ClonePathForContext(
		gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: key}), "tangled", host, owner, name)
	require.NoError(err)
	require.NoError(os.MkdirAll(filepath.Dir(cloneDir), 0o755))
	git(cloneBase, "clone", "--bare", remote, cloneDir)
	mgr := newTestManager(t, d, gitfixture.ScratchDir(t))
	mgr.SetClones(clones)
	tmuxScript, _ := writeRecorderScript(t)
	mgr.SetTmuxCommand([]string{tmuxScript})

	spec, err := databaseLaunchSpecResolver{db: d}.ResolveWorkspaceLaunchSpec(t.Context(), providerplane.WorkspaceLaunchRequest{
		Repository: providerplane.RepositoryRoute{Provider: "tangled", PlatformHost: host, Owner: owner, Name: name},
		ItemType:   db.WorkspaceItemTypePullRequest, ItemNumber: 7,
	})
	require.NoError(err)
	spec.Pull.HeadOID = first
	git(cloneDir, "remote", "set-url", "origin", spec.Repository.CloneURL)
	git(cloneDir, "config", "url."+remote+".insteadOf", spec.Repository.CloneURL)
	ws, err := mgr.CreateFromLaunchSpec(t.Context(), spec)
	require.NoError(err)
	require.NoError(mgr.Setup(t.Context(), ws))
	require.Equal(first, git(ws.WorktreePath, "rev-parse", "HEAD"))

	require.NoError(mgr.RefreshWorkspaceMergeRequestHeadRef(t.Context(), ws, second))

	require.Equal(second, git(ws.WorktreePath, "rev-parse", workspaceMergeRequestHeadRef(ws)))
	require.Equal(first, git(ws.WorktreePath, "rev-parse", "HEAD"), "a refresh must not move the checkout")
}
