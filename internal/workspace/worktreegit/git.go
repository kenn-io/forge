// Package worktreegit runs git in workspace worktrees and reads what a
// worktree's branch tracks. It knows nothing about workspaces.
package worktreegit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"go.kenn.io/forge/internal/procutil"
)

// Output runs git in dir and returns its standard output.
func Output(
	ctx context.Context,
	dir string,
	args ...string,
) ([]byte, error) {
	return OutputWithInput(ctx, dir, nil, args...)
}

// OutputWithInput is Output with input on standard input.
func OutputWithInput(
	ctx context.Context,
	dir string,
	input []byte,
	args ...string,
) ([]byte, error) {
	if dir == "" {
		return nil, errors.New("empty worktree dir")
	}
	// procutil.GitRunner provides kenn-forge's required git hygiene for workspace
	// reads: strip inherited GIT_* hook state, ignore user/system config,
	// and disable interactive prompts. The procutil wrapper below preserves
	// the app-wide git subprocess capacity guard for potentially expensive
	// diff commands.
	cmd := procutil.GitRunner().Command(ctx, dir, args...)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := procutil.Output(ctx, cmd, "git workspace diff subprocess capacity")
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// CombinedOutput runs git in dir, returning combined output. On failure
// the returned error includes the trimmed output, and the raw output is
// still returned so callers can inspect it.
func CombinedOutput(
	ctx context.Context, dir string, args ...string,
) (string, error) {
	cmd := Command(ctx, dir, args...)
	out, err := procutil.CombinedOutput(
		ctx, cmd, "git subprocess capacity",
	)
	if err != nil {
		return string(out), fmt.Errorf(
			"%w: %s", err, strings.TrimSpace(string(out)),
		)
	}
	return string(out), nil
}

// RefSHA returns the commit ref names in dir, or false when ref does not exist.
func RefSHA(
	ctx context.Context, dir, ref string,
) (string, bool, error) {
	out, err := CombinedOutput(
		ctx, dir, "rev-parse", "--verify", "--quiet",
		ref+"^{commit}",
	)
	if err == nil {
		return strings.TrimSpace(out), true, nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
		return "", false, nil
	}
	return "", false, err
}

// Command builds a git command for dir. The caller runs it.
func Command(
	ctx context.Context, dir string, args ...string,
) *exec.Cmd {
	// Keep git process construction centralized so workspace mutations share
	// kit's automation defaults: no inherited GIT_* hook state, no global or
	// system config, and no terminal prompts. Callers remain responsible for
	// wrapping commands in procutil when they need the shared capacity guard.
	runner := procutil.GitRunner()
	runner.Env = procutil.RemoveEnvironmentVariable(runner.Env, "KENN_FORGE_ROBOREV_AUTH_KEY")
	return runner.Command(ctx, dir, args...)
}

// HeadSHA returns the commit checked out in dir.
func HeadSHA(
	ctx context.Context,
	dir string,
) (string, error) {
	out, err := UncappedOutput(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// UncappedOutput is CombinedOutput without the subprocess limit, for quick reads.
// It returns no output on failure.
func UncappedOutput(
	ctx context.Context,
	dir string,
	args ...string,
) (string, error) {
	cmd := procutil.GitRunner().Command(ctx, dir, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
