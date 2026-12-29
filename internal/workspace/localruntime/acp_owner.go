package localruntime

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/rpc"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/tracing"
	"go.kenn.io/kit/atomicfile"
)

// The owner runs beneath tmux/ptyowner. Only this process owns the SDK pipes,
// so detaching the daemon cannot cancel a turn or a pending permission.
type acpOwnerConfig struct {
	DisableForgeTools bool
	Root              string
	Info              SessionInfo
	Command           []string
	CWD               string
	Strip             []string
	Preferences       string
	Activity          string
	MCP               ACPMCPBinding
	// Options are this chat's launch options, applied over the remembered ones.
	Options map[string]string
	// IdleTimeoutMillis is how long the owner keeps an idle, unviewed chat's
	// agent running before parking it; zero uses acpOwnerIdleTimeout.
	IdleTimeoutMillis int64
	// Env is the agent's configured environment.
	Env map[string]string
	// ShareAgents starts the agent on a shared host when it supports one;
	// HostCommand and HostIdleTimeoutMillis configure the host.
	ShareAgents           bool
	HostCommand           []string
	HostIdleTimeoutMillis int64
	// TraceContext joins the owner's start spans to the trace that launched it.
	TraceContext map[string]string `json:",omitempty"`
}

type acpSavedSession struct {
	SessionID string
	State     ACPState
	// LoadSession records that the agent can load this session back, so a
	// replacement owner keeps the agent's context.
	LoadSession bool
	// Base identifies this snapshot; journal records name the snapshot they
	// extend. See acp_journal.go.
	Base string `json:",omitempty"`
	// Import marks a record that holds only an agent session another client
	// started, so its load builds the transcript from the agent's history.
	// The chat's first save drops it. See Manager.ResumeACPSession.
	Import bool `json:",omitempty"`
	// Mirrored marks a record a chat wrote when it took over an agent that ran
	// outside Forge. Unlike another import, a load of it that finds nothing
	// starts a new session when the agent was never prompted.
	Mirrored bool `json:",omitempty"`
	// AgentPrompted records that the agent received a prompt the saved state
	// may not show, as for a mirrored agent whose transcript Forge did not read.
	// A load that finds no session then fails, instead of starting a new one.
	AgentPrompted bool `json:",omitempty"`
}

func (m *Manager) acpSessionPath(key string) string {
	paths, err := ptyowner.NewSessionPaths(m.acpSessionsDir, key)
	if err != nil {
		return ""
	}
	return filepath.Join(paths.Dir, "session.json")
}

// ACPReloadable reports whether a saved ACP session exists and its agent can
// load it, so stopping the owner loses neither transcript nor agent context.
func (m *Manager) ACPReloadable(key string) bool {
	saved, err := m.loadACPSaved(key)
	return err == nil && saved != nil && saved.LoadSession
}

