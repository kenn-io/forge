package localruntime

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestAppendNativeInitialMessage(t *testing.T) {
	t.Parallel()
	const prompt = "--review this PR\nfocus on edge cases"

	tests := []struct {
		name     string
		command  []string
		message  string
		wantCmd  []string
		wantUsed bool
	}{
		{
			name:     "claude passes positional prompt after separator",
			command:  []string{"claude", "--model", "model-a"},
			message:  prompt,
			wantCmd:  []string{"claude", "--model", "model-a", "--", prompt},
			wantUsed: true,
		},
		{
			name:     "agy passes prompt-interactive flag",
			command:  []string{"agy", "--model", "model-a", "--dangerously-skip-permissions"},
			message:  prompt,
			wantCmd:  []string{"agy", "--model", "model-a", "--dangerously-skip-permissions", "--prompt-interactive=" + prompt},
			wantUsed: true,
		},
		{
			name:     "agy via absolute shim path",
			command:  []string{filepath.Join(string(filepath.Separator), "opt", "shims", "agy"), "--model", "model-a"},
			message:  prompt,
			wantCmd:  []string{filepath.Join(string(filepath.Separator), "opt", "shims", "agy"), "--model", "model-a", "--prompt-interactive=" + prompt},
			wantUsed: true,
		},
		{
			name:     "agy windows executable",
			command:  []string{"agy.exe"},
			message:  prompt,
			wantCmd:  []string{"agy.exe", "--prompt-interactive=" + prompt},
			wantUsed: true,
		},
		{
			name:     "agy acp subcommand is not treated as interactive launch",
			command:  []string{"agy", "acp", "--process-per-session"},
			message:  prompt,
			wantCmd:  []string{"agy", "acp", "--process-per-session"},
			wantUsed: false,
		},
		{
			name:     "agy conversations subcommand is not treated as interactive launch",
			command:  []string{"agy", "conversations", "list"},
			message:  prompt,
			wantCmd:  []string{"agy", "conversations", "list"},
			wantUsed: false,
		},
		{
			name:     "agy subcommand after flags is not treated as interactive launch",
			command:  []string{"agy", "--model", "model-a", "--sandbox", "acp"},
			message:  prompt,
			wantCmd:  []string{"agy", "--model", "model-a", "--sandbox", "acp"},
			wantUsed: false,
		},
		{
			name:     "agy command with existing interactive prompt flag is left untouched",
			command:  []string{"agy", "-i", "existing"},
			message:  prompt,
			wantCmd:  []string{"agy", "-i", "existing"},
			wantUsed: false,
		},
		{
			name:     "agy command with print flag is left untouched",
			command:  []string{"agy", "--print", "existing"},
			message:  prompt,
			wantCmd:  []string{"agy", "--print", "existing"},
			wantUsed: false,
		},
		{
			name:     "agy command with argument separator is left untouched",
			command:  []string{"agy", "--", "extra"},
			message:  prompt,
			wantCmd:  []string{"agy", "--", "extra"},
			wantUsed: false,
		},
		{
			name:     "shell wrapper is left untouched",
			command:  []string{"/bin/sh", "-c", `exec agy "$@"`, "agy"},
			message:  prompt,
			wantCmd:  []string{"/bin/sh", "-c", `exec agy "$@"`, "agy"},
			wantUsed: false,
		},
		{
			name:     "relative agy path is rejected",
			command:  []string{"./agy"},
			message:  prompt,
			wantCmd:  []string{"./agy"},
			wantUsed: false,
		},
		{
			name:     "codex uses terminal paste handoff",
			command:  []string{"codex", "--full-auto"},
			message:  prompt,
			wantCmd:  []string{"codex", "--full-auto"},
			wantUsed: false,
		},
		{
			name:     "empty message is a no-op",
			command:  []string{"agy"},
			message:  "",
			wantCmd:  []string{"agy"},
			wantUsed: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, used := appendNativeInitialMessage(tc.command, tc.message)
			assert.Equal(t, tc.wantUsed, used)
			assert.Equal(t, tc.wantCmd, got)
		})
	}
}

