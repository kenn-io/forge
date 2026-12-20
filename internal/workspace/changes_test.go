package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestObserveChanges(t *testing.T) {
	repo := gitfixture.NewRepository(t, false)
	ws := Workspace{Status: "ready", WorktreePath: repo.Dir, GitHeadRef: "other", ExternalWorktree: true}
	manager := new(Manager)
	observe := func(base string) ChangeObservation {
		t.Helper()
		result, err := manager.ObserveChanges(t.Context(), ws, base)
		require.NoError(t, err)
		return result
	}
	assert := assert.New(t)
	head := gitfixture.SHA(t, repo.Dir, "HEAD")
	clean := observe(head)
	assert.Equal("main", clean.Branch)
	assert.Equal(head, clean.Head)
	assert.NotEmpty(clean.ObservedAt)
	assert.Equal(new([]string{}), clean.Paths)
	assert.Equal(new([]string{}), clean.CommittedPaths)
	repo.Write(t, "staged", "new")
	repo.Stage(t, "staged")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "add")
	descendant := gitfixture.SHA(t, repo.Dir, "HEAD")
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
	dirty := observe(descendant)
	assert.Empty(dirty.Branch)
	assert.Equal(head, dirty.Head)
	assert.Equal("base_unavailable", dirty.BaseReason)
	assert.Nil(dirty.CommittedPaths)
	assert.Equal(new([]string{".gitignore", "nested/other file", "seed.md", "staged"}), dirty.Paths)
	assert.Equal("another writer", string(read(".git/index.lock")))
	require.NoError(t, os.Remove(lock))
	assert.Equal(dirty.Paths, observe("").Paths)
	assert.NoFileExists(lock)
	assert.Equal(index, read(".git/index"))
	assert.Equal(head, gitfixture.SHA(t, repo.Dir, "HEAD"))
	assert.Equal(refs, gitfixture.Run(t, repo.Dir, "show-ref"))
	assert.Equal("other", string(read("nested/other file")))
	assert.Equal("file", string(read("staged")))
	assert.NoFileExists(filepath.Join(repo.Dir, "seed.md"))

	ws.WorktreePath = filepath.Join(repo.Dir, "nested")
	assert.Nil(observe("").Paths)
	ws.WorktreePath = repo.Dir
	repo.Write(t, ".gitattributes", "* filter=test\n")
	gitfixture.Run(t, repo.Dir, "config", "filter.test.clean", "echo ran > sentinel; cat")
	assert.Equal("unavailable", observe("").Reason)
	assert.NoFileExists(filepath.Join(repo.Dir, "sentinel"))
	ws.Status = "creating"
	assert.Equal("not_ready", observe("").Reason)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := manager.ObserveChanges(ctx, ws, "")
	assert.ErrorIs(err, context.Canceled)
}

func TestObserveChangesNames(t *testing.T) {
	prefix := "# branch.oid " + strings.Repeat("a", 40) + "\x00# branch.head main\x00"
	obs, ok := parseChangeStatus(prefix + "? \tname\n\x00")
	require.True(t, ok)
	assert.Equal(t, new([]string{"\tname\n"}), obs.Paths)
	for _, record := range []string{"? \xff\x00", "? partial", "? ../outside\x00", "1 broken\x00", "2 unknown\x00"} {
		_, ok := parseChangeStatus(prefix + record)
		assert.False(t, ok)
	}
}

func TestObserveChangesLiteralDetached(t *testing.T) {
	repo := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, repo.Dir, "checkout", "-b", "(detached)")
	obs, err := new(Manager).ObserveChanges(t.Context(), Workspace{Status: "ready", WorktreePath: repo.Dir, ExternalWorktree: true}, "")
	require.NoError(t, err)
	assert.Equal(t, "(detached)", obs.Branch)
}

func TestObserveChangesReplacementCheckout(t *testing.T) {
	repo := gitfixture.NewRepository(t, false)
	ws := Workspace{ID: "managed", Status: "ready", WorktreePath: filepath.Join(t.TempDir(), "checkout")}
	gitfixture.Run(t, repo.Dir, "worktree", "add", "--detach", ws.WorktreePath, "HEAD")
	require.NoError(t, writeTestWorkspaceIdentity(t, t.Context(), repo.Dir, &ws))
	manager := newTestManager(t, nil, t.TempDir())
	obs, err := manager.ObserveChanges(t.Context(), ws, "")
	require.NoError(t, err)
	require.NotNil(t, obs.Paths)
	require.NoError(t, os.Rename(ws.WorktreePath, ws.WorktreePath+"-original"))
	other := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, other.Dir, "worktree", "add", "--detach", ws.WorktreePath, "HEAD")
	obs, err = manager.ObserveChanges(t.Context(), ws, "")
	require.NoError(t, err)
	assert.Equal(t, "unavailable", obs.Reason)
	assert.Nil(t, obs.Paths)
	assert.Empty(t, obs.Head)
}

func TestObserveChangesUnreadableDirectory(t *testing.T) {
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, "hidden/file", "untracked")
	dir := filepath.Join(repo.Dir, "hidden")
	require.NoError(t, os.Chmod(dir, 0))
	t.Cleanup(func() { require.NoError(t, os.Chmod(dir, 0o700)) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("filesystem permits reading the directory")
	}
	obs, err := new(Manager).ObserveChanges(t.Context(), Workspace{Status: "ready", WorktreePath: repo.Dir, ExternalWorktree: true}, "")
	require.NoError(t, err)
	assert.Equal(t, "unavailable", obs.Reason)
	assert.Nil(t, obs.Paths)
}

func TestObserveChangesExternalReplacement(t *testing.T) {
	manager, database, ws, root := externalWorkspaceFixture(t)
	ctx := t.Context()
	require.NoError(t, manager.Setup(ctx, ws))
	spec, err := database.GetWorkspaceLaunchSpec(ctx, ws.ID)
	require.NoError(t, err)
	require.NotNil(t, spec)
	require.NotNil(t, spec.Pull)
	spec.Pull.HeadOID = gitfixture.SHA(t, root, "HEAD")
	_, err = database.PutRefreshedWorkspaceLaunchSpec(ctx, ws.ID, *spec)
	require.NoError(t, err)
	commitInWorktree(t, root, "next.txt")
	gitfixture.Run(t, root, "checkout", "--detach")
	obs, err := manager.ObserveChanges(ctx, *ws, "")
	require.NoError(t, err)
	require.NotNil(t, obs.Paths)
	assert.Equal(t, gitfixture.SHA(t, root, "HEAD"), obs.Head)

	require.NoError(t, os.Rename(root, filepath.Join(t.TempDir(), "original")))
	other := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, other.Dir, "worktree", "add", "--detach", root, "HEAD")
	obs, err = manager.ObserveChanges(ctx, *ws, "")
	require.NoError(t, err)
	assert.Equal(t, "unavailable", obs.Reason)
	assert.Nil(t, obs.Paths)
}
