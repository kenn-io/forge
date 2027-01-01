package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"go.kenn.io/forge/internal/workspace/worktreegit"
	gitworktree "go.kenn.io/kit/git/worktree"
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
// the checks for them that failed, and the exact nested worktree paths checked.
// The status of root leaves out those in a folder that Git ignores.
func nestedWorktreeBlockers(ctx context.Context, root string) (blockers, failures, paths []string) {
	nested, err := nestedWorktrees(ctx, root, root)
	if err != nil {
		return nil, []string{fmt.Sprintf("(check for worktrees inside the workspace failed: %v)", err)}, nil
	}
	paths = make([]string, 0, len(nested))
	for _, wt := range nested {
		paths = append(paths, wt.Path)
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
	return blockers, failures, paths
}