// loadACPSaved reads a key's saved ACP session, or nil when none is saved.
func (m *Manager) loadACPSaved(key string) (*acpSavedSession, error) {
	saved, err := readACPSaved(m.acpSessionPath(key))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

// saveTakenEffect saves a change that has already taken effect, such as a
// prompt the agent received or an answer it was sent, without holding a.mu
// during disk I/O. A failed save cannot undo the change, so the command still
// succeeds and the chat reports the error; a refusal would tell the sender
// that the change never happened.
func (a *ACP) saveTakenEffect(change string) {
	if err := a.persist(); err != nil {
		a.mu.Lock()
		a.setErrorLocked(fmt.Errorf("save chat after %s: %w", change, err))
		a.changedLocked()
		a.mu.Unlock()
	}
}

// restoreSendersLocked gives queued prompts and turn records saved before
// senders were recorded the person sender. Their real sender is unknown;
// untagged transcript messages read as a person's too, and clients accept
// no empty sender.
func (a *ACP) restoreSendersLocked() {
	person := ACPSender{Kind: ACPSenderUser}
	for i := range a.state.Queue {
		if a.state.Queue[i].Sender.Kind == "" {
			a.state.Queue[i].Sender = person
		}
	}
	for i := range a.state.Turns {
		if a.state.Turns[i].Sender.Kind == "" {
			a.state.Turns[i].Sender = person
		}
	}
}

// restoreTranscriptLocked makes the saved transcript the conversation of
// record after a reload. A reloaded conversation never starts queued work on
// its own, unless a replaced owner handed it over; see ACP.applyOwnerUpgrade.
func (a *ACP) restoreTranscriptLocked(saved ACPState) {
	a.state.Messages = saved.Messages
	a.messageIndex = nil
	a.messageChanges.Init()
	a.messageCursor = 0
	a.initializeMessagesLocked()
	a.state.Queue = saved.Queue
	a.restoreSubmissionsLocked(saved)
	a.restoreSendersLocked()
	a.state.QueuePaused = len(a.state.Queue) > 0
	a.state.Plan = saved.Plan
	a.state.Answered = saved.Answered
	matched := map[string]bool{}
	for _, e := range saved.Elicitations {
		if i := e.questionTool(a.state.Messages, matched); i >= 0 {
			matched[a.state.Messages[i].ToolCallID] = true
			a.state.Elicitations = append(a.state.Elicitations, e)
			if a.state.Messages[i].Status != "cancelled" {
				// session/load cannot finish the old process's tool call.
				a.state.Messages[i].Status = "cancelled"
				a.publishMessageLocked(i)
			}
		}
	}
	a.state.Supervision = saved.Supervision
	// Commands the agent advertised while reloading are current; otherwise
	// keep the last set until it sends a new one.
	if a.state.Commands == nil {
		a.state.Commands = saved.Commands
	}
}

func (m *Manager) acpLaunchCommand(ctx context.Context, target LaunchTarget, workspaceID, key, cwd string, options map[string]string) (launchCommand, error) {
	configPath, err := m.writeACPOwnerConfig(ctx, target, workspaceID, key, cwd, options)
	if err != nil {
		return launchCommand{}, err
	}
	command := slices.Clone(m.acpOwnerCommand)
	if len(command) == 0 {
		executable, err := os.Executable()
		if err != nil {
			return launchCommand{}, err
		}
		command = []string{executable, "acp-owner"}
	}
	command = append(command, configPath)
	return m.shellLaunchCommand(ctx, command, workspaceID, key, cwd)
}

// writeACPOwnerConfig writes what an owner, and any later restore of the chat,
// starts its agent from.
func (m *Manager) writeACPOwnerConfig(ctx context.Context, target LaunchTarget, workspaceID, key, cwd string, options map[string]string) (string, error) {
	if m.acpSessionsDir == "" {
		return "", errors.New("ACP owner state directory is required")
	}
	paths, err := ptyowner.NewSessionPaths(m.acpSessionsDir, key)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(paths.Dir, 0o700); err != nil {
		return "", err
	}
	cfg := acpOwnerConfig{Root: m.acpSessionsDir, Info: SessionInfo{Key: key, WorkspaceID: workspaceID, TargetKey: target.Key, Kind: LaunchTargetACP}, Command: target.Command, CWD: cwd, Strip: m.currentStripEnvVars(), Preferences: m.acpPreferencesPath, Activity: m.agentActivityDir, MCP: ACPMCPBinding{URL: m.agentMCPURL, Token: m.agentMCPToken}}
	cfg.DisableForgeTools = target.DisableForgeTools
	cfg.Options = options
	cfg.Env = target.Env
	cfg.IdleTimeoutMillis = m.acpIdleTimeout.Milliseconds()
	cfg.ShareAgents = m.shareACPAgents
	cfg.HostCommand = m.acpHostCommand
	cfg.HostIdleTimeoutMillis = m.acpHostIdleTimeout.Milliseconds()
	cfg.TraceContext = injectTraceContext(ctx)
	if cfg.DisableForgeTools {
		cfg.MCP = ACPMCPBinding{}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	configPath := filepath.Join(paths.Dir, "config.json")
	if err := atomicfile.WriteFile(configPath, data, atomicfile.WithPerm(0o600)); err != nil && !errors.Is(err, atomicfile.ErrPublished) {
		return "", err
	}
	// A start failure recorded by an earlier owner must not fail this one.
	if err := os.Remove(filepath.Join(paths.Dir, acpStartErrorFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return configPath, nil
}

// acpStartErrorFile records why an owner failed to start. No owner listens
// after such a failure, so the daemon waiting to attach reads it instead. Its
// first line is the owner RPC code of a failure the daemon branches on, such
// as ErrACPCannotReload, or empty; the rest is the failure's message.
const acpStartErrorFile = "start-error"

// acpAttachTimeout bounds how long the daemon waits for a new owner's socket.
// It covers an owner that tries a shared host and then a start of its own,
// each within acpHandshakeTimeout (see Manager.startACPAgent), then restores
// the chat's settings before it listens (see Manager.startACP).
var acpAttachTimeout = 2*acpHandshakeTimeout + codexACPInitialModeTimeout + acpSettingsRestoreTimeout + 5*time.Second

func recordACPStartError(dir string, err error) error {
	record := ACPErrorCode(err) + "\n" + err.Error()
	if err := atomicfile.WriteFile(filepath.Join(dir, acpStartErrorFile), []byte(record), atomicfile.WithPerm(0o600)); err != nil && !errors.Is(err, atomicfile.ErrPublished) {
		return err
	}
	return nil
}

// acpStartError restores a recorded start failure: the owner's message,
// wrapping the sentinel the daemon branches on, if any. It is nil for an
// empty record.
func acpStartError(record string) error {
	code, message, _ := strings.Cut(record, "\n")
	message = strings.TrimSpace(message)
	sentinel := acpCodeError(code)
	switch {
	case message == "":
		return sentinel
	case sentinel == nil:
		return errors.New(message)
	default:
		return &acpRecordedStartError{message: message, err: sentinel}
	}
}

// acpRecordedStartError keeps an owner's start failure message while
// matching its sentinel.
type acpRecordedStartError struct {
	message string
	err     error
}

func (e *acpRecordedStartError) Error() string { return e.message }
func (e *acpRecordedStartError) Unwrap() error { return e.err }

func (m *Manager) startACPOwner(ctx context.Context, info SessionInfo, command []string, cwd string, strip []string) (_ *session, err error) {
	ctx, span := acpTracer.Start(ctx, "acp.owner.start", acpSpanAttributes(info))
	defer func() { tracing.EndSpan(span, err) }()
	var backend *session
	if info.TmuxSession == "" {
		if m.ptyOwnerRuntime == nil {
			return nil, errors.New("ACP requires tmux or ptyowner")
		}
		backend, err = startPtyOwnerSession(ctx, m.ptyOwnerRuntime, info, command, cwd, strip, nil)
		if err != nil {
			return nil, err
		}
		// Drain/wait for the PTY just like a terminal. ACP traffic uses the socket.
		go backend.watch()
	}
	attached, err := m.attachACPOwner(ctx, info)
	if err != nil {
		if backend != nil {
			_ = backend.stop(context.WithoutCancel(ctx))
		}
		return nil, err
	}
	if backend != nil {
		backend.detach()
	}
	return attached, nil
}

// ErrACPNotRunning reports a stored chat with no running, compatible owner to
// attach. It starts when a command needs its agent.
var ErrACPNotRunning = errors.New("chat agent is not running")

// restoreACP attaches the chat's running, compatible owner. Otherwise, unless
// attachOnly, it replaces an incompatible owner or starts a new one that loads
// the saved session.
func (m *Manager) restoreACP(ctx context.Context, info SessionInfo, cwd string, attachOnly bool) (_ *session, err error) {
	ctx, span := acpTracer.Start(ctx, "acp.restore", acpSpanAttributes(info))
	defer func() { tracing.EndSpan(span, err) }()
	// A running owner is authoritative even if the configured executable changed.
	paths, err := ptyowner.NewSessionPaths(m.acpSessionsDir, info.Key)
	if err != nil {
		return nil, err
	}
	replaced := false
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", paths.Socket)
	if err == nil {
		attached, attachErr := m.boundedACPAttachment(ctx, info, conn)
		mismatch, incompatible := errors.AsType[*acpOwnerMismatchError](attachErr)
		if !incompatible {
			return attached, attachErr
		}
		if attachOnly {
			return nil, fmt.Errorf("%w: %w", ErrACPNotRunning, mismatch)
		}
		if err := m.replaceIncompatibleACPOwner(ctx, info, mismatch); err != nil {
			return nil, err
		}
		replaced = true
	}
	if attachOnly {
		return nil, ErrACPNotRunning
	}
	// Only start a replacement when the backend is definitely gone. Do not turn
	// a slow/unavailable owner into a second agent with the same conversation.
	dialErr := err
	// replaceStarted replaces an incompatible owner that finished starting
	// while the daemon waited for it. For any other result it reports false
	// and the error the restore ends with.
	replaceStarted := func(err error) (bool, error) {
		mismatch, incompatible := errors.AsType[*acpOwnerMismatchError](err)
		if !incompatible {
			return false, err
		}
		if err := m.replaceIncompatibleACPOwner(ctx, info, mismatch); err != nil {
			return false, err
		}
		replaced = true
		return true, nil
	}
	if info.TmuxSession != "" {
		err := m.requireTmuxSession(ctx, info.TmuxSession)
		if err == nil {
			attached, err := m.attachRunningACPOwner(ctx, info, paths, dialErr, func(ctx context.Context) <-chan struct{} {
				return m.tmuxSessionGone(ctx, info.TmuxSession)
			})
			if !errors.Is(err, errACPProcessExited) {
				if ok, err := replaceStarted(err); !ok {
					return attached, err
				}
			}
		} else if !errors.Is(err, ErrSessionNotFound) {
			return nil, err
		}
	} else if m.ptyOwnerRuntime != nil {
		backend, err := m.ptyOwnerRuntime.Attach(ctx, info.Key)
		if err == nil {
			defer backend.Close()
			// The attachment reports the process's exit only after it hands
			// over every output frame, and nothing else reads them here.
			go func() {
				for range backend.Output() { //nolint:revive // empty-block: draining is the loop's only job.
				}
			}()
			attached, err := m.attachRunningACPOwner(ctx, info, paths, dialErr, func(context.Context) <-chan struct{} {
				return backend.Done()
			})
			if errors.Is(err, errACPProcessExited) {
				if err := m.ptyOwnerRuntime.Stop(ctx, info.Key); err != nil {
					return nil, err
				}
			} else if ok, err := replaceStarted(err); !ok {
				return attached, err
			}
		} else if !errors.Is(err, ptyowner.ErrOwnerGone) {
			return nil, err
		}
	}
	data, err := os.ReadFile(filepath.Join(paths.Dir, "config.json"))
	if err != nil {
		return nil, fmt.Errorf("%w: read ACP owner configuration: %w", ErrSessionUnavailable, err)
	}
	var cfg acpOwnerConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	// The owner's saved SDK session ID is loaded in the replacement process.
	if _, err := os.Stat(m.acpSessionPath(info.Key)); err != nil {
		return nil, fmt.Errorf("%w: saved ACP session: %w", ErrSessionUnavailable, err)
	}
	launch, err := m.acpLaunchCommand(ctx, LaunchTarget{Key: info.TargetKey, Kind: LaunchTargetACP, Command: cfg.Command, Env: cfg.Env, DisableForgeTools: cfg.DisableForgeTools}, info.WorkspaceID, info.Key, cwd, cfg.Options)
	if err != nil {
		return nil, err
	}
	info.TmuxSession = launch.TmuxSession
	attached, err := m.startACPOwner(ctx, info, launch.Command, cwd, m.currentStripEnvVars())
	if err != nil && replaced {
		return nil, fmt.Errorf("reload this chat after the Forge upgrade: %w", err)
	}
	return attached, err
}

// ErrACPOwnerUnresponsive reports a chat whose owner process runs but did not
// listen on its socket, or did not answer on it, while the daemon waited, so
// the chat can neither be attached nor safely replaced.
var ErrACPOwnerUnresponsive = fmt.Errorf("%w: ACP owner is running but not responding", ErrSessionUnavailable)

// boundedACPAttachment attaches the owner listening on conn. The chat start
// that calls it outlives its caller, so an owner that never answers would
// otherwise hold the workspace's runtime lock for good; one that does not
// answer within the attach timeout is unresponsive.
func (m *Manager) boundedACPAttachment(ctx context.Context, info SessionInfo, conn net.Conn) (*session, error) {
	attachCtx, cancel := context.WithTimeout(ctx, acpAttachTimeout)
	defer cancel()
	attached, err := m.acpAttachment(attachCtx, info, conn)
	if err != nil && attachCtx.Err() != nil {
		err = fmt.Errorf("%w: %w", ErrACPOwnerUnresponsive, err)
		slog.Warn("ACP owner is listening but did not answer", "workspace_id", info.WorkspaceID, "session_key", info.Key, "err", err)
	}
	return attached, err
}

// attachRunningACPOwner attaches an owner whose process runs but refused the
// first dial (dialErr). Such an owner is usually still starting, as when the
// daemon that launched it stopped waiting, or is exiting. It waits for the
// owner like a start does; exited watches the owner's process and is called
// with the wait's context. It returns errACPProcessExited once the process is
// gone, which is the only case a replacement may start.
func (m *Manager) attachRunningACPOwner(ctx context.Context, info SessionInfo, paths ptyowner.SessionPaths, dialErr error, exited func(context.Context) <-chan struct{}) (*session, error) {
	slog.Info("ACP owner is running but not listening; waiting for it",
		"workspace_id", info.WorkspaceID, "session_key", info.Key, "err", dialErr)
	waitCtx, cancel := context.WithTimeout(ctx, acpAttachTimeout)
	defer cancel()
	unresponsive := func(err error) error {
		err = fmt.Errorf("%w: %w: %w", ErrACPOwnerUnresponsive, dialErr, err)
		slog.Warn("ACP owner is running but did not answer", "workspace_id", info.WorkspaceID, "session_key", info.Key, "err", err)
		return err
	}
	conn, err := dialStartingACPProcess(waitCtx, paths.Dir, paths.Socket, exited(waitCtx))
	switch {
	case err == nil:
		attached, err := m.acpAttachment(waitCtx, info, conn)
		if err != nil && waitCtx.Err() != nil {
			return nil, unresponsive(err)
		}
		return attached, err
	case errors.Is(err, errACPProcessExited):
		return nil, err
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return nil, unresponsive(err)
	default:
		return nil, fmt.Errorf("start ACP owner: %w", err)
	}
}

// tmuxSessionGone returns a channel closed once session no longer exists. It
// checks until ctx ends; a failed check counts as the session still running.
func (m *Manager) tmuxSessionGone(ctx context.Context, session string) <-chan struct{} {
	gone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if errors.Is(m.requireTmuxSession(ctx, session), ErrSessionNotFound) {
				close(gone)
				return
			}
		}
	}()
	return gone
}

// RestoreSupervisedACP restores a supervised chat from the daemon's stored
// record, even after this daemon saw its agent exit on its own; ordinary
// restoration skips such sessions. Like workspace reopen it attaches a running
// owner and relaunches only once the owner's backend is gone, loading the saved
// native session. It refuses chats no coordinator holds, including taken-over
// chats, running or not (ErrSessionUnavailable), and agents that cannot reload
// the session (ErrACPCannotReload); the saved session stays.
func (m *Manager) RestoreSupervisedACP(ctx context.Context, restored RestoredRuntimeSession) error {
	restored.WorkspaceID = strings.TrimSpace(restored.WorkspaceID)
	restored.SessionKey = strings.TrimSpace(restored.SessionKey)
	restored.TargetKey = strings.TrimSpace(restored.TargetKey)
	restored.TmuxSession = strings.TrimSpace(restored.TmuxSession)
	restored.Kind = LaunchTargetACP
	if m.acpSessionsDir == "" || restored.WorkspaceID == "" || restored.SessionKey == "" {
		return ErrSessionNotFound
	}
	if restored.TargetKey == "" {
		return errors.New("restore supervised ACP: target key is required")
	}
	key := restored.SessionKey
	if err := m.requireACPWorkspace(restored.WorkspaceID, key); err != nil {
		return err
	}
	startMu := m.startLock(key)
	startMu.Lock()
	defer startMu.Unlock()
	if err := m.ensureOpen(); err != nil {
		return err
	}
	saved, err := m.readSavedACP(key)
	if err != nil {
		return fmt.Errorf("%w: saved ACP session: %w", ErrSessionUnavailable, err)
	}
	if !saved.State.Supervision.held() {
		return fmt.Errorf("%w: %q is not supervised", ErrSessionUnavailable, key)
	}
	if m.runningSession(m.sessions, key) != nil {
		return nil
	}
	return m.startRestoredSession(ctx, restored)
}

// SupervisedACP reports whether a coordinator holds the saved chat key,
// running or not. A chat with no saved session, or one people took over, is
// not supervised. It returns ErrSessionNotFound when workspaceID has no such
// chat.
func (m *Manager) SupervisedACP(workspaceID, key string) (bool, error) {
	if m.acpSessionsDir == "" || workspaceID == "" || key == "" {
		return false, ErrSessionNotFound
	}
	if err := m.requireACPWorkspace(workspaceID, key); err != nil {
		return false, err
	}
	saved, err := m.readSavedACP(key)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return saved.State.Supervision.held(), nil
}

// requireACPWorkspace returns ErrSessionNotFound unless key names a chat
// owner configured for workspaceID.
func (m *Manager) requireACPWorkspace(workspaceID, key string) error {
	paths, err := ptyowner.NewSessionPaths(m.acpSessionsDir, key)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(paths.Dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return ErrSessionNotFound
	}
	if err != nil {
		return err
	}
	var cfg acpOwnerConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return err
	}
	if cfg.Info.WorkspaceID != workspaceID {
		return ErrSessionNotFound
	}
	return nil
}

func (m *Manager) readSavedACP(key string) (acpSavedSession, error) {
	return readACPSaved(m.acpSessionPath(key))
}

func (m *Manager) attachACPOwner(ctx context.Context, info SessionInfo) (_ *session, err error) {
	ctx, span := acpTracer.Start(ctx, "acp.owner.attach", acpSpanAttributes(info))
	defer func() { tracing.EndSpan(span, err) }()
	paths, err := ptyowner.NewSessionPaths(m.acpSessionsDir, info.Key)
	if err != nil {
		return nil, err
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, acpAttachTimeout)
	defer cancel()
	conn, err := dialStartingACPProcess(ctx, paths.Dir, paths.Socket, nil)
	switch {
	case err == nil:
		span.AddEvent("owner listening")
		return m.acpAttachment(ctx, info, conn)
	case ctx.Err() == nil:
		return nil, fmt.Errorf("start ACP owner: %w", err)
	case parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, fmt.Errorf("attach ACP owner: the agent did not finish starting within %s: %w", acpAttachTimeout, ctx.Err())
	default:
		return nil, fmt.Errorf("attach ACP owner: %w", ctx.Err())
	}
}

// errACPProcessExited reports a starting process that exited without
// listening or recording why.
var errACPProcessExited = errors.New("exited before it was ready")

// dialStartingACPProcess dials socket until the process starting in dir, an
// owner or an agent host, listens on it. The failure that process recorded
// in dir, its exit when exited is not nil, or the end of ctx stops the wait.
func dialStartingACPProcess(ctx context.Context, dir, socket string, exited <-chan struct{}) (net.Conn, error) {
	// A chat waits on this; a failed dial and a missing record are cheap.
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
		if err == nil {
			return conn, nil
		}
		if startErr := recordedACPStartError(dir); startErr != nil {
			return nil, startErr
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-exited:
			if startErr := recordedACPStartError(dir); startErr != nil {
				return nil, startErr
			}
			return nil, errACPProcessExited
		case <-ticker.C:
		}
	}
}

