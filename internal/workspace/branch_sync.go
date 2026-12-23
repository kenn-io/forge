package workspace

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/kwt/worktree"
)

var (
	ErrWorktreeDirty      = errors.New("worktree has uncommitted changes")
	ErrWorktreeDiverged   = errors.New("worktree branch diverged from upstream")
	ErrWorktreeNoUpstream = errors.New("worktree branch has no upstream")
	ErrWorktreeInSync     = errors.New("worktree branch is already in sync")
	ErrWorktreeMoved      = errors.New("worktree switched branches or commits during sync; try again")
)

type branchUpstream struct {
	remote string
	branch string
}

func (u branchUpstream) trackingRef() string {
	return "refs/remotes/" + u.remote + "/" + u.branch
}

// worktreeCheckout is what a worktree has checked out: the full branch ref and
// its commit.
type worktreeCheckout struct {
	ref    string
	commit string
}

func readWorktreeCheckout(ctx context.Context, dir string) (worktreeCheckout, error) {
	out, err := worktreeGitOutput(ctx, dir, "rev-parse", "HEAD", "--symbolic-full-name", "HEAD")
	if err != nil {
		return worktreeCheckout{}, fmt.Errorf("read worktree checkout: %w", err)
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 {
		return worktreeCheckout{}, fmt.Errorf("read worktree checkout: unexpected rev-parse output: %q", out)
	}
	return worktreeCheckout{commit: fields[0], ref: fields[1]}, nil
}

// networkedBranchGit runs a branch-sync git command that contacts the remote
// (fetch, push, or ls-remote) in the worktree dir. Successful stdout is used
// only for explicit read queries and is never returned through the API.
type networkedBranchGit func(ctx context.Context, dir, remote string, args ...string) (string, error)

// branchSyncGit returns the runner used for the networked steps of branch
// push/pull. For provider workspaces with clone management it routes fetch and push through
// the authenticated gitclone runner so the provider host's PAT or GitHub App
// credential is injected, expired tokens are re-resolved on auth failure, and
// raw git remote output is redacted out of returned errors. Project-backed
// workspaces and callers without clone management use plain git, which carries
// no injected credential.
func (m *Manager) branchSyncGit(
	platformName, platformHost, owner, name string, localProject bool,
) networkedBranchGit {
	if m.clones == nil || localProject {
		return func(ctx context.Context, dir, _ string, args ...string) (string, error) {
			cmd := workspaceGitCommand(ctx, dir, args...)
			out, err := procutil.Output(ctx, cmd, "git subprocess capacity")
			if err == nil {
				return string(out), nil
			}
			if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
				stderr := strings.TrimSpace(string(exitErr.Stderr))
				if stderr != "" {
					return string(out), fmt.Errorf("%w: %s", err, stderr)
				}
			}
			return string(out), err
		}
	}
	return func(ctx context.Context, dir, remote string, args ...string) (string, error) {
		out, err := m.clones.RunGitForNamedRemote(
			ctx, platformName, platformHost, owner, name,
			remote, dir, args...,
		)
		return string(out), err
	}
}

// PushWorktreeBranch pushes the current branch to its configured upstream.
// This is a user-triggered git operation, so it intentionally uses normal git
// hook behavior instead of the internal no-hooks mutation helper. The fetch
// and push are networked: they run through the host's authenticated git runner
// so managed HTTPS workspaces inject the provider credential, and the push is
// marked as a mutation so it stays on the user's own PAT chain rather than a
// GitHub App installation token.
func (m *Manager) PushWorktreeBranch(
	ctx context.Context,
	workspaceID, platformName, platformHost, owner, name, dir string,
) error {
	validated, requireCredential, err := m.validateBranchSyncLaunchSpec(ctx, workspaceID)
	if err != nil {
		return err
	}
	if validated != nil {
		platformName = validated.Platform
		platformHost = validated.PlatformHost
		owner = validated.RepoOwner
		name = validated.RepoName
		dir = validated.WorktreePath
	}
	if requireCredential {
		ctx = gitclone.WithRequiredCredential(ctx)
	}
	run := m.branchSyncGit(platformName, platformHost, owner, name, validated != nil && validated.ProjectID != "")
	return pushWorktreeBranch(ctx, m.branchSyncFetchRecovery(run, validated), dir)
}

