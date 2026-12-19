package t3code

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// The desktop and standalone shims both pass %* to a native executable.
func TestT3BatchChild(t *testing.T) {
	switch flag.Arg(0) {
	case "args":
		fmt.Printf("%q\n", flag.Args()[1:])
	case "block":
		fmt.Println(os.Getpid())
		_, _ = io.Copy(io.Discard, os.Stdin)
	}
}

func desktopLauncher(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	launcher := filepath.Join(t.TempDir(), "T3 & Tools", "t3.cmd")
	require.NoError(t, os.MkdirAll(filepath.Dir(launcher), 0o755))
	script := "@echo off\r\n\"" + exe + "\" -test.run=TestT3BatchChild -- %*\r\n"
	require.NoError(t, os.WriteFile(launcher, []byte(script), 0o755))
	return launcher
}

func TestWindowsDesktopLauncher(t *testing.T) {
	t.Parallel()
	launcher := desktopLauncher(t)
	args := []string{"--base-dir", `C:\T3 Home\`, "thread:%PATH% & echo !literal!", `C:\Demo\\`}
	out, err := CLICommand(t.Context(), launcher, append([]string{"args"}, args...)...).Output()
	require.NoError(t, err)
	line, _, _ := strings.Cut(string(out), "\n")
	assert.Equal(t, fmt.Sprintf("%q", args), strings.TrimSpace(line))

	err = CLICommand(t.Context(), launcher, "thread", "show", "--", `bad" & echo`).Run()
	assert.ErrorContains(t, err, "invalid character")
}

func TestWindowsDesktopLauncherCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := CLICommand(ctx, desktopLauncher(t), "block")
	// Keep the child blocked on stdin and a Go copy goroutine on stderr.
	cmd.Stderr = io.Discard
	input, err := cmd.StdinPipe()
	require.NoError(t, err)
	output, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = input.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	})
	var pid uint32
	_, err = fmt.Fscanln(output, &pid)
	require.NoError(t, err)
	child, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	require.NoError(t, err)
	defer windows.CloseHandle(child)

	cancel()
	status, err := windows.WaitForSingleObject(child, 5000)
	require.NoError(t, err)
	require.Equal(t, uint32(windows.WAIT_OBJECT_0), status, "batch child survived cancellation")
	require.Error(t, cmd.Wait())
}
