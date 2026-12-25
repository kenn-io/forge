package worktreegit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// LinkedRoot returns the resolved root of the linked worktree (one
// made by `git worktree add`) that holds dir. It returns empty when dir is in
// no checkout, or in a repository's main checkout, which moves between
// branches as its owner works.
func LinkedRoot(ctx context.Context, dir string) (string, error) {
	out, err := UncappedOutput(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		// Git also fails on a checkout it refuses to read, such as one with
		// dubious ownership. Only a folder with no .git above it is no checkout.
		if _, exited := errors.AsType[*exec.ExitError](err); errors.Is(err, os.ErrNotExist) || (exited && !hasGitEntryAbove(dir)) {
			return "", nil
		}
		return "", fmt.Errorf("find checkout root: %w", err)
	}
	root, err := filepath.EvalSymlinks(strings.TrimSpace(out))
	if err != nil {
		return "", fmt.Errorf("resolve checkout root: %w", err)
	}
	dirs, err := UncappedOutput(ctx, root, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("read git dirs: %w", err)
	}
	gitDir, commonDir, ok := strings.Cut(strings.TrimSpace(dirs), "\n")
	if !ok {
		return "", fmt.Errorf("read git dirs: unexpected output %q", dirs)
	}
	if filepath.Clean(strings.TrimSpace(gitDir)) == filepath.Clean(strings.TrimSpace(commonDir)) {
		return "", nil
	}
	return root, nil
}

// hasGitEntryAbove reports whether dir or a folder above it holds a .git
// directory or file. A folder Forge cannot look into may hold one, so it
// counts.
func hasGitEntryAbove(dir string) bool {
	current := filepath.Clean(dir)
	// A symlinked folder sits in its target's checkout.
	if resolved, err := filepath.EvalSymlinks(current); err == nil {
		current = resolved
	}
	for {
		if _, err := os.Lstat(filepath.Join(current, ".git")); !errors.Is(err, os.ErrNotExist) {
			return true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false
		}
		current = parent
	}
}

// Root returns the resolved root of the checkout holding cwd, or
// empty when cwd is in no checkout.
func Root(ctx context.Context, cwd string) (string, error) {
	output, err := UncappedOutput(ctx, cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); ok || errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("find checkout root: %w", err)
	}
	root, err := filepath.EvalSymlinks(strings.TrimSpace(output))
	if err != nil {
		return "", fmt.Errorf("resolve checkout root: %w", err)
	}
	return root, nil
}
