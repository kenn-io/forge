package terminal

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/terminalwebsocket"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
)

func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	return dbtest.Open(t)
}

func TestHandlerWorkspaceNotFound(t *testing.T) {
	d := openTestDB(t)
	mgr := workspacetest.NewManager(t, d, t.TempDir())
	h := &Handler{Workspaces: mgr}

	req := httptest.NewRequestWithContext(t.Context(),
		http.MethodGet, "/api/v1/workspaces/nonexistent/terminal",
		nil,
	)
	req.SetPathValue("id", "nonexistent")
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	assert := assert.New(t)
	assert.Equal(http.StatusNotFound, rec.Code)
	assert.Contains(rec.Body.String(), "not found")
}

func TestHandlerWorkspaceNotReady(t *testing.T) {
	d := openTestDB(t)
	wtDir := t.TempDir()

	mgr := workspacetest.NewManager(t, d, wtDir)
	ws := &workspace.Workspace{
		ID: "ws-creating", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42,
		GitHeadRef: "feature/thing", WorktreePath: t.TempDir(),
		TmuxSession: "forge-ws-creating", Status: "creating",
	}
	require.NoError(t, d.InsertWorkspace(t.Context(), ws))
	require.Equal(t, "creating", ws.Status)

	h := &Handler{Workspaces: mgr}

	req := httptest.NewRequestWithContext(t.Context(),
		http.MethodGet,
		"/api/v1/workspaces/"+ws.ID+"/terminal",
		nil,
	)
	req.SetPathValue("id", ws.ID)
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	assert := assert.New(t)
	assert.Equal(http.StatusConflict, rec.Code)
	assert.Contains(rec.Body.String(), "not ready")
}

func TestHandlerSharesAttachmentsAndExcludesIdleStop(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	h := &Handler{}
	phone, err := h.claimTerminalSlot("ws-1", false)
	require.NoError(err)
	desktop, err := h.claimTerminalSlot("ws-1", false)
	require.NoError(err)
	assert.Equal(2, h.active["ws-1"].attachments)

	stop, err := h.claimTerminalSlot("ws-1", true)
	require.Error(err)
	assert.Nil(stop)
	phone()
	phone()
	assert.Equal(1, h.active["ws-1"].attachments, "release is idempotent")
	stop, err = h.claimTerminalSlot("ws-1", true)
	require.Error(err)
	assert.Nil(stop, "one remaining attachment still prevents idle stop")
	desktop()
	assert.Empty(h.active)
	stop, err = h.claimTerminalSlot("ws-1", true)
	require.NoError(err)
	attach, err := h.claimTerminalSlot("ws-1", false)
	require.Error(err)
	assert.Nil(attach)
	stop()
	stop()
	assert.Empty(h.active)
	reattach, err := h.claimTerminalSlot("ws-1", false)
	require.NoError(err)
	reattach()
	assert.Empty(h.active)
}

type blockingStopPtyOwnerClient struct {
	workspace.PtyOwnerClient
	started chan struct{}
	release chan struct{}
}

