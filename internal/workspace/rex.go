package workspace

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"time"

	"go.kenn.io/kwt/rex"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// SetRexConfig applies the validated terminal backend and Rex endpoint
// override. They affect only workspaces created afterwards.
func (m *Manager) SetRexConfig(backend, endpoint string) {
	m.rexConfigMu.Lock()
	m.rexBackend, m.rexEndpoint = backend, endpoint
	m.rexConfigMu.Unlock()
}

func (m *Manager) rexBackendSelected() bool {
	m.rexConfigMu.RLock()
	selected := m.rexBackend == config.TerminalBackendRex
	m.rexConfigMu.RUnlock()
	return selected
}

func (m *Manager) configuredRexEndpoint() string {
	m.rexConfigMu.RLock()
	endpoint := m.rexEndpoint
	m.rexConfigMu.RUnlock()
	return endpoint
}

func (m *Manager) lockRexShell(id string) func() {
	lock, _ := m.rexLocks.LoadOrStore(id, new(sync.Mutex))
	mu := lock.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// RexEndpoint is the Rex endpoint for a local Unix socket path.
func RexEndpoint(socket string) string { return (&url.URL{Scheme: "unix", Path: socket}).String() }

// rexBaseShellLabel names the workspace's own shell and its window in Rex.
const rexBaseShellLabel = "Workspace"

// RexSessionLabel names a workspace's session as Rex's apps and CLI show it.
func RexSessionLabel(ws *db.Workspace) string {
	label := "forge · " + db.RepoPath(ws.RepoOwner, ws.RepoName)
	branch := ws.WorkspaceBranch
	if branch == "" || branch == workspaceBranchUnknown {
		branch = ws.GitHeadRef
	}
	switch {
	case ws.ItemNumber > 0:
		label += fmt.Sprintf(" #%d", ws.ItemNumber)
	case branch != "":
		label += " · " + branch
	}
	return localruntime.SanitizeRexLabel(label)
}

// A refused initial create rolls back the new checkout. Only that cleared
// reservation and an absent path justify ignoring a failed dirty check.
func (m *Manager) rexCheckoutRolledBack(ctx context.Context, ws *db.Workspace) bool {
	if ws.TerminalBackend != TerminalBackendRex || workspaceRequiresExistingDirectory(ws) {
		return false
	}
	if _, err := os.Lstat(ws.WorktreePath); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	shell, err := m.db.WorkspaceRexShell(ctx, ws.ID)
	if err != nil {
		return false
	}
	if shell == nil {
		return ws.Status == "error"
	}
	return !shell.MayHaveSession()
}

// RexSession returns the Rex session that holds a workspace's terminals,
// restarting its base shell when that has ended. The zero value means Rex
// does not run this runtime.
func (m *Manager) RexSession(ctx context.Context, workspaceID string) (localruntime.RexSession, error) {
	ws, err := m.db.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return localruntime.RexSession{}, err
	}
	// Host and project-worktree runtimes belong to no workspace.
	if ws == nil || ws.TerminalBackend != TerminalBackendRex {
		return localruntime.RexSession{}, nil
	}
	shell, err := m.RexShell(ctx, ws)
	if err != nil {
		return localruntime.RexSession{}, err
	}
	return localruntime.RexSession{Endpoint: shell.Endpoint, SessionID: shell.SessionID}, nil
}

// closeRuntimeRexBlock ends a shell tab or agent that runs in the workspace's
// Rex session. A workspace with no session has nothing left to end.
func (m *Manager) closeRuntimeRexBlock(ctx context.Context, workspaceID, blockID string) error {
	shell, err := m.db.WorkspaceRexShell(ctx, workspaceID)
	if err != nil || shell == nil || shell.SessionID == "" {
		return err
	}
	return localruntime.CloseRexBlock(ctx, shell.Endpoint, shell.SessionID, blockID)
}

