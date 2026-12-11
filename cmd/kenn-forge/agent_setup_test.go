package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/kit/agentsetup"
)

func setupAgentTest(t *testing.T, dataDir string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("KENN_FORGE_HOME", filepath.Join(home, "forge"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	t.Setenv("PATH", filepath.Join(home, "bin"))
	t.Setenv("KENN_FORGE_API_TOKEN", "")
	require.NoError(t, os.MkdirAll(filepath.Dir(config.DefaultConfigPath()), 0o700))
	require.NoError(t, os.WriteFile(config.DefaultConfigPath(), []byte("data_dir = '"+dataDir+"'\n"), 0o600))
	return home
}

func TestAgentSetupInactiveMCP(t *testing.T) {
	setupAgentTest(t, "/tmp/forge-test-data")
	var out bytes.Buffer
	cmd := newAgentCommand(func(context.Context, string, time.Duration) (mcpQuickstartInfo, error) {
		info := daemonMCPQuickstart(mcpSettingsInfo{Enabled: true}, "")
		info.pid = 123
		return info, nil
	}, &recordingDaemonRunner{})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"setup", "--agent", "claude", "--check"})
	require.ErrorIs(t, cmd.ExecuteContext(t.Context()), agentsetup.ErrNotReady)
	assert.Contains(t, out.String(), "Forge MCP is on in settings but isn't active in the running daemon")
	assert.Contains(t, out.String(), "Restart the Forge daemon")
}

func TestAgentSetupStoppedPrint(t *testing.T) {
	setupAgentTest(t, "/tmp/forge-test-data")
	cmd := newAgentCommand(func(_ context.Context, path string, _ time.Duration) (mcpQuickstartInfo, error) {
		return stoppedMCPQuickstart(true, path), nil
	}, &recordingDaemonRunner{})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"setup", "--agent", "claude", "--print"})
	err := cmd.ExecuteContext(t.Context())
	require.ErrorContains(t, err, "Forge daemon isn't running")
	require.ErrorContains(t, err, "kenn-forge daemon start")
}

func TestAgentSetupRelativeDataDir(t *testing.T) {
	home := setupAgentTest(t, "relative")
	info := daemonMCPQuickstart(mcpSettingsInfo{Enabled: true, ActiveURL: "http://127.0.0.1:8091/mcp"}, "")
	info.pid = 123
	loader := func(context.Context, string, time.Duration) (mcpQuickstartInfo, error) { return info, nil }
	var out bytes.Buffer
	cmd := newAgentCommand(loader, &recordingDaemonRunner{})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"setup", "--agent", "codex", "--json"})
	require.ErrorIs(t, cmd.ExecuteContext(t.Context()), agentsetup.ErrNotReady)
	var report agentsetup.Report
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	require.Len(t, report.Rows, 2)
	assert.Equal(t, agentsetup.StateFailed, report.Rows[0].State)
	assert.Contains(t, report.Rows[0].Reason, "absolute data_dir")
	assert.Equal(t, "Check the Forge data directory and config, then retry.", report.Rows[0].NextStep)
	data, err := os.ReadFile(filepath.Join(home, "codex", "config.toml"))
	require.NoError(t, err)
	assert.Contains(t, string(data), info.Endpoint)
}

func TestAgentSetupMalformedConfig(t *testing.T) {
	setupAgentTest(t, "/tmp/forge-test-data")
	require.NoError(t, os.WriteFile(config.DefaultConfigPath(), []byte("[invalid\n"), 0o600))
	var out bytes.Buffer
	cmd := newAgentCommand(loadMCPQuickstart, &recordingDaemonRunner{})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"setup", "--agent", "codex", "--json"})
	require.ErrorIs(t, cmd.ExecuteContext(t.Context()), agentsetup.ErrNotReady)
	var report agentsetup.Report
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	require.Len(t, report.Rows, 2)
	assert.Contains(t, report.Rows[1].Reason, "load config")
	assert.Contains(t, report.Rows[1].NextStep, "config")
	assert.NotContains(t, report.Rows[1].NextStep, "mcp quickstart")
}

