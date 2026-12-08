package localruntime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"sync"
	"time"

	"github.com/cenkalti/backoff/v7"
	"go.kenn.io/kwt/rex"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/ptysize"
	internalretry "go.kenn.io/forge/internal/retry"
)

// RexSession locates the Rex session that holds a workspace's terminals.
type RexSession struct {
	Endpoint  string
	SessionID string
}

// RexSessions finds the Rex session of a workspace whose terminals Rex runs.
// The zero RexSession means the workspace uses tmux or the PTY owner.
type RexSessions interface {
	RexSession(ctx context.Context, workspaceID string) (RexSession, error)
}

type rexSessionLifecycle struct {
	endpoint  string
	sessionID string
	blockID   string
	pty       *rexPTY
}

func (l rexSessionLifecycle) Detach() { l.pty.Close() }

// Stop ends the program. While Rex cannot confirm that, the attachment stays,
// so the session still shows as running and can be stopped again.
func (l rexSessionLifecycle) Stop(ctx context.Context) error {
	if err := CloseRexBlock(ctx, l.endpoint, l.sessionID, l.blockID); err != nil {
		return err
	}
	l.pty.Close()
	return nil
}

// rexPTY keeps one attachment to a Rex terminal for as long as its program
// runs. Rex owns the program, so a lost connection is not an exit: the
// attachment reconnects until Rex reports the program's exit status or
// confirms the terminal is gone. When it knows the server instance that
// started the program, a reconnect to another instance ends it too: a
// restarted Rex restores the terminal with a shell in the program's place.
type rexPTY struct {
	ctx    context.Context
	cancel context.CancelFunc
	output chan []byte
	done   chan struct{}
	input  chan []byte
	sizes  chan rex.Size

	// instance names the server process that started the program, or is
	// empty when any instance may run it.
	instance string

	mu       sync.Mutex
	size     rex.Size
	exitCode int
	// restarted reports that the program ended because its server restarted.
	restarted bool
}

// rexInputWait bounds how long typed input waits for a reconnecting terminal.
const rexInputWait = 5 * time.Second

var errRexTerminalClosed = errors.New("the Rex terminal is closed")

// rexReconnectingNotice is shown in the terminal when its Rex attachment is lost.
const rexReconnectingNotice = "\r\n\x1b[90m[Lost the connection to Rex — reconnecting...]\x1b[0m\r\n"

// rexTerminal is the part of Rex one attachment uses. Tests replace it.
type rexTerminal struct {
	// attach shows the terminal until its program exits or the attachment ends.
	attach func(ctx context.Context, opts rex.AttachOptions) (*int, error)
	// probe reports the terminal's program and the server instance.
	probe func(ctx context.Context) (rexBlock, error)
}

var newRexReattachBackOff = func() backoff.BackOff { return internalretry.DefaultBackOff() }

func startRexPTY(info SessionInfo) *rexPTY {
	endpoint, sessionID, blockID := info.RexEndpoint, info.RexSessionID, info.RexBlockID
	terminal := rexTerminal{
		attach: func(ctx context.Context, opts rex.AttachOptions) (*int, error) {
			opts.SessionID, opts.BlockID = sessionID, blockID
			return rex.Attach(ctx, endpoint, opts)
		},
		probe: func(ctx context.Context) (rexBlock, error) {
			return rexBlockProgram(ctx, endpoint, sessionID, blockID)
		},
	}
	return attachRexPTY(terminal, rexPTYInstance(info))
}

// rexPTYInstance is the server instance a session's attachment must stay on.
// A shell that Rex restores is still a shell, so only an agent is lost when
// its server restarts.
func rexPTYInstance(info SessionInfo) string {
	if info.Kind != LaunchTargetAgent {
		return ""
	}
	return info.RexInstanceID
}

func attachRexPTY(terminal rexTerminal, instance string) *rexPTY {
	ctx, cancel := context.WithCancel(context.Background())
	p := &rexPTY{
		ctx:      ctx,
		cancel:   cancel,
		output:   make(chan []byte, 64),
		done:     make(chan struct{}),
		input:    make(chan []byte, 64),
		sizes:    make(chan rex.Size, 1),
		size:     rex.Size{Columns: 120, Rows: 30},
		exitCode: -1,
		instance: instance,
	}
	go p.run(terminal)
	return p
}

