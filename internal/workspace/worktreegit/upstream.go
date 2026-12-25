package worktreegit

import (
	"context"
	"errors"
	"fmt"
	"strings"
) // ErrNoUpstream means the branch names no remote branch to sync with.
var ErrNoUpstream = errors.New("worktree branch has no upstream")

// Upstream is the remote branch that a local branch tracks.
type Upstream struct {
	Remote string
	Branch string
}

// TrackingRef returns the full name of the remote-tracking ref.
func (u Upstream) TrackingRef() string {
	return "refs/remotes/" + u.Remote + "/" + u.Branch
}

// CurrentUpstream returns the upstream of the branch checked out in dir.
func CurrentUpstream(ctx context.Context, dir string) (Upstream, error) {
	out, err := CombinedOutput(ctx, dir, "branch", "--show-current")
	if err != nil {
		return Upstream{}, fmt.Errorf("git branch --show-current: %w", err)
	}
	branch := strings.TrimSpace(out)
	if branch == "" {
		return Upstream{}, ErrNoUpstream
	}
	return UpstreamOf(ctx, dir, branch)
}

// UpstreamOf returns the upstream of branch in the repository at dir.
func UpstreamOf(ctx context.Context, dir, branch string) (Upstream, error) {
	remote, err := CombinedOutput(ctx, dir, "config", "--get", "branch."+branch+".remote")
	if err != nil {
		return Upstream{}, fmt.Errorf("%w: branch %s", ErrNoUpstream, branch)
	}
	mergeRef, err := CombinedOutput(ctx, dir, "config", "--get", "branch."+branch+".merge")
	if err != nil {
		return Upstream{}, fmt.Errorf("%w: branch %s", ErrNoUpstream, branch)
	}
	// A pull request ref such as refs/pull/7/head names no branch to sync with.
	if ref := strings.TrimSpace(mergeRef); strings.HasPrefix(ref, "refs/") && !strings.HasPrefix(ref, "refs/heads/") {
		return Upstream{}, fmt.Errorf("%w: branch %s tracks %s", ErrNoUpstream, branch, ref)
	}
	upstream := Upstream{
		Remote: strings.TrimSpace(remote),
		Branch: strings.TrimPrefix(strings.TrimSpace(mergeRef), "refs/heads/"),
	}
	if upstream.Remote == "" || upstream.Branch == "" {
		return Upstream{}, fmt.Errorf("%w: branch %s", ErrNoUpstream, branch)
	}
	if upstream.Remote == "." {
		return Upstream{}, fmt.Errorf(
			"%w: branch %s tracks unsupported remote %s",
			ErrNoUpstream, branch, upstream.Remote,
		)
	}
	return upstream, nil
}

// UpstreamState is what a branch is configured to track.
type UpstreamState struct {
	BranchName  string
	RemoteName  string
	RemoteURL   string
	HasTracking bool
}

// BranchName returns the checked-out branch, or empty for a detached HEAD.
func BranchName(
	ctx context.Context,
	dir string,
) (string, error) {
	out, err := UncappedOutput(ctx, dir, "branch", "--show-current")
	if err != nil {
		return "", fmt.Errorf("git branch --show-current: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// ReadUpstreamState returns a state without tracking when branch has no upstream
// or tracks another local branch.
func ReadUpstreamState(
	ctx context.Context,
	dir, branch string,
) (UpstreamState, error) {
	state := UpstreamState{}
	remoteName, remoteErr := ConfigValue(
		ctx, dir, "branch."+branch+".remote",
	)
	mergeRef, mergeErr := ConfigValue(
		ctx, dir, "branch."+branch+".merge",
	)
	// Git uses "." when the upstream is another local branch.
	if remoteErr == nil && mergeErr == nil && remoteName != "." {
		state.HasTracking = true
		state.RemoteName = remoteName
		state.BranchName = strings.TrimPrefix(mergeRef, "refs/heads/")
		remoteURL, err := RemoteURL(ctx, dir, remoteName)
		if err != nil {
			return state, fmt.Errorf("git remote get-url %q: %w", remoteName, err)
		}
		state.RemoteURL = remoteURL
		return state, nil
	}
	return state, nil
}
