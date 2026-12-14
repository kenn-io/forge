package gitlayout

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

func TestMain(m *testing.M) {
	os.Exit(gitsafe.RunIsolatedMain(m))
}

func TestResolveGitDirsLayouts(t *testing.T) {
	repoDir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, repoDir, "init", "--initial-branch=main")
	gitfixture.Run(t, repoDir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "initial")
	wtDir := filepath.Join(gitfixture.ScratchDir(t), "feature")
	gitfixture.Run(t, repoDir, "worktree", "add", wtDir)
	require := require.New(t)
	assert := assert.New(t)

	root, err := Resolve(repoDir)
	require.NoError(err)
	assert.Equal(filepath.Join(repoDir, ".git"), root.GitDir)
	assert.Equal(root.GitDir, root.CommonDir, "a main checkout shares one directory")

	// git records symlink-resolved absolute paths in the worktree pointer
	// files, so compare in resolved space.
	physicalRepo, err := filepath.EvalSymlinks(repoDir)
	require.NoError(err)
	linked, err := Resolve(wtDir)
	require.NoError(err)
	linkedGitDir, err := filepath.EvalSymlinks(linked.GitDir)
	require.NoError(err)
	linkedCommonDir, err := filepath.EvalSymlinks(linked.CommonDir)
	require.NoError(err)
	assert.Equal(
		filepath.Join(physicalRepo, ".git", "worktrees", "feature"),
		linkedGitDir,
	)
	assert.Equal(
		filepath.Join(physicalRepo, ".git"),
		linkedCommonDir,
		"a linked worktree's refs live in the main repository",
	)

	bareDir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, bareDir, "init", "-q", "--bare")
	bare, err := Resolve(bareDir)
	require.NoError(err)
	assert.Equal(bareDir, bare.GitDir)
	assert.Equal(bareDir, bare.CommonDir)

	_, err = Resolve(t.TempDir())
	assert.Error(err, "a plain directory is not a checkout")
}
