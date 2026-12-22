package workspace

import (
	"context"
	"fmt"
	"strings"

	"go.kenn.io/forge/internal/db"
	gitworktree "go.kenn.io/kit/git/worktree"
)

// LocalOnlyCommits counts the commits that deleting these workspaces would
// leave unreachable: those held only by the branches and checkouts that delete
// removes. A commit shared by several of the workspaces counts once. skipDirty
// leaves out the workspaces that a delete without force keeps. It changes
// nothing on disk, and a Git failure is an error, never a zero count.
func (m *Manager) LocalOnlyCommits(
	ctx context.Context, ids []string, skipDirty bool,
) (int, error) {
	repositories := map[string][]*Workspace{}
	for _, id := range ids {
		ws, err := m.db.GetWorkspace(ctx, id)
		if err != nil {
			return 0, fmt.Errorf("get workspace: %w", err)
		}
		// Delete removes no branch for these.
		if ws == nil || ws.ExternalWorktree || workspaceRequiresExistingDirectory(ws) {
			continue
		}
		if skipDirty && len(m.unforcedDeleteBlockers(ctx, ws)) > 0 {
			continue
		}
		repository, ok, err := m.workspaceRemovalRepository(ctx, ws)
		if err != nil {
			return 0, fmt.Errorf("find repository of workspace %s: %w", ws.ID, err)
		}
		if ok {
			repositories[repository] = append(repositories[repository], ws)
		}
	}

	commits := map[string]struct{}{}
	for repository, workspaces := range repositories {
		shas, err := localOnlyRepositoryCommits(ctx, repository, workspaces, "")
		if err != nil {
			return 0, err
		}
		for _, sha := range shas {
			commits[sha] = struct{}{}
		}
	}
	return len(commits), nil
}

// workspaceRemovalRepository returns the common Git directory that delete would
// remove the workspace's branches from.
func (m *Manager) workspaceRemovalRepository(
	ctx context.Context, ws *Workspace,
) (string, bool, error) {
	gitDir, ok, err := m.workspaceCleanupGitDir(ctx, ws)
	if err == nil && !ok {
		gitDir, ok, err = m.workspaceRegisteredCleanupGitDir(ctx, ws)
	}
	if err != nil || !ok {
		return "", false, err
	}
	commonDir, err := worktreeCommonGitDir(ctx, gitDir)
	if err != nil {
		return "", false, err
	}
	commonDir, err = canonicalFilesystemPath(commonDir)
	return commonDir, err == nil, err
}

// commitsAtRisk reports what a delete of ws must keep so that no commit becomes
// unreachable: the branch it would remove, or, as blockers, the whole workspace
// when its detached HEAD holds the commits. A check that fails keeps them.
func (m *Manager) commitsAtRisk(
	ctx context.Context, repository string, ws *Workspace,
) (keepBranch bool, blockers []string) {
	// A squash or rebase merge leaves the branch's own commits out of the base,
	// but the provider keeps the pull request head.
	head := m.storedPullHead(ctx, repository, ws)
	lost, err := localOnlyRepositoryCommits(ctx, repository, []*Workspace{ws}, head)
	if err == nil && len(lost) == 0 {
		return false, nil
	}
	branchKept := *ws
	branchKept.WorkspaceBranch = ""
	lost, err = localOnlyRepositoryCommits(ctx, repository, []*Workspace{&branchKept}, head)
	if err != nil {
		return true, []string{fmt.Sprintf("(commit check failed: %v)", err)}
	}
	if len(lost) > 0 {
		return true, []string{fmt.Sprintf("(no branch holds the commits on its detached HEAD: %d)", len(lost))}
	}
	return true, nil
}

// storedPullHead returns the head Forge last stored for the workspace's pull
// request, or "" when it is unknown or repository lacks that commit.
func (m *Manager) storedPullHead(ctx context.Context, repository string, ws *Workspace) string {
	number := ws.AssociatedPRNumber
	if ws.ItemType == db.WorkspaceItemTypePullRequest {
		number = &ws.ItemNumber
	}
	if number == nil {
		return ""
	}
	mr, err := m.db.GetMergeRequestByRepoIDAndNumber(ctx, ws.RepoID, *number)
	if err != nil || mr == nil || mr.PlatformHeadSHA == "" {
		return ""
	}
	sha, _, _ := gitRefSHA(ctx, repository, mr.PlatformHeadSHA)
	return sha
}

// localOnlyRepositoryCommits lists the commits that only the workspaces'
// checkouts and removable branches hold. Commits reachable from pullHead, if
// set, count as held elsewhere.
func localOnlyRepositoryCommits(
	ctx context.Context, repository string, workspaces []*Workspace, pullHead string,
) ([]string, error) {
	checkouts := map[string]bool{}
	branches := map[string]bool{}
	for _, ws := range workspaces {
		// Resolves symlinked parents even when the checkout folder is gone.
		path, err := canonicalWorktreeListPath(ws.WorktreePath)
		if err != nil {
			return nil, err
		}
		checkouts[path] = true
		for _, branch := range workspaceRemovalBranches(ws, ws.WorkspaceBranch) {
			branches[branch.Name] = true
		}
	}

	list, err := worktreeGitOutput(ctx, repository, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", err)
	}
	var tips, held []string
	if pullHead != "" {
		held = append(held, pullHead)
	}
	for _, entry := range gitworktree.ParsePorcelain(string(list)) {
		// An unborn HEAD is all zeros and names no commit.
		if entry.Bare || strings.Trim(entry.Head, "0") == "" {
			continue
		}
		path, err := canonicalWorktreeListPath(entry.Path)
		if err != nil {
			return nil, err
		}
		switch {
		case checkouts[path]:
			tips = append(tips, entry.Head)
		// Git keeps a branch that another checkout has out.
		case !entry.Prunable || entry.Branch != "":
			held = append(held, entry.Head)
		}
	}

	var excludes []string
	for branch := range branches {
		sha, ok, err := gitRefSHA(ctx, repository, "refs/heads/"+branch)
		if err != nil {
			return nil, fmt.Errorf("resolve branch %s: %w", branch, err)
		}
		if ok {
			tips = append(tips, sha)
			excludes = append(excludes, "--exclude=refs/heads/"+branch)
		}
	}
	if len(tips) == 0 {
		return nil, nil
	}

	// --exclude applies only to the next ref option, here --glob.
	args := append([]string{"rev-list"}, tips...)
	args = append(args, "--not")
	args = append(args, excludes...)
	args = append(args, "--glob=refs/*")
	args = append(args, held...)
	out, err := worktreeGitOutput(ctx, repository, args...)
	if err != nil {
		return nil, fmt.Errorf("list local-only commits: %w", err)
	}
	return strings.Fields(string(out)), nil
}
