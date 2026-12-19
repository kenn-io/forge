package terminal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/kwt/rex"
)

// Supply the Unix socket of a disposable Rex server on the test host.
func TestLiveRexWorkspaceReconnect(t *testing.T) {
	socket := os.Getenv("KENN_FORGE_LIVE_REX_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Rex server")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	d := openTestDB(t)
	root := t.TempDir()
	mgr := workspacetest.NewManager(t, d, root)
	mgr.SetTerminalConfig(workspace.TerminalBackendRex, socket)
	ws := &workspace.Workspace{
		ID: "shell-a", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 1, GitHeadRef: "feature", WorktreePath: "/tmp", TmuxSession: "work-a", TerminalBackend: mgr.PreferredTerminalBackend(), Status: "ready", ExternalWorktree: true,
	}
	require.NoError(t, d.InsertWorkspace(ctx, ws))
	attach := func(m *workspace.Manager, active bool) *websocket.Conn {
		mux := http.NewServeMux()
		mux.Handle("GET /api/v1/workspaces/{id}/terminal", &Handler{Workspaces: m})
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/workspaces/shell-a/terminal?cols=80&rows=24"
		if !active {
			url += "&resize_active=0"
		}
		conn, resp, err := websocket.Dial(ctx, url, nil)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.CloseNow() })
		return conn
	}
	readUntil := func(c *websocket.Conn, kind websocket.MessageType, want string) {
		var received strings.Builder
		for {
			k, b, err := c.Read(ctx)
			require.NoError(t, err)
			if k == kind {
				received.Write(b)
				if strings.Contains(received.String(), want) {
					return
				}
			}
		}
	}
	first := attach(mgr, true)
	require.NoError(t, first.Write(ctx, websocket.MessageBinary, []byte("saved=alive; printf 'first-%s\\n' ready\r")))
	readUntil(first, websocket.MessageBinary, "first-ready")
	owner, err := d.WorkspaceRexShell(ctx, ws.ID)
	require.NoError(t, err)
	require.NotNil(t, owner)
	snapshot, err := mgr.TerminalPaneSnapshot(ctx, ws, ws.TmuxSession)
	require.NoError(t, err)
	require.Contains(t, snapshot.Output, "first-ready")
	viewer := attach(mgr, false)
	c, err := rex.Dial(ctx, workspace.RexEndpoint(socket))
	require.NoError(t, err)
	defer c.Close()
	require.NoError(t, c.Call(ctx, "session.attach", map[string]string{"session_id": owner.SessionID}, nil))
	expectSize := func(cols, rows int) {
		t.Helper()
		require.Eventually(t, func() bool {
			var size struct{ Columns, Rows int }
			return c.BlockCall(ctx, owner.SessionID, owner.BlockID, "size", map[string]any{}, &size) == nil && size.Columns == cols && size.Rows == rows
		}, 5*time.Second, 50*time.Millisecond)
	}
	control := func(msg string) {
		t.Helper()
		require.NoError(t, viewer.Write(ctx, websocket.MessageText, []byte(msg)))
	}
	control(`{"type":"claim_resize","cols":95,"rows":37}`)
	control(`{"type":"resize","cols":100,"rows":40}`)
	expectSize(100, 40)
	control(`{"type":"resize_active","active":false}`)
	control(`{"type":"resize","cols":85,"rows":24}`)
	control(`{"type":"heartbeat"}`)
	readUntil(viewer, websocket.MessageText, "heartbeat")
	expectSize(100, 40)
	control(`{"type":"claim_resize","cols":95,"rows":37}`)
	control(`{"type":"resize","cols":110,"rows":45}`)
	expectSize(110, 45)
	require.NoError(t, viewer.Write(ctx, websocket.MessageBinary, []byte("printf 'cwd-%s\\n' \"$PWD\"\r")))
	readUntil(first, websocket.MessageBinary, "cwd-/tmp")
	require.NoError(t, viewer.Close(websocket.StatusNormalClosure, "detach"))
	require.NoError(t, first.Close(websocket.StatusNormalClosure, "detach"))
	// A fresh manager has no in-memory attachment or preference for new shells.
	restarted := workspacetest.NewManager(t, d, root)
	second := attach(restarted, true)
	require.NoError(t, second.Write(ctx, websocket.MessageBinary, []byte("printf 'still-%s\\n' \"$saved\"\r")))
	readUntil(second, websocket.MessageBinary, "still-alive")
	sibling, err := rex.NewWindow(ctx, workspace.RexEndpoint(socket), rex.NewWindowOptions{SessionID: owner.SessionID})
	require.NoError(t, err)
	other, err := rex.NewWindow(ctx, workspace.RexEndpoint(socket), rex.NewWindowOptions{})
	require.NoError(t, err)
	defer c.Call(ctx, "session.destroy", map[string]string{"session_id": other.SessionID}, nil)
	require.NoError(t, second.Write(ctx, websocket.MessageBinary, []byte("exit 37\r")))
	readUntil(second, websocket.MessageText, `"code":37`)
	replacement, err := restarted.RexShell(ctx, ws)
	require.NoError(t, err)
	require.NotEqual(t, owner.BlockID, replacement.BlockID)
	require.Equal(t, owner.SessionID, replacement.SessionID)
	require.NoError(t, c.Call(ctx, "session.attach", map[string]string{"session_id": sibling.SessionID}, nil))
	require.NoError(t, c.Call(ctx, "session.describe_block", map[string]string{"session_id": sibling.SessionID, "block_id": sibling.BlockID}, nil))
	_, err = restarted.Delete(ctx, ws.ID, true, nil)
	require.NoError(t, err)
	require.NoError(t, c.Call(ctx, "session.attach", map[string]string{"session_id": other.SessionID}, nil))
	require.NoError(t, c.Call(ctx, "session.describe_block", map[string]string{"session_id": other.SessionID, "block_id": other.BlockID}, nil))
	err = c.Call(ctx, "session.attach", map[string]string{"session_id": replacement.SessionID}, nil)
	require.True(t, rex.IsCode(err, "session_not_found"), "%v", err)

	// Closing the only shell may also remove its window or session.
	ws.ID, ws.TmuxSession = "shell-only", "work-only"
	require.NoError(t, d.InsertWorkspace(ctx, ws))
	only, err := mgr.RexShell(ctx, ws)
	require.NoError(t, err)
	require.NoError(t, c.Call(ctx, "session.attach", map[string]string{"session_id": only.SessionID}, nil))
	require.NoError(t, c.BlockCall(ctx, only.SessionID, only.BlockID, "write", map[string]string{"data": "exit 0\r"}, nil))
	require.Eventually(t, func() bool {
		var status struct {
			LastExit *struct{} `json:"last_exit"`
		}
		err := c.BlockCall(ctx, only.SessionID, only.BlockID, "process", map[string]any{}, &status)
		return status.LastExit != nil || rex.IsCode(err, "not_found") || rex.IsCode(err, "block_not_found") || rex.IsCode(err, "session_not_found")
	}, 5*time.Second, 50*time.Millisecond)
	next, err := mgr.RexShell(ctx, ws)
	require.NoError(t, err)
	require.NotEqual(t, only.BlockID, next.BlockID)
	require.NoError(t, c.Call(ctx, "session.attach", map[string]string{"session_id": next.SessionID}, nil))
	require.NoError(t, c.Call(ctx, "session.destroy", map[string]string{"session_id": next.SessionID}, nil))
	// Refusal after the previously recorded session disappeared is also definitive.
	// Forge never sends a label Rex refuses, so a stored overlong one stands in
	// for any refusal, such as a server at its session limit.
	relabel := func(label string) {
		_, err := d.WriteDB().ExecContext(ctx, `UPDATE forge_workspace_rex_shells SET session_label = ? WHERE workspace_id = ?`, label, ws.ID)
		require.NoError(t, err)
	}
	relabel(strings.Repeat("a", 129))
	_, err = mgr.RexShell(ctx, ws)
	require.True(t, rex.IsCode(err, "bad_request"), "%v", err)
	remaining, err := d.WorkspaceRexShell(ctx, ws.ID)
	require.NoError(t, err)
	require.NotNil(t, remaining)
	require.Empty(t, remaining.RequestKey)
	require.Equal(t, workspace.RexEndpoint(socket), remaining.Endpoint)
	// Retry uses the recorded socket even though this manager has no Rex preference.
	relabel("forge · acme/widget #1")
	repaired, err := restarted.RexShell(ctx, ws)
	require.NoError(t, err)
	require.NotEmpty(t, repaired.BlockID)
	_, err = mgr.Delete(ctx, ws.ID, false, nil)
	require.NoError(t, err)

	// A definitive refusal creates no session. Deletion must not issue the
	// refused request again, as when a server has reached its session limit.
	ws.ID = "shell-rejected"
	require.NoError(t, d.InsertWorkspace(ctx, ws))
	reserved, err := d.ReserveRexShell(ctx, ws.ID, workspace.RexEndpoint(socket), strings.Repeat("a", 129))
	require.NoError(t, err)
	require.NoError(t, d.ClearRexCreateRequest(ctx, ws.ID, reserved.RequestKey))
	_, err = mgr.RexShell(ctx, ws)
	require.True(t, rex.IsCode(err, "bad_request"), "%v", err)
	_, err = mgr.Delete(ctx, ws.ID, false, nil)
	require.NoError(t, err)
}
