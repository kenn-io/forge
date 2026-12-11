//go:build !windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/procutil"
)

func TestDaemonStartOffersRestartOnlyAtTerminalE2E(t *testing.T) {
	oldBin := buildForgeVersion(t, "v0.1.0")
	newBin := buildForgeVersion(t, "v0.2.0")
	fixture := newDaemonLifecycleFixture(t, oldBin)
	dataDir := fixture.dataDir("data")
	fixture.writeConfig(dataDir)
	t.Cleanup(func() {
		_, _, _ = runDaemonLifecycle(newBin, "stop", "--config", fixture.configPath)
	})
	_, stderr, err := fixture.run("start")
	require.NoError(t, err, stderr)
	old := fixture.verifiedRuntime(dataDir)

	for _, tt := range []struct {
		name           string
		stdinTerminal  bool
		stderrTerminal bool
	}{
		{name: "piped input", stderrTerminal: true},
		{name: "piped stderr", stdinTerminal: true},
		{name: "terminal", stdinTerminal: true, stderrTerminal: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			output, runErr := runStartWithAnswer(t, newBin, fixture.configPath, "y\n", tt.stdinTerminal, tt.stderrTerminal)

			current := fixture.verifiedRuntime(dataDir)
			if tt.stdinTerminal && tt.stderrTerminal {
				require.NoError(runErr, output)
				assert.Contains(output, "Restart now?")
				assert.NotContains(output, "data_dir")
				assert.Equal("v0.2.0", current.Version)
				return
			}
			require.Error(runErr)
			assert.NotContains(output, "Restart now?")
			assert.Contains(output, "run `kenn-forge daemon restart` to replace it")
			assert.Equal(old.PID, current.PID)
		})
	}
}

func TestDaemonStartOffersRestartAfterDataDirMoveE2E(t *testing.T) {
	oldBin := buildForgeVersion(t, "v0.1.0")
	newBin := buildForgeVersion(t, "v0.2.0")
	fixture := newDaemonLifecycleFixture(t, oldBin)
	oldDir := fixture.dataDir("old-data")
	newDir := fixture.dataDir("new-data")
	fixture.writeConfig(oldDir)
	t.Cleanup(func() {
		_, _, _ = runDaemonLifecycle(newBin, "stop", "--config", fixture.configPath)
	})
	_, stderr, err := fixture.run("start")
	require.NoError(t, err, stderr)
	old := fixture.verifiedRuntime(oldDir)
	fixture.writeConfig(newDir)

	output, runErr := runStartWithAnswer(t, newBin, fixture.configPath, "y\n", true, true)

	require.NoError(t, runErr, output)
	question, _, found := strings.Cut(output, "Restart now?")
	require.True(t, found, output)
	assert.Contains(t, question, fmt.Sprintf("It uses data_dir %q; your config now points to %q.", oldDir, newDir))
	assert.Equal(t, "v0.2.0", fixture.verifiedRuntime(newDir).Version)
	assert.ErrorIs(t, syscall.Kill(old.PID, 0), syscall.ESRCH, "old daemon still running")
}

// runStartWithAnswer runs `daemon start`, feeding answer on stdin, and returns
// what it wrote to stderr. A terminal stream is a pty; otherwise stdin is a
// pipe and stderr a buffer.
func runStartWithAnswer(
	t *testing.T,
	bin, configPath, answer string,
	stdinTerminal, stderrTerminal bool,
) (string, error) {
	t.Helper()
	terminal, tty, err := pty.Open()
	require.NoError(t, err)
	defer terminal.Close()
	defer tty.Close()
	_, err = terminal.WriteString(answer)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := procutil.CommandContext(ctx, bin, "daemon", "start", "--config", configPath)
	cmd.Env = append(os.Environ(), "KENN_FORGE_LOG_LEVEL=warn")
	cmd.Stdin = strings.NewReader(answer)
	if stdinTerminal {
		cmd.Stdin = tty
	}
	var piped, shown bytes.Buffer
	cmd.Stderr = &piped
	if stderrTerminal {
		cmd.Stderr = tty
	}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		// Reading ends with an error once the terminal side closes.
		_, _ = io.Copy(&shown, terminal)
	}()
	runErr := cmd.Run()
	require.NoError(t, tty.Close())
	select {
	case <-copied:
	case <-ctx.Done():
		require.FailNow(t, "terminal output did not close")
	}
	return piped.String() + shown.String(), runErr
}
