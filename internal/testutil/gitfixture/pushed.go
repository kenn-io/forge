package gitfixture

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// CommitFile commits a new file called name and returns the commit.
func CommitFile(t *testing.T, worktree, name string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(worktree, name), []byte(name+"\n"), 0o644))
	Run(t, worktree, "add", ".")
	Run(t, worktree, "commit", "-m", name)
	return strings.TrimSpace(string(Run(t, worktree, "rev-parse", "HEAD")))
}

// PushedWorktree returns a clone with one pushed commit on main.
func PushedWorktree(t *testing.T) string {
	t.Helper()
	dir := ScratchDir(t)
	CopyPushed(t, dir)
	return filepath.Join(dir, "work")
}

// CopyPushed puts remote.git and work, a clone of it with one pushed
// commit on main, in dir.
func CopyPushed(t *testing.T, dir string) {
	t.Helper()
	Copy(t, dir, "pushed", func(dir string) { BuildPushed(t, dir) })
}

// BuildPushed is CopyPushed without the shared template.
func BuildPushed(t *testing.T, dir string) {
	t.Helper()
	remote, work := filepath.Join(dir, "remote.git"), filepath.Join(dir, "work")
	Run(t, dir, "init", "--bare", "--initial-branch=main", remote)
	Run(t, dir, "clone", remote, work)
	Run(t, work, "config", "user.email", "test@test.com")
	Run(t, work, "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o644))
	Run(t, work, "add", ".")
	Run(t, work, "commit", "-m", "base commit")
	Run(t, work, "push", "origin", "main")
}

// InitRepository creates a repository in dir with one commit on main.
func InitRepository(t *testing.T, dir string) {
	t.Helper()
	Run(t, dir, "init", "--initial-branch=main", ".")
	Run(t, dir, "config", "user.email", "test@example.com")
	Run(t, dir, "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("base\n"), 0o644))
	Run(t, dir, "add", "tracked.txt")
	Run(t, dir, "commit", "-m", "base")
}
