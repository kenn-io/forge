package terminal

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty"
	"go.opentelemetry.io/otel/attribute"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/ptysize"
	"go.kenn.io/forge/internal/terminalwebsocket"
	"go.kenn.io/forge/internal/tracing"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/internal/workspace/terminalstream"
)

// Handler serves WebSocket connections that bridge a
// PTY-attached tmux session to the browser.
type Handler struct {
	Workspaces  *workspace.Manager
	TmuxCommand []string
	// Typed reports input typed into a pty-owner workspace terminal.
	Typed func(workspaceID string)

	mu     sync.Mutex
	active map[string]*terminalSlot
}

// Attachments share the running process; idle stop must exclude every attachment.
type terminalSlot struct {
	attachments int
	stopping    bool
}

func (h *Handler) ServeHTTP(
	w http.ResponseWriter, r *http.Request,
) {
	ctx, attachSpan := tracing.StartAttachSpan(r, "terminal.attach")
	r = r.WithContext(ctx)
	// endAttachSpan is called explicitly before the streaming/bridge
	// phase so the span stays bounded to setup, and is deferred as a
	// safety net for every early-return error path; OnceFunc makes
	// the double-call harmless.
	endAttachSpan := sync.OnceFunc(func() { attachSpan.End() })
	defer endAttachSpan()

	id := r.PathValue("id")
	if id == "" {
		http.Error(w, "missing workspace id", http.StatusBadRequest)
		return
	}
	logWebsocketDebug(
		"workspace terminal websocket request",
		"workspace_id", id,
		"path", r.URL.Path,
		"query", r.URL.RawQuery,
		"remote_addr", r.RemoteAddr,
		"user_agent", r.UserAgent(),
	)

	ws, err := h.Workspaces.Get(r.Context(), id)
	if err != nil {
		slog.Error("get workspace", "id", id, "err", err)
		attachSpan.SetAttributes(attribute.Bool("error", true))
		http.Error(
			w, "internal error",
			http.StatusInternalServerError,
		)
		return
	}
	if ws == nil {
		logWebsocketDebug(
			"workspace terminal rejected: workspace not found",
			"workspace_id", id,
		)
		http.Error(w, "workspace not found", http.StatusNotFound)
		return
	}
	if ws.Status != "ready" {
		logWebsocketDebug(
			"workspace terminal rejected: workspace not ready",
			"workspace_id", id,
			"status", ws.Status,
		)
		http.Error(
			w,
			fmt.Sprintf("workspace not ready (status: %s)", ws.Status),
			http.StatusConflict,
		)
		return
	}

	geometry := parseGeometry(r)
	cols, rows := geometry.Cols, geometry.Rows
	logWebsocketDebug(
		"workspace terminal attaching",
		"workspace_id", id,
		"tmux_session", ws.TmuxSession,
		"cols", cols,
		"rows", rows,
	)

	releaseTerminal, err := h.claimTerminalSlot(id, false)
	if err != nil {
		logWebsocketDebug(
			"workspace terminal rejected: slot unavailable",
			"workspace_id", id,
			"err", err,
		)
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	defer releaseTerminal()

	conn, err := terminalwebsocket.Accept(w, r)
	if err != nil {
		slog.Error("websocket accept", "err", err)
		attachSpan.SetAttributes(attribute.Bool("error", true))
		return
	}
	logWebsocketDebug("workspace terminal websocket accepted", "workspace_id", id)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	if ws.TerminalBackend == workspace.TerminalBackendRex {
		shell, err := h.Workspaces.RexShell(ctx, ws)
		if err != nil {
			slog.Error("open Rex workspace shell", "workspace_id", id, "err", err)
			attachSpan.SetAttributes(attribute.Bool("error", true))
			conn.Close(websocket.StatusInternalError, "Rex workspace shell unavailable")
			return
		}
		endAttachSpan()
		serveRexTerminal(ctx, conn, id, shell, geometry, r.URL.Query().Get("resize_active") != "0", func() {
			if h.Typed != nil {
				h.Typed(id)
			}
		})
		return
	}
	if h.Workspaces.UsesPtyOwnerForWorkspace(ws) {
		if err := h.Workspaces.EnsureTerminal(ctx, ws); err != nil {
			slog.Error("ensure pty owner", "err", err)
			attachSpan.SetAttributes(attribute.Bool("error", true))
			conn.Close(websocket.StatusInternalError, "failed to start pty owner")
			return
		}
		attachment, err := h.Workspaces.AttachPtyOwnerTerminal(
			ctx, ws.TmuxSession, geometry,
		)
		if err != nil {
			slog.Error("attach pty owner", "err", err)
			attachSpan.SetAttributes(attribute.Bool("error", true))
			conn.Close(websocket.StatusInternalError, "failed to attach pty owner")
			return
		}
		// Setup is complete; end the span before the long-lived bridge
		// loop so terminal.attach stays bounded to the attach phase.
		endAttachSpan()
		exited := bridgePtyOwnerAttachment(ctx, conn, id, attachment, func() {
			if h.Typed != nil {
				h.Typed(ws.ID)
			}
		})
		if exited {
			conn.Close(websocket.StatusNormalClosure, "session ended")
		} else {
			conn.Close(websocket.StatusNormalClosure, "detached")
		}
		return
	}

	if tmuxErr := h.Workspaces.EnsureWorkspaceTmux(ctx, ws); tmuxErr != nil {
		slog.Error("ensure tmux", "err", tmuxErr)
		attachSpan.SetAttributes(attribute.Bool("error", true))
		reason := "failed to start tmux"
		if procutil.IsResourceExhausted(tmuxErr) {
			reason = "host process limit reached"
		}
		conn.Close(
			websocket.StatusInternalError,
			reason,
		)
		return
	}
	logWebsocketDebug(
		"workspace terminal tmux ready",
		"workspace_id", id,
		"tmux_session", ws.TmuxSession,
	)

	prefix := h.TmuxCommand
	if len(prefix) == 0 {
		prefix = config.DefaultTmuxCommand()
	}
	argv := tmuxAttachCommand(prefix, ws.TmuxSession)
	cmd := procutil.CommandContext(ctx, argv[0], argv[1:]...)
	// Attach cannot spawn the tmux server, but a user tmux.conf with a
	// widened update-environment could copy client variables into the
	// session environment; give the attach client only the non-secret
	// allowlist.
	cmd.Env = append(
		localruntime.TmuxClientEnvironment(
			os.Environ(), h.Workspaces.TmuxStripEnvVars(),
		),
		"TERM=xterm-256color",
	)
	logWebsocketDebug(
		"workspace terminal starting tmux attach",
		"workspace_id", id,
		"program", argv[0],
		"argc", len(argv),
		"tmux_session", ws.TmuxSession,
	)

	releaseProc, err := procutil.TryAcquire(
		ctx, "terminal attach subprocess capacity",
	)
	if err != nil {
		slog.Error("terminal attach capacity", "err", err)
		attachSpan.SetAttributes(attribute.Bool("error", true))
		conn.Close(
			websocket.StatusInternalError,
			"host process limit reached",
		)
		return
	}
	defer releaseProc()

	// A new tmux client needs a size. A shared PTY owner instead preserves its
	// current size when an inactive browser attaches without resize authority.
	if geometry.Cols == 0 {
		geometry.Cols = 120
	}
	if geometry.Rows == 0 {
		geometry.Rows = 30
	}
	winSize := ptysize.Winsize(geometry)
	ptmx, err := pty.StartWithSize(cmd, winSize)
	if err != nil {
		slog.Error("pty start", "err", err)
		attachSpan.SetAttributes(attribute.Bool("error", true))
		reason := "failed to start pty"
		if procutil.IsResourceExhausted(err) {
			reason = "host process limit reached"
		}
		conn.Close(
			websocket.StatusInternalError,
			reason,
		)
		return
	}
	defer ptmx.Close()
	logWebsocketDebug(
		"workspace terminal pty started",
		"workspace_id", id,
		"pid", cmd.Process.Pid,
	)

	// Setup is complete; end the span before the long-lived bridge
	// loops so terminal.attach stays bounded to the attach phase.
	endAttachSpan()

	var wg sync.WaitGroup

	// Cancel context when either bridge goroutine exits.
	// This unblocks cmd.Wait below if the browser disconnects.
	bridgeDone := make(chan error, 2)

	// PTY -> WebSocket
	wg.Go(func() { bridgeDone <- ptyToWS(ctx, ptmx, conn) })

	// WebSocket -> PTY
	var inputErr error // read only after wg.Wait
	wg.Go(func() {
		inputErr = wsToPTY(ctx, ptmx, conn)
		bridgeDone <- inputErr
	})

	// Wait for tmux exit OR bridge disconnect (whichever first).
	cmdDone := make(chan int, 1)
	go func() {
		cmdDone <- processExitCode(cmd.Wait())
	}()

	var exitCode int
	var bridgeErr error // stays nil when the terminal process ended
	select {
	case exitCode = <-cmdDone:
		// tmux exited normally.
		logWebsocketDebug(
			"workspace terminal tmux attach exited",
			"workspace_id", id,
			"exit_code", exitCode,
		)
	case bridgeErr = <-bridgeDone:
		// Browser disconnected. Cancel context to kill tmux attach.
		logWebsocketDebug(
			"workspace terminal bridge disconnected",
			"workspace_id", id,
		)
		cancel()
		_ = ptmx.Close()
		// Wait briefly for cmd to finish.
		select {
		case exitCode = <-cmdDone:
		case <-time.After(2 * time.Second):
			exitCode = -1
		}
	}

	exitMsg, _ := json.Marshal(map[string]any{
		"type": "exited",
		"code": exitCode,
	})
	// Use a short-lived context for the final write — the bridge
	// context may already be cancelled from a disconnect path.
	writeCtx, writeCancel := context.WithTimeout(
		context.Background(), 2*time.Second)
	_ = conn.Write(writeCtx, websocket.MessageText, exitMsg)
	writeCancel()
	cancel()
	wg.Wait()
	if errors.Is(bridgeErr, net.ErrClosed) {
		// The read side closed the socket, so it knows why.
		bridgeErr = inputErr
	}
	if bridgeErr != nil {
		terminalwebsocket.LogDisconnect(
			r.Context(), "workspace terminal disconnected", bridgeErr,
			"workspace_id", id, "terminal_backend", "tmux",
		)
	}
	conn.Close(websocket.StatusNormalClosure, "session ended")
	logWebsocketDebug(
		"workspace terminal websocket closed",
		"workspace_id", id,
		"exit_code", exitCode,
	)
}

func tmuxAttachCommand(prefix []string, session string) []string {
	argv := make([]string, 0, len(prefix)+4)
	argv = append(argv, prefix...)
	// Kenn Forge may run as a service without locale variables. Force UTF-8 so
	// tmux does not replace non-ASCII terminal output with underscores.
	// -E disables update-environment: a pane can widen that server
	// option, and without -E the next attach would copy the attach
	// client's variables into the session environment.
	return append(argv, "-u", "attach-session", "-E", "-t", session)
}

func bridgePtyOwnerAttachment(
	ctx context.Context,
	conn *websocket.Conn,
	workspaceID string,
	attachment *ptyowner.Attachment,
	onInput func(),
) bool {
	defer attachment.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Each says why its goroutine ended, and is set before its channel closes.
	var inputErr, outputErr error
	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				inputErr = fmt.Errorf("read from client: %w", err)
				return
			}
			switch typ {
			case websocket.MessageBinary:
				if !terminalstream.RepliesOnly(data) {
					onInput()
				}
				if err := attachment.Write(data); err != nil {
					inputErr = fmt.Errorf("write to terminal: %w", err)
					return
				}
			case websocket.MessageText:
				var msg controlMsg
				if err := json.Unmarshal(data, &msg); err != nil {
					slog.Warn("bad pty owner terminal control message", "err", err)
					continue
				}
				if msg.Type == "heartbeat" {
					if err := terminalwebsocket.WriteHeartbeat(ctx, conn); err != nil {
						logWebsocketDebug("pty owner terminal heartbeat write ended", "err", err)
						inputErr = fmt.Errorf("send heartbeat: %w", err)
						return
					}
					continue
				}
				if msg.Type == "resize" || msg.Type == "claim_resize" {
					_ = attachment.Resize(ptysize.Geometry{
						Cols:        msg.Cols,
						Rows:        msg.Rows,
						PixelWidth:  msg.PixelWidth,
						PixelHeight: msg.PixelHeight,
					})
				}
			}
		}
	}()

	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		for {
			select {
			case data, ok := <-attachment.Output:
				if !ok {
					return
				}
				if err := conn.Write(
					ctx, websocket.MessageBinary, data,
				); err != nil {
					outputErr = fmt.Errorf("write to client: %w", err)
					return
				}
			case <-ctx.Done():
				outputErr = ctx.Err()
				return
			}
		}
	}()

	logDisconnect := func(err error) {
		terminalwebsocket.LogDisconnect(
			ctx, "workspace terminal disconnected", err,
			"workspace_id", workspaceID, "terminal_backend", "ptyowner",
		)
	}
	// finish runs after attachment.Done, which also closes on a lost stream.
	finish := func() {
		if _, exited := attachment.ExitStatus(); !exited {
			logDisconnect(attachment.Err())
		}
		cancel()
		writeTerminalExit(conn, attachment.ExitCode())
	}

	select {
	case <-attachment.Done:
		select {
		case <-outputDone:
		case <-time.After(2 * time.Second):
			logDisconnect(errors.New("client did not take the final output in time"))
			cancel()
			return false
		}
		finish()
		return true
	case <-inputDone:
		logDisconnect(inputErr)
		cancel()
		return false
	case <-outputDone:
		select {
		case <-attachment.Done:
			finish()
			return true
		case <-time.After(100 * time.Millisecond):
			if errors.Is(outputErr, net.ErrClosed) {
				// The read side closed the socket, so it knows why.
				select {
				case <-inputDone:
					outputErr = inputErr
				case <-ctx.Done():
					outputErr = ctx.Err()
				}
			}
			logDisconnect(outputErr)
			cancel()
			return false
		}
	case <-ctx.Done():
		logDisconnect(ctx.Err())
		return false
	}
}

