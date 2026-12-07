package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"go.kenn.io/forge/internal/db"
)

// ExternalWorktreePR is the open pull request a worktree outside Forge holds
// the head branch of.
type ExternalWorktreePR struct {
	WorktreePath string
	Branch       string
	Identity     db.PlatformIdentity
	Number       int
}

// FindExternalWorktreePR finds the pull request whose head the checkout at cwd
// holds. A remote URL names only a route, so a match also needs the pull
// request's head commit in the checkout's history: a reused branch name on an
// unrelated checkout never matches. Anything ambiguous matches nothing.
func (m *PRMonitor) FindExternalWorktreePR(
	ctx context.Context, cwd string, identify func(remoteURL string) *db.PlatformIdentity,
) (*ExternalWorktreePR, error) {
	root, err := externalWorktreeRoot(ctx, cwd)
	if err != nil || root == "" {
		return nil, err
	}
	branch, err := gitBranchName(ctx, root)
	if err != nil {
		return nil, err
	}
	if branch == "" {
		return nil, nil
	}
	remotes, err := gitOutput(ctx, root, "remote")
	if err != nil {
		return nil, fmt.Errorf("list remotes: %w", err)
	}
	var found *ExternalWorktreePR
	seen := make(map[db.PlatformIdentity]bool)
	for remote := range strings.FieldsSeq(remotes) {
		url, err := gitRemoteURL(ctx, root, remote)
		if err != nil {
			return nil, fmt.Errorf("read remote %s: %w", remote, err)
		}
		identity := identify(url)
		if identity == nil || seen[*identity] {
			continue
		}
		seen[*identity] = true
		mr, err := m.externalWorktreePR(ctx, &Workspace{
			Platform: identity.Platform, PlatformHost: identity.Host,
			RepoOwner: identity.Owner, RepoName: identity.Name,
			ItemType: db.WorkspaceItemTypeAdHoc, WorktreePath: root,
		}, branch)
		if err != nil {
			return nil, err
		}
		if mr == nil {
			continue
		}
		if found != nil {
			return nil, nil
		}
		found = &ExternalWorktreePR{WorktreePath: root, Branch: branch, Identity: *identity, Number: mr.Number}
	}
	return found, nil
}

// externalWorktreePR returns the open pull request ws's checkout holds the head
// of. Beyond the upstream and exact-head matches a Forge workspace uses, an
// agent may have committed past the head it pushed without setting an
// upstream, so a single same-branch pull request whose head the checkout's
// history holds matches too.
func (m *PRMonitor) externalWorktreePR(ctx context.Context, ws *Workspace, branch string) (*db.MergeRequest, error) {
	mr, err := m.detectWorktreePR(ctx, ws)
	if err != nil || mr != nil {
		if mr != nil && !worktreeHoldsCommit(ctx, ws.WorktreePath, mr.PlatformHeadSHA) {
			mr = nil
		}
		return mr, err
	}
	candidates, err := m.listOpenPullCandidates(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("list merge requests: %w", err)
	}
	upstream, err := gitUpstreamState(ctx, ws.WorktreePath, branch)
	if err != nil {
		return nil, err
	}
	var found *db.MergeRequest
	for i := range candidates {
		candidate := &candidates[i]
		if candidate.HeadBranch != branch || strings.TrimSpace(candidate.PlatformHeadSHA) == "" ||
			!localBranchCandidateMatchesUpstream(ws.Platform, ws.PlatformHost, *candidate, upstream) ||
			!worktreeHoldsCommit(ctx, ws.WorktreePath, candidate.PlatformHeadSHA) {
			continue
		}
		if found != nil {
			return nil, nil
		}
		found = candidate
	}
	return found, nil
}

// LinkedWorktreeRoot returns the resolved root of the linked worktree (one
// made by `git worktree add`) that holds dir. It returns empty when dir is in
// no checkout, or in a repository's main checkout, which moves between
// branches as its owner works.
func LinkedWorktreeRoot(ctx context.Context, dir string) (string, error) {
	out, err := gitOutput(ctx, dir, "rev-parse", "--show-toplevel")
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
	dirs, err := gitOutput(ctx, root, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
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

// externalWorktreeRoot returns the resolved root of the checkout holding cwd, or
// empty when cwd is in no checkout.
func externalWorktreeRoot(ctx context.Context, cwd string) (string, error) {
	output, err := gitOutput(ctx, cwd, "rev-parse", "--show-toplevel")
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

// worktreeHoldsCommit reports whether sha is in the history of the checkout's
// HEAD. A provider that reports no head commit leaves only the branch to go by.
func worktreeHoldsCommit(ctx context.Context, root, sha string) bool {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return true
	}
	_, err := gitOutput(ctx, root, "merge-base", "--is-ancestor", sha, "HEAD")
	return err == nil
}

// setupExternalWorktree readies a workspace on a worktree Forge did not create.
// It changes nothing in the checkout: no fetch, branch move, or Git config.
func (m *Manager) setupExternalWorktree(ctx context.Context, ws *Workspace) error {
	info, err := os.Lstat(ws.WorktreePath)
	if err != nil {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, fmt.Errorf("external worktree: %w", err))
	}
	if !info.IsDir() {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, fmt.Errorf("external worktree %s is not a directory", ws.WorktreePath))
	}
	root, err := externalWorktreeRoot(ctx, ws.WorktreePath)
	if err != nil {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, err)
	}
	if root != ws.WorktreePath {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, fmt.Errorf("external worktree %s is no longer a checkout root", ws.WorktreePath))
	}
	branch, err := gitBranchName(ctx, root)
	if err != nil {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, err)
	}
	if branch != ws.WorkspaceBranch {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, fmt.Errorf("external worktree %s moved from branch %q to %q", ws.WorktreePath, ws.WorkspaceBranch, branch))
	}
	if err := m.EnsureTerminal(ctx, ws); err != nil {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageTmuxSession, err)
	}
	m.recordSetupEvent(ctx, ws.ID, workspaceSetupStageSetup, "ready", "workspace ready")
	if err := m.updateWorkspaceStatus(ctx, ws.ID, "ready", nil); err != nil {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageSetup, fmt.Errorf("update status to ready: %w", err))
	}
	ws.Status = "ready"
	return nil
}
