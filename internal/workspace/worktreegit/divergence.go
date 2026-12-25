package worktreegit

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

// UpstreamDivergence computes ahead/behind counts between the
// worktree at dir and its `@{upstream}` tracking branch.
//
// The second return value is false when upstream data is unavailable — either
// HEAD is detached or the branch has no upstream configured. Those are normal
// states, not errors. The error return is reserved for unexpected git failures
// (missing worktree, command crashed, parse failure).
func UpstreamDivergence(
	ctx context.Context, dir string,
) (Divergence, bool, error) {
	_, div, ok, err := ResolveUpstreamDivergence(ctx, dir)
	return div, ok, err
}

// ResolveUpstreamDivergence is UpstreamDivergence that also returns the
// revision it compared with, for callers that go on to diff or list against it.
func ResolveUpstreamDivergence(
	ctx context.Context, dir string,
) (string, Divergence, bool, error) {
	div, ok, err := DivergenceFrom(ctx, dir, "@{upstream}")
	if !errors.Is(err, errUpstreamNotStored) {
		return "@{upstream}", div, ok, err
	}
	// Branch sync keeps the tracking ref even when the saved fetch configuration
	// does not cover the branch, so read it directly.
	upstream, err := CurrentUpstream(ctx, dir)
	if errors.Is(err, ErrNoUpstream) {
		return "", Divergence{}, false, nil
	}
	if err != nil {
		return "", Divergence{}, false, err
	}
	div, ok, err = DivergenceFrom(ctx, dir, upstream.TrackingRef())
	return upstream.TrackingRef(), div, ok, err
}

// DivergenceFromRef computes ahead/behind counts between the worktree
// at dir and a fully qualified local ref. A fork pull-request branch has no
// upstream, so the provider's merge-request head ref is the only local record
// of where the pull request points. Like the upstream probe it never contacts
// a remote: the counts are as fresh as the last fetch of ref.
//
// The second return value is false when ref does not exist locally.
func DivergenceFromRef(
	ctx context.Context, dir, ref string,
) (Divergence, bool, error) {
	if !strings.HasPrefix(ref, "refs/") {
		return Divergence{}, false, fmt.Errorf(
			"divergence ref %q is not fully qualified", ref,
		)
	}
	return DivergenceFrom(ctx, dir, ref)
}

func DivergenceFrom(
	ctx context.Context, dir, base string,
) (Divergence, bool, error) {
	if dir == "" {
		return Divergence{}, false, errors.New("empty worktree dir")
	}

	cmd := Command(
		ctx, dir,
		"rev-list", "--left-right", "--count",
		base+"...HEAD",
	)
	cmd.Env = append(cmd.Env, "LC_ALL=C") // The checks below match Git's English messages.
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

// UnpushedSHAs returns the set of commit SHAs reachable from the
// worktree's HEAD but not from its `@{upstream}` tracking branch — the commits
// that have not been pushed yet.
//
// The second return value is false when upstream data is unavailable because
// HEAD is detached or the branch has no upstream configured. Callers cannot
// infer push status in that case: a fresh branch has pushed nothing, but a fork
// PR head also has no upstream while already existing on a remote. The error
// return is reserved for unexpected git failures.
func UnpushedSHAs(
	ctx context.Context, dir string,
) (map[string]struct{}, bool, error) {
	base, _, ok, err := ResolveUpstreamDivergence(ctx, dir)
	if err != nil || !ok {
		return nil, false, err
	}
	out, err := Output(ctx, dir, "rev-list", base+"..HEAD")
	if err != nil {
		return nil, false, fmt.Errorf("git rev-list: %w", err)
	}

	// rev-list emits one full SHA per line and never embeds whitespace, so
	// Fields cleanly tokenizes the output regardless of trailing newlines.
	shas := strings.Fields(string(out))
	unpushed := make(map[string]struct{}, len(shas))
	for _, sha := range shas {
		unpushed[sha] = struct{}{}
	}
	return unpushed, true, nil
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