// recordedACPStartError is the start failure a process recorded in dir, or
// nil when it recorded none.
func recordedACPStartError(dir string) error {
	if record, err := os.ReadFile(filepath.Join(dir, acpStartErrorFile)); err == nil {
		return acpStartError(string(record))
	}
	return nil
}

func (m *Manager) acpAttachment(ctx context.Context, info SessionInfo, conn net.Conn) (*session, error) {
	client := rpc.NewClient(conn)
	remote := &acpAttachment{
		client: client, done: make(chan struct{}), subscribers: make(map[chan struct{}]struct{}), workspaceID: info.WorkspaceID, key: info.Key,
		reloadable: func() bool { return m.ACPReloadable(info.Key) },
	}
	var snapshot ACPUpdate
	if err := remote.call(ctx, "ACP.Snapshot", struct{}{}, &snapshot); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("read ACP owner protocol: %w", err)
	}
	if snapshot.Protocol != ACPOwnerProtocol {
		_ = client.Close()
		return nil, &acpOwnerMismatchError{protocol: snapshot.Protocol, state: snapshot.State}
	}
	var reply struct{}
	if err := remote.call(ctx, "ACP.Bind", ACPMCPBinding{URL: m.agentMCPURL, Token: m.agentMCPToken}, &reply); err != nil {
		_ = client.Close()
		return nil, err
	}
	info.Status = SessionStatusRunning
	go remote.watch()
	return &session{info: info, tmuxSession: info.TmuxSession, acp: remote, lifecycle: remote, done: make(chan struct{})}, nil
}

