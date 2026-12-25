package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/workspace/worktreegit"
)

// CommitsNotIn counts the commits that deleting ws could take with it and sha
// does not contain: those reachable from the worktree's HEAD or from a branch
// the delete removes. A recorded branch that no longer exists holds nothing to
// lose. A commit git cannot resolve or a failed lookup is an error, so a caller
// never reads an unanswered question as zero.
func (m *Manager) CommitsNotIn(
	ctx context.Context, ws *Workspace, sha string,
) (int, error) {
	if ws.WorktreePath == "" {
		return 0, errors.New("empty worktree dir")
	}

	args := []string{"rev-list", "--count", "HEAD"}
	for _, branch := range workspaceRemovalBranches(ws, ws.WorkspaceBranch) {
		exists, err := localBranchExists(ctx, ws.WorktreePath, branch.Name)
		if err != nil {
			return 0, fmt.Errorf("look up branch %q: %w", branch.Name, err)
		}
		if exists {
			args = append(args, "refs/heads/"+branch.Name)
		}
	}
	args = append(args, "^"+sha, "--")
	cmd := worktreegit.Command(ctx, ws.WorktreePath, args...)
	out, err := procutil.Output(ctx, cmd, "git commit count subprocess capacity")
	if err != nil {
		var stderr []byte
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			stderr = exitErr.Stderr
		}
		return 0, fmt.Errorf(
			"git rev-list: %w: %s", err, bytes.TrimSpace(stderr),
		)
	}
	count, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("parse commit count %q: %w", out, err)
	}
	return count, nil
}