// PullWorktreeBranch fast-forwards the current branch from its configured
// upstream. It rejects dirty or diverged worktrees so the UI action cannot
// silently merge, rebase, or overwrite local work. The upstream refresh is
// networked and runs through the host's authenticated git runner; the merge
// itself is local, of the commit that fetch stored.
func (m *Manager) PullWorktreeBranch(
	ctx context.Context,
	workspaceID, platformName, platformHost, owner, name, dir string,
) error {
	validated, requireCredential, err := m.validateBranchSyncLaunchSpec(ctx, workspaceID)
	if err != nil {
		return err
	}
	if validated != nil {
		platformName = validated.Platform
		platformHost = validated.PlatformHost
		owner = validated.RepoOwner
		name = validated.RepoName
		dir = validated.WorktreePath
	}
	if requireCredential {
		ctx = gitclone.WithRequiredCredential(ctx)
	}
	run := m.branchSyncGit(platformName, platformHost, owner, name, validated != nil && validated.ProjectID != "")
	return pullWorktreeBranch(ctx, m.branchSyncFetchRecovery(run, validated), dir)
}

func (m *Manager) branchSyncFetchRecovery(run networkedBranchGit, ws *Workspace) networkedBranchGit {
	if ws == nil || m.clones == nil {
		return run
	}
	return func(ctx context.Context, dir, remote string, args ...string) (string, error) {
		if len(args) == 0 || args[0] != "fetch" {
			return run(ctx, dir, remote, args...)
		}
		commonDir, err := worktreeCommonGitDir(ctx, dir)
		if err != nil {
			return "", err
		}
		managed, err := m.existingWorktreeUsesManagedClone(ctx, commonDir, ws)
		if err != nil || !managed {
			return run(ctx, dir, remote, args...)
		}
		var out []byte
		err = m.withRepoLockForGitDir(ctx, commonDir, func(*worktree.Scope) error {
			if err := m.revalidateExistingWorkspaceWorktree(ctx, commonDir, false, ws); err != nil {
				return err
			}
			out, err = gitclone.WithFetchLockRecoveryLocked(ctx, commonDir, func(ctx context.Context) ([]byte, error) {
				result, err := run(ctx, dir, remote, args...)
				return []byte(result), err
			})
			return err
		})
		return string(out), err
	}
}

func (m *Manager) validateBranchSyncLaunchSpec(
	ctx context.Context, workspaceID string,
) (*Workspace, bool, error) {
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" {
		return nil, false, nil
	}
	if m == nil || m.db == nil {
		return nil, false, ErrWorkspaceNotFound
	}
	workspace, err := m.db.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, false, fmt.Errorf("get workspace for branch synchronization: %w", err)
	}
	if workspace == nil {
		return nil, false, ErrWorkspaceNotFound
	}
	if m.executionWorker.Enabled {
		// The broker rechecks repository access for every network operation.
		// A source-context lease is needed for setup, not an existing checkout.
		return workspace, true, m.verifyWorkspaceRepository(ctx, workspace)
	}
	spec, err := m.RequireWorkspaceLaunchSpec(ctx, workspace)
	return workspace, spec != nil && m.requireProviderCredential, err
}

func pushWorktreeBranch(
	ctx context.Context,
	run networkedBranchGit,
	dir string,
) error {
	start, upstream, err := startBranchSync(ctx, dir)
	if err != nil {
		return err
	}
	upstreamExists, err := remoteBranchExists(ctx, run, dir, upstream)
	if err != nil {
		return err
	}
	if !upstreamExists {
		now, err := readWorktreeCheckout(ctx, dir)
		if err != nil {
			return err
		}
		if now != start {
			return ErrWorktreeMoved
		}
		return pushBranch(ctx, run, dir, start.commit, upstream)
	}
	fetched, err := fetchBranchUpstream(ctx, run, dir, upstream)
	if err != nil {
		return err
	}
	div, err := branchSyncDivergence(ctx, dir, start, fetched)
	if err != nil {
		return err
	}
	if div.Behind > 0 {
		return fmt.Errorf("%w: %d ahead, %d behind", ErrWorktreeDiverged, div.Ahead, div.Behind)
	}
	if div.Ahead == 0 {
		return ErrWorktreeInSync
	}
	return pushBranch(ctx, run, dir, start.commit, upstream)
}