// RunACPOwner is the hidden executable entry point, not a daemon-start task.
func RunACPOwner(ctx context.Context, configPath string) (err error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	var cfg acpOwnerConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return err
	}
	paths, err := ptyowner.NewSessionPaths(cfg.Root, cfg.Info.Key)
	if err != nil {
		return err
	}
	// No owner listens after a failed start, so the daemon waiting to attach
	// reads why instead of waiting out its deadline.
	listening := false
	defer func() {
		if err != nil && !listening {
			err = errors.Join(err, recordACPStartError(paths.Dir, err))
		}
	}()
	// The start span ends once the owner listens; startCtx carries it only
	// into the start itself.
	startCtx, startSpan := acpTracer.Start(extractTraceContext(ctx, cfg.TraceContext), "acp.owner.run", acpSpanAttributes(cfg.Info))
	defer func() {
		if !listening {
			tracing.EndSpan(startSpan, err)
		}
	}()
	if err := os.MkdirAll(filepath.Dir(paths.Socket), 0o700); err != nil {
		return err
	}
	// The backend owns launch serialization. A stale socket can remain after an
	// owner crash; a live socket must never be replaced.
	if conn, err := (&net.Dialer{}).DialContext(ctx, "unix", paths.Socket); err == nil {
		_ = conn.Close()
		return errors.New("ACP owner already running")
	}
	if err := os.Remove(paths.Socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	proxy, err := newACPMCPProxy(cfg.MCP, cfg.Info.WorkspaceID, cfg.DisableForgeTools)
	if err != nil {
		return err
	}
	defer proxy.Close()
	manager := NewManager(Options{
		ACPSessionsDir: cfg.Root, ACPPreferencesPath: cfg.Preferences, AgentMCPURL: proxy.URL(), AgentMCPToken: proxy.token,
		ShareACPAgents: cfg.ShareAgents, ACPHostCommand: cfg.HostCommand, ACPHostIdleTimeout: time.Duration(cfg.HostIdleTimeoutMillis) * time.Millisecond,
	})
	saved, err := manager.loadACPSaved(cfg.Info.Key)
	if err != nil {
		return err
	}
	agent, err := manager.startACP(startCtx, cfg.Info, cfg.Command, cfg.CWD, cfg.Strip, cfg.Env, saved, cfg.Options)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(paths.Dir, acpStartErrorFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(err, agent.Stop(context.WithoutCancel(ctx)))
	}
	if err := agent.applyOwnerUpgrade(paths.Dir); err != nil {
		return errors.Join(err, agent.Stop(context.Background()))
	}
	reported := make(chan struct{})
	go func() {
		defer close(reported)
		reportACPActivity(agentactivity.NewStore(cfg.Activity), agent, cfg.Info.Key, cfg.CWD)
	}()
	defer func() { _ = agent.Stop(context.WithoutCancel(ctx)); <-reported }()
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", paths.Socket)
	if err != nil {
		return err
	}
	listening = true
	startSpan.End()
	defer listener.Close()
	server := rpc.NewServer()
	service := &acpOwnerRPC{agent: agent, proxy: proxy, stop: make(chan struct{}), stopped: make(chan struct{})}
	if err := server.RegisterName("ACP", service); err != nil {
		return err
	}
	idleTimeout := time.Duration(cfg.IdleTimeoutMillis) * time.Millisecond
	if idleTimeout <= 0 {
		idleTimeout = acpOwnerIdleTimeout
	}
	agent.markUsed()
	go reapACPOwner(ctx, agent, service, paths.Dir, paths.Socket, idleTimeout)
	var clients sync.WaitGroup
	var connections sync.Map
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Store(conn, struct{}{})
			clients.Go(func() { defer connections.Delete(conn); server.ServeConn(conn) })
		}
	}()
	naturalExit := false
	select {
	case <-ctx.Done():
		// On shutdown the owner can receive SIGTERM before its shared
		// host. Keep the Input report when Stop closes that connection.
		agent.mu.Lock()
		if slices.ContainsFunc(agent.state.Elicitations, ACPElicitation.isClaudeQuestion) {
			agent.parked = true
		}
		agent.mu.Unlock()
	case <-agent.Done():
		naturalExit = true
	case <-service.stop:
	}
	// Close the listener, which removes the socket, before stopping the agent
	// or acknowledging a stop, so a caller that sees the exit or park finds no
	// socket left to dial.
	_ = listener.Close()
	<-accepted
	// ctx may have ended the owner; stopping the agent must still finish.
	err = agent.Stop(context.WithoutCancel(ctx))
	drained := make(chan struct{})
	go func() { clients.Wait(); close(drained) }()
	if naturalExit {
		// Existing viewers drain final updates over their open connections.
		// An explicit stop still removes saved state before acknowledging it.
		select {
		case <-drained:
			return err
		case <-ctx.Done():
		case <-service.stop:
		}
	}
	select {
	case <-service.stop:
		if service.park {
			break
		}
		if removeErr := removeACPSaved(agent.recordPath); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
	default:
	}
	service.stopErr = err
	close(service.stopped)

	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		connections.Range(func(key, _ any) bool { _ = key.(net.Conn).Close(); return true })
		<-drained
	}
	return err
}

