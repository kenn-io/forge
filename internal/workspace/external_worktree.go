package workspace

import (
	"context"
	"fmt"
	"os"

	"go.kenn.io/forge/internal/workspace/worktreegit"
)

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
	root, err := worktreegit.Root(ctx, ws.WorktreePath)
	if err != nil {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, err)
	}
	if root != ws.WorktreePath {
		return m.failSetup(ctx, ws.ID, workspaceSetupStageWorktree, fmt.Errorf("external worktree %s is no longer a checkout root", ws.WorktreePath))
	}
	branch, err := worktreegit.BranchName(ctx, root)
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
