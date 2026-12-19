package runtime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/ptyowner"
)

func TestWindowsShellSurvivesAttachmentLoss(t *testing.T) {
	const session = "shell"
	root := t.TempDir()
	client := &ptyowner.Client{Root: root, InProcess: true}
	owner := New(client, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	command := []string{"cmd.exe", "/d", "/q", "/k", "echo ready"}
	pty, err := owner.Start(ctx, session, root, command, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() {
		pty.Close()
		require.NoError(t, owner.Stop(context.WithoutCancel(t.Context()), session))
	})

	output := pty.Output()
	done := pty.Done()
	readUntil := func(marker string) {
		t.Helper()
		var text strings.Builder
		for !strings.Contains(text.String(), marker) {
			select {
			case chunk, ok := <-output:
				require.True(t, ok, "output closed waiting for %q", marker)
				text.Write(chunk)
			case <-ctx.Done():
				require.FailNow(t, "timed out waiting for shell", "%q", marker)
			}
		}
	}
	readUntil("ready")
	require.NoError(t, pty.Write([]byte("set original=survived\r")))
	require.NoError(t, pty.Write([]byte("echo %original%-before\r")))
	readUntil("survived-before")
	shell := pty.(*ownedPTY)
	first := shell.current()
	first.Close()
	select {
	case <-first.Done:
	case <-ctx.Done():
		require.FailNow(t, "attachment did not close")
	}
	require.NoError(t, client.Ping(ctx, session))
	require.Eventually(t, func() bool {
		return shell.current() != first
	}, 5*time.Second, 10*time.Millisecond)
	select {
	case <-done:
		require.FailNow(t, "live shell reported as exited")
	default:
	}
	require.NoError(t, pty.Write([]byte("echo %original%-after\r")))
	readUntil("survived-after")
	require.NoError(t, pty.Write([]byte("exit 7\r")))
	select {
	case <-done:
		require.Equal(t, 7, pty.ExitCode())
	case <-ctx.Done():
		require.FailNow(t, "shell did not exit")
	}
}
