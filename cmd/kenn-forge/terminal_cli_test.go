package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
)

func runTerminalCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := newRootCommand(cliOptions{Stdout: &out, Stderr: &out})
	cmd.SetArgs(append([]string{"terminal"}, args...))
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	err := cmd.Execute()
	return out.String(), err
}

func TestTerminalUseRefusesRexThatCannotRunWorkspaces(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	offline := filepath.Join(t.TempDir(), "rex.sock")

	_, err := runTerminalCLI(t, "use", "rex", "--config", cfgPath, "--rex-endpoint", offline)

	require.ErrorContains(t, err, "not switching to Rex: cannot reach the Rex server at unix://"+offline)
	assert.NoFileExists(t, cfgPath, "a refused switch must not change the config")

	_, err = runTerminalCLI(t, "use", "screen", "--config", cfgPath)
	require.ErrorContains(t, err, `terminal.backend must be "tmux", "rex", or "pty_owner"`)
}

func TestTerminalStatusReportsBackendAndRexReadiness(t *testing.T) {
	offline := filepath.Join(t.TempDir(), "rex.sock")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("[terminal]\nbackend = \"rex\"\nrex_endpoint = \""+offline+"\"\n"), 0o600))

	out, err := runTerminalCLI(t, "status", "--config", cfgPath, "--json")
	require.NoError(t, err)
	var report struct {
		Backend     string `json:"backend"`
		RexEndpoint string `json:"rex_endpoint"`
		Rex         struct {
			State  string `json:"state"`
			Detail string `json:"detail"`
		} `json:"rex"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &report))
	assert.Equal(t, "rex", report.Backend)
	assert.Equal(t, "unix://"+offline, report.RexEndpoint)
	assert.Equal(t, "unreachable", report.Rex.State)
	assert.Contains(t, report.Rex.Detail, "cannot reach the Rex server")

	out, err = runTerminalCLI(t, "status", "--config", cfgPath)
	require.NoError(t, err)
	assert.Contains(t, out, "New workspaces use: rex\n")
	assert.Contains(t, out, "Rex: not ready. cannot reach the Rex server at unix://"+offline)
}

func TestTerminalUseSwitchesBackToTmuxAndClearsEndpoint(t *testing.T) {
	offline := filepath.Join(t.TempDir(), "rex.sock")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("[terminal]\nbackend = \"rex\"\nrex_endpoint = \""+offline+"\"\n"), 0o600))
	// Keep discovery from reaching a Rex server installed on the test host.
	t.Setenv("REX_SERVER", "unix://"+offline)

	out, err := runTerminalCLI(t, "use", "tmux", "--config", cfgPath, "--rex-endpoint", "")
	require.NoError(t, err)
	assert.Contains(t, out, "New workspaces use: tmux\n")

	saved, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, config.TerminalBackendTmux, saved.TerminalBackend())
	assert.Empty(t, saved.TerminalRexEndpoint())
}

func TestTerminalUseBuiltInPTY(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("REX_SERVER", "unix://"+filepath.Join(t.TempDir(), "offline.sock"))
	_, err := runTerminalCLI(t, "use", "pty_owner", "--config", cfgPath)
	require.NoError(t, err)
	out, err := runTerminalCLI(t, "status", "--config", cfgPath, "--json")
	require.NoError(t, err)
	var report terminalReport
	require.NoError(t, json.Unmarshal([]byte(out), &report))
	assert.Equal(t, config.TerminalBackendPtyOwner, report.Backend)
}

func TestLiveTerminalUseSwitchesToReadyRex(t *testing.T) {
	socket := os.Getenv("KENN_FORGE_LIVE_REX_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Rex server")
	}
	cfgPath := filepath.Join(t.TempDir(), "config.toml")

	out, err := runTerminalCLI(t, "use", "rex", "--config", cfgPath, "--rex-endpoint", socket)
	require.NoError(t, err)
	assert.Contains(t, out, "New workspaces use: rex\n")
	assert.Contains(t, out, "Rex: ready (Rex ")
	assert.Contains(t, out, "at unix://"+socket)

	saved, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, config.TerminalBackendRex, saved.TerminalBackend())
	assert.Equal(t, "unix://"+socket, saved.TerminalRexEndpoint())
}
