package workspace

import (
	"context"
	"fmt"
	"strings"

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
		shas, err := localOnlyRepositoryCommits(ctx, repository, workspaces)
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

func localOnlyRepositoryCommits(
	ctx context.Context, repository string, workspaces []*Workspace,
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
			excludes = append(excludes, "--exclude="+branch)
		}
	}
	if len(tips) == 0 {
		return nil, nil
	}

	// --exclude applies only to the next ref option, here --branches.
	args := append([]string{"rev-list"}, tips...)
	args = append(args, "--not")
	args = append(args, excludes...)
	args = append(args,
		"--branches", "--remotes", "--tags",
		// Pull request heads fetched from the code host.
		"--glob=refs/pull/*/head", "--glob=refs/merge-requests/*/head",
		"--glob=refs/pull-requests/*/from",
		"--glob=refs/forge/bitbucket/pull-requests/*/head",
	)
	args = append(args, held...)
	out, err := worktreeGitOutput(ctx, repository, args...)
	if err != nil {
		return nil, fmt.Errorf("list local-only commits: %w", err)
	}
	return strings.Fields(string(out)), nil
}