func (p *rexPTY) run(terminal rexTerminal) {
	defer close(p.done)
	defer close(p.output)
	lost := false
	exitCode, err := backoff.Retry(p.ctx, func() (int, error) {
		if lost {
			// Check the terminal before reattaching: attaching to a restored
			// terminal would show its shell as the program.
			block, err := terminal.probe(p.ctx)
			if err != nil {
				return -1, fmt.Errorf("check the Rex terminal before reattaching: %w", err)
			}
			if p.instance != "" && block.instance != "" && block.instance != p.instance {
				p.mu.Lock()
				p.restarted = true
				p.mu.Unlock()
				return -1, nil
			}
			if !block.running {
				// The program ended while nothing was attached to see its status.
				return -1, nil
			}
		}
		p.mu.Lock()
		size := p.size
		p.mu.Unlock()
		exit, err := terminal.attach(p.ctx, rex.AttachOptions{
			In: p.input, Out: rexPTYWriter{p}, Sizes: p.sizes, Size: size,
		})
		if exit != nil {
			return *exit, nil
		}
		if p.ctx.Err() != nil {
			return -1, backoff.Permanent(p.ctx.Err())
		}
		lost = true
		// Without this the tab keeps the last frame and looks alive while
		// Rex is unreachable. The reattach repaints over it.
		_, _ = rexPTYWriter{p}.Write([]byte(rexReconnectingNotice))
		return -1, errors.Join(errors.New("lost the Rex terminal attachment"), err)
	},
		backoff.WithBackOff(newRexReattachBackOff()),
		backoff.WithMaxElapsedTime(0),
		backoff.WithNotify(func(err error, next time.Duration) {
			slog.Warn("reattaching to Rex terminal", "next", next, "err", err)
		}),
	)
	if err != nil {
		return
	}
	// A terminal Rex kept for an agent's exit stays open here. The exit
	// handler closes it once the agent's stored row is gone, so a failed
	// delete or a crash still leaves the next start a record of the exit.
	p.mu.Lock()
	p.exitCode = exitCode
	p.mu.Unlock()
}

type rexPTYWriter struct{ pty *rexPTY }

func (w rexPTYWriter) Write(b []byte) (int, error) {
	select {
	case w.pty.output <- bytes.Clone(b):
		return len(b), nil
	case <-w.pty.ctx.Done():
		return 0, w.pty.ctx.Err()
	}
}

func (p *rexPTY) Output() <-chan []byte { return p.output }
func (p *rexPTY) Done() <-chan struct{} { return p.done }

func (p *rexPTY) Write(data []byte) error {
	select {
	case <-p.done:
		return errRexTerminalClosed
	default:
	}
	wait := time.NewTimer(rexInputWait)
	defer wait.Stop()
	select {
	case p.input <- bytes.Clone(data):
		return nil
	case <-p.done:
		return errRexTerminalClosed
	case <-wait.C:
		return errors.New("the Rex terminal is not accepting input")
	}
}

// Resize keeps only the newest size. The attachment applies it when it is
// connected and starts from it after a reconnect.
func (p *rexPTY) Resize(geometry ptysize.Geometry) error {
	normalized := ptysize.Normalize(geometry)
	size := rex.Size{Columns: normalized.Cols, Rows: normalized.Rows}
	p.mu.Lock()
	p.size = size
	p.mu.Unlock()
	for {
		select {
		case p.sizes <- size:
			return nil
		default:
		}
		select {
		case <-p.sizes:
		default:
		}
	}
}

func (p *rexPTY) ExitCode() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitCode
}

// Restarted reports that the program ended because its Rex server restarted.
func (p *rexPTY) Restarted() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.restarted
}

// Close detaches. The program keeps running in Rex.
func (p *rexPTY) Close() { p.cancel() }

// rexSessionForLaunch returns the workspace's Rex session when Rex should run
// target. Chats keep their own process owner, which no terminal backs.
func (m *Manager) rexSessionForLaunch(ctx context.Context, workspaceID string, target LaunchTarget) (RexSession, error) {
	if m.rexSessions == nil || (target.Kind != LaunchTargetAgent && target.Kind != LaunchTargetPlainShell) {
		return RexSession{}, nil
	}
	return m.rexSessions.RexSession(ctx, workspaceID)
}

