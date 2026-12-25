package prmonitor

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"sync"

	"go.kenn.io/forge/internal/workspace"
)

// MissingWorktrees tracks warnings shared by background workspace checks.
type MissingWorktrees struct {
	mu     sync.Mutex
	warned map[string]struct{}
}

func (m *MissingWorktrees) skip(ws *workspace.Workspace) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := os.Stat(ws.WorktreePath)
	if err == nil {
		delete(m.warned, ws.ID)
		return false
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if m.warned == nil {
		m.warned = make(map[string]struct{})
	}
	if _, warned := m.warned[ws.ID]; !warned {
		m.warned[ws.ID] = struct{}{}
		slog.Warn("workspace worktree folder missing", "workspace_id", ws.ID, "path", ws.WorktreePath)
	}
	return true
}
