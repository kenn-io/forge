package terminal

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"

	"github.com/coder/websocket"
	"go.kenn.io/kwt/rex"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/ptysize"
	"go.kenn.io/forge/internal/terminalwebsocket"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

type rexOutput struct {
	ctx  context.Context
	conn *websocket.Conn
}

func (o rexOutput) Write(b []byte) (int, error) {
	if err := o.conn.Write(o.ctx, websocket.MessageBinary, b); err != nil {
		return 0, err
	}
	return len(b), nil
}

func serveRexTerminal(parent context.Context, conn *websocket.Conn, workspaceID string, target *db.WorkspaceRexShell, geometry ptysize.Geometry, active bool, typed func()) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	defer func() { _ = conn.CloseNow() }()
	input := make(chan []byte)
	sizes := make(chan rex.Size)
	if !active {
		geometry = ptysize.Geometry{}
	}
	go func() {
		defer close(input)
		for {
			kind, b, err := conn.Read(ctx)
			if err != nil {
				cancel(fmt.Errorf("read from client: %w", err))
				return
			}
			if kind == websocket.MessageBinary {
				if typed != nil && !localruntime.TerminalRepliesOnly(b) {
					typed()
				}
				select {
				case input <- b:
				case <-ctx.Done():
					return
				}
				continue
			}
			var msg struct {
				controlMsg
				Active bool `json:"active"`
			}
			if json.Unmarshal(b, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "resize_active":
				active = msg.Active
			case "heartbeat":
				if err := terminalwebsocket.WriteHeartbeat(ctx, conn); err != nil {
					cancel(fmt.Errorf("send heartbeat: %w", err))
					return
				}
			case "resize", "claim_resize":
				if msg.Type == "claim_resize" {
					active = true
				}
				if !active {
					continue
				}
				size := ptysize.Normalize(ptysize.Geometry{Cols: msg.Cols, Rows: msg.Rows})
				select {
				case sizes <- rex.Size{Columns: size.Cols, Rows: size.Rows}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	exit, err := rex.Attach(ctx, target.Endpoint, rex.AttachOptions{
		BlockID: target.BlockID, SessionID: target.SessionID, In: input, Out: rexOutput{ctx, conn}, Sizes: sizes,
		Size: rex.Size{Columns: geometry.Cols, Rows: geometry.Rows},
	})
	if err != nil && ctx.Err() == nil {
		slog.Warn("Rex workspace attach", "err", err)
		conn.Close(websocket.StatusInternalError, "Rex terminal unavailable")
		return
	}
	if exit != nil {
		writeTerminalExit(conn, *exit)
		conn.Close(websocket.StatusNormalClosure, "session ended")
		return
	}
	cause := context.Cause(ctx)
	if cause == nil {
		cause = errors.New("stream ended without an exit status")
	}
	terminalwebsocket.LogDisconnect(
		parent, "workspace terminal disconnected", cause,
		"workspace_id", workspaceID, "terminal_backend", "rex",
	)
}