func remoteBranchExists(
	ctx context.Context,
	run networkedBranchGit,
	dir string,
	upstream branchUpstream,
) (bool, error) {
	ref := "refs/heads/" + upstream.branch
	out, err := run(ctx, dir, upstream.remote, "ls-remote", "--heads", upstream.remote, ref)
	if err != nil {
		return false, fmt.Errorf("check remote branch: %w", err)
	}
	if strings.TrimSpace(out) == "" {
		return false, nil
	}
	fields := strings.Fields(out)
	if len(fields) != 2 || fields[1] != ref {
		return false, errors.New("check remote branch: unexpected ls-remote output")
	}
	return true, nil
}

func branchUpstreamExists(ctx context.Context, dir string, upstream branchUpstream) (bool, error) {
	ref := upstream.trackingRef()
	out, err := gitCombinedOutput(ctx, dir, "for-each-ref", "--format=%(refname)", ref)
	if err != nil {
		return false, fmt.Errorf("check branch upstream: %w", err)
	}
	return strings.TrimSpace(out) == ref, nil
}

// WorktreeBranchUpstreamMissing reports whether the current branch has a
// named upstream configured but its local remote-tracking ref does not exist.
func WorktreeBranchUpstreamMissing(ctx context.Context, dir string) (bool, error) {
	upstream, err := currentBranchUpstream(ctx, dir)
	if err != nil {
		if errors.Is(err, ErrWorktreeNoUpstream) {
			return false, nil
		}
		return false, err
	}
	exists, err := branchUpstreamExists(ctx, dir, upstream)
	return !exists, err
}

func pushBranch(ctx context.Context, run networkedBranchGit, dir, commit string, upstream branchUpstream) error {
	// A failed read leaves this empty, which update-ref takes as "must not exist".
	tracked, _ := worktreeGitOutput(ctx, dir, "rev-parse", "--verify", "--quiet", upstream.trackingRef())
	// User-triggered pushes retain mutation authentication.
	if _, err := run(
		tokenauth.WithMutationAuth(ctx), dir, upstream.remote,
		"push", upstream.remote, commit+":refs/heads/"+upstream.branch,
	); err != nil {
		return fmt.Errorf("git push: %w", err)
	}
	// Git updates the tracking ref itself only when the saved fetch configuration
	// covers the branch. Record the acknowledged push without another fetch. This
	// fails when Git or a concurrent fetch already moved the ref, which is fine:
	// the push has succeeded either way.
	_, _ = worktreeGitOutput(
		ctx, dir, "update-ref", upstream.trackingRef(), commit, strings.TrimSpace(string(tracked)),
	)
	return nil
}

func pullWorktreeBranch(ctx context.Context, run networkedBranchGit, dir string) error {
	start, upstream, err := startBranchSync(ctx, dir)
	if err != nil {
		return err
	}
	fetched, err := fetchBranchUpstream(ctx, run, dir, upstream)
	if err != nil {
		return err
	}
	div, err := branchSyncDivergence(ctx, dir, start, fetched)
	if err != nil {
		return err
	}
	if div.Ahead > 0 {
		return fmt.Errorf("%w: %d ahead, %d behind", ErrWorktreeDiverged, div.Ahead, div.Behind)
	}
	if div.Behind == 0 {
		return ErrWorktreeInSync
	}
	if _, err := gitCombinedOutput(ctx, dir, "merge", "--ff-only", fetched); err != nil {
		return fmt.Errorf("git merge --ff-only upstream: %w", err)
	}
	return nil
}

// startBranchSync reads what the sync will act on and refuses a dirty worktree.
// The checkout comes first and names the branch for every later step, so a
// switch at any point is caught before the merge or push.
func startBranchSync(ctx context.Context, dir string) (worktreeCheckout, branchUpstream, error) {
	start, err := readWorktreeCheckout(ctx, dir)
	if err != nil {
		return worktreeCheckout{}, branchUpstream{}, err
	}
	if err := ensureBranchSyncClean(ctx, dir); err != nil {
		return worktreeCheckout{}, branchUpstream{}, err
	}
	branch, ok := strings.CutPrefix(start.ref, "refs/heads/")
	if !ok {
		return worktreeCheckout{}, branchUpstream{}, ErrWorktreeNoUpstream
	}
	upstream, err := upstreamOfBranch(ctx, dir, branch)
	return start, upstream, err
}

