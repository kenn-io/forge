package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"go.kenn.io/forge/internal/workspace/worktreegit"
	gitworktree "go.kenn.io/kit/git/worktree"
	"go.kenn.io/kwt/worktree"
)

// nestedWorktree is another checkout of a workspace's repository whose folder
// is inside the workspace, such as one a coding agent made. Deleting the
// workspace deletes that folder.
type nestedWorktree struct {
	gitworktree.PorcelainEntry
	// name is the path relative to the workspace, with forward slashes.
	name string
}

// nestedWorktrees lists the existing worktrees inside root. repository is any
// directory of the repository that root is a checkout of.
func nestedWorktrees(ctx context.Context, repository, root string) ([]nestedWorktree, error) {
	root, err := canonicalWorktreeListPath(root)
	if err != nil {
		return nil, err
	}
	list, err := worktreegit.Output(ctx, repository, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", err)
	}
	var nested []nestedWorktree
	for _, entry := range gitworktree.ParsePorcelain(string(list)) {
		if entry.Path, err = canonicalWorktreeListPath(entry.Path); err != nil {
			return nil, err
		}
		name, ok := nestedPath(root, entry.Path)
		if !ok {
			continue
		}
		// Git reports a locked worktree the same way whether its folder exists.
		if _, err := os.Lstat(entry.Path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		nested = append(nested, nestedWorktree{PorcelainEntry: entry, name: name})
	}
	return nested, nil
}

// nestedPath returns path relative to root, with forward slashes, when path is
// below root. Both must be canonical.
func nestedPath(root, path string) (string, bool) {
	name, err := filepath.Rel(root, path)
	if err != nil || name == "." || !filepath.IsLocal(name) {
		return "", false
	}
	return filepath.ToSlash(name), true
}

// nestedWorktreeBlockers lists the uncommitted files in worktrees inside root,
// and the checks for them that failed.
// The status of root leaves out those in a folder that Git ignores.
func nestedWorktreeBlockers(ctx context.Context, root string) (blockers, failures []string) {
	nested, err := nestedWorktrees(ctx, root, root)
	if err != nil {
		return nil, []string{fmt.Sprintf("(check for worktrees inside the workspace failed: %v)", err)}
	}
	for _, wt := range nested {
		// Without this file, Git run in the folder answers for root.
		if _, err := os.Lstat(filepath.Join(wt.Path, ".git")); errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Sprintf("(%s is a worktree without its .git file, so its changes cannot be checked)", wt.name))
			continue
		}
		files, err := dirtyFiles(ctx, wt.Path, true)
		if err != nil {
			failures = append(failures, fmt.Sprintf("(dirty check of %s failed: %v)", wt.name, err))
		}
		for _, file := range files {
			blockers = append(blockers, wt.name+"/"+file)
		}
	}
	return blockers, failures
}

// removeNestedWorktrees removes registered worktrees inside ws before the
// workspace itself is removed. Their branches stay. A locked inner worktree is
// unlocked first, because kwt will not remove a locked worktree even with Force.
func (m *Manager) removeNestedWorktrees(ctx context.Context, scope *worktree.Scope, ws *Workspace) error {
	nested, err := nestedWorktrees(ctx, ws.WorktreePath, ws.WorktreePath)
	if err != nil {
		return err
	}
	slices.SortFunc(nested, func(a, b nestedWorktree) int {
		return len(b.Path) - len(a.Path)
	})
	for _, wt := range nested {
		if wt.Locked {
			if _, err := worktreegit.Output(ctx, ws.WorktreePath, "worktree", "unlock", wt.Path); err != nil {
				return fmt.Errorf("unlock worktree %s inside workspace %s: %w", wt.name, ws.ID, err)
			}
		}
		// Without its .git file, Git run in the folder answers for the workspace,
		// so kwt refuses the removal as a changed backlink. The folder still goes
		// away with the workspace, and pruning drops the stale registration.
		if _, err := os.Lstat(filepath.Join(wt.Path, ".git")); errors.Is(err, os.ErrNotExist) {
			if err := os.RemoveAll(wt.Path); err != nil {
				return fmt.Errorf("remove worktree %s inside workspace %s: %w", wt.name, ws.ID, err)
			}
			if _, err := worktreegit.Output(ctx, ws.WorktreePath, "worktree", "prune"); err != nil {
				return fmt.Errorf("prune worktree %s inside workspace %s: %w", wt.name, ws.ID, err)
			}
			continue
		}
		result, err := scope.Remove(ctx, worktree.RemovalRequest{
			Path: wt.Path, Force: true, Authority: worktree.ExactRegisteredPath,
		})
		if err != nil && (!result.CheckoutRemoved || !result.RegistrationRemoved) {
			return fmt.Errorf("remove worktree %s inside workspace %s: %w", wt.name, ws.ID, err)
		}
	}
	return nil
}
