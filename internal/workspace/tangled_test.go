package workspace

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
)

func TestTangledWorkspaceStartsAtSubmittedCommit(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"same_repo", "fork", "unknown"} {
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
				spec := pullLaunchSpecForWorkspace(ws, kind, headRepo)
				spec.Pull.HeadOID = submitted

				_, err := addTestWorktree(newTestManager(t, openTestDB(t), t.TempDir()), t.Context(),
					workspaceGitDir{path: cloneDir, remote: originRemoteName}, ws, workspaceGitFetchOptions{launchSpec: spec})
				require.NoError(err)

				head, err := gitHeadSHA(t.Context(), ws.WorktreePath)
				require.NoError(err)
				assert.Equal(t, submitted, head)
			})
		}
	}
}
