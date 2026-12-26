package routepolicy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestValidateFilesystemRepoExpandsHomePath(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	home := gitfixture.ScratchDir(t)
	t.Setenv("HOME", home)
	gitfixture.Run(t, home, "init", "--initial-branch=main", "repo")

	out, err := (&Handlers{}).ValidateFilesystemRepo(
		t.Context(), &filesystemValidateRepoInput{Path: "~/repo"},
	)
	require.NoError(err)
	assert.Empty(out.Body.Message)
	assert.True(out.Body.IsValid)
	assert.Equal("repo", filepath.Base(out.Body.RootPath))

	out, err = (&Handlers{}).ValidateFilesystemRepo(
		t.Context(), &filesystemValidateRepoInput{Path: `~\repo`},
	)
	require.NoError(err)
	// Only Windows separates folders with a backslash.
	assert.Equal(runtime.GOOS == "windows", out.Body.IsValid, out.Body.Message)
}

func TestValidateFilesystemRepoQuotedPath(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	repo := gitfixture.ScratchDir(t)
	gitfixture.Run(t, repo, "init", "--initial-branch=main")

	out, err := (&Handlers{}).ValidateFilesystemRepo(
		t.Context(), &filesystemValidateRepoInput{Path: `"` + repo + `"`},
	)
	require.NoError(err)
	// Windows adds the quotes on "Copy as path"; elsewhere they are part of
	// the file name.
	assert.Equal(runtime.GOOS == "windows", out.Body.IsValid, out.Body.Message)

	out, err = (&Handlers{}).ValidateFilesystemRepo(
		t.Context(), &filesystemValidateRepoInput{Path: `""`},
	)
	require.NoError(err)
	assert.False(out.Body.IsValid)
	assert.Equal("Directory not found", out.Body.Message)
}

func TestValidateFilesystemRepoGitUnavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell launcher fixture requires Unix")
	}
	require := require.New(t)
	assert := assert.New(t)
	repo := gitfixture.ScratchDir(t)
	gitfixture.Run(t, repo, "init", "--initial-branch=main")
	bin := t.TempDir()
	launcher := filepath.Join(bin, "git")
	require.NoError(os.WriteFile(launcher, []byte("#!/bin/sh\necho 'xcode-select: note: No developer tools were found' >&2\nexit 1\n"), 0o755))
	originalPath := os.Getenv("PATH")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+originalPath)
	input := &filesystemValidateRepoInput{Path: repo}
	out, err := (&Handlers{}).ValidateFilesystemRepo(t.Context(), input)
	require.NoError(err)
	assert.False(out.Body.IsValid)
	assert.Contains(out.Body.Message, "Git can't run")
	if runtime.GOOS == "darwin" {
		assert.Contains(out.Body.Message, "xcode-select --install")
	} else {
		assert.NotContains(out.Body.Message, "xcode-select --install")
	}
	assert.Contains(out.Body.Message, "restart Forge")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.False(gitUnavailable(ctx, exec.ErrNotFound))

	require.NoError(os.WriteFile(launcher, []byte("#!/missing-git-interpreter\n"), 0o755))
	out, err = (&Handlers{}).ValidateFilesystemRepo(t.Context(), input)
	require.NoError(err)
	assert.Contains(out.Body.Message, "Git can't run")

	interpreter := filepath.Join(bin, "interpreter")
	require.NoError(os.WriteFile(interpreter, []byte("#!/bin/sh\n"), 0o644))
	require.NoError(os.WriteFile(launcher, []byte("#!"+interpreter+"\n"), 0o755))
	out, err = (&Handlers{}).ValidateFilesystemRepo(t.Context(), input)
	require.NoError(err)
	assert.Contains(out.Body.Message, "Git can't run")

	require.NoError(os.Remove(launcher))
	t.Setenv("TMPDIR", filepath.Join(bin, "missing"))
	out, err = (&Handlers{}).ValidateFilesystemRepo(t.Context(), &filesystemValidateRepoInput{Path: bin})
	require.NoError(err)
	assert.Equal("Not a git repository", out.Body.Message)
	t.Setenv("PATH", bin)
	out, err = (&Handlers{}).ValidateFilesystemRepo(t.Context(), input)
	require.NoError(err)
	assert.Contains(out.Body.Message, "Git can't run")
}

func TestValidateFilesystemRepoInaccessibleDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix directory permissions required")
	}
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0))
	t.Cleanup(func() { require.NoError(t, os.Chmod(dir, 0o700)) })
	if f, err := os.Open(dir); err == nil {
		f.Close()
		t.Skip("directory permissions are not enforced")
	}
	out, err := (&Handlers{}).ValidateFilesystemRepo(t.Context(), &filesystemValidateRepoInput{Path: dir})
	require.NoError(t, err)
	assert.False(t, out.Body.IsValid)
	assert.Equal(t, "Not a git repository", out.Body.Message)
}

func TestGitUnavailableMessage(t *testing.T) {
	assert.Contains(t, gitUnavailableMessage("darwin"), "xcode-select --install")
	assert.NotContains(t, gitUnavailableMessage("linux"), "xcode-select --install")
	assert.NotContains(t, gitUnavailableMessage("windows"), "xcode-select --install")
}

func TestGitUnavailableProcessStartResourceError(t *testing.T) {
	err := &os.PathError{Op: "fork/exec", Path: "git", Err: syscall.EAGAIN}
	assert.False(t, gitUnavailable(t.Context(), err))
}
