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
)

// errUpstreamNotStored means the branch has an upstream, but the saved fetch
// configuration does not cover it, so Git cannot name its tracking ref.
var errUpstreamNotStored = errors.New("upstream is not stored as a remote-tracking branch")

// Divergence reports how the worktree's HEAD has drifted from its
// upstream tracking branch.
type Divergence struct {
	Ahead  int // commits on HEAD not on upstream
	Behind int // commits on upstream not on HEAD
}

// WorktreeDivergence computes ahead/behind counts between the
// worktree at dir and its `@{upstream}` tracking branch.
//
// The second return value is false when upstream data is unavailable — either
// HEAD is detached or the branch has no upstream configured. Those are normal
// states, not errors. The error return is reserved for unexpected git failures
// (missing worktree, command crashed, parse failure).
func WorktreeDivergence(
	ctx context.Context, dir string,
) (Divergence, bool, error) {
	div, ok, err := worktreeDivergenceFrom(ctx, dir, "@{upstream}")
	if !errors.Is(err, errUpstreamNotStored) {
		return div, ok, err
	}
	// Branch sync keeps the tracking ref even when the saved fetch configuration
	// does not cover the branch, so read it directly.
	upstream, err := currentBranchUpstream(ctx, dir)
	if errors.Is(err, ErrWorktreeNoUpstream) {
		return Divergence{}, false, nil
	}
	if err != nil {
		return Divergence{}, false, err
	}
	return WorktreeDivergenceFromRef(ctx, dir, upstream.trackingRef())
}

// WorktreeDivergenceFromRef computes ahead/behind counts between the worktree
// at dir and a fully qualified local ref. A fork pull-request branch has no
// upstream, so the provider's merge-request head ref is the only local record
// of where the pull request points. Like the upstream probe it never contacts
// a remote: the counts are as fresh as the last fetch of ref.
//
// The second return value is false when ref does not exist locally.
func WorktreeDivergenceFromRef(
	ctx context.Context, dir, ref string,
) (Divergence, bool, error) {
	if !strings.HasPrefix(ref, "refs/") {
		return Divergence{}, false, fmt.Errorf(
			"divergence ref %q is not fully qualified", ref,
		)
	}
	return worktreeDivergenceFrom(ctx, dir, ref)
}

func worktreeDivergenceFrom(
	ctx context.Context, dir, base string,
) (Divergence, bool, error) {
	if dir == "" {
		return Divergence{}, false, errors.New("empty worktree dir")
	}

	cmd := workspaceGitCommand(
		ctx, dir,
		"rev-list", "--left-right", "--count",
		base+"...HEAD",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	// /api/v1/workspaces fans out a divergence probe per workspace
	// on every poll, so the calls must respect the global git
	// subprocess limiter (the same one cleanup, dirty-check, and
	// tmux paths use). cmd.Run() bypasses procutil's capture/output
	// helpers because we need stderr separately for the no-upstream
	// detection below; gate it manually with TryAcquire instead.
	release, err := procutil.TryAcquire(
		ctx, "git divergence subprocess capacity",
	)
	if err != nil {
		return Divergence{}, false, err
	}
	defer release()

	err = cmd.Run()
	if err != nil {
		// Git emits exit code 128 with a "no upstream configured"
		// (or "no such ref") message when the branch isn't tracking
		// anything yet. Treat that as a normal "no data" outcome
		// instead of a hard error.
		stderrText := stderr.String()
		if _, ok := errors.AsType[*exec.ExitError](err); ok && isNoUpstreamMessage(stderrText) {
			return Divergence{}, false, nil
		}
		if strings.Contains(stderrText, "not stored as a remote-tracking branch") {
			return Divergence{}, false, errUpstreamNotStored
		}
		return Divergence{}, false, fmt.Errorf(
			"git rev-list: %w: %s", err, strings.TrimSpace(stderrText),
		)
	}

	fields := strings.Fields(stdout.String())
	if len(fields) != 2 {
		return Divergence{}, false, fmt.Errorf(
			"unexpected rev-list output: %q", stdout.String(),
		)
	}
	behind, err := strconv.Atoi(fields[0])
	if err != nil {
		return Divergence{}, false, fmt.Errorf(
			"parse behind count %q: %w", fields[0], err,
		)
	}
	ahead, err := strconv.Atoi(fields[1])
	if err != nil {
		return Divergence{}, false, fmt.Errorf(
			"parse ahead count %q: %w", fields[1], err,
		)
	}
	return Divergence{Ahead: ahead, Behind: behind}, true, nil
}

// WorktreeUnpushedSHAs returns the set of commit SHAs reachable from the
// worktree's HEAD but not from its `@{upstream}` tracking branch — the commits
// that have not been pushed yet.
//
// The second return value is false when upstream data is unavailable because
// HEAD is detached or the branch has no upstream configured. Callers cannot
// infer push status in that case: a fresh branch has pushed nothing, but a fork
// PR head also has no upstream while already existing on a remote. The error
// return is reserved for unexpected git failures.
func WorktreeUnpushedSHAs(
	ctx context.Context, dir string,
) (map[string]struct{}, bool, error) {
	if dir == "" {
		return nil, false, errors.New("empty worktree dir")
	}

	cmd := workspaceGitCommand(
		ctx, dir, "rev-list", "@{upstream}..HEAD",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	// Like WorktreeDivergence, the commit picker can fan this probe out per
	// workspace, so gate it on the shared git subprocess limiter. We keep
	// stderr separate (rather than using procutil's combined-output helpers)
	// so the no-upstream branch below can recognize git's "no upstream"
	// message exactly as the divergence probe does.
	release, err := procutil.TryAcquire(
		ctx, "git unpushed subprocess capacity",
	)
	if err != nil {
		return nil, false, err
	}
	defer release()

	if err := cmd.Run(); err != nil {
		stderrText := stderr.String()
		if _, ok := errors.AsType[*exec.ExitError](err); ok && isNoUpstreamMessage(stderrText) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf(
			"git rev-list: %w: %s", err, strings.TrimSpace(stderrText),
		)
	}

	// rev-list emits one full SHA per line and never embeds whitespace, so
	// Fields cleanly tokenizes the output regardless of trailing newlines.
	shas := strings.Fields(stdout.String())
	unpushed := make(map[string]struct{}, len(shas))
	for _, sha := range shas {
		unpushed[sha] = struct{}{}
	}
	return unpushed, true, nil
}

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
	cmd := workspaceGitCommand(ctx, ws.WorktreePath, args...)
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

// isNoUpstreamMessage matches the stderr texts git uses when the
// current branch has no `@{upstream}` configured.
func isNoUpstreamMessage(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "no upstream configured") ||
		strings.Contains(s, "unknown revision") ||
		strings.Contains(s, "no such ref") ||
		strings.Contains(s, "ambiguous argument") ||
		strings.Contains(s, "head does not point to a branch")
}
