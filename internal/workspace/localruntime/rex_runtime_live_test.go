package localruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kwt/rex"

	"go.kenn.io/forge/internal/ptysize"
)

type fixedRexSession RexSession

func (s fixedRexSession) RexSession(context.Context, string) (RexSession, error) {
	return RexSession(s), nil
}

// outputCollector accumulates everything an attachment prints.
type outputCollector struct {
	output <-chan []byte
	seen   strings.Builder
}

func (c *outputCollector) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for !strings.Contains(c.seen.String(), want) {
		select {
		case chunk, open := <-c.output:
			if !open {
				require.Failf(t, "terminal output ended", "want %q in %q", want, c.seen.String())
			}
			c.seen.Write(chunk)
		case <-deadline:
			require.Failf(t, "timed out waiting for terminal output", "want %q in %q", want, c.seen.String())
		}
	}
}

func TestLiveRexRuntimeSessionLifecycle(t *testing.T) {
	socket := os.Getenv("KENN_FORGE_LIVE_REX_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Rex server sharing the test filesystem")
	}
	ctx := t.Context()
	endpoint := "unix://" + socket

	status := ProbeRex(ctx, socket)
	require.Equal(t, RexStateReady, status.State, status.Detail)
	require.Equal(t, endpoint, status.Endpoint)
	require.NotEmpty(t, status.Version)

	base, err := rex.NewWindow(ctx, endpoint, rex.NewWindowOptions{Label: "forge live runtime", Cwd: "/tmp"})
	require.NoError(t, err)
	control, err := rex.Dial(ctx, endpoint)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanup := context.WithoutCancel(ctx)
		_ = control.Call(cleanup, "session.attach", map[string]string{"session_id": base.SessionID}, nil)
		_ = control.Call(cleanup, "session.destroy", map[string]string{"session_id": base.SessionID}, nil)
		_ = control.Close()
	})

	// The agent prints what it was started with, turns on bracketed paste as
	// a prompt would, acknowledges each line it reads, and exits with a
	// recognizable status. Only a delivered Enter produces an acknowledgement:
	// the terminal echoes typed text by itself.
	workDir := t.TempDir()
	agent := filepath.Join(t.TempDir(), "agent")
	require.NoError(t, os.WriteFile(agent, []byte(`#!/bin/sh
printf 'token=[%s] key=[%s] custom=[%s] block=[%s] cwd=[%s] arg=[%s]\n' "$GITHUB_TOKEN" "$KENN_FORGE_RUNTIME_SESSION_KEY" "$AGENT_SETTING" "${REX_BLOCK:+set}" "$PWD" "$1"
printf '\033[?2004h'
count=0
while IFS= read -r line; do
  case "$line" in
    *quit*) exit 7 ;;
    *) count=$((count + 1)); printf 'read-line-%s\n' "$count" ;;
  esac
done
`), 0o700))
	t.Setenv("GITHUB_TOKEN", "host-credential")

	exits := make(chan SessionInfo, 4)
	newManager := func() *Manager {
		return NewManager(Options{
			TmuxEnvironmentDir: t.TempDir(),
			Targets: []LaunchTarget{{
				Key: "agent", Label: "Agent", Kind: LaunchTargetAgent, Available: true,
				Command: []string{agent, "--flag"}, Env: map[string]string{"AGENT_SETTING": "from-target"},
			}},
			RexSessions:                    fixedRexSession{Endpoint: endpoint, SessionID: base.SessionID},
			OnSessionExit:                  func(info SessionInfo) { exits <- info },
			DetachSessionsForServerRestart: true,
		})
	}
	mgr := newManager()

	info, err := mgr.Launch(ctx, "ws-1", workDir, "agent")
	require.NoError(t, err)
	require.Equal(t, endpoint, info.RexEndpoint)
	require.Equal(t, base.SessionID, info.RexSessionID)
	require.NotEmpty(t, info.RexBlockID)
	require.Empty(t, info.TmuxSession)

	// The window and its terminal carry the session's name, in the workspace session.
	terminal, err := control.Terminal(ctx, info.RexBlockID)
	require.NoError(t, err)
	assert.Equal(t, base.SessionID, terminal.SessionID)
	assert.Equal(t, "Agent", terminal.WindowLabel)
	assert.Equal(t, "Agent", terminal.Label)

	attachment, err := mgr.AttachSession("ws-1", info.Key)
	require.NoError(t, err)
	screen := &outputCollector{output: attachment.Output}
	// Host credentials are stripped, and the target's own settings arrive.
	screen.waitFor(t, "token=[] key=["+info.Key+"] custom=[from-target] block=[set] cwd=["+workDir+"] arg=[--flag]")

	require.NoError(t, attachment.Resize(ptysize.Geometry{Cols: 132, Rows: 44}))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var size struct{ Columns, Rows int }
		require.NoError(c, control.Call(ctx, "session.attach", map[string]string{"session_id": base.SessionID}, nil))
		require.NoError(c, control.BlockCall(ctx, base.SessionID, info.RexBlockID, "size", map[string]any{}, &size))
		assert.Equal(c, 132, size.Columns)
		assert.Equal(c, 44, size.Rows)
	}, 5*time.Second, 50*time.Millisecond)

	require.NoError(t, mgr.SubmitAgentMessage(ctx, "ws-1", info.Key, "first prompt", ACPSender{}))
	screen.waitFor(t, "read-line-1")
	assert.Contains(t, screen.seen.String(), "first prompt")
	attachment.Close()

	// A daemon restart detaches. The agent keeps running in Rex.
	mgr.Shutdown()
	running, err := RexBlockRunning(ctx, endpoint, base.SessionID, info.RexBlockID)
	require.NoError(t, err)
	require.True(t, running, "shutting Forge down must not stop the agent")

	restarted := newManager()
	t.Cleanup(restarted.Shutdown)
	restored := RestoredRuntimeSession{
		WorkspaceID: "ws-1", SessionKey: info.Key, TargetKey: "agent", Label: "Agent", Kind: LaunchTargetAgent,
		Rex: RexSession{Endpoint: endpoint, SessionID: base.SessionID}, RexBlockID: info.RexBlockID,
		CWD: workDir, CreatedAt: info.CreatedAt,
	}
	require.NoError(t, restarted.RestoreRuntimeSessions(ctx, []RestoredRuntimeSession{restored}))
	reattached, err := restarted.AttachSession("ws-1", info.Key)
	require.NoError(t, err)
	defer reattached.Close()
	screen = &outputCollector{output: reattached.Output}
	// The reattached terminal repaints what was on screen before the restart.
	screen.waitFor(t, "read-line-1")
	require.NoError(t, restarted.SubmitAgentMessage(ctx, "ws-1", info.Key, "after restart", ACPSender{}))
	screen.waitFor(t, "read-line-2")

	// The agent's own exit status reaches the exit handler.
	require.NoError(t, reattached.Write([]byte("quit\r")))
	select {
	case exited := <-exits:
		require.Equal(t, info.Key, exited.Key)
		require.NotNil(t, exited.ExitCode)
		assert.Equal(t, 7, *exited.ExitCode)
	case <-time.After(10 * time.Second):
		require.Fail(t, "agent exit was not reported")
	}
	// Rex keeps the agent's terminal for its exit status until the exit handler
	// has forgotten the agent, so a daemon that restores it before then learns
	// how it ended.
	_, err = control.Terminal(ctx, info.RexBlockID)
	require.NoError(t, err)
	later := newManager()
	t.Cleanup(later.Shutdown)
	err = later.RestoreRuntimeSessions(ctx, []RestoredRuntimeSession{restored})
	ended, ok := errors.AsType[*AgentEndedError](err)
	require.True(t, ok, "restore must report the kept exit, got %v", err)
	assert.Equal(t, AgentExit{Recorded: true, Status: 7}, ended.Exit)
	require.NoError(t, ended.Close(ctx))
	_, err = control.Terminal(ctx, info.RexBlockID)
	require.ErrorIs(t, err, rex.ErrTerminalNotFound)

	// A launch that could not be recorded is rolled back, even when its agent
	// already exited and Rex kept the terminal for that exit.
	unrecorded, err := restarted.Launch(ctx, "ws-1", workDir, "agent")
	require.NoError(t, err)
	tab, err := restarted.AttachSession("ws-1", unrecorded.Key)
	require.NoError(t, err)
	defer tab.Close()
	require.NoError(t, tab.Write([]byte("quit\r")))
	select {
	case exited := <-exits:
		require.Equal(t, unrecorded.Key, exited.Key)
	case <-time.After(10 * time.Second):
		require.Fail(t, "agent exit was not reported")
	}
	_, err = control.Terminal(ctx, unrecorded.RexBlockID)
	require.NoError(t, err)
	require.NoError(t, restarted.RollbackLaunch(ctx, unrecorded))
	_, err = control.Terminal(ctx, unrecorded.RexBlockID)
	require.ErrorIs(t, err, rex.ErrTerminalNotFound)

	// Stopping a session ends its program in Rex.
	second, err := restarted.Launch(ctx, "ws-1", workDir, "agent")
	require.NoError(t, err)
	require.NoError(t, restarted.Stop(ctx, "ws-1", second.Key))
	running, err = RexBlockRunning(ctx, endpoint, base.SessionID, second.RexBlockID)
	require.NoError(t, err)
	require.False(t, running)
}