// callACPOwner calls an owner RPC; an owner that is not running is not an error.
func (m *Manager) callACPOwner(ctx context.Context, key, method string) error {
	if m.acpSessionsDir == "" {
		return nil
	}
	paths, err := ptyowner.NewSessionPaths(m.acpSessionsDir, key)
	if err != nil {
		return err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", paths.Socket)
	if err != nil {
		// A missing or refusing socket means the owner is dead.
		if ptyowner.IsAbsentOwner(err) {
			return nil
		}
		return err
	}
	client := rpc.NewClient(conn)
	defer client.Close()
	return (&acpAttachment{client: client}).call(ctx, method, struct{}{}, &struct{}{})
}

// StopDormantACP stops an owner even before the workspace has been reopened.
// It never starts or loads an agent during workspace deletion.
func (m *Manager) StopDormantACP(ctx context.Context, workspaceID, key string) error {
	if _, err := m.ACP(workspaceID, key); err == nil {
		return nil
	}
	if m.acpSessionsDir == "" {
		return nil
	}
	paths, err := ptyowner.NewSessionPaths(m.acpSessionsDir, key)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(paths.Dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var cfg acpOwnerConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return err
	}
	if cfg.Info.WorkspaceID != workspaceID {
		return ErrSessionNotFound
	}
	if err := m.callACPOwner(ctx, key, "ACP.Stop"); err != nil {
		return err
	}
	if err := removeACPSaved(m.acpSessionPath(key)); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.parked, key)
	m.mu.Unlock()
	return nil
}
