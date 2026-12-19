package workspace

import (
	"context"
	"errors"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/ptysize"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

const (
	TerminalBackendTmux     = config.TerminalBackendTmux
	TerminalBackendRex      = config.TerminalBackendRex
	TerminalBackendPtyOwner = config.TerminalBackendPtyOwner
)

type PtyOwnerClient interface {
	HasState(session string) bool
	Ensure(ctx context.Context, session string, cwd string) error
	Attach(
		ctx context.Context,
		session string,
		geometry ptysize.Geometry,
	) (*ptyowner.Attachment, error)
	Stop(ctx context.Context, session string) error
	Snapshot(ctx context.Context, session string) (ptyowner.Status, error)
}

func (m *Manager) SetPtyOwnerClient(client PtyOwnerClient) {
	m.ptyOwner = client
	m.preferPtyOwner = client != nil
}

func (m *Manager) SetPtyOwnerFallbackClient(client PtyOwnerClient) {
	m.ptyOwner = client
}

func (m *Manager) UsesPtyOwner() bool {
	return m.preferPtyOwner
}

func (m *Manager) UsesPtyOwnerForWorkspace(ws *db.Workspace) bool {
	return m.usesPtyOwnerForWorkspace(ws)
}

// SetTerminalConfig applies the host's settings for new workspaces.
func (m *Manager) SetTerminalConfig(backend, rexEndpoint string) {
	m.terminalConfigMu.Lock()
	m.terminalBackend, m.rexEndpoint = backend, rexEndpoint
	m.terminalConfigMu.Unlock()
}

func (m *Manager) PreferredTerminalBackend() string {
	m.terminalConfigMu.RLock()
	defer m.terminalConfigMu.RUnlock()
	switch m.terminalBackend {
	case TerminalBackendRex, TerminalBackendPtyOwner:
		return m.terminalBackend
	}
	if m.preferPtyOwner {
		return TerminalBackendPtyOwner
	}
	return TerminalBackendTmux
}

// WorkspaceTerminal routes new tabs and agents by the workspace's saved
// backend. Host and project runtimes have no workspace and use the default
// launch path, as do tmux workspaces.
func (m *Manager) WorkspaceTerminal(ctx context.Context, workspaceID string) (localruntime.TerminalBackend, error) {
	ws, err := m.db.GetWorkspace(ctx, workspaceID)
	if err != nil || ws == nil {
		return nil, err
	}
	switch m.workspaceTerminalBackend(ws) {
	case TerminalBackendPtyOwner:
		return localruntime.PtyOwnerBackend{}, nil
	case TerminalBackendRex:
		shell, err := m.RexShell(ctx, ws)
		if err != nil {
			return nil, err
		}
		return localruntime.RexSession{Endpoint: shell.Endpoint, SessionID: shell.SessionID}, nil
	default:
		return nil, nil
	}
}

func (m *Manager) EnsureTerminal(
	ctx context.Context,
	ws *db.Workspace,
) error {
	if ws.TerminalBackend == TerminalBackendRex {
		_, err := m.RexShell(ctx, ws)
		return err
	}
	if m.usesPtyOwnerForWorkspace(ws) {
		if m.ptyOwner == nil {
			return errors.New("pty owner backend unavailable")
		}
		return m.ptyOwner.Ensure(ctx, ws.TmuxSession, ws.WorktreePath)
	}
	return m.EnsureWorkspaceTmux(ctx, ws)
}

// EnsureWorkspaceTmux checks the workspace again while preventing a missing
// session check from marking it errored as its terminal is recreated.
func (m *Manager) EnsureWorkspaceTmux(ctx context.Context, ws *db.Workspace) error {
	unlock, err := m.terminalLocks.acquire(ctx, ws.ID)
	if err != nil {
		return err
	}
	defer unlock()
	current, err := m.db.GetWorkspace(ctx, ws.ID)
	if err != nil {
		return err
	}
	if current == nil || current.Status != ws.Status || current.TmuxSession != ws.TmuxSession {
		return ErrWorkspaceInvalidState
	}
	return m.EnsureTmux(ctx, ws.TmuxSession, ws.WorktreePath)
}

func (m *Manager) AttachPtyOwnerTerminal(
	ctx context.Context,
	session string,
	geometry ptysize.Geometry,
) (*ptyowner.Attachment, error) {
	if m.ptyOwner == nil {
		return nil, ErrWorkspaceInvalidState
	}
	return m.ptyOwner.Attach(ctx, session, geometry)
}

// StopPtyOwnerTerminal stops a running base terminal without changing workspace state.
func (m *Manager) StopPtyOwnerTerminal(ctx context.Context, ws *db.Workspace) error {
	if m.ptyOwner == nil {
		return nil
	}
	return m.ptyOwner.Stop(ctx, ws.TmuxSession)
}

func (m *Manager) newTerminalSession(
	ctx context.Context,
	ws *db.Workspace,
) error {
	if ws.TerminalBackend == TerminalBackendRex {
		_, err := m.RexShell(ctx, ws)
		return err
	}
	if m.usesPtyOwnerForWorkspace(ws) {
		if m.ptyOwner == nil {
			return errors.New("pty owner backend unavailable")
		}
		return m.ptyOwner.Ensure(ctx, ws.TmuxSession, ws.WorktreePath)
	}
	return m.newTmuxSession(ctx, ws.TmuxSession, ws.WorktreePath)
}

func (m *Manager) usesPtyOwnerForWorkspace(ws *db.Workspace) bool {
	return m.workspaceTerminalBackend(ws) == TerminalBackendPtyOwner
}

func (m *Manager) workspaceTerminalBackend(ws *db.Workspace) string {
	backend := workspaceTerminalBackend(ws, m.preferPtyOwner)
	if backend != "" {
		return backend
	}
	if m.ptyOwner != nil && ws != nil && ws.TmuxSession != "" &&
		m.ptyOwner.HasState(ws.TmuxSession) {
		return TerminalBackendPtyOwner
	}
	return TerminalBackendTmux
}

func workspaceTerminalBackend(ws *db.Workspace, preferPtyOwner bool) string {
	if ws != nil && ws.TerminalBackend != "" {
		return ws.TerminalBackend
	}
	if preferPtyOwner {
		return TerminalBackendPtyOwner
	}
	return ""
}