// startRexSession runs target in a new window of the workspace's Rex session.
func (m *Manager) startRexSession(
	ctx context.Context,
	rexSession RexSession,
	info SessionInfo,
	target LaunchTarget,
	cwd string,
) (*session, error) {
	command := target.Command
	extraEnv := target.Env
	if target.Kind == LaunchTargetAgent {
		extraEnv = m.terminalAgentEnv(target)
	}
	if len(command) == 0 || command[0] == "" {
		return nil, errors.New("session command is empty")
	}
	resolvedPath, err := resolveExecutable(command[0])
	if err != nil {
		return nil, err
	}
	resolvedCommand := append([]string{resolvedPath}, command[1:]...)

	policy := tmuxAgentEnvPolicy
	if info.Kind == LaunchTargetPlainShell {
		policy = tmuxShellEnvPolicy
	}
	env := maps.Clone(extraEnv)
	if env == nil {
		env = map[string]string{}
	}
	env[agentactivity.RuntimeSessionKeyEnv] = info.Key
	// Rex saves a terminal's options to disk, so credentials reach the program
	// through the same private, self-deleting script a tmux pane uses. Rex's
	// own per-terminal variables pass through it untouched.
	pane := paneEnvironmentFromEnvWithPaneLocals(
		policy.environment(os.Environ(), m.currentStripEnvVars()), env, resolvedCommand,
		[]string{"TERM", "REX_SESSION", "REX_BLOCK"},
	)
	handoff, cleanupHandoff, err := paneHandoffArgv(m.tmuxEnvironmentDir, pane)
	if err != nil {
		return nil, err
	}
	created, err := NewRexCommandWindow(ctx, rexSession.Endpoint, RexCommandWindow{
		SessionID: rexSession.SessionID,
		Label:     info.Label,
		Cwd:       cwd,
		Command:   handoff,
		// An agent that finishes while Forge is down must not look lost, or
		// the next start would resume its finished conversation.
		KeepAfterExit: info.Kind == LaunchTargetAgent,
	})
	if err != nil {
		cleanupHandoff()
		return nil, fmt.Errorf("start Rex terminal: %w", err)
	}
	info.RexEndpoint, info.RexSessionID, info.RexBlockID = rexSession.Endpoint, created.SessionID, created.BlockID
	info.RexInstanceID = created.InstanceID
	slog.Debug(
		"runtime session rex window started",
		"workspace_id", info.WorkspaceID,
		"session_key", info.Key,
		"target_key", info.TargetKey,
		"rex_session_id", info.RexSessionID,
		"rex_block_id", info.RexBlockID,
	)
	return newRexSession(info, startRexPTY(info)), nil
}

// attachRestoredRexSession reconnects to a terminal that kept running in Rex
// while Forge was down.
func attachRestoredRexSession(ctx context.Context, info SessionInfo) (*session, error) {
	if info.RexEndpoint == "" || info.RexSessionID == "" {
		return nil, fmt.Errorf("%w: the workspace of %q has no Rex session", ErrSessionNotFound, info.Key)
	}
	block, err := rexBlockProgram(ctx, info.RexEndpoint, info.RexSessionID, info.RexBlockID)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %w", ErrSessionUnavailable, info.Key, err)
	}
	if info.Kind == LaunchTargetAgent && info.RexInstanceID != "" && block.instance != "" &&
		block.instance != info.RexInstanceID {
		// Rex restarted since it started the agent and restored its terminal
		// with a shell, or with a program Rex's own resume rules started, in
		// the agent's place. Close it before recovery resumes the
		// conversation, so two programs never run it at once.
		if err := CloseRexBlock(ctx, info.RexEndpoint, info.RexSessionID, info.RexBlockID); err != nil {
			return nil, fmt.Errorf("%w: close the terminal Rex restored for %q: %w", ErrSessionUnavailable, info.Key, err)
		}
		return nil, fmt.Errorf("%w: Rex restarted after it started the agent of %q", ErrSessionNotFound, info.Key)
	}
	if exit := block.exit; exit != nil {
		// Rex kept the terminal only to report this exit. It stays until the
		// caller has acted on the exit, so a failed cleanup still shows the
		// next start how the agent ended.
		return nil, &AgentEndedError{
			SessionKey: info.Key, Exit: *exit,
			rexEndpoint: info.RexEndpoint, rexSessionID: info.RexSessionID, rexBlockID: info.RexBlockID,
		}
	}
	if !block.running {
		return nil, fmt.Errorf("%w: Rex terminal for %q has ended", ErrSessionNotFound, info.Key)
	}
	return newRexSession(info, startRexPTY(info)), nil
}

func newRexSession(info SessionInfo, pty *rexPTY) *session {
	info.Status = SessionStatusRunning
	s := &session{
		info: info,
		pty:  pty,
		lifecycle: rexSessionLifecycle{
			endpoint:  info.RexEndpoint,
			sessionID: info.RexSessionID,
			blockID:   info.RexBlockID,
			pty:       pty,
		},
		done:        make(chan struct{}),
		outputDone:  make(chan struct{}),
		subscribers: make(map[chan []byte]struct{}),
	}
	go s.drainOutput()
	return s
}
