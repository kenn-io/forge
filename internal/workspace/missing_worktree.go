package workspace

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"sync"
)

type missingWorktreeWarnings struct {
	mu     sync.Mutex
	warned map[string]struct{}
}

func (m *PRMonitor) skipMissingWorktree(ws *Workspace, report bool) bool {
	_, err := os.Stat(ws.WorktreePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	m.missing.mu.Lock()
	defer m.missing.mu.Unlock()
	if err == nil {
		delete(m.missing.warned, ws.ID)
		return false
	}
	if report {
		if m.missing.warned == nil {
			m.missing.warned = make(map[string]struct{})
		}
		if _, warned := m.missing.warned[ws.ID]; !warned {
			m.missing.warned[ws.ID] = struct{}{}
			slog.Warn("workspace worktree folder missing", "workspace_id", ws.ID, "path", ws.WorktreePath)
		}
	}
	return true
}

func (o *PushedHeadObserver) dropMissingWorktrees(workspaces []Workspace) []Workspace {
	return slices.DeleteFunc(workspaces, func(ws Workspace) bool {
		return !ws.RepositoryUnresolved() && pushedHeadWorkspaceEligible(&ws) &&
			o.monitor.skipMissingWorktree(&ws, !workspacePRMonitorEligible(&ws))
	})
}
