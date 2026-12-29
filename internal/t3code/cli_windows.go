package t3code

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/internal/procutil"
	"golang.org/x/sys/windows"
)

// CLICommand runs the native service binary directly. The desktop and
// PowerShell installers supply batch launchers, which need cmd.exe.
func CLICommand(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := procutil.CommandContext(ctx, bin, args...)
	if cmd.Err != nil || !strings.EqualFold(filepath.Ext(cmd.Path), ".cmd") {
		return cmd
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		cmd.Err = err
		return cmd
	}
	shell := procutil.CommandContext(ctx, filepath.Join(system, "cmd.exe"))
	// The CLI inherits the shell's pipes. Stop both on cancellation and
	// bound the pipe drain even if Windows cannot stop the entire tree.
	shell.Cancel = func() error {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		kill := procutil.CommandContext(cleanup, filepath.Join(system, "taskkill.exe"), "/T", "/F", "/PID", strconv.Itoa(shell.Process.Pid))
		if err := kill.Run(); err != nil {
			return shell.Process.Kill()
		}
		return nil
	}
	shell.WaitDelay = time.Second
	shell.Env = shell.Environ()
	// cmd.exe has different quoting rules from CreateProcess. Expand each
	// value once, inside quotes, so paths and thread IDs stay literal even
	// with spaces, %, ! or &. The shim forwards these quoted words via %*.
	var line strings.Builder
	line.WriteString(`cmd.exe /d /v:off /s /c "`)
	for i, word := range append([]string{cmd.Path}, args...) {
		if strings.ContainsAny(word, "\"\r\n") {
			shell.Err = errors.New("invalid character in T3 Code launcher argument")
			return shell
		}
		// The native argv parser consumes pairs of backslashes before a closing quote.
		word += word[len(strings.TrimRight(word, `\`)):]
		key := fmt.Sprintf("FORGE_T3_ARG_%d", i)
		shell.Env = append(shell.Env, key+"="+word)
		if i > 0 {
			line.WriteByte(' ')
		}
		line.WriteString(`"%` + key + `%"`)
	}
	line.WriteByte('"')
	shell.SysProcAttr.CmdLine = line.String()
	return shell
}