func (c *blockingStopPtyOwnerClient) Stop(ctx context.Context, _ string) error {
	close(c.started)
	select {
	case <-c.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestStopUnattachedTerminalReservesOnlyWorkspaceSlot(t *testing.T) {
	require := require.New(t)
	client := &blockingStopPtyOwnerClient{started: make(chan struct{}), release: make(chan struct{})}
	unblock := sync.OnceFunc(func() { close(client.release) })
	t.Cleanup(unblock)
	mgr := workspacetest.NewManager(t, nil, t.TempDir())
	mgr.SetPtyOwnerClient(client)
	h := &Handler{Workspaces: mgr}
	ws := &db.Workspace{ID: "ws-1", TerminalBackend: workspace.TerminalBackendPtyOwner}
	done := make(chan error, 1)
	go func() { done <- h.StopUnattachedTerminal(t.Context(), ws) }()
	require.Eventually(func() bool {
		select {
		case <-client.started:
			return true
		default:
			return false
		}
	}, 5*time.Second, time.Millisecond)

	require.True(h.mu.TryLock(), "stopping a terminal must release the shared admission lock")
	h.mu.Unlock()
	release, err := h.claimTerminalSlot(ws.ID, false)
	require.Error(err)
	require.Nil(release)
	releaseOther, err := h.claimTerminalSlot("ws-2", false)
	require.NoError(err)
	releaseOther()
	require.NoError(h.StopUnattachedTerminal(t.Context(), ws))

	unblock()
	require.NoError(<-done)
	release, err = h.claimTerminalSlot(ws.ID, false)
	require.NoError(err)
	release()
}

func TestTmuxAttachCommandForcesUTF8(t *testing.T) {
	assert.Equal(
		t,
		[]string{
			"/usr/bin/env", "tmux", "-u",
			"attach-session", "-E", "-t", "=kenn-forge-test",
		},
		tmuxAttachCommand(
			[]string{"/usr/bin/env", "tmux"},
			"kenn-forge-test",
		),
	)
}

func TestTmuxAttachCommandDoesNotPrefixMatchSiblingSessionRealTmux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tmux requires Unix")
	}
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	require := require.New(t)
	ctx := t.Context()

	sockDir, err := os.MkdirTemp("", "ftmux-*")
	require.NoError(err)
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	socket := "forge-attach-exact"
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", sockDir)
	tmuxBase := []string{tmuxPath, "-L", socket, "-f", "/dev/null"}
	t.Cleanup(func() {
		_ = exec.CommandContext(context.WithoutCancel(ctx), tmuxBase[0], append(slices.Clone(tmuxBase[1:]), "kill-server")...).Run()
	})

	out, err := exec.CommandContext(ctx, tmuxBase[0], append(slices.Clone(tmuxBase[1:]), "new-session", "-d", "-s", "forge-ws-agent", "sleep 60")...).CombinedOutput()
	require.NoError(err, string(out))

	// Attaching to the missing base session "forge-ws" must fail rather than
	// prefix-matching the surviving sibling session "forge-ws-agent".
	attachArgs := tmuxAttachCommand(tmuxBase, "forge-ws")
	attachCmd := exec.CommandContext(ctx, attachArgs[0], attachArgs[1:]...)
	ptmx, err := pty.Start(attachCmd)
	require.NoError(err)
	t.Cleanup(func() { _ = ptmx.Close() })
	var output bytes.Buffer
	_, _ = output.ReadFrom(ptmx)
	err = attachCmd.Wait()
	require.Error(err, "attach-session for missing base session must not prefix-match forge-ws-agent")
	assert.Contains(t, output.String(), "can't find session")
}