func writeTerminalExit(conn *websocket.Conn, exitCode int) {
	exitMsg, _ := json.Marshal(map[string]any{
		"type": "exited",
		"code": exitCode,
	})
	// Callers cancel the bridge context first, so the frame gets its own.
	writeCtx, writeCancel := context.WithTimeout(
		context.Background(), 2*time.Second)
	_ = conn.Write(writeCtx, websocket.MessageText, exitMsg)
	writeCancel()
}

// StopUnattachedTerminal claims the workspace slot so an attach cannot restart it mid-pass.
func (h *Handler) StopUnattachedTerminal(ctx context.Context, ws *db.Workspace) error {
	release, err := h.claimTerminalSlot(ws.ID, true)
	if err != nil {
		return nil
	}
	defer release()
	return h.Workspaces.StopPtyOwnerTerminal(ctx, ws)
}

func (h *Handler) claimTerminalSlot(
	id string, stopping bool,
) (func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active == nil {
		h.active = make(map[string]*terminalSlot)
	}
	slot := h.active[id]
	if slot == nil {
		slot = &terminalSlot{}
	}
	if slot.stopping || (stopping && slot.attachments > 0) {
		return nil, errors.New("workspace terminal already active")
	}
	slot.stopping = stopping
	if !stopping {
		slot.attachments++
	}
	h.active[id] = slot
	logWebsocketDebug(
		"workspace terminal slot claimed",
		"workspace_id", id,
		"active", slot.attachments,
		"stopping", slot.stopping,
	)
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if stopping {
				slot.stopping = false
			} else {
				slot.attachments--
			}
			if slot.attachments == 0 && !slot.stopping {
				delete(h.active, id)
			}
			logWebsocketDebug(
				"workspace terminal slot released",
				"workspace_id", id,
				"active", slot.attachments,
				"stopping", slot.stopping,
			)
		})
	}, nil
}

// Ensure Handler implements http.Handler.
var _ http.Handler = (*Handler)(nil)
