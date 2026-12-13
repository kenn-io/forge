package gitstatustest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/workspace"
)

func TestWorktreeDivergenceCleanInSync(t *testing.T) {
	work := gitfixture.DivergenceWorktree(t)

	div, ok, err := workspace.WorktreeDivergence(t.Context(), work)
	require := require.New(t)
	require.NoError(err)
	require.True(ok)
	assert := assert.New(t)
	assert.Equal(0, div.Ahead)
	assert.Equal(0, div.Behind)
}

func TestWorktreeDivergenceAheadOfRemote(t *testing.T) {
	work := gitfixture.DivergenceWorktree(t)
	require.NoError(t, os.WriteFile(
		filepath.Join(work, "f.txt"), []byte("ahead-1\n"), 0o644,
	))
	gitfixture.Run(t, work, "add", ".")
	gitfixture.Run(t, work, "commit", "-m", "ahead 1")
	require.NoError(t, os.WriteFile(
		filepath.Join(work, "f.txt"), []byte("ahead-2\n"), 0o644,
	))
	gitfixture.Run(t, work, "add", ".")
	gitfixture.Run(t, work, "commit", "-m", "ahead 2")

	div, ok, err := workspace.WorktreeDivergence(t.Context(), work)
	require := require.New(t)
	require.NoError(err)
	require.True(ok)
	assert := assert.New(t)
	assert.Equal(2, div.Ahead)
	assert.Equal(0, div.Behind)
}

func TestWorktreeDivergenceBehindRemote(t *testing.T) {
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)

	// Push an extra commit from a parallel clone so `origin/feature`
	// moves forward without the local `work` clone advancing.
	other := filepath.Join(filepath.Dir(work), "other")
	remote := filepath.Join(filepath.Dir(work), "remote.git")
	gitfixture.Run(t, filepath.Dir(work), "clone", remote, other)
	gitfixture.Run(t, other, "config", "user.email", "o@test.com")
	gitfixture.Run(t, other, "config", "user.name", "Other")
	gitfixture.Run(t, other, "checkout", "-b", "feature", "origin/feature")
	require.NoError(os.WriteFile(
		filepath.Join(other, "f.txt"), []byte("remote-extra\n"), 0o644,
	))
	gitfixture.Run(t, other, "add", ".")
	gitfixture.Run(t, other, "commit", "-m", "remote extra")
	gitfixture.Run(t, other, "push", "origin", "feature")

	gitfixture.Run(t, work, "fetch", "origin")

	div, ok, err := workspace.WorktreeDivergence(t.Context(), work)
	require.NoError(err)
	require.True(ok)
	assert := assert.New(t)
	assert.Equal(0, div.Ahead)
	assert.Equal(1, div.Behind)
}

func TestWorktreeDivergenceWithoutUpstream(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	work := filepath.Join(root, "work")
	gitfixture.Run(t, root, "init", "--initial-branch=main", work)
	gitfixture.Run(t, work, "config", "user.email", "t@test.com")
	gitfixture.Run(t, work, "config", "user.name", "Test")
	require.NoError(os.WriteFile(
		filepath.Join(work, "x.txt"), []byte("x\n"), 0o644,
	))
	gitfixture.Run(t, work, "add", ".")
	gitfixture.Run(t, work, "commit", "-m", "init")

	div, ok, err := workspace.WorktreeDivergence(t.Context(), work)
	require.NoError(err)
	assert.New(t).False(ok, "expected ok=false for branch without upstream")
	assert.New(t).Equal(workspace.Divergence{}, div)
}

func TestWorktreeDivergenceDetachedHead(t *testing.T) {
	work := gitfixture.DivergenceWorktree(t)
	gitfixture.Run(t, work, "checkout", "--detach")

	div, ok, err := workspace.WorktreeDivergence(t.Context(), work)
	require.NoError(t, err)
	assert.False(t, ok, "expected ok=false for detached HEAD")
	assert.Equal(t, workspace.Divergence{}, div)
}

func TestWorktreeDivergenceFromRefCountsBothDirections(t *testing.T) {
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	// A fork PR branch has no upstream; the provider head ref is the only
	// local record of where the PR currently points.
	gitfixture.Run(t, work, "branch", "--unset-upstream")
	gitfixture.Run(t, work, "update-ref", "refs/pull/7/head", "HEAD")
	gitfixture.Run(t, work, "reset", "--hard", "HEAD~1")
	require.NoError(os.WriteFile(
		filepath.Join(work, "local.txt"), []byte("local\n"), 0o644,
	))
	gitfixture.Run(t, work, "add", ".")
	gitfixture.Run(t, work, "commit", "-m", "local only")

	div, ok, err := workspace.WorktreeDivergenceFromRef(
		t.Context(), work, "refs/pull/7/head",
	)
	require.NoError(err)
	require.True(ok)
	assert := assert.New(t)
	assert.Equal(1, div.Ahead)
	assert.Equal(1, div.Behind)
}

func TestWorktreeDivergenceFromRefMissingRef(t *testing.T) {
	work := gitfixture.DivergenceWorktree(t)

	div, ok, err := workspace.WorktreeDivergenceFromRef(
		t.Context(), work, "refs/pull/7/head",
	)
	require.NoError(t, err)
	assert.False(t, ok, "expected ok=false when the head ref was never fetched")
	assert.Equal(t, workspace.Divergence{}, div)
}

