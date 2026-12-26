//go:build !windows

package localruntime

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startShellAgent runs script the way Forge runs an ACP agent.
func startShellAgent(t *testing.T, script string) acpProcess {
	t.Helper()
	process, err := startACPProcess([]string{"/bin/sh", "-c", script}, t.TempDir(), os.Environ())
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = killSessionProcess(process.cmd.Process)
		_ = process.stdin.Close()
		_ = process.stdout.Close()
		_ = process.stderr.Close()
	})
	return process
}

// waitingContext calls waiting when its reader starts to wait for its end.
type waitingContext struct {
	context.Context
	waiting func()
}

func (c waitingContext) Done() <-chan struct{} {
	c.waiting()
	return c.Context.Done()
}

func TestReapACPProcessKeepsTheAgentsStatusAndStopsItsChildren(t *testing.T) {
	t.Parallel()
	process := startShellAgent(t, `tail -f /dev/null >/dev/null & exec >&-; read -r _; exit 7`)
	_, err := io.ReadAll(process.stdout)
	require.NoError(t, err)

	// The agent finishes only once the reaper waits for it, so killing it
	// before that wait always loses its status.
	ctx := waitingContext{Context: t.Context(), waiting: func() { _ = process.stdin.Close() }}
	assert.Equal(t, 7, waitExitCode(reapACPProcess(ctx, process.cmd)))

	// The child holds stderr open until it dies.
	_, err = io.ReadAll(process.stderr)
	require.NoError(t, err)
}

func TestReapACPProcessKillsAnAgentThatLivesOn(t *testing.T) {
	t.Parallel()
	process := startShellAgent(t, `exec tail -f /dev/null`)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Equal(t, -1, waitExitCode(reapACPProcess(ctx, process.cmd)))
}

type failingStdout struct{ io.ReadCloser }

func (failingStdout) Read([]byte) (int, error) { return 0, errors.New("broken stream") }

// The bubble's clock stands still while the agent runs, because waiting for a
// process never blocks durably. The grace period therefore cannot end early in
// the first case, and the second would hang if it waited for one.
func TestACPExitCodeAfterItsConnectionEnds(t *testing.T) {
	t.Run("agent exits after closing stdout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			process := startShellAgent(t, `exec >&-; read -r _; exit 7`)
			a := newACP(process.stdin, process.stdout, nil)
			a.cmd = process.cmd
			a.open()
			<-a.client.Done()
			require.NoError(t, process.stdin.Close())
			<-a.Done()
			assert.Equal(t, 7, a.ExitCode())
		})
	})
	t.Run("connection fails while the agent runs", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			process := startShellAgent(t, `exec tail -f /dev/null`)
			a := newACP(process.stdin, failingStdout{process.stdout}, nil)
			a.cmd = process.cmd
			start := time.Now()
			a.open()
			<-a.Done()
			assert.Equal(t, -1, a.ExitCode())
			assert.Zero(t, time.Since(start))
		})
	})
}