func TestAgentSetupSelectedConfig(t *testing.T) {
	home := setupAgentTest(t, "/tmp/forge-test-data")
	path := filepath.Join(home, "custom config.toml")
	require.NoError(t, os.WriteFile(path, []byte("data_dir = '/tmp/custom-data'\n"), 0o600))
	var out bytes.Buffer
	cmd := newAgentCommand(func(_ context.Context, got string, _ time.Duration) (mcpQuickstartInfo, error) {
		assert.Equal(t, path, got)
		return stoppedMCPQuickstart(true, got), nil
	}, &recordingDaemonRunner{})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"setup", "--agent", "claude", "--config", path})
	require.ErrorIs(t, cmd.ExecuteContext(t.Context()), agentsetup.ErrNotReady)
	data, err := os.ReadFile(filepath.Join(home, "claude", "settings.json"))
	require.NoError(t, err)
	assert.Contains(t, string(data), path)
	assert.Contains(t, out.String(), "then run `kenn-forge agent setup --config '"+path+"' --agent claude`")
}

func TestAgentSetupMCPTokenSettings(t *testing.T) {
	for _, tc := range []struct {
		name      string
		auth      bool
		token     string
		wantToken string
	}{
		{name: "auth on", auth: true, wantToken: "KENN_FORGE_API_TOKEN"},
		{name: "auth off removes Forge token", token: "KENN_FORGE_API_TOKEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := setupAgentTest(t, "/tmp/forge-test-data")
			path := filepath.Join(home, "claude", ".claude.json")
			contents := `{"mcpServers":{"kenn-forge":{"type":"http","url":"http://127.0.0.1:8091/mcp"`
			if tc.token != "" {
				contents += `,"headers":{"Authorization":"Bearer ${` + tc.token + `}"}`
			}
			contents += `}}}`
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
			info := daemonMCPQuickstart(mcpSettingsInfo{Enabled: true, ActiveURL: "http://127.0.0.1:8091/mcp", ActiveRequiresAuth: tc.auth}, "/tmp/token")
			item := forgeSetupMCP("claude", info, nil, "kenn-forge agent setup")
			require.NoError(t, item.Install(t.Context()))
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var document map[string]any
			require.NoError(t, json.Unmarshal(data, &document))
			server := document["mcpServers"].(map[string]any)["kenn-forge"].(map[string]any)
			headers, _ := server["headers"].(map[string]any)
			if tc.wantToken == "" {
				assert.NotContains(t, headers, "Authorization")
			} else {
				assert.Equal(t, "Bearer ${"+tc.wantToken+"}", headers["Authorization"])
			}
		})
	}
}

func TestAgentSetupAuthGuidance(t *testing.T) {
	setupAgentTest(t, "/tmp/forge-test-data")
	info := daemonMCPQuickstart(mcpSettingsInfo{Enabled: true, ActiveURL: "http://127.0.0.1:8091/mcp", ActiveRequiresAuth: true}, "/tmp/token")
	info.pid = 123
	var out bytes.Buffer
	cmd := newAgentCommand(func(context.Context, string, time.Duration) (mcpQuickstartInfo, error) { return info, nil }, &recordingDaemonRunner{})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"setup", "--agent", "codex", "--print"})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	assert.Contains(t, out.String(), "export KENN_FORGE_API_TOKEN=\"$(cat /tmp/token)\"")
	out.Reset()
	cmd = newAgentCommand(func(context.Context, string, time.Duration) (mcpQuickstartInfo, error) { return info, nil }, &recordingDaemonRunner{})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"setup", "--agent", "codex", "--check", "--json"})
	require.ErrorIs(t, cmd.ExecuteContext(t.Context()), agentsetup.ErrNotReady)
	var report agentsetup.Report
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	require.Len(t, report.Rows, 2)
	assert.Contains(t, report.Rows[1].NextStep, "export KENN_FORGE_API_TOKEN from /tmp/token")
}

func TestAgentSetupPowerShellTokenPath(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh is not installed")
	}
	t.Setenv(mcpTokenEnvironment, "")
	for _, name := range []string{"token's file", "token[1]"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), name)
			require.NoError(t, os.WriteFile(path, []byte("example-token\n"), 0o600))
			info := daemonMCPQuickstart(mcpSettingsInfo{Enabled: true, ActiveURL: "http://127.0.0.1:8091/mcp", ActiveRequiresAuth: true}, path)
			item := forgeSetupMCP("codex", info, nil, "kenn-forge agent setup")
			commands, err := item.Commands()
			require.NoError(t, err)
			line, _, found := strings.Cut(commands.PowerShell, "\n")
			require.True(t, found)
			cmd := procutil.CommandContext(t.Context(), pwsh, "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference = 'Stop'\n"+line+"\n[Console]::Write($env:KENN_FORGE_API_TOKEN)")
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			assert.Equal(t, "example-token", string(out))
		})
	}
}

func TestAgentSetupWithoutConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KENN_FORGE_HOME", filepath.Join(home, "forge"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	t.Setenv("KENN_FORGE_DATA_DIR", "")
	require.NoError(t, os.Unsetenv("KENN_FORGE_DATA_DIR"))
	var out bytes.Buffer
	cmd := newAgentCommand(loadMCPQuickstart, &recordingDaemonRunner{})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"setup", "--agent", "claude", "--check", "--json"})
	require.ErrorIs(t, cmd.ExecuteContext(t.Context()), agentsetup.ErrNotReady)
	var report agentsetup.Report
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	require.Len(t, report.Rows, 2)
	assert.Equal(t, agentsetup.StateMissing, report.Rows[0].State)
	entries, err := os.ReadDir(home)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestAgentSetupForeignHooks(t *testing.T) {
	home := setupAgentTest(t, filepath.Join(t.TempDir(), "data"))
	path := filepath.Join(home, "claude", "settings.json")
	fixture := []byte(`{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"/other/forge agent-hook run --source kenn-forge-agent-activity # skillshare:forge"}]}]}}`)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, fixture, 0o600))
	var out bytes.Buffer
	cmd := newAgentCommand(func(_ context.Context, path string, _ time.Duration) (mcpQuickstartInfo, error) {
		return stoppedMCPQuickstart(true, path), nil
	}, &recordingDaemonRunner{})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"setup", "--agent", "claude", "--json", "--replace"})
	_ = cmd.ExecuteContext(t.Context()) // MCP is stopped; check the hook row independently.
	var report agentsetup.Report
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	require.Len(t, report.Rows, 2)
	assert.Equal(t, agentsetup.StateOK, report.Rows[0].State)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "/other/forge")
}

// startingDaemonRunner stands in for a daemon start and runs onStart to leave
// behind what a real one would.
type startingDaemonRunner struct {
	recordingDaemonRunner
	starts  int
	onStart func(configPath string) error
}

func (r *startingDaemonRunner) Start(_ context.Context, configPath string, stdout io.Writer) error {
	r.starts++
	if _, err := fmt.Fprintln(stdout, "kenn-forge running"); err != nil {
		return err
	}
	return r.onStart(configPath)
}

const agentSetupTestMCPURL = "http://127.0.0.1:8091/mcp"