func TestReuseAgyWorkspaceTrust(t *testing.T) {
	t.Parallel()

	writeSettings := func(t *testing.T, home string, trusted []string) {
		t.Helper()
		dir := filepath.Join(home, ".gemini", "antigravity-cli")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		data, err := json.Marshal(map[string]any{
			"trustedWorkspaces": trusted,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), data, 0o600))
	}
	homeEnv := func(home string) []string {
		if runtime.GOOS == "windows" {
			return []string{"USERPROFILE=" + home}
		}
		return []string{"HOME=" + home}
	}
	settingsJSONFor := func(t *testing.T, path string) string {
		t.Helper()
		data, err := json.Marshal(struct {
			TrustedWorkspaces []string `json:"trustedWorkspaces"`
		}{TrustedWorkspaces: []string{path}})
		require.NoError(t, err)
		return string(data)
	}

	t.Run("already trusted exact path leaves command unchanged", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		ws := evalSymlinksOrClean(t.TempDir())
		writeSettings(t, home, []string{ws})

		got, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy", "--model", "m"}, homeEnv(home), ws, nil, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy", "--model", "m"}, got)
	})

	t.Run("untrusted workspace leaves command unchanged", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		other := evalSymlinksOrClean(t.TempDir())
		ws := evalSymlinksOrClean(t.TempDir())
		writeSettings(t, home, []string{other})

		got, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy"}, homeEnv(home), ws, nil, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy"}, got)
	})

	t.Run("trusted parent directory never extends trust to child worktrees", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		worktreesRoot := evalSymlinksOrClean(t.TempDir())
		repoDir := filepath.Join(worktreesRoot, "github", "github.com", "acme", "widget")
		ws := filepath.Join(repoDir, "pr-2")
		require.NoError(t, os.MkdirAll(ws, 0o755))
		writeSettings(t, home, []string{worktreesRoot, repoDir})

		gotAllowed, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy", "--model", "m"}, homeEnv(home), ws, []string{worktreesRoot}, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy", "--model", "m"}, gotAllowed)

		gotFork, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy", "--model", "m"}, homeEnv(home), ws, []string{worktreesRoot}, false)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy", "--model", "m"}, gotFork)
	})

	t.Run("deleted sibling worktree in same Forge repo dir reuses trust only when opted in", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		worktreesRoot := evalSymlinksOrClean(t.TempDir())
		deletedSibling := filepath.Join(worktreesRoot, "github", "github.com", "acme", "widget", "pr-1")
		newWS := filepath.Join(worktreesRoot, "github", "github.com", "acme", "widget", "pr-2")
		otherRepoWS := filepath.Join(worktreesRoot, "github", "github.com", "acme", "other", "pr-2")
		require.NoError(t, os.MkdirAll(newWS, 0o755))
		require.NoError(t, os.MkdirAll(otherRepoWS, 0o755))
		writeSettings(t, home, []string{deletedSibling})

		got, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy"}, homeEnv(home), newWS, []string{worktreesRoot}, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy", "--settings", settingsJSONFor(t, newWS)}, got)

		gotFork, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy"}, homeEnv(home), newWS, []string{worktreesRoot}, false)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy"}, gotFork, "fork PR must not inherit sibling trust")

		gotOtherRepo, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy"}, homeEnv(home), otherRepoWS, []string{worktreesRoot}, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy"}, gotOtherRepo, "different repository must not inherit sibling trust")
	})

	t.Run("execution worker repo worktree layout reuses sibling trust without crossing repos", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		workerRoot := evalSymlinksOrClean(t.TempDir())
		deletedSibling := filepath.Join(workerRoot, "acme", "widget", "pr-1")
		newWS := filepath.Join(workerRoot, "acme", "widget", "pr-2")
		shallowSibling := filepath.Join(workerRoot, "acme", "other")
		require.NoError(t, os.MkdirAll(newWS, 0o755))
		require.NoError(t, os.MkdirAll(shallowSibling, 0o755))
		writeSettings(t, home, []string{deletedSibling})

		got, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy"}, homeEnv(home), newWS, []string{workerRoot}, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy", "--settings", settingsJSONFor(t, newWS)}, got)

		// Depth 2 (<root>/<owner>/<repo>) is an owner directory, not a per-repo directory.
		writeSettings(t, home, []string{filepath.Join(workerRoot, "acme", "trusted-repo")})
		gotShallow, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy"}, homeEnv(home), shallowSibling, []string{workerRoot}, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy"}, gotShallow)
	})

	t.Run("live sibling git worktree reuses trust only when opted in", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		repo := gitfixture.NewRepository(t, false)
		sibling := filepath.Join(gitfixture.ScratchDir(t), "sibling-wt")
		gitfixture.Run(t, repo.Dir, "worktree", "add", "-b", "feature", sibling)
		canonBase := evalSymlinksOrClean(repo.Dir)
		canonSibling := evalSymlinksOrClean(sibling)
		writeSettings(t, home, []string{canonBase})

		got, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy"}, homeEnv(home), sibling, nil, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy", "--settings", settingsJSONFor(t, canonSibling)}, got)

		gotFork, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy"}, homeEnv(home), sibling, nil, false)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy"}, gotFork)
	})

	t.Run("merges with existing inline and file --settings flags", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		worktreesRoot := evalSymlinksOrClean(t.TempDir())
		deletedSibling := filepath.Join(worktreesRoot, "acme", "widget", "pr-1")
		ws := filepath.Join(worktreesRoot, "acme", "widget", "pr-2")
		require.NoError(t, os.MkdirAll(ws, 0o755))
		writeSettings(t, home, []string{deletedSibling})

		gotInline, err := reuseAgyWorkspaceTrust(
			t.Context(),
			[]string{"agy", "--settings", `{"verbosity":"low","trustedWorkspaces":["/other"]}`},
			homeEnv(home), ws, []string{worktreesRoot}, true,
		)
		require.NoError(t, err)
		require.Len(t, gotInline, 3)
		var decoded map[string]any
		require.NoError(t, json.Unmarshal([]byte(gotInline[2]), &decoded))
		assert.Equal(t, "low", decoded["verbosity"])
		assert.Equal(t, []any{"/other", ws}, decoded["trustedWorkspaces"])

		settingsFile := filepath.Join(worktreesRoot, "override.json")
		require.NoError(t, os.WriteFile(settingsFile, []byte(`{"colorScheme":"dark"}`), 0o600))
		gotFile, err := reuseAgyWorkspaceTrust(
			t.Context(),
			[]string{"agy", "--settings=" + settingsFile},
			homeEnv(home), ws, []string{worktreesRoot}, true,
		)
		require.NoError(t, err)
		require.Len(t, gotFile, 2)
		const prefix = "--settings="
		require.Contains(t, gotFile[1], prefix)
		var decodedFile map[string]any
		require.NoError(t, json.Unmarshal([]byte(gotFile[1][len(prefix):]), &decodedFile))
		assert.Equal(t, "dark", decodedFile["colorScheme"])
		assert.Equal(t, []any{ws}, decodedFile["trustedWorkspaces"])
	})

	t.Run("malformed existing --settings preserves command and reports error", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		worktreesRoot := evalSymlinksOrClean(t.TempDir())
		deletedSibling := filepath.Join(worktreesRoot, "acme", "widget", "pr-1")
		ws := filepath.Join(worktreesRoot, "acme", "widget", "pr-2")
		require.NoError(t, os.MkdirAll(ws, 0o755))
		writeSettings(t, home, []string{deletedSibling})

		cmd := []string{"agy", "--settings", "{not-json"}
		got, err := reuseAgyWorkspaceTrust(t.Context(), cmd, homeEnv(home), ws, []string{worktreesRoot}, true)
		require.Error(t, err)
		assert.Equal(t, cmd, got)
	})

	t.Run("subcommands are left unchanged", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		worktreesRoot := evalSymlinksOrClean(t.TempDir())
		deletedSibling := filepath.Join(worktreesRoot, "acme", "widget", "pr-1")
		ws := filepath.Join(worktreesRoot, "acme", "widget", "pr-2")
		require.NoError(t, os.MkdirAll(ws, 0o755))
		writeSettings(t, home, []string{deletedSibling})

		for _, cmd := range [][]string{
			{"agy", "acp"},
			{"agy", "conversations", "list"},
			{"agy", "--model", "m", "acp"},
		} {
			got, err := reuseAgyWorkspaceTrust(t.Context(), cmd, homeEnv(home), ws, []string{worktreesRoot}, true)
			require.NoError(t, err)
			assert.Equal(t, cmd, got)
		}
	})

	t.Run("symlinked cwd resolves to canonical path", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation requires privileges on Windows")
		}
		home := t.TempDir()
		root := evalSymlinksOrClean(t.TempDir())
		ws := filepath.Join(root, "real-ws")
		link := filepath.Join(root, "link-ws")
		require.NoError(t, os.MkdirAll(ws, 0o755))
		require.NoError(t, os.Symlink(ws, link))
		writeSettings(t, home, []string{link})

		got, err := reuseAgyWorkspaceTrust(t.Context(), []string{"agy"}, homeEnv(home), link, nil, false)
		require.NoError(t, err)
		assert.Equal(t, []string{"agy", "--settings", settingsJSONFor(t, ws)}, got)
	})
}