func TestHandlerAttachesPtyOwnerTerminal(t *testing.T) {
	require := require.New(t)

	d := openTestDB(t)
	mgr := workspacetest.NewManager(t, d, t.TempDir())
	ownerRoot := t.TempDir()
	mgr.SetPtyOwnerClient(&ptyowner.Client{Root: ownerRoot})
	ws := &workspace.Workspace{
		ID:              "ws-owner",
		PlatformHost:    "github.com",
		RepoOwner:       "acme",
		RepoName:        "widget",
		ItemType:        db.WorkspaceItemTypePullRequest,
		ItemNumber:      42,
		GitHeadRef:      "feature/thing",
		WorkspaceBranch: "feature/thing",
		WorktreePath:    t.TempDir(),
		TmuxSession:     "kenn-forge-owner-test",
		TerminalBackend: workspace.TerminalBackendPtyOwner,
		Status:          "ready",
	}
	require.NoError(d.InsertWorkspace(t.Context(), ws))

	ctx := t.Context()
	ownerDone := make(chan error, 1)
	go func() {
		ownerDone <- ptyowner.RunOwner(ctx, ptyowner.Options{
			Root:    ownerRoot,
			Session: ws.TmuxSession,
			Cwd:     ws.WorktreePath,
			Command: []string{"sh", "-c", "printf ready; exec sh"},
		})
	}()
	require.Eventually(func() bool {
		return (&ptyowner.Client{Root: ownerRoot}).Ping(
			t.Context(), ws.TmuxSession,
		) == nil
	}, 2*time.Second, 20*time.Millisecond)
	t.Cleanup(func() {
		_ = (&ptyowner.Client{Root: ownerRoot}).Stop(
			context.WithoutCancel(t.Context()), ws.TmuxSession,
		)
		select {
		case <-ownerDone:
		case <-time.After(2 * time.Second):
		}
	})

	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/workspaces/{id}/terminal", &Handler{
		Workspaces: mgr,
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	terminalURL := "ws" + strings.TrimPrefix(server.URL, "http") +
		"/api/v1/workspaces/" + ws.ID + "/terminal"
	conn, resp, err := websocket.Dial(
		t.Context(), terminalURL,
		&websocket.DialOptions{
			CompressionMode: websocket.CompressionContextTakeover,
		},
	)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	defer conn.Close(websocket.StatusNormalClosure, "done")
	require.Contains(
		resp.Header.Get("Sec-WebSocket-Extensions"),
		"permessage-deflate",
	)

	require.Contains(readWebSocketUntil(t, conn, "ready"), "ready")
	second, secondResp, err := websocket.Dial(t.Context(), terminalURL, nil)
	if err != nil && secondResp != nil && secondResp.Body != nil {
		_ = secondResp.Body.Close()
	}
	require.NoError(err)
	defer second.Close(websocket.StatusNormalClosure, "done")
	require.Contains(readWebSocketUntil(t, second, "ready"), "ready")
	require.NoError(conn.Write(
		t.Context(), websocket.MessageText,
		[]byte(terminalwebsocket.HeartbeatMessage),
	))
	heartbeatCtx, cancelHeartbeat := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancelHeartbeat()
	for {
		typ, data, err := conn.Read(heartbeatCtx)
		require.NoError(err)
		if typ == websocket.MessageText {
			require.JSONEq(terminalwebsocket.HeartbeatMessage, string(data))
			break
		}
	}
	require.NoError(conn.Write(
		t.Context(), websocket.MessageText,
		[]byte(`{"type":"claim_resize","cols":101,"rows":33}`),
	))
	require.NoError(conn.Write(
		t.Context(), websocket.MessageBinary,
		[]byte("printf 'got:hello size:'; stty size\n"),
	))
	require.Contains(readWebSocketUntil(t, conn, "got:hello size:33 101"), "got:hello size:33 101")
	require.Contains(readWebSocketUntil(t, second, "got:hello size:33 101"), "got:hello size:33 101")
	require.NoError(conn.Close(websocket.StatusNormalClosure, "phone detached"))
	require.NoError(second.Write(t.Context(), websocket.MessageBinary,
		[]byte("printf 'after:%s\\n' first-close\n")))
	require.Contains(readWebSocketUntil(t, second, "after:first-close"), "after:first-close")
}

func TestBridgePtyOwnerAttachmentLogsUnexpectedDisconnects(t *testing.T) { //nolint:paralleltest // swaps slog.Default to capture logs
	for _, tt := range []struct {
		name       string
		disconnect func(*websocket.Conn)
		want       string // empty when nothing may be logged
	}{
		{
			name:       "client closed",
			disconnect: func(conn *websocket.Conn) { _ = conn.Close(websocket.StatusNormalClosure, "") },
		},
		{
			name:       "client vanished",
			disconnect: func(conn *websocket.Conn) { _ = conn.CloseNow() },
			want:       `level=WARN msg="workspace terminal disconnected" workspace_id=ws-1 terminal_backend=ptyowner err="read from client: `,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			bridged := make(chan struct{})
			accepted := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(bridged)
				conn, err := terminalwebsocket.Accept(w, r)
				if err != nil {
					return
				}
				close(accepted)
				bridgePtyOwnerAttachment(r.Context(), conn, "ws-1", &ptyowner.Attachment{
					Output: make(chan []byte), Done: make(chan struct{}),
				}, func() {})
			}))
			t.Cleanup(server.Close)
			conn, resp, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if resp != nil && resp.Body != nil {
				t.Cleanup(func() { _ = resp.Body.Close() })
			}
			require.NoError(t, err)

			// Dial can return before Accept has stopped the HTTP server's read.
			// Close only after the WebSocket owns the socket, so this tests its
			// disconnect error instead of HTTP request cancellation during upgrade.
			<-accepted
			tt.disconnect(conn)
			<-bridged

			if tt.want == "" {
				assert.Empty(t, logs.String())
				return
			}
			assert.Equal(t, 1, strings.Count(logs.String(), "\n"), logs.String())
			assert.Contains(t, logs.String(), tt.want)
		})
	}
}

