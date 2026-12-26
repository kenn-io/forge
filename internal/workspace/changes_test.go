package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

func TestObserveChanges(t *testing.T) {
	t.Parallel()
	repo := gitfixture.NewRepository(t, false)
	ws := Workspace{Status: "ready", WorktreePath: repo.Dir, GitHeadRef: "other", ExternalWorktree: true}
	manager := new(Manager)
	observe := func() ChangeObservation { return manager.ObserveChanges(t.Context(), &ws) }
	assert := assert.New(t)
	head := gitfixture.SHA(t, repo.Dir, "HEAD")
	clean := observe()
	assert.Equal("main", clean.Branch)
	assert.Equal(head, clean.Head)
	assert.NotEmpty(clean.ObservedAt)
	assert.Equal(new([]string{}), clean.Paths)
	gitfixture.Run(t, repo.Dir, "checkout", "--detach", head)
	require.NoError(t, os.Remove(filepath.Join(repo.Dir, "seed.md")))
	repo.Write(t, ".gitignore", "ignored\n")
	repo.Write(t, "ignored", "excluded")
	repo.Write(t, "staged", "file")
	repo.Stage(t, "staged")
	repo.Write(t, "nested/other file", "other")
	// Force a stat refresh if optional index writes are ever re-enabled.
	stamp := time.Unix(1_600_000_000, 0)
	require.NoError(t, os.Chtimes(filepath.Join(repo.Dir, "staged"), stamp, stamp))

	read := func(path string) []byte {
		t.Helper()
		content, err := os.ReadFile(filepath.Join(repo.Dir, path))
		require.NoError(t, err)
		return content
	}
	lock := filepath.Join(repo.Dir, ".git", "index.lock")
	index := read(".git/index")
	refs := gitfixture.Run(t, repo.Dir, "show-ref")
	require.NoError(t, os.WriteFile(lock, []byte("another writer"), 0o600))
	dirty := observe()
	assert.Empty(dirty.Branch)
	assert.Equal(head, dirty.Head)
	assert.Equal(new([]string{".gitignore", "nested/other file", "seed.md", "staged"}), dirty.Paths)
	assert.Equal("another writer", string(read(".git/index.lock")))
	require.NoError(t, os.Remove(lock))
	assert.Equal(dirty.Paths, observe().Paths)
	assert.NoFileExists(lock)
	assert.Equal(index, read(".git/index"))
	assert.Equal(head, gitfixture.SHA(t, repo.Dir, "HEAD"))
	assert.Equal(refs, gitfixture.Run(t, repo.Dir, "show-ref"))
	assert.Equal("other", string(read("nested/other file")))
	assert.Equal("file", string(read("staged")))
	assert.NoFileExists(filepath.Join(repo.Dir, "seed.md"))

	ws.WorktreePath = filepath.Join(repo.Dir, "nested")
	assert.Nil(observe().Paths)
	assert.Equal("unavailable", observe().Reason)
	ws.WorktreePath = repo.Dir
	ws.Status = "creating"
	assert.Equal("not_ready", observe().Reason)
}

func TestObserveChangesConflictAndRename(t *testing.T) {
	t.Parallel()
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, "both sides", "base\n")
	repo.Write(t, "old name", "a file long enough for Git to call it a rename\n")
	repo.Stage(t, "both sides", "old name")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "base")
	gitfixture.Run(t, repo.Dir, "checkout", "-b", "other")
	repo.Write(t, "both sides", "other\n")
	gitfixture.Run(t, repo.Dir, "commit", "-am", "other")
	gitfixture.Run(t, repo.Dir, "checkout", "main")
	repo.Write(t, "both sides", "main\n")
	gitfixture.Run(t, repo.Dir, "commit", "-am", "main")
	_, err := gitsafe.Runner().Output(t.Context(), repo.Dir, "merge", "other")
	require.Error(t, err)
	gitfixture.Run(t, repo.Dir, "mv", "old name", "new name")
	obs := new(Manager).ObserveChanges(t.Context(), &Workspace{Status: "ready", WorktreePath: repo.Dir, ExternalWorktree: true})
	assert.Equal(t, new([]string{"both sides", "new name", "old name"}), obs.Paths)
}

// Names Git accepts are evidence even when a user could not propose them.
func TestObserveChangesUnusualNames(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow these names")
	}
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, `\start`, "")
	repo.Write(t, "line\nbreak", "")
	obs := new(Manager).ObserveChanges(t.Context(), &Workspace{Status: "ready", WorktreePath: repo.Dir, ExternalWorktree: true})
	assert.Equal(t, new([]string{`\start`, "line\nbreak"}), obs.Paths)
}

func TestObserveChangesBranchWithoutCommits(t *testing.T) {
	t.Parallel()
	repo := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, repo.Dir, "checkout", "--orphan", "fresh")
	obs := new(Manager).ObserveChanges(t.Context(), &Workspace{Status: "ready", WorktreePath: repo.Dir, ExternalWorktree: true})
	assert.Equal(t, "fresh", obs.Branch)
	assert.Empty(t, obs.Head)
	assert.Equal(t, new([]string{"seed.md"}), obs.Paths)
}

func TestObserveChangesReplacementCheckout(t *testing.T) {
	t.Parallel()
	repo := gitfixture.NewRepository(t, false)
	ws := Workspace{ID: "managed", Status: "ready", WorktreePath: filepath.Join(t.TempDir(), "checkout")}
	gitfixture.Run(t, repo.Dir, "worktree", "add", "--detach", ws.WorktreePath, "HEAD")
	require.NoError(t, writeTestWorkspaceIdentity(t, t.Context(), repo.Dir, &ws))
	manager := newTestManager(t, nil, t.TempDir())
	obs := manager.ObserveChanges(t.Context(), &ws)
	require.NotNil(t, obs.Paths)
	require.NoError(t, os.Rename(ws.WorktreePath, ws.WorktreePath+"-original"))
	other := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, other.Dir, "worktree", "add", "--detach", ws.WorktreePath, "HEAD")
	obs = manager.ObserveChanges(t.Context(), &ws)
	assert.Equal(t, "unavailable", obs.Reason)
	assert.Nil(t, obs.Paths)
	assert.Empty(t, obs.Head)
}

func TestObserveChangesNonUTF8Path(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires byte-oriented filenames")
	}
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, "bad\xff", "")
	assertUnavailablePaths(t, repo.Dir)
}

func TestObserveChangesUnreadableDirectory(t *testing.T) {
	t.Parallel()
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, "hidden/file", "untracked")
	dir := filepath.Join(repo.Dir, "hidden")
	require.NoError(t, os.Chmod(dir, 0))
	t.Cleanup(func() { require.NoError(t, os.Chmod(dir, 0o700)) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("filesystem permits reading the directory")
	}
	assertUnavailablePaths(t, repo.Dir)
}

func assertUnavailablePaths(t *testing.T, dir string) {
	t.Helper()
	obs := new(Manager).ObserveChanges(t.Context(), &Workspace{Status: "ready", WorktreePath: dir, ExternalWorktree: true})
	assert.Equal(t, "main", obs.Branch)
	assert.Equal(t, "unavailable", obs.Reason)
	assert.Nil(t, obs.Paths)
}
