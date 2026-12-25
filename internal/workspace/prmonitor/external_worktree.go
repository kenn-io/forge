package prmonitor

import (
	"context"
	"fmt"
	"strings"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/worktreegit"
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
func (m *Monitor) FindExternalWorktreePR(
	ctx context.Context, cwd string, identify func(remoteURL string) *db.PlatformIdentity,
) (*ExternalWorktreePR, error) {
	root, err := worktreegit.Root(ctx, cwd)
	if err != nil || root == "" {
		return nil, err
	}
	branch, err := worktreegit.BranchName(ctx, root)
	if err != nil {
		return nil, err
	}
	if branch == "" {
		return nil, nil
	}
	remotes, err := worktreegit.UncappedOutput(ctx, root, "remote")
	if err != nil {
		return nil, fmt.Errorf("list remotes: %w", err)
	}
	var found *ExternalWorktreePR
	seen := make(map[db.PlatformIdentity]bool)
	for remote := range strings.FieldsSeq(remotes) {
		url, err := worktreegit.RemoteURL(ctx, root, remote)
		if err != nil {
			return nil, fmt.Errorf("read remote %s: %w", remote, err)
		}
		identity := identify(url)
		if identity == nil || seen[*identity] {
			continue
		}
		seen[*identity] = true
		mr, err := m.externalWorktreePR(ctx, &workspace.Workspace{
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
func (m *Monitor) externalWorktreePR(ctx context.Context, ws *workspace.Workspace, branch string) (*db.MergeRequest, error) {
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
	upstream, err := worktreegit.ReadUpstreamState(ctx, ws.WorktreePath, branch)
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

// worktreeHoldsCommit reports whether sha is in the history of the checkout's
// HEAD. A provider that reports no head commit leaves only the branch to go by.
func worktreeHoldsCommit(ctx context.Context, root, sha string) bool {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return true
	}
	_, err := worktreegit.UncappedOutput(ctx, root, "merge-base", "--is-ancestor", sha, "HEAD")
	return err == nil
}
