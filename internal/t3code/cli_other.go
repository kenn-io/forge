//go:build !windows

package t3code

import (
	"context"
	"os/exec"

	"go.kenn.io/forge/internal/procutil"
)

// CLICommand runs the local T3 Code executable or desktop launcher.
func CLICommand(ctx context.Context, bin string, args ...string) *exec.Cmd {
	return procutil.CommandContext(ctx, bin, args...)
}
