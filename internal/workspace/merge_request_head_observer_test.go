package workspace_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/prmonitor"
	"go.kenn.io/forge/internal/workspace/worktreegit"
)

// runHeadRefPass runs one observer pass and then its reserved fetches, the
// way the workspace handler does, and returns the workspaces whose ref was
// fetched.
func runHeadRefPass(t *testing.T, observer *prmonitor.PushedHeadObserver) []string {
	t.Helper()
	result, err := observer.RunOnce(t.Context())
	require.NoError(t, err)
	var fetched []string
	for _, fetch := range result.HeadRefFetches {
		if observer.FetchHeadRef(t.Context(), fetch) {
			fetched = append(fetched, fetch.WorkspaceID)
		}
	}
	return fetched
}

// A fork PR workspace counts commits against its fetched pull ref. Pushing to
// the fork never moves that ref, so without a refresh the pushed commits read
// as unpushed, and a push by someone else never shows the workspace as behind.
func TestPushedHeadObserverKeepsForkPullRefAtProviderHead(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	f := workspace.NewForkPullRefFixture(t)
	observer := prmonitor.NewPushedHeadObserver(f.DB, f.Manager, prmonitor.Options{LaunchSpecs: f.Manager})

	pushed := f.PushFromWorkspace(t)
	require.Equal(worktreegit.Divergence{Ahead: 1}, f.Divergence(t), "the stale ref reports the push as unpushed")

	f.SetProviderHead(t, pushed)
	assert.Equal([]string{f.Workspace.ID}, runHeadRefPass(t, observer))
	assert.Equal(worktreegit.Divergence{}, f.Divergence(t))

	// Another maintainer pushes to the same PR from their own checkout.
	other := filepath.Join(gitfixture.ScratchDir(t), "other")
	gitfixture.Run(t, gitfixture.ScratchDir(t), "clone", "--branch", f.Branch, f.Fork, other)
	gitfixture.Run(t, other, "config", "user.email", "test@test.com")
	gitfixture.Run(t, other, "config", "user.name", "Test")
	require.NoError(os.WriteFile(filepath.Join(other, "other.txt"), []byte("other\n"), 0o644))
	gitfixture.Run(t, other, "add", ".")
	gitfixture.Run(t, other, "commit", "-m", "other maintainer")
	gitfixture.Run(t, other, "push", "origin", "HEAD:refs/heads/"+f.Branch)
	f.ProviderMovesPullRef(t)
	otherHead := strings.TrimSpace(string(gitfixture.Run(t, other, "rev-parse", "HEAD")))

	f.SetProviderHead(t, otherHead)
	assert.Equal([]string{f.Workspace.ID}, runHeadRefPass(t, observer))
	assert.Equal(worktreegit.Divergence{Behind: 1}, f.Divergence(t))
}