// RexShell returns the owned base shell block, or creates a shell when Rex
// confirms it ended.
func (m *Manager) RexShell(ctx context.Context, ws *db.Workspace) (*db.WorkspaceRexShell, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	unlock := m.lockRexShell(ws.ID)
	defer unlock()
	shell, err := m.db.WorkspaceRexShell(ctx, ws.ID)
	if err != nil {
		return nil, err
	}
	if shell != nil && shell.RequestKey == "" {
		if err := m.db.RenewRexShell(ctx, ws.ID, shell); err != nil {
			return nil, err
		}
		return m.createRexShell(ctx, ws, shell)
	}
	if shell != nil {
		c, err := rex.Dial(ctx, shell.Endpoint)
		if err != nil {
			// Say why the workspace's Rex server cannot be used, as a new
			// workspace is told.
			if _, unavailable := localruntime.ResolveRexEndpoint(ctx, shell.Endpoint); unavailable != nil {
				return nil, unavailable
			}
			return nil, err
		}
		defer c.Close()
		if shell.BlockID == "" {
			if err := m.recoverRexShell(ctx, c, ws, shell); err != nil {
				return nil, err
			}
		}
		err = attachRexSession(ctx, c, shell)
		if err == nil {
			var process struct {
				LastExit *struct{} `json:"last_exit"`
				Child    *struct{} `json:"child"`
			}
			err = c.BlockCall(ctx, shell.SessionID, shell.BlockID, "process", map[string]any{}, &process)
			if err == nil && (process.LastExit == nil || process.Child != nil) {
				return shell, nil
			}
			if err == nil {
				err = closeRexBlock(ctx, c, shell)
			}
		}
		if err != nil && !localruntime.RexTargetGone(err) {
			return nil, err
		}
		if rex.IsCode(err, "session_not_found") {
			shell.SessionID = ""
		}
		if err := m.db.RenewRexShell(ctx, ws.ID, shell); err != nil {
			return nil, err
		}
	}
	if shell == nil {
		endpoint, err := localruntime.ResolveRexEndpoint(ctx, m.configuredRexEndpoint())
		if err != nil {
			return nil, err
		}
		shell, err = m.db.ReserveRexShell(ctx, ws.ID, endpoint, RexSessionLabel(ws))
		if err != nil {
			return nil, err
		}
	}
	return m.createRexShell(ctx, ws, shell)
}

func attachRexSession(ctx context.Context, c *rex.Client, s *db.WorkspaceRexShell) error {
	return c.Call(ctx, "session.attach", map[string]string{"session_id": s.SessionID}, nil)
}

func closeRexBlock(ctx context.Context, c *rex.Client, s *db.WorkspaceRexShell) error {
	return c.Call(ctx, "block.close", map[string]string{"session_id": s.SessionID, "block_id": s.BlockID}, nil)
}

func (m *Manager) createRexShell(ctx context.Context, ws *db.Workspace, shell *db.WorkspaceRexShell) (*db.WorkspaceRexShell, error) {
	options := rex.NewWindowOptions{Cwd: ws.WorktreePath, SessionID: shell.SessionID, IdempotencyKey: shell.RequestKey, BlockLabel: rexBlockLabel(shell), Background: true}
	if options.SessionID == "" {
		options.Label = shell.SessionLabel
	}
	result, err := rex.NewWindow(ctx, shell.Endpoint, options)
	if shell.SessionID != "" && rex.IsCode(err, "session_not_found") {
		shell.SessionID = ""
		if err := m.db.RenewRexShell(ctx, ws.ID, shell); err != nil {
			return nil, err
		}
		return m.createRexShell(ctx, ws, shell)
	}
	if err != nil {
		_, refused := errors.AsType[*rex.Error](err)
		if refused || errors.Is(err, rex.ErrCreateNotSent) {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			err = errors.Join(err, m.db.ClearRexCreateRequest(cleanup, ws.ID, shell.RequestKey))
		}
		return nil, err
	}
	if result.BlockID == "" || result.SessionID == "" {
		return nil, errors.New("missing shell identity in Rex create response")
	}
	shell.SessionID, shell.BlockID = result.SessionID, result.BlockID
	// Once Rex creates a shell, save its identity even if the browser has gone.
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := m.db.SaveRexShell(save, ws.ID, *shell); err != nil {
		return nil, fmt.Errorf("save Rex shell identity: %w", err)
	}
	// The request label identified the shell until its IDs were saved. People
	// and agents address it in Rex by a readable name from here on.
	if err := localruntime.LabelRexTerminal(save, shell.Endpoint, result, rexBaseShellLabel); err != nil {
		slog.Warn("label Rex workspace shell", "workspace_id", ws.ID, "err", err)
	}
	return shell, nil
}

func rexBlockLabel(shell *db.WorkspaceRexShell) string { return "forge-" + shell.RequestKey }

