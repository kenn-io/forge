package localruntime

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	shellquote "github.com/kballard/go-shellquote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/testtmux"
)

func TestClaudeInitialMessageWaitsForTrustWithRealCLI(t *testing.T) {
	if !testtmux.Supported() {
		t.Skip("requires private tmux")
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude unavailable")
	}
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	require := require.New(t)
	dir := t.TempDir()
	// Keep onboarding and authentication out of this check; the workspace is
	// deliberately untrusted. /help runs locally without a model request.
	require.NoError(os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(
		`{"hasCompletedOnboarding":true,"theme":"dark","customApiKeyResponses":{"approved":["test-key"],"rejected":[]}}`,
	), 0o600))
	wrapper := filepath.Join(dir, "claude")
	command := []string{
		"env", "CLAUDE_CONFIG_DIR=" + dir, "ANTHROPIC_API_KEY=test-key",
		"ANTHROPIC_BASE_URL=http://127.0.0.1:1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", claude,
	}
	require.NoError(os.WriteFile(wrapper, []byte("#!/bin/sh\nexec "+shellquote.Join(command...)+" \"$@\"\n"), 0o700))
	tmuxCommand := privateTmuxOwner.Command(t, tmux)
	mgr := NewTmuxRuntimeFixture(t, tmuxCommand).NewAgentManager(tmuxCommand, Options{
		Targets: []LaunchTarget{{
			Key: "reviewer", Kind: LaunchTargetAgent, Available: true,
			Command: []string{
				wrapper, "--dangerously-skip-permissions", "--tools", "", "--strict-mcp-config",
				"--settings", `{"skipDangerousModePermissionPrompt":true}`,
			},
		}, {Key: string(LaunchTargetShell), Kind: LaunchTargetShell, Available: true}},
	})
	info, err := mgr.LaunchWithInitialMessage(t.Context(), "ws-1", dir, "reviewer", "/help", nil)
	require.NoError(err)
	if !info.InitialMessageProvided {
		require.Eventually(func() bool {
			return mgr.SubmitInitialMessage(t.Context(), "ws-1", info.Key, "/help", ACPSender{Kind: ACPSenderUser}) == nil
		}, 10*time.Second, 100*time.Millisecond)
	}
	capture := append(slices.Clone(tmuxCommand[1:]), "capture-pane", "-p", "-S", "-80", "-t", info.TmuxSession)
	require.Eventually(func() bool {
		out, err := exec.CommandContext(t.Context(), tmuxCommand[0], capture...).CombinedOutput()
		return err == nil && strings.Contains(string(out), "Yes, I trust this folder")
	}, 10*time.Second, 100*time.Millisecond, "the initial prompt must leave the trust decision to the user")
	attachment, err := mgr.AttachSession("ws-1", info.Key)
	require.NoError(err)
	defer attachment.Close()
	// Claude's trust input guard remounts the choices after startup and can
	// reject early Enter. Observe a stable selection beyond its 150 ms guard.
	var selectedSince time.Time
	var selectionRequestedAt time.Time
	require.Eventually(func() bool {
		out, err := exec.CommandContext(t.Context(), tmuxCommand[0], capture...).CombinedOutput()
		if err != nil {
			return false
		}
		if strings.Contains(string(out), "❯ Yes, I trust this folder") {
			if selectedSince.IsZero() {
				selectedSince = time.Now()
			}
			return time.Since(selectedSince) >= 300*time.Millisecond
		}
		if !selectedSince.IsZero() {
			selectedSince = time.Time{}
		}
		if time.Since(selectionRequestedAt) >= 300*time.Millisecond &&
			strings.Contains(string(out), "❯ No, exit") {
			if attachment.Write([]byte("\x1b[B")) == nil {
				selectionRequestedAt = time.Now()
			}
		}
		return false
	}, 10*time.Second, 100*time.Millisecond)
	require.NoError(attachment.Write([]byte("\r")))
	require.EventuallyWithT(func(c *assert.CollectT) {
		out, err := exec.CommandContext(t.Context(), tmuxCommand[0], capture...).CombinedOutput()
		assert.NoError(c, err)
		assert.Contains(c, string(out), "For more help:")
	}, 10*time.Second, 100*time.Millisecond, "Claude must run the queued prompt after the trust decision")
}

func seedIsolatedAgyHome(t *testing.T, settings map[string]any) (string, string) {
	t.Helper()
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "antigravity-cli")
	require.NoError(t, os.MkdirAll(filepath.Join(cfgDir, "cache"), 0o700))
	require.NoError(t, os.WriteFile(
		filepath.Join(cfgDir, "cache", "onboarding.json"),
		[]byte(`{"consumerOnboardingComplete":true,"enterpriseOnboardingComplete":false,"onboardingComplete":true}`),
		0o600,
	))
	settingsPath := filepath.Join(cfgDir, "settings.json")
	data, err := json.Marshal(settings)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(settingsPath, data, 0o600))
	return home, settingsPath
}

func offlineAgyTestEnv(home string) map[string]string {
	// Point proxy variables at an unroutable loopback port so agy never
	// reaches the network and the test passes offline.
	return map[string]string{
		"HOME":           home,
		"GEMINI_API_KEY": "test-key",
		"HTTP_PROXY":     "http://127.0.0.1:1",
		"HTTPS_PROXY":    "http://127.0.0.1:1",
		"ALL_PROXY":      "http://127.0.0.1:1",
		"NO_PROXY":       "",
	}
}