func TestCommitsNotInCountsWhatDeletingTheWorkspaceWouldLose(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	work := gitfixture.DivergenceWorktree(t)
	head := revParseTestSHA(t, work, "HEAD")
	manager := &workspace.Manager{}
	ws := &workspace.Workspace{WorktreePath: work, WorkspaceBranch: "feature"}
	count := func(sha string) int {
		t.Helper()
		got, err := manager.CommitsNotIn(t.Context(), ws, sha)
		require.NoError(err)
		return got
	}

	assert.Zero(count(head), "at the pull request head")
	gitfixture.Run(t, work, "checkout", "-b", "behind", "HEAD~1")
	gitfixture.Run(t, work, "branch", "-f", "feature", "HEAD")
	gitfixture.Run(t, work, "checkout", "feature")
	assert.Zero(count(head), "behind the pull request head")

	gitfixture.Run(t, work, "reset", "--hard", head)
	gitfixture.Run(t, work, "commit", "--allow-empty", "-m", "local 1")
	gitfixture.Run(t, work, "commit", "--allow-empty", "-m", "local 2")
	assert.Equal(2, count(head), "after a failed push")

	gitfixture.Run(t, work, "checkout", "-b", "elsewhere", head)
	assert.Equal(2, count(head), "removal branch keeps commits HEAD no longer has")

	_, err := manager.CommitsNotIn(t.Context(), ws, strings.Repeat("0", 40))
	require.Error(err)
}

func TestCommitsNotInSkipsARenamedRecordedBranch(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	work := gitfixture.DivergenceWorktree(t)
	head := revParseTestSHA(t, work, "HEAD")
	manager := &workspace.Manager{}
	ws := &workspace.Workspace{WorktreePath: work, WorkspaceBranch: "feature"}
	gitfixture.Run(t, work, "branch", "-m", "renamed")

	got, err := manager.CommitsNotIn(t.Context(), ws, head)
	require.NoError(err)
	assert.Zero(got, "pushed workspace")

	gitfixture.Run(t, work, "commit", "--allow-empty", "-m", "local 1")
	got, err = manager.CommitsNotIn(t.Context(), ws, head)
	require.NoError(err)
	assert.Equal(1, got, "unpushed commit on HEAD")
}

func TestWorktreeUnpushedSHAsInSync(t *testing.T) {
	work := gitfixture.DivergenceWorktree(t)

	unpushed, ok, err := workspace.WorktreeUnpushedSHAs(t.Context(), work)
	require := require.New(t)
	require.NoError(err)
	require.True(ok)
	assert.New(t).Empty(unpushed)
}

func TestWorktreeUnpushedSHAsAheadOfRemote(t *testing.T) {
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	pushedHead := revParseTestSHA(t, work, "HEAD")

	require.NoError(os.WriteFile(
		filepath.Join(work, "f.txt"), []byte("ahead-1\n"), 0o644,
	))
	gitfixture.Run(t, work, "add", ".")
	gitfixture.Run(t, work, "commit", "-m", "ahead 1")
	first := revParseTestSHA(t, work, "HEAD")

	require.NoError(os.WriteFile(
		filepath.Join(work, "f.txt"), []byte("ahead-2\n"), 0o644,
	))
	gitfixture.Run(t, work, "add", ".")
	gitfixture.Run(t, work, "commit", "-m", "ahead 2")
	second := revParseTestSHA(t, work, "HEAD")

	unpushed, ok, err := workspace.WorktreeUnpushedSHAs(t.Context(), work)
	require.NoError(err)
	require.True(ok)
	assert := assert.New(t)
	assert.Len(unpushed, 2)
	assert.Contains(unpushed, first)
	assert.Contains(unpushed, second)
	assert.NotContains(unpushed, pushedHead,
		"commit already on the upstream must not be reported as unpushed")
}

func TestWorktreeUnpushedSHAsWithoutUpstream(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	work := filepath.Join(root, "work")
	gitfixture.Run(t, root, "init", "--initial-branch=main", work)
	gitfixture.Run(t, work, "config", "user.email", "t@test.com")
	gitfixture.Run(t, work, "config", "user.name", "Test")
	require.NoError(os.WriteFile(
		filepath.Join(work, "x.txt"), []byte("x\n"), 0o644,
	))
	gitfixture.Run(t, work, "add", ".")
	gitfixture.Run(t, work, "commit", "-m", "init")

	unpushed, ok, err := workspace.WorktreeUnpushedSHAs(t.Context(), work)
	require.NoError(err)
	assert.New(t).False(ok, "expected ok=false for branch without upstream")
	assert.New(t).Nil(unpushed)
}

func TestWorktreeUnpushedSHAsDetachedHead(t *testing.T) {
	work := gitfixture.DivergenceWorktree(t)
	gitfixture.Run(t, work, "checkout", "--detach")

	unpushed, ok, err := workspace.WorktreeUnpushedSHAs(t.Context(), work)
	require.NoError(t, err)
	assert.False(t, ok, "expected ok=false for detached HEAD")
	assert.Nil(t, unpushed)
}

func revParseTestSHA(t *testing.T, dir, ref string) string {
	t.Helper()
	return strings.TrimSpace(string(
		gitfixture.Run(t, dir, "rev-parse", ref),
	))
}
