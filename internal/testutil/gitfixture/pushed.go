package gitfixture

import (
	"os"
	"path/filepath"
	"strconv"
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
	require.NoError(t, outsideRepositories(t.Context(), dir))
	Run(t, dir, "init", "--initial-branch=main", ".")
	Run(t, dir, "config", "user.email", "test@example.com")
	Run(t, dir, "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("base\n"), 0o644))
	Run(t, dir, "add", "tracked.txt")
	Run(t, dir, "commit", "-m", "base")
}

// ForkPullRemote returns a bare remote with a pull request from a fork and the
// commit at its head. The remote holds that commit as branch and as the pull ref.
func ForkPullRemote(
	t *testing.T, branch string, prNumber int,
) (remote, pullSHA string) {
	t.Helper()
	dir := ScratchDir(t)
	work := filepath.Join(dir, "work")
	remote = filepath.Join(dir, "remote.git")
	Run(t, dir, "init", "--initial-branch=main", work)
	Run(t, work, "config", "user.email", "test@test.com")
	Run(t, work, "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(
		filepath.Join(work, "base.txt"), []byte("base\n"), 0o644,
	))
	Run(t, work, "add", ".")
	Run(t, work, "commit", "-m", "base commit")
	Run(t, dir, "init", "--bare", "--initial-branch=main", remote)
	Run(t, work, "remote", "add", "origin", remote)
	Run(t, work, "push", "origin", "main")

	originSHA := strings.TrimSpace(string(Run(
		t, work, "rev-parse", "HEAD",
	)))
	require.NoError(t, os.WriteFile(
		filepath.Join(work, "fork.txt"), []byte("fork\n"), 0o644,
	))
	Run(t, work, "add", ".")
	Run(t, work, "commit", "-m", "fork head")
	pullSHA = strings.TrimSpace(string(Run(
		t, work, "rev-parse", "HEAD",
	)))
	require.NotEqual(t, originSHA, pullSHA)
	Run(
		t, work, "push", "origin",
		pullSHA+":refs/heads/"+branch,
		pullSHA+":refs/pull/"+strconv.Itoa(prNumber)+"/head",
	)
	return remote, pullSHA
}