// serveAgentSetupDaemon makes loadMCPQuickstart find a running daemon that
// uses dataDir and publishes active MCP settings.
func serveAgentSetupDaemon(t *testing.T, dataDir string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"mcp":{"enabled":true,"active_url":"`+agentSetupTestMCPURL+`"}}`)
	}))
	t.Cleanup(server.Close)
	require.NoError(t, os.MkdirAll(dataDir, 0o700))
	lock, err := runtimelock.Acquire(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, lock.Release()) })
	require.NoError(t, lock.WriteMetadata(runtimelock.Metadata{
		PID: os.Getpid(), ListenAddr: server.Listener.Addr().String(),
	}))
}

func assertAgentSetupConnected(t *testing.T, home, dataDir string) {
	t.Helper()
	claude, err := os.ReadFile(filepath.Join(home, "claude", ".claude.json"))
	require.NoError(t, err)
	assert.Contains(t, string(claude), agentSetupTestMCPURL)
	codex, err := os.ReadFile(filepath.Join(home, "codex", "config.toml"))
	require.NoError(t, err)
	assert.Contains(t, string(codex), agentSetupTestMCPURL)
	for _, path := range []string{filepath.Join(home, "claude", "settings.json"), filepath.Join(home, "codex", "hooks.json")} {
		hooks, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(hooks), dataDir)
	}
}

func TestAgentSetupStartsStoppedDaemon(t *testing.T) {
	home := setupAgentTest(t, filepath.Join(t.TempDir(), "before"))
	dataDir := filepath.Join(t.TempDir(), "after")
	runner := &startingDaemonRunner{onStart: func(configPath string) error {
		if err := os.WriteFile(configPath, []byte("data_dir = '"+dataDir+"'\n"), 0o600); err != nil {
			return err
		}
		serveAgentSetupDaemon(t, dataDir)
		return nil
	}}
	var out, errOut bytes.Buffer
	cmd := newAgentCommand(loadMCPQuickstart, runner)
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"setup", "--agent", "claude,codex", "--json"})
	// The agent CLIs are absent from PATH, so only the report's rows matter.
	_ = cmd.ExecuteContext(t.Context())
	assert.Equal(t, 1, runner.starts)
	assert.Contains(t, errOut.String(), "kenn-forge running")
	var report agentsetup.Report
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	require.Len(t, report.Rows, 4)
	assertAgentSetupConnected(t, home, dataDir)
}

func TestAgentSetupDoesNotStartDaemon(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		config  string
		running bool
	}{
		{name: "bad agent name", args: []string{"--agent", "not/valid"}},
		{name: "check", args: []string{"--agent", "claude", "--check"}},
		{name: "print", args: []string{"--agent", "claude", "--print"}},
		{name: "mcp off", args: []string{"--agent", "claude"}, config: "[mcp]\nenabled = false\n"},
		{name: "already running", args: []string{"--agent", "claude"}, running: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := filepath.Join(t.TempDir(), "data")
			setupAgentTest(t, dataDir)
			require.NoError(t, os.WriteFile(config.DefaultConfigPath(), []byte("data_dir = '"+dataDir+"'\n"+tc.config), 0o600))
			if tc.running {
				serveAgentSetupDaemon(t, dataDir)
			}
			runner := &startingDaemonRunner{onStart: func(string) error { return nil }}
			cmd := newAgentCommand(loadMCPQuickstart, runner)
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&bytes.Buffer{})
			cmd.SetArgs(append([]string{"setup"}, tc.args...))
			_ = cmd.ExecuteContext(t.Context())
			assert.Zero(t, runner.starts)
		})
	}
}

// setupLegacyAgentTest writes old settings with MCP off under a temp HOME and
// leaves KENN_FORGE_HOME unset, so the default config path is in play.
func setupLegacyAgentTest(t *testing.T) (home, legacyDataDir string) {
	t.Helper()
	home = setupAgentTest(t, "/tmp/forge-test-data")
	t.Setenv("KENN_FORGE_HOME", "")
	legacyHome := filepath.Join(home, ".config", "middleman")
	legacyDataDir = filepath.Join(home, "legacy-data")
	require.NoError(t, os.MkdirAll(legacyHome, 0o700))
	require.NoError(t, os.MkdirAll(legacyDataDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(legacyHome, "config.toml"),
		[]byte("data_dir = '"+legacyDataDir+"'\n[mcp]\nenabled = false\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(legacyDataDir, "middleman.db"), []byte("old database"), 0o600))
	return home, legacyDataDir
}

func TestAgentSetupLegacyMCPOff(t *testing.T) {
	for _, untouchedDefault := range []bool{false, true} {
		for _, args := range [][]string{nil, {"--check"}} {
			t.Run(fmt.Sprintf("default=%t %v", untouchedDefault, args), func(t *testing.T) {
				home, legacyDataDir := setupLegacyAgentTest(t)
				if untouchedDefault {
					require.NoError(t, config.EnsureDefault(config.DefaultConfigPath()))
				}
				paths := []string{
					filepath.Join(home, ".config", "middleman", "config.toml"),
					filepath.Join(legacyDataDir, "middleman.db"),
					config.DefaultConfigPath(),
				}
				read := func() []string {
					var contents []string
					for _, path := range paths {
						data, err := os.ReadFile(path)
						if !errors.Is(err, os.ErrNotExist) {
							require.NoError(t, err)
						}
						contents = append(contents, string(data))
					}
					return contents
				}
				before := read()
				runner := &startingDaemonRunner{onStart: func(string) error { return nil }}
				var out bytes.Buffer
				cmd := newAgentCommand(loadMCPQuickstart, runner)
				cmd.SetOut(&out)
				cmd.SetArgs(append([]string{"setup", "--agent", "claude,codex", "--json"}, args...))
				require.ErrorIs(t, cmd.ExecuteContext(t.Context()), agentsetup.ErrNotReady)
				assert.Zero(t, runner.starts)
				var report agentsetup.Report
				require.NoError(t, json.Unmarshal(out.Bytes(), &report))
				require.Len(t, report.Rows, 4)
				assert.Equal(t, "Forge MCP is off in settings", report.Rows[1].Reason)
				assert.Contains(t, report.Rows[1].NextStep, "Enable the MCP companion")
				assert.Equal(t, "Forge MCP is off in settings", report.Rows[3].Reason)
				assert.Contains(t, report.Rows[3].NextStep, "Enable the MCP companion")
				assert.Equal(t, before, read())
				if args == nil {
					for _, path := range []string{filepath.Join(home, "claude", "settings.json"), filepath.Join(home, "codex", "hooks.json")} {
						hooks, err := os.ReadFile(path)
						require.NoError(t, err)
						assert.Contains(t, string(hooks), legacyDataDir)
					}
				}
			})
		}
	}
}

// Follows the disabled-MCP next step as printed: a file edit goes into Forge's
// config, and Forge Settings is only reachable once the daemon has started.
func TestAgentSetupLegacyMCPOffGuidanceCanBeFollowed(t *testing.T) {
	for _, untouchedDefault := range []bool{false, true} {
		t.Run(fmt.Sprintf("default=%t", untouchedDefault), func(t *testing.T) {
			_, legacyDataDir := setupLegacyAgentTest(t)
			path := config.DefaultConfigPath()
			// setupAgentTest wrote a config under the temp KENN_FORGE_HOME;
			// the default path now in play must start out missing.
			require.NoFileExists(t, path)
			if untouchedDefault {
				require.NoError(t, config.EnsureDefault(path))
			}
			var out bytes.Buffer
			cmd := newAgentCommand(loadMCPQuickstart, &recordingDaemonRunner{})
			cmd.SetOut(&out)
			cmd.SetArgs([]string{"setup", "--agent", "claude", "--json"})
			require.ErrorIs(t, cmd.ExecuteContext(t.Context()), agentsetup.ErrNotReady)
			var report agentsetup.Report
			require.NoError(t, json.Unmarshal(out.Bytes(), &report))
			require.Len(t, report.Rows, 2)
			hint := report.Rows[1].NextStep
			start := strings.Index(hint, "kenn-forge daemon start")
			require.GreaterOrEqual(t, start, 0, hint)

			if edit := strings.Index(hint, "[mcp].enabled = true"); edit >= 0 {
				require.Less(t, edit, start, hint)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				require.NoError(t, err)
				_, err = file.WriteString("\n[mcp]\nenabled = true\n")
				require.NoError(t, err)
				require.NoError(t, file.Close())
				_, err = config.LoadOrCreate(path)
				require.NoError(t, err, "daemon start after following: %s", hint)
			} else {
				require.Greater(t, strings.Index(hint, "Settings"), start, hint)
				cfg, err := config.LoadOrCreate(path)
				require.NoError(t, err, "daemon start after following: %s", hint)
				enabled := true
				cfg.MCP.Enabled = &enabled
				require.NoError(t, cfg.Save(path))
			}

			restarted, err := config.LoadOrCreate(path)
			require.NoError(t, err, "daemon restart after following: %s", hint)
			assert.True(t, restarted.MCPEnabled())
			assert.Equal(t, legacyDataDir, restarted.DataDir)
		})
	}
}

func TestAgentSetupRunningDaemonIgnoresLegacyConfig(t *testing.T) {
	home, _ := setupLegacyAgentTest(t)
	require.NoError(t, config.EnsureDefault(config.DefaultConfigPath()))
	dataDir := config.DefaultDataDir()
	serveAgentSetupDaemon(t, dataDir)
	runner := &startingDaemonRunner{onStart: func(string) error { return nil }}
	cmd := newAgentCommand(loadMCPQuickstart, runner)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"setup", "--agent", "claude,codex"})
	_ = cmd.ExecuteContext(t.Context())
	assert.Zero(t, runner.starts)
	assertAgentSetupConnected(t, home, dataDir)
}

func TestAgentSetupStartFailure(t *testing.T) {
	home := setupAgentTest(t, filepath.Join(t.TempDir(), "data"))
	runner := &startingDaemonRunner{onStart: func(string) error { return errors.New("daemon start: port in use") }}
	var out bytes.Buffer
	cmd := newAgentCommand(loadMCPQuickstart, runner)
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"setup", "--agent", "claude,codex", "--json"})
	require.ErrorIs(t, cmd.ExecuteContext(t.Context()), agentsetup.ErrNotReady)
	assert.Equal(t, 1, runner.starts)
	var report agentsetup.Report
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	require.Len(t, report.Rows, 4)
	assert.Contains(t, report.Rows[1].Reason, "port in use")
	assert.Contains(t, report.Rows[3].Reason, "port in use")
	for _, path := range []string{filepath.Join(home, "claude", "settings.json"), filepath.Join(home, "codex", "hooks.json")} {
		assert.FileExists(t, path)
	}
}