func ensureBranchSyncClean(ctx context.Context, dir string) error {
	dirty, err := dirtyFiles(ctx, dir, false)
	if err != nil {
		return fmt.Errorf("check worktree dirty state: %w", err)
	}
	if len(dirty) > 0 {
		return fmt.Errorf("%w: %s", ErrWorktreeDirty, strings.Join(dirty, ", "))
	}
	return nil
}

func currentBranchUpstream(ctx context.Context, dir string) (branchUpstream, error) {
	out, err := gitCombinedOutput(ctx, dir, "branch", "--show-current")
	if err != nil {
		return branchUpstream{}, fmt.Errorf("git branch --show-current: %w", err)
	}
	branch := strings.TrimSpace(out)
	if branch == "" {
		return branchUpstream{}, ErrWorktreeNoUpstream
	}
	return upstreamOfBranch(ctx, dir, branch)
}

func upstreamOfBranch(ctx context.Context, dir, branch string) (branchUpstream, error) {
	remote, err := gitCombinedOutput(ctx, dir, "config", "--get", "branch."+branch+".remote")
	if err != nil {
		return branchUpstream{}, fmt.Errorf("%w: branch %s", ErrWorktreeNoUpstream, branch)
	}
	mergeRef, err := gitCombinedOutput(ctx, dir, "config", "--get", "branch."+branch+".merge")
	if err != nil {
		return branchUpstream{}, fmt.Errorf("%w: branch %s", ErrWorktreeNoUpstream, branch)
	}
	// A pull request ref such as refs/pull/7/head names no branch to sync with.
	if ref := strings.TrimSpace(mergeRef); strings.HasPrefix(ref, "refs/") && !strings.HasPrefix(ref, "refs/heads/") {
		return branchUpstream{}, fmt.Errorf("%w: branch %s tracks %s", ErrWorktreeNoUpstream, branch, ref)
	}
	upstream := branchUpstream{
		remote: strings.TrimSpace(remote),
		branch: strings.TrimPrefix(strings.TrimSpace(mergeRef), "refs/heads/"),
	}
	if upstream.remote == "" || upstream.branch == "" {
		return branchUpstream{}, fmt.Errorf("%w: branch %s", ErrWorktreeNoUpstream, branch)
	}
	if upstream.remote == "." {
		return branchUpstream{}, fmt.Errorf(
			"%w: branch %s tracks unsupported remote %s",
			ErrWorktreeNoUpstream, branch, upstream.remote,
		)
	}
	return upstream, nil
}

// fetchBranchUpstream fetches the upstream branch and returns the commit now in
// its tracking ref. It names that ref itself because @{upstream} depends on the
// saved fetch configuration, which may not cover the branch.
func fetchBranchUpstream(
	ctx context.Context, run networkedBranchGit, dir string, upstream branchUpstream,
) (string, error) {
	refspec := "+refs/heads/" + upstream.branch + ":" + upstream.trackingRef()
	if _, err := run(ctx, dir, upstream.remote, "fetch", "--prune", upstream.remote, refspec); err != nil {
		return "", fmt.Errorf("git fetch %s %s: %w", upstream.remote, upstream.branch, err)
	}
	out, err := worktreeGitOutput(ctx, dir, "rev-parse", "--verify", upstream.trackingRef()+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("read fetched branch %s: %w", upstream.trackingRef(), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// branchSyncDivergence compares the worktree with the fetched commit, then
// checks that the worktree still has the starting checkout. A concurrent pull
// that already brought the same branch level is in sync, not a moved worktree.
func branchSyncDivergence(
	ctx context.Context, dir string, start worktreeCheckout, fetched string,
) (Divergence, error) {
	div, ok, err := worktreeDivergenceFrom(ctx, dir, fetched)
	if err != nil {
		return Divergence{}, err
	}
	if !ok {
		return Divergence{}, ErrWorktreeNoUpstream
	}
	now, err := readWorktreeCheckout(ctx, dir)
	if err != nil {
		return Divergence{}, err
	}
	if now.ref != start.ref || (now.commit != start.commit && div != Divergence{}) {
		return Divergence{}, ErrWorktreeMoved
	}
	return div, nil
}
