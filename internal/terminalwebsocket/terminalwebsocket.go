// Package terminalwebsocket owns the transport policy for terminal streams.
package terminalwebsocket

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/coder/websocket"
)

// HeartbeatMessage is the terminal liveness probe and reply payload.
const HeartbeatMessage = `{"type":"heartbeat"}`

// ACPReadLimit removes the websocket frame limit on ACP chat connections,
// local and relayed. Chat prompts, transcript pages, and agent content have no
// size limit; the library would otherwise default to 32 KiB.
const ACPReadLimit = -1

// ErrDetached ends a connection whose session the server detached on purpose,
// such as an idle stop. The client reconnects.
var ErrDetached = errors.New("server detached the session")

// LogDisconnect logs why a terminal connection ended before its process did.
// It logs nothing when the client closed the connection.
func LogDisconnect(ctx context.Context, msg string, err error, args ...any) {
	status := websocket.CloseStatus(err)
	if status == websocket.StatusNormalClosure || status == websocket.StatusGoingAway ||
		status == websocket.StatusNoStatusRcvd {
		return
	}
	level := slog.LevelWarn
	// The server cancels its connections when it shuts down.
	if errors.Is(err, ErrDetached) || errors.Is(err, context.Canceled) {
		level = slog.LevelInfo
	}
	slog.Log(ctx, level, msg, append(args, "err", err)...)
}

// WriteHeartbeat acknowledges a terminal liveness probe.
func WriteHeartbeat(ctx context.Context, conn *websocket.Conn) error {
	return conn.Write(ctx, websocket.MessageText, []byte(HeartbeatMessage))
}

// Accept upgrades a terminal connection with compression suited to repetitive
// terminal repaint streams.
func Accept(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		CompressionMode:    websocket.CompressionContextTakeover,
	})
	if err != nil {
		return nil, err
	}
	// The browser sends a whole paste as one message, often larger than 32 KiB.
	conn.SetReadLimit(-1)
	return conn, nil
}

// Dial opens an upstream terminal connection with the same compression policy
// used for browser-facing terminal connections.
func Dial(
	ctx context.Context,
	url string,
	header http.Header,
	client *http.Client,
) (*websocket.Conn, *http.Response, error) {
	conn, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPClient:      client,
		HTTPHeader:      header,
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err == nil {
		// On reconnect the host can replay 64 KiB of output in one message.
		conn.SetReadLimit(-1)
	}
	return conn, resp, err
}
