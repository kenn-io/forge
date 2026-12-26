package terminal

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strconv"

	"github.com/coder/websocket"

	"go.kenn.io/forge/internal/ptysize"
	"go.kenn.io/forge/internal/terminalwebsocket"
)

type controlMsg struct {
	Type        string `json:"type"`
	Cols        int    `json:"cols,omitempty"`
	Rows        int    `json:"rows,omitempty"`
	PixelWidth  int    `json:"pixel_width,omitempty"`
	PixelHeight int    `json:"pixel_height,omitempty"`
}

func processExitCode(waitErr error) int {
	if waitErr == nil {
		return 0
	}
	if exit, ok := errors.AsType[*exec.ExitError](waitErr); ok {
		return exit.ExitCode()
	}
	return -1
}

// ptyToWS returns nil when the terminal process ended.
func ptyToWS(
	ctx context.Context,
	ptmx *os.File,
	conn *websocket.Conn,
) error {
	buf := make([]byte, 32*1024)
	for {
		n, err := ptmx.Read(buf)
		if n > 0 {
			if wErr := conn.Write(
				ctx, websocket.MessageBinary, buf[:n],
			); wErr != nil {
				logWebsocketDebug("terminal websocket write ended", "err", wErr)
				return fmt.Errorf("write to client: %w", wErr)
			}
		}
		if err != nil {
			logWebsocketDebug("terminal pty read ended", "err", err)
			return nil
		}
	}
}

func wsToPTY(
	ctx context.Context,
	ptmx *os.File,
	conn *websocket.Conn,
) error {
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			logWebsocketDebug("terminal websocket read ended", "err", err)
			return fmt.Errorf("read from client: %w", err)
		}

		switch typ {
		case websocket.MessageBinary:
			if _, wErr := ptmx.Write(data); wErr != nil {
				logWebsocketDebug("terminal pty write ended", "err", wErr)
				return fmt.Errorf("write to terminal: %w", wErr)
			}
		case websocket.MessageText:
			var msg controlMsg
			if jsonErr := json.Unmarshal(data, &msg); jsonErr != nil {
				slog.Warn("bad control message", "err", jsonErr)
				continue
			}
			if msg.Type == "heartbeat" {
				if wErr := terminalwebsocket.WriteHeartbeat(ctx, conn); wErr != nil {
					logWebsocketDebug("terminal heartbeat write ended", "err", wErr)
					return fmt.Errorf("send heartbeat: %w", wErr)
				}
				continue
			}
			handleControl(ptmx, &msg)
		}
	}
}

func handleControl(ptmx *os.File, msg *controlMsg) {
	if msg.Type != "resize" && msg.Type != "claim_resize" {
		return
	}
	if msg.Cols <= 0 || msg.Rows <= 0 {
		return
	}
	logWebsocketDebug(
		"terminal resize requested",
		"cols", msg.Cols,
		"rows", msg.Rows,
		"pixel_width", msg.PixelWidth,
		"pixel_height", msg.PixelHeight,
	)
	if err := ptysize.Resize(ptmx, ptysize.Geometry{
		Cols:        msg.Cols,
		Rows:        msg.Rows,
		PixelWidth:  msg.PixelWidth,
		PixelHeight: msg.PixelHeight,
	}); err != nil {
		slog.Warn("pty resize", "err", err)
	}
}

func parseGeometry(r *http.Request) ptysize.Geometry {
	return ptysize.Normalize(ptysize.Geometry{
		Cols:        parseIntParam(r, "cols", 0),
		Rows:        parseIntParam(r, "rows", 0),
		PixelWidth:  parseIntParam(r, "pixel_width", 0),
		PixelHeight: parseIntParam(r, "pixel_height", 0),
	})
}

func parseIntParam(
	r *http.Request, name string, fallback int,
) int {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}