func TestAgyInitialMessageWaitsForTrustWithRealCLI(t *testing.T) {
	if !testtmux.Supported() {
		t.Skip("requires private tmux")
	}
	agy, err := exec.LookPath("agy")
	if err != nil {
		t.Skip("agy unavailable")
	}
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	require := require.New(t)
	home, _ := seedIsolatedAgyHome(t, map[string]any{"modelProvider": "gemini"})
	ws, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(err)
	tmuxCommand := privateTmuxOwner.Command(t, tmux)
	mgr := NewTmuxRuntimeFixture(t, tmuxCommand).NewAgentManager(tmuxCommand, Options{
		Targets: []LaunchTarget{{
			Key: "reviewer", Kind: LaunchTargetAgent, Available: true,
			Command: []string{agy},
			Env:     offlineAgyTestEnv(home),
		}, {Key: string(LaunchTargetShell), Kind: LaunchTargetShell, Available: true}},
	})

	const prompt = "review this change"
	info, err := mgr.LaunchWithInitialMessage(t.Context(), "ws-1", ws, "reviewer", prompt, nil)
	require.NoError(err)
	require.True(info.InitialMessageProvided, "agy must pass the opening prompt via CLI flag")

	capture := append(slices.Clone(tmuxCommand[1:]), "capture-pane", "-p", "-S", "-80", "-t", info.TmuxSession)
	require.Eventually(func() bool {
		out, err := exec.CommandContext(t.Context(), tmuxCommand[0], capture...).CombinedOutput()
		text := string(out)
		return err == nil && strings.Contains(text, "Yes, I trust this folder") && !strings.Contains(text, "> "+prompt)
	}, 10*time.Second, 100*time.Millisecond, "the initial prompt must wait behind the trust decision")

	attachment, err := mgr.AttachSession("ws-1", info.Key)
	require.NoError(err)
	defer attachment.Close()
	require.NoError(attachment.Write([]byte("\r")))

	require.EventuallyWithT(func(c *assert.CollectT) {
		out, err := exec.CommandContext(t.Context(), tmuxCommand[0], capture...).CombinedOutput()
		assert.NoError(c, err)
		// agy renders the submitted prompt line immediately in the local TUI
		// before any model response arrives, verifying delivery offline.
		assert.Contains(c, string(out), "> "+prompt)
	}, 10*time.Second, 100*time.Millisecond, "agy must run the queued prompt after the trust decision")
}

func TestAgyReusesSiblingWorkspaceTrustWithRealCLI(t *testing.T) {
	if !testtmux.Supported() {
		t.Skip("requires private tmux")
	}
	agy, err := exec.LookPath("agy")
	if err != nil {
		t.Skip("agy unavailable")
	}
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	require := require.New(t)
	worktreesRoot, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(err)
	deletedSibling := filepath.Join(worktreesRoot, "github", "github.com", "acme", "widget", "pr-1")
	ws := filepath.Join(worktreesRoot, "github", "github.com", "acme", "widget", "pr-2")
	require.NoError(os.MkdirAll(ws, 0o755))

	home, settingsPath := seedIsolatedAgyHome(t, map[string]any{
		"modelProvider":     "gemini",
		"colorScheme":       "tokyo night",
		"trustedWorkspaces": []string{deletedSibling},
	})
	tmuxCommand := privateTmuxOwner.Command(t, tmux)
	mgr := NewTmuxRuntimeFixture(t, tmuxCommand).NewAgentManager(tmuxCommand, Options{
		WorktreeRoots: []string{worktreesRoot},
		Targets: []LaunchTarget{{
			Key: "reviewer", Kind: LaunchTargetAgent, Available: true,
			Command: []string{agy},
			Env:     offlineAgyTestEnv(home),
		}, {Key: string(LaunchTargetShell), Kind: LaunchTargetShell, Available: true}},
	})

	const prompt = "review this change"
	info, err := mgr.LaunchWithInitialMessage(t.Context(), "ws-2", ws, "reviewer", prompt, nil, WithSiblingTrustReuse())
	require.NoError(err)
	require.True(info.InitialMessageProvided)

	capture := append(slices.Clone(tmuxCommand[1:]), "capture-pane", "-p", "-S", "-80", "-t", info.TmuxSession)
	require.EventuallyWithT(func(c *assert.CollectT) {
		out, err := exec.CommandContext(t.Context(), tmuxCommand[0], capture...).CombinedOutput()
		assert.NoError(c, err)
		assert.NotContains(c, string(out), "Do you trust the contents of this project?")
		assert.Contains(c, string(out), "> "+prompt)
	}, 10*time.Second, 100*time.Millisecond, "agy must skip the trust prompt and execute the initial prompt")

	after, err := os.ReadFile(settingsPath)
	require.NoError(err)
	var saved struct {
		ColorScheme       string   `json:"colorScheme"`
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
	}
	require.NoError(json.Unmarshal(after, &saved))
	assert.Equal(t, "tokyo night", saved.ColorScheme)
	assert.Equal(t, []string{deletedSibling}, saved.TrustedWorkspaces, "session trust override must not mutate settings.json")
}
