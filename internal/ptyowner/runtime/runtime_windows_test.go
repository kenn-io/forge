package runtime

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/ptysize"
)

func TestWindowsShellSurvivesAttachmentLoss(t *testing.T) {
	t.Run("Go", func(t *testing.T) { testShellReconnect(t, "") })
	if path := os.Getenv("KENN_FORGE_PTY_MANAGER_TEST"); path != "" {
		t.Run("Rust", func(t *testing.T) { testShellReconnect(t, path) })
	}
}

func testShellReconnect(t *testing.T, managerPath string) {
	t.Helper()
	const session = "shell"
	root := t.TempDir()
	client := &ptyowner.Client{Root: root, InProcess: managerPath == "", ManagerPath: managerPath}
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
	readUntil := func(marker string) string {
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
		return text.String()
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
	require.NotContains(t, readUntil("survived-after"), "survived-before")
	second := shell.current()
	second.Close()
	require.Error(t, pty.Resize(ptysize.FallbackGeometry(88, 32)))
	require.Error(t, pty.Resize(ptysize.FallbackGeometry(97, 34)))
	require.Eventually(t, func() bool {
		return shell.current() != second
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, pty.Write([]byte("mode con & echo %original%-sized\r")))
	size := readUntil("survived-sized")
	require.Regexp(t, `:[ \t]+97\b`, size)
	require.Regexp(t, `:[ \t]+34\b`, size)
	require.NoError(t, pty.Write([]byte("exit 7\r")))
	select {
	case <-done:
		require.Equal(t, 7, pty.ExitCode())
	case <-ctx.Done():
		require.FailNow(t, "shell did not exit")
	}
}
