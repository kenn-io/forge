package workspace

import (
	"context"
	"fmt"
	"path/filepath"

	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	"go.kenn.io/kwt/worktree"
)

// NewRepositoryCoordinator selects Forge's lock layout independently of the
// optional item-workspace manager. Projects are available without that manager.
func NewRepositoryCoordinator(worktreeDir string) (*worktree.Coordinator, error) {
	base := ""
	if worktreeDir != "" {
		root, err := filepath.Abs(worktreeDir)
		if err != nil {
			return nil, fmt.Errorf("resolve worktree root: %w", err)
		}
		base = filepath.Join(root, ".kenn-forge-worktree-base-locks")
	}
	return worktree.NewCoordinator(worktree.LockPolicy{
		FileName: gitclone.RepositoryLockFile, NonBareRoot: base,
		BareUsesSuppliedPath: true,
	})
}

// RepositoryWorktrees returns the coordinator that serializes worktree changes.
func (m *Manager) RepositoryWorktrees() *worktree.Coordinator { return m.repositoryWorktrees }

func (m *Manager) openRepositoryWorktrees(ctx context.Context, path string) (*worktree.Repository, error) {
	return worktreegit.OpenRepository(ctx, m.repositoryWorktrees, path)
}
