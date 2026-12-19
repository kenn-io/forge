package localruntime

import "context"

// TerminalBackend starts and reconnects workspace tabs and terminal agents.
// The returned session owns the attachment and its stop/detach behavior.
type TerminalBackend interface {
	start(ctx context.Context, m *Manager, info SessionInfo, target LaunchTarget, cwd string) (*session, error)
	restore(ctx context.Context, m *Manager, info SessionInfo, restored RestoredRuntimeSession) (*session, error)
}

// WorkspaceTerminal resolves a workspace's backend. A nil result keeps the
// normal launch path, including the host's tmux agent setting.
type WorkspaceTerminal func(ctx context.Context, workspaceID string) (TerminalBackend, error)

// A restored session belongs to the backend that started it, regardless of
// current settings or whether tmux is now available.
func (r RestoredRuntimeSession) terminalBackend() TerminalBackend {
	if r.RexBlockID != "" {
		return r.Rex
	}
	if r.TmuxSession == "" {
		return PtyOwnerBackend{}
	}
	return nil
}

type sessionLifecycle interface {
	Detach()
	Stop(context.Context) error
}
