package t3code

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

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
	shell.Env = shell.Environ()
	// cmd.exe has different quoting rules from CreateProcess. Expand each
	// value once, inside quotes, so paths and thread IDs stay literal even
	// with spaces, %, ! or &. The shim forwards these quoted words via %*.
	line := `cmd.exe /d /v:off /s /c "`
	for i, word := range append([]string{cmd.Path}, args...) {
		if strings.ContainsAny(word, "\"\r\n") {
			shell.Err = errors.New("invalid character in T3 Code launcher argument")
			return shell
		}
		key := fmt.Sprintf("FORGE_T3_ARG_%d", i)
		shell.Env = append(shell.Env, key+"="+word)
		if i > 0 {
			line += " "
		}
		line += `"%` + key + `%"`
	}
	shell.SysProcAttr.CmdLine = line + `"`
	return shell
}