// Rex keeps retry keys briefly. A lost database receipt can outlive that cache.
// Match the block label generated for this request inside the expected session
// before using its IDs. A renamed or moved shell needs the owner's intervention.
func (m *Manager) recoverRexShell(ctx context.Context, c *rex.Client, ws *db.Workspace, shell *db.WorkspaceRexShell) error {
	terminals, err := c.Terminals(ctx)
	if err != nil {
		return err
	}
	var match *rex.Terminal
	for i := range terminals {
		t := &terminals[i]
		if t.Label != rexBlockLabel(shell) {
			continue
		}
		if shell.SessionID != "" && t.SessionID != shell.SessionID || shell.SessionID == "" && t.SessionLabel != shell.SessionLabel {
			continue
		}
		if match != nil {
			return errors.New("multiple Rex shells match the pending workspace create")
		}
		match = t
	}
	if match == nil {
		return fmt.Errorf("cannot identify the pending Rex shell %s; inspect the Rex server before force-deleting the workspace", rexBlockLabel(shell))
	}
	shell.SessionID, shell.BlockID = match.SessionID, match.BlockID
	return m.db.SaveRexShell(ctx, ws.ID, *shell)
}

// closeRexShell runs under the workspace lock through deletion of its database row.
func (m *Manager) closeRexShell(ctx context.Context, ws *db.Workspace, force bool) error {
	shell, err := m.db.WorkspaceRexShell(ctx, ws.ID)
	if err != nil || shell == nil || !shell.MayHaveSession() {
		return err
	}

	remoteCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err = m.destroyRexSession(remoteCtx, ws, shell)
	if err != nil && force && ctx.Err() == nil {
		slog.Warn("forced workspace deletion left Rex cleanup to the operator", "workspace_id", ws.ID, "endpoint", shell.Endpoint, "session_id", shell.SessionID, "block_label", rexBlockLabel(shell), "err", err)
		return nil
	}
	return err
}

func (m *Manager) destroyRexSession(ctx context.Context, ws *db.Workspace, shell *db.WorkspaceRexShell) error {
	c, err := rex.Dial(ctx, shell.Endpoint)
	if err != nil {
		return err
	}
	defer c.Close()
	if shell.SessionID == "" {
		if err := m.recoverRexShell(ctx, c, ws, shell); err != nil {
			return err
		}
	}
	err = attachRexSession(ctx, c, shell)
	if err == nil {
		err = c.Call(ctx, "session.destroy", map[string]string{"session_id": shell.SessionID}, nil)
	}
	if rex.IsCode(err, "session_not_found") {
		return nil
	}
	return err
}

// Activity probes only read an existing terminal. Opening the terminal owns
// creation. An empty blockID reads the workspace's base shell.
func (m *Manager) rexPaneSnapshot(ctx context.Context, workspaceID, blockID string) (TerminalPaneSnapshot, error) {
	var pane TerminalPaneSnapshot
	shell, err := m.db.WorkspaceRexShell(ctx, workspaceID)
	if err != nil || shell == nil {
		return pane, err
	}
	if blockID == "" {
		blockID = shell.BlockID
	}
	if blockID == "" || shell.SessionID == "" {
		return pane, nil
	}
	c, err := rex.Dial(ctx, shell.Endpoint)
	if err != nil {
		return pane, err
	}
	defer c.Close()
	if err := attachRexSession(ctx, c, shell); err != nil {
		if localruntime.RexTargetGone(err) {
			return pane, nil
		}
		return pane, err
	}
	err = c.BlockCall(ctx, shell.SessionID, blockID, "title", map[string]any{}, &pane)
	if localruntime.RexTargetGone(err) {
		return pane, nil
	}
	if err != nil {
		return pane, err
	}
	// The activity tracker needs recent output. A large scrollback can exceed
	// the control message limit, so ask for a bounded reply and read its tail.
	const tailBytes = 8 * 1024
	const jsonBytes = 6 * tailBytes
	var screen struct {
		Content   string
		ID, Total int
	}
	err = c.BlockCall(ctx, shell.SessionID, blockID, "format", map[string]any{"format": "text", "max_bytes": jsonBytes}, &screen)
	if err != nil {
		return pane, err
	}
	pane.Output = screen.Content
	if screen.ID != 0 {
		var tail struct{ Data string }
		err = c.BlockCall(ctx, shell.SessionID, blockID, "blob_read", map[string]any{"id": screen.ID, "offset": max(0, screen.Total-tailBytes), "max_bytes": jsonBytes}, &tail)
		pane.Output = tail.Data
	}
	return pane, err
}