func TestHandleControlAppliesResizeClaim(t *testing.T) {
	ptmx, tty, err := pty.Open()
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = ptmx.Close()
		_ = tty.Close()
	})

	handleControl(ptmx, &controlMsg{
		Type:        "claim_resize",
		Cols:        103,
		Rows:        35,
		PixelWidth:  824,
		PixelHeight: 560,
	})

	size, err := pty.GetsizeFull(ptmx)
	require.NoError(t, err)
	require.Equal(t, &pty.Winsize{
		Cols: 103,
		Rows: 35,
		X:    824,
		Y:    560,
	}, size)
}

func TestWSToPTYAnswersHeartbeat(t *testing.T) {
	require := require.New(t)
	ptmx, tty, err := pty.Open()
	require.NoError(err)
	t.Cleanup(func() {
		_ = ptmx.Close()
		_ = tty.Close()
	})

	handlerDone := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, acceptErr := terminalwebsocket.Accept(w, r)
		if acceptErr != nil {
			handlerDone <- acceptErr
			return
		}
		defer conn.CloseNow()
		wsToPTY(r.Context(), ptmx, conn)
		handlerDone <- nil
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(
		ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil,
	)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	require.NoError(conn.Write(
		ctx, websocket.MessageText,
		[]byte(terminalwebsocket.HeartbeatMessage),
	))
	typ, data, err := conn.Read(ctx)
	require.NoError(err)
	require.Equal(websocket.MessageText, typ)
	require.JSONEq(terminalwebsocket.HeartbeatMessage, string(data))
	require.NoError(conn.Close(websocket.StatusNormalClosure, "done"))
	require.NoError(<-handlerDone)
}

func TestProcessExitCode(t *testing.T) {
	assert := assert.New(t)
	assert.Equal(0, processExitCode(nil))
	assert.Equal(-1, processExitCode(errors.New("wait failed")))
}

func TestParseGeometryPreservesResizeAuthority(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		cols, rows  int
	}{
		{name: "inactive attachment"},
		{name: "invalid dimensions", query: "?cols=bad&rows=0"},
		{name: "visible attachment", query: "?cols=91&rows=27", cols: 91, rows: 27},
		{name: "partial dimensions", query: "?cols=91", cols: 91},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+tc.query, nil)
			geometry := parseGeometry(req)
			assert := assert.New(t)
			assert.Equal(tc.cols, geometry.Cols)
			assert.Equal(tc.rows, geometry.Rows)
		})
	}
}

func readWebSocketUntil(
	t *testing.T,
	conn *websocket.Conn,
	needle string,
) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Second)
	defer cancel()
	var builder strings.Builder
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			require.New(t).Failf(
				"read websocket",
				"waiting for %q: %v; got %q",
				needle, err, builder.String(),
			)
		}
		if typ != websocket.MessageBinary {
			continue
		}
		builder.Write(data)
		if strings.Contains(builder.String(), needle) {
			return builder.String()
		}
	}
}

func TestHandlerDesktopCanAttachWhilePhoneOwnsWorkspace(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	mgr := workspacetest.NewManager(t, d, t.TempDir())
	ws := &workspace.Workspace{
		ID: "shared-workspace", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42,
		GitHeadRef: "feature/test", WorktreePath: t.TempDir(),
		TmuxSession: "forge-shared-workspace", Status: "ready", TerminalBackend: workspace.TerminalBackendTmux,
	}
	require.NoError(d.InsertWorkspace(t.Context(), ws))
	handler := &Handler{Workspaces: mgr}
	// The phone already owns a claim. Exercise desktop admission without
	// needing a websocket or subprocess; rejection precedes both backend paths.
	releasePhone, err := handler.claimTerminalSlot(ws.ID, false)
	require.NoError(err)
	defer releasePhone()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/ws/v1/workspaces/"+ws.ID+"/terminal", nil)
	request.SetPathValue("id", ws.ID)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	require.Equal(http.StatusUpgradeRequired, recorder.Code,
		"desktop must reach websocket upgrade while phone remains attached: %s", recorder.Body.String())
	require.Contains(recorder.Body.String(), `Connection header "" does not contain Upgrade`)
	require.Equal(1, handler.active[ws.ID].attachments, "the rejected handshake releases only its own claim")
}
