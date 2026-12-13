package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

func TestWorkspaceGitEnvironmentOmitsForgeRoborevKey(t *testing.T) {
	keyName := "KENN_FORGE_ROBOREV_AUTH_KEY"
	if runtime.GOOS == "windows" {
		keyName = strings.ToLower(keyName)
	}
	t.Setenv(keyName, "forge-secret")
	roborevDataDir := t.TempDir()
	t.Setenv("ROBOREV_DATA_DIR", roborevDataDir)

	// The hook installer uses the same environment for the Roborev CLI.
	env := workspaceGitCommand(t.Context(), t.TempDir(), "status").Env
	assert.NotContains(t, strings.Join(env, "\n"), "forge-secret")
	assert.Contains(t, env, "ROBOREV_DATA_DIR="+roborevDataDir)
}

func TestRoborevManagedCloneServerAddress(t *testing.T) {
	tests := []struct {
		endpoint string
		want     string
		wantErr  bool
	}{
		{endpoint: "http://127.0.0.1:7373", want: "127.0.0.1:7373"},
		{endpoint: "http://localhost:7373", want: "localhost:7373"},
		{endpoint: "http://[::1]:7373", want: "[::1]:7373"},
		{endpoint: "https://127.0.0.1:7373", wantErr: true},
		{endpoint: "http://roborev.example:7373", wantErr: true},
		{endpoint: "unix:///tmp/roborev.sock", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.endpoint, func(t *testing.T) {
			got, err := roborevManagedCloneServerAddress(tt.endpoint)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestAllowedRoborevSnapshotDir(t *testing.T) {
	assert := assert.New(t)
	assert.True(roborevSnapshotDirAllowed("reviews", "reviews"))
	assert.True(roborevSnapshotDirAllowed(".roborev", "reviews"))
	assert.False(roborevSnapshotDirAllowed("branch-controlled", "reviews"))
	assert.False(roborevSnapshotDirAllowed("../outside", "reviews"))
	assert.False(roborevSnapshotDirAllowed(".git/reviews", ".git/reviews"))
	assert.False(roborevSnapshotDirAllowed("bad\npath", "bad\npath"))
}

func TestManagedCloneExcludeIsWorktreeScoped(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	source := filepath.Join(root, "source")
	commonDir := filepath.Join(root, "managed.git")
	firstWorktree := filepath.Join(root, "first")
	secondWorktree := filepath.Join(root, "second")
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	userGit := gitsafe.UserConfigRunner(t, userHome, t.TempDir())
	require.NoError(os.WriteFile(
		filepath.Join(root, "global-exclude"),
		[]byte("/editor-cache/\n"), 0o644,
	))
	_, stderr, err := userGit.Run(
		t.Context(), root, nil, "config", "--global", "core.excludesFile", "../global-exclude",
	)
	require.NoError(err, string(stderr))

	runWorkspaceTestGit(t, root, "init", "--initial-branch=main", source)
	runWorkspaceTestGit(t, source, "config", "user.email", "test@example.com")
	runWorkspaceTestGit(t, source, "config", "user.name", "Test")
	runWorkspaceTestGit(t, source, "commit", "--allow-empty", "-m", "initial")
	runWorkspaceTestGit(t, root, "clone", "--bare", source, commonDir)
	runWorkspaceTestGit(t, commonDir, "worktree", "add", "-b", "first", firstWorktree, "main")
	runWorkspaceTestGit(t, commonDir, "worktree", "add", "-b", "second", secondWorktree, "main")
	_, stderr, err = userGit.Run(
		t.Context(), firstWorktree, nil,
		"check-ignore", "--quiet", "--", "editor-cache/settings.json",
	)
	require.NoError(err, string(stderr))

	require.NoError(ensureManagedCloneExclude(t.Context(), commonDir, firstWorktree, "review*data"))
	assert.Equal(
		t, "true", strings.TrimSpace(string(runWorkspaceTestGit(
			t, commonDir, "config", "--local", "--get", "core.bare",
		))),
	)
	assert.Equal(
		t, "false", strings.TrimSpace(string(runWorkspaceTestGit(
			t, firstWorktree, "config", "--worktree", "--get", "core.bare",
		))),
	)
	assert.Equal(
		t, "false", strings.TrimSpace(string(runWorkspaceTestGit(
			t, secondWorktree, "rev-parse", "--is-bare-repository",
		))),
	)
	assertGitIgnored(t, firstWorktree, "review*data/snapshot.json")
	assertGitNotIgnored(t, firstWorktree, "review-public-data/snapshot.json")
	_, stderr, err = userGit.Run(
		t.Context(), firstWorktree, nil,
		"check-ignore", "--quiet", "--", "editor-cache/settings.json",
	)
	require.NoError(err, string(stderr))

	assertGitNotIgnored(t, secondWorktree, "review*data/snapshot.json")

	require.NoError(os.WriteFile(
		filepath.Join(root, "worktree-exclude"),
		[]byte("/workspace-cache/\n"), 0o644,
	))
	_, stderr, err = userGit.Run(
		t.Context(), firstWorktree, nil,
		"config", "--worktree", "core.excludesFile", "../worktree-exclude",
	)
	require.NoError(err, string(stderr))
	require.NoError(ensureManagedCloneExclude(t.Context(), commonDir, firstWorktree, "new-reviews"))
	assertGitNotIgnored(t, firstWorktree, "review*data/snapshot.json")
	assertGitIgnored(t, firstWorktree, "new-reviews/snapshot.json")
	_, stderr, err = userGit.Run(
		t.Context(), firstWorktree, nil,
		"check-ignore", "--quiet", "--", "workspace-cache/settings.json",
	)
	require.NoError(err, string(stderr))

	require.NoError(ensureManagedCloneExclude(t.Context(), commonDir, firstWorktree, "final-reviews"))
	assertGitNotIgnored(t, firstWorktree, "new-reviews/snapshot.json")
	assertGitIgnored(t, firstWorktree, "final-reviews/snapshot.json")
	_, stderr, err = userGit.Run(
		t.Context(), firstWorktree, nil,
		"check-ignore", "--quiet", "--", "workspace-cache/settings.json",
	)
	require.NoError(err, string(stderr))
}

func TestManagedCloneExcludePreservesImplicitGlobalIgnore(t *testing.T) {
	tests := []struct {
		name    string
		useXDG  bool
		setPath func(home, xdg string) string
	}{
		{
			name: "home config",
			setPath: func(home, _ string) string {
				return filepath.Join(home, ".config", "git", "ignore")
			},
		},
		{
			name:   "XDG config",
			useXDG: true,
			setPath: func(_, xdg string) string {
				return filepath.Join(xdg, "git", "ignore")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)
			root := t.TempDir()
			source := filepath.Join(root, "source")
			commonDir := filepath.Join(root, "managed.git")
			worktree := filepath.Join(root, "worktree")
			userHome := t.TempDir()
			xdgHome := ""
			if tt.useXDG {
				xdgHome = t.TempDir()
			}
			t.Setenv("HOME", userHome)
			t.Setenv("XDG_CONFIG_HOME", xdgHome)
			ignorePath := tt.setPath(userHome, xdgHome)
			require.NoError(os.MkdirAll(filepath.Dir(ignorePath), 0o755))
			require.NoError(os.WriteFile(ignorePath, []byte("/editor-cache/\n"), 0o644))

			runWorkspaceTestGit(t, root, "init", "--initial-branch=main", source)
			runWorkspaceTestGit(t, source, "config", "user.email", "test@example.com")
			runWorkspaceTestGit(t, source, "config", "user.name", "Test")
			runWorkspaceTestGit(t, source, "commit", "--allow-empty", "-m", "initial")
			runWorkspaceTestGit(t, root, "clone", "--bare", source, commonDir)
			runWorkspaceTestGit(t, commonDir, "worktree", "add", "-b", "first", worktree, "main")

			userGit := gitsafe.UserConfigRunner(t, userHome, xdgHome)
			_, stderr, err := userGit.Run(
				t.Context(), worktree, nil,
				"check-ignore", "--quiet", "--", "editor-cache/settings.json",
			)
			require.NoError(err, string(stderr))

			require.NoError(ensureManagedCloneExclude(t.Context(), commonDir, worktree, "reviews"))
			_, stderr, err = userGit.Run(
				t.Context(), worktree, nil,
				"check-ignore", "--quiet", "--", "editor-cache/settings.json",
			)
			require.NoError(err, string(stderr))

			require.NoError(ensureManagedCloneExclude(t.Context(), commonDir, worktree, "new-reviews"))
			_, stderr, err = userGit.Run(
				t.Context(), worktree, nil,
				"check-ignore", "--quiet", "--", "editor-cache/settings.json",
			)
			require.NoError(err, string(stderr))
		})
	}
}

func TestValidateManagedCloneHooksDirRejectsExistingEffectiveHooks(t *testing.T) {
	require := require.New(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := t.TempDir()
	source := filepath.Join(root, "source")
	commonDir := filepath.Join(root, "managed.git")
	firstWorktree := filepath.Join(root, "first")
	secondWorktree := filepath.Join(root, "second")
	customHooks := filepath.Join(root, "custom-hooks")
	require.NoError(os.MkdirAll(customHooks, 0o755))
	hookPath := filepath.Join(customHooks, "pre-push")
	hookContent := []byte("#!/bin/sh\n# existing security hook\n")
	require.NoError(os.WriteFile(hookPath, hookContent, 0o755))

	runWorkspaceTestGit(t, root, "init", "--initial-branch=main", source)
	runWorkspaceTestGit(t, source, "config", "user.email", "test@example.com")
	runWorkspaceTestGit(t, source, "config", "user.name", "Test")
	runWorkspaceTestGit(t, source, "commit", "--allow-empty", "-m", "initial")
	runWorkspaceTestGit(t, root, "clone", "--bare", source, commonDir)
	runWorkspaceTestGit(t, commonDir, "worktree", "add", "-b", "first", firstWorktree, "main")
	runWorkspaceTestGit(t, commonDir, "worktree", "add", "-b", "second", secondWorktree, "main")
	runWorkspaceTestGit(t, commonDir, "config", "--local", "core.hooksPath", customHooks)

	err := validateManagedCloneHooksDir(t.Context(), commonDir, firstWorktree)
	require.ErrorContains(err, "existing hooks directory")
	resolved, resolveErr := effectiveHooksDir(t.Context(), secondWorktree)
	require.NoError(resolveErr)
	canonicalCustomHooks, canonicalErr := canonicalFilesystemPath(customHooks)
	require.NoError(canonicalErr)
	assert.Equal(t, canonicalCustomHooks, resolved)
	content, readErr := os.ReadFile(hookPath)
	require.NoError(readErr)
	assert.Equal(t, hookContent, content)
}

func TestRefreshManagedCloneExcludePicksUpALaterGlobalIgnore(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	source := filepath.Join(root, "source")
	commonDir := filepath.Join(root, "managed.git")
	worktree := filepath.Join(root, "worktree")
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("XDG_CONFIG_HOME", "")

	runWorkspaceTestGit(t, root, "init", "--initial-branch=main", source)
	runWorkspaceTestGit(t, source, "config", "user.email", "test@example.com")
	runWorkspaceTestGit(t, source, "config", "user.name", "Test")
	runWorkspaceTestGit(t, source, "commit", "--allow-empty", "-m", "initial")
	runWorkspaceTestGit(t, root, "clone", "--bare", source, commonDir)
	runWorkspaceTestGit(t, commonDir, "worktree", "add", "-b", "first", worktree, "main")
	require.NoError(ensureManagedCloneExclude(t.Context(), commonDir, worktree, "reviews"))

	// The user adds a global rule after the workspace was set up.
	ignorePath := filepath.Join(userHome, ".config", "git", "ignore")
	require.NoError(os.MkdirAll(filepath.Dir(ignorePath), 0o755))
	require.NoError(os.WriteFile(ignorePath, []byte("**/.claude/settings.local.json\n"), 0o644))
	assertGitNotIgnored(t, worktree, ".claude/settings.local.json")

	require.NoError(refreshManagedCloneExclude(t.Context(), worktree))
	assertGitIgnored(t, worktree, ".claude/settings.local.json")
	assertGitIgnored(t, worktree, "reviews/snapshot.json")

	// A second refresh with no change leaves the file as it is.
	require.NoError(refreshManagedCloneExclude(t.Context(), worktree))
	assertGitIgnored(t, worktree, ".claude/settings.local.json")
	assertGitIgnored(t, worktree, "reviews/snapshot.json")
}

func TestRefreshManagedCloneExcludeLeavesAnUnmanagedWorktreeAlone(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	runWorkspaceTestGit(t, root, "init", "--initial-branch=main", "repo")
	repo := filepath.Join(root, "repo")
	userExclude := filepath.Join(root, "user-exclude")
	require.NoError(os.WriteFile(userExclude, []byte("/cache/\n"), 0o644))
	runWorkspaceTestGit(t, repo, "config", "core.excludesFile", userExclude)

	require.NoError(refreshManagedCloneExclude(t.Context(), repo))
	content, err := os.ReadFile(userExclude)
	require.NoError(err)
	assert.Equal(t, "/cache/\n", string(content))
	assertGitIgnored(t, repo, "cache/file")
}

func TestRefreshManagedCloneExcludeSkipsALinkedWorktreeWithoutWorktreeConfig(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	commonDir := filepath.Join(root, "managed.git")
	worktree := filepath.Join(root, "worktree")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")

	runWorkspaceTestGit(t, root, "init", "--initial-branch=main", source)
	runWorkspaceTestGit(t, source, "config", "user.email", "test@example.com")
	runWorkspaceTestGit(t, source, "config", "user.name", "Test")
	runWorkspaceTestGit(t, source, "commit", "--allow-empty", "-m", "initial")
	runWorkspaceTestGit(t, root, "clone", "--bare", source, commonDir)
	runWorkspaceTestGit(t, commonDir, "worktree", "add", "-b", "first", worktree, "main")

	require.NoError(t, refreshManagedCloneExclude(t.Context(), worktree))
}

func TestEnableWorktreeConfigVisitsLinkedWorktreesOnce(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	root := gitfixture.ScratchDir(t)
	source, bare := filepath.Join(root, "source"), filepath.Join(root, "bare.git")
	runWorkspaceTestGit(t, root, "init", "--initial-branch=main", source)
	runWorkspaceTestGit(t, source, "-c", "user.name=Test", "-c", "user.email=test@test.com",
		"commit", "--allow-empty", "-m", "base")
	runWorkspaceTestGit(t, root, "clone", "--bare", source, bare)
	worktrees := []string{filepath.Join(root, "one"), filepath.Join(root, "two")}
	for _, dir := range worktrees {
		runWorkspaceTestGit(t, bare, "worktree", "add", "-b", filepath.Base(dir), dir, "main")
	}

	require.NoError(enableWorktreeConfig(t.Context(), bare))

	for _, dir := range worktrees {
		assert.Equal("false\n", string(runWorkspaceTestGit(t, dir, "config", "--worktree", "core.bare")))
	}

	// A second call leaves the worktrees' settings alone.
	runWorkspaceTestGit(t, worktrees[0], "config", "--worktree", "core.bare", "true")
	require.NoError(enableWorktreeConfig(t.Context(), bare))
	assert.Equal("true\n", string(runWorkspaceTestGit(t, worktrees[0], "config", "--worktree", "core.bare")))
}
