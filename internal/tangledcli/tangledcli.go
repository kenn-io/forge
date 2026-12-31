// Package tangledcli runs Tangled's official `tangled` command, which holds
// the user's Tangled login.
package tangledcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"time"

	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/platform/tangled"
)

// Run implements tangled.CLI.
func Run(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	cmd := procutil.CommandContext(ctx, "tangled", args...)
	// The CLI reads an account pin from the Git checkout it runs in.
	cmd.Dir = os.TempDir()
	cmd.Env = procutil.MergeEnvironment(
		procutil.RemoveEnvironmentVariable(os.Environ(), "TANGLED_REPO"),
		map[string]string{"NO_COLOR": "1", "TANGLED_INTERACTIVE": "never", "TANGLED_PAGER": "cat"},
	)
	cmd.WaitDelay = time.Second
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := procutil.Run(ctx, cmd, "running the tangled CLI")
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return nil, tangled.ErrCLINotInstalled
	}
	if _, exited := errors.AsType[*exec.ExitError](err); exited && ctx.Err() == nil {
		if message := refusal(stderr.String()); message != "" {
			return stdout.Bytes(), &tangled.CLIError{Message: message}
		}
	}
	if err != nil {
		return stdout.Bytes(), fmt.Errorf("run the tangled CLI: %w", err)
	}
	return stdout.Bytes(), nil
}

// refusal returns the first error that the CLI printed.
func refusal(stderr string) string {
	for line := range strings.Lines(stderr) {
		if message, ok := strings.CutPrefix(line, "Error: "); ok {
			return strings.TrimSpace(message)
		}
	}
	return ""
}
