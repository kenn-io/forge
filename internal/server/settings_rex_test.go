package server

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kwt/rex"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/workspace"
)

type rexTestServer struct {
	*Server
	t        *testing.T
	database *db.DB
}

func newRexTestServer(t *testing.T) rexTestServer {
	t.Helper()
	return newRexTestServerWithConfig(t, serverfake.DefaultTestConfigContent)
}

func newRexTestServerWithConfig(t *testing.T, configContent string) rexTestServer {
	t.Helper()
	srv, database, _, _ := setupTestServerWithConfigContentAndOptions(
		t, configContent, &serverfake.MockGH{},
		ServerOptions{
			HostCheckAllowLoopbackAnyPort:      true,
			WorktreeDir:                        t.TempDir(),
			DisableWorkspaceBackgroundMonitors: true,
		},
	)
	return rexTestServer{Server: srv, t: t, database: database}
}

// call sends one API request and decodes the JSON response into out.
func (s rexTestServer) call(method, path string, body, out any) int {
	s.t.Helper()
	var payload bytes.Buffer
	if body != nil {
		require.NoError(s.t, json.MarshalWrite(&payload, body))
	}
	req := httptest.NewRequestWithContext(s.t.Context(), method, "http://127.0.0.1:8080/api/v1"+path, &payload)
	req.RemoteAddr = "127.0.0.1:12345"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if out != nil && rec.Body.Len() > 0 {
		require.NoError(s.t, json.Unmarshal(rec.Body.Bytes(), out), rec.Body.String())
	}
	return rec.Code
}

func (s rexTestServer) terminalSettings(backend, rexEndpoint string) map[string]any {
	var current struct {
		Terminal map[string]any `json:"terminal"`
	}
	require.Equal(s.t, http.StatusOK, s.call(http.MethodGet, "/settings", nil, &current))
	current.Terminal["backend"] = backend
	current.Terminal["rex_endpoint"] = rexEndpoint
	return map[string]any{"terminal": current.Terminal}
}

func (s rexTestServer) seedRexWorkspace(id string, number int) *db.Workspace {
	ws := &db.Workspace{
		ID: id, Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: number, GitHeadRef: "feature/rex",
		WorktreePath: s.t.TempDir(), TmuxSession: "forge-" + id,
		TerminalBackend: workspace.TerminalBackendRex, Status: "ready", ExternalWorktree: true,
	}
	require.NoError(s.t, s.database.InsertWorkspace(s.t.Context(), ws))
	return ws
}

type rexProblem struct {
	Code    string `json:"code"`
	Detail  string `json:"detail"`
	Details struct {
		Reason string `json:"reason"`
	} `json:"details"`
}

func TestRexStatusEndpointChecksASocketBeforeItIsSaved(t *testing.T) {
	srv := newRexTestServer(t)
	offline := filepath.Join(t.TempDir(), "rex.sock")

	var status struct {
		State    string `json:"state"`
		Endpoint string `json:"endpoint"`
		Detail   string `json:"detail"`
	}
	code := srv.call(http.MethodGet, "/settings/terminal/rex?endpoint="+offline, nil, &status)

	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "unreachable", status.State)
	assert.Equal(t, "unix://"+offline, status.Endpoint)
	assert.Contains(t, status.Detail, "cannot reach the Rex server")
}

func TestTerminalSettingsSelectBuiltInPTY(t *testing.T) {
	srv := newRexTestServer(t)
	update := srv.terminalSettings("pty_owner", "")
	require.Equal(t, http.StatusOK, srv.call(http.MethodPut, "/settings", update, nil))
	assert.Equal(t, workspace.TerminalBackendPtyOwner, srv.workspaces.PreferredTerminalBackend())
	saved, err := config.Load(srv.cfgPath)
	require.NoError(t, err)
	assert.Equal(t, config.TerminalBackendPtyOwner, saved.TerminalBackend())
}

func TestSwitchingToUnusableRexIsRefusedAndChangesNothing(t *testing.T) {
	srv := newRexTestServer(t)
	offline := filepath.Join(t.TempDir(), "rex.sock")

	var problem rexProblem
	code := srv.call(http.MethodPut, "/settings", srv.terminalSettings("rex", offline), &problem)

	require.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, "rexUnavailable", problem.Code)
	assert.Equal(t, "unreachable", problem.Details.Reason)
	assert.Contains(t, problem.Detail, "cannot reach the Rex server at unix://"+offline)
	assert.Equal(t, workspace.TerminalBackendTmux, srv.workspaces.PreferredTerminalBackend())
	saved, err := config.Load(srv.cfgPath)
	require.NoError(t, err)
	assert.Equal(t, config.TerminalBackendTmux, saved.TerminalBackend())
}

func TestTerminalSettingsUpdateWithoutBackendKeepsRexHostOnRex(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "rex.sock")
	srv := newRexTestServerWithConfig(t, serverfake.DefaultTestConfigContent+
		"\n[terminal]\nbackend = \"rex\"\nrex_endpoint = \""+socket+"\"\n")
	// An older client saves a font size and knows nothing about multiplexers.
	update := srv.terminalSettings("", "")
	terminal := update["terminal"].(map[string]any)
	delete(terminal, "backend")
	delete(terminal, "rex_endpoint")
	terminal["font_size"] = 17

	require.Equal(t, http.StatusOK, srv.call(http.MethodPut, "/settings", update, nil))

	saved, err := config.Load(srv.cfgPath)
	require.NoError(t, err)
	assert.Equal(t, 17, saved.Terminal.FontSize)
	assert.Equal(t, config.TerminalBackendRex, saved.TerminalBackend())
	assert.Equal(t, "unix://"+socket, saved.TerminalRexEndpoint())
	assert.Equal(t, workspace.TerminalBackendRex, srv.workspaces.PreferredTerminalBackend())
}

func TestRexWorkspaceLaunchReportsUnavailableRex(t *testing.T) {
	srv := newRexTestServer(t)
	// The host was switched to Rex, then its server went away.
	srv.workspaces.SetTerminalConfig(config.TerminalBackendRex, filepath.Join(t.TempDir(), "rex.sock"))
	ws := srv.seedRexWorkspace("ws-rex-offline", 100)

	var problem rexProblem
	code := srv.call(http.MethodPost, "/workspaces/"+ws.ID+"/runtime/sessions",
		map[string]any{"target_key": "plain_shell"}, &problem)

	require.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, "rexUnavailable", problem.Code)
	assert.Equal(t, "unreachable", problem.Details.Reason)
}

func TestLiveRexWorkspaceTerminalsOverHTTP(t *testing.T) {
	socket := os.Getenv("KENN_FORGE_LIVE_REX_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Rex server sharing the test filesystem")
	}
	ctx := t.Context()
	srv := newRexTestServer(t)
	endpoint := "unix://" + socket

	// Switching applies to the running server without a restart.
	require.Equal(t, http.StatusOK, srv.call(http.MethodPut, "/settings", srv.terminalSettings("rex", socket), nil))
	require.Equal(t, workspace.TerminalBackendRex, srv.workspaces.PreferredTerminalBackend())
	var settings struct {
		Terminal struct {
			Backend     string `json:"backend"`
			RexEndpoint string `json:"rex_endpoint"`
		} `json:"terminal"`
	}
	require.Equal(t, http.StatusOK, srv.call(http.MethodGet, "/settings", nil, &settings))
	assert.Equal(t, "rex", settings.Terminal.Backend)
	assert.Equal(t, endpoint, settings.Terminal.RexEndpoint)

	ws := srv.seedRexWorkspace("ws-rex-live", 99)
	var launched struct {
		Key string `json:"key"`
	}
	require.Equal(t, http.StatusOK, srv.call(http.MethodPost, "/workspaces/"+ws.ID+"/runtime/sessions",
		map[string]any{"target_key": "plain_shell"}, &launched))
	require.NotEmpty(t, launched.Key)

	var detail struct {
		TerminalBackend string `json:"terminal_backend"`
		RexSessionID    string `json:"rex_session_id"`
		RexSessionLabel string `json:"rex_session_label"`
	}
	require.Equal(t, http.StatusOK, srv.call(http.MethodGet, "/workspaces/"+ws.ID, nil, &detail))
	assert.Equal(t, "rex", detail.TerminalBackend)
	assert.Equal(t, "forge · acme/widget #99", detail.RexSessionLabel)
	require.NotEmpty(t, detail.RexSessionID)

	// The attach spec names the shell tab's own terminal in the workspace session.
	var spec struct {
		Kind         string   `json:"kind"`
		RexEndpoint  string   `json:"rex_endpoint"`
		RexSessionID string   `json:"rex_session_id"`
		RexBlockID   string   `json:"rex_block_id"`
		Command      []string `json:"command"`
	}
	require.Equal(t, http.StatusOK, srv.call(http.MethodGet,
		"/workspaces/"+ws.ID+"/runtime/sessions/"+launched.Key+"/attach-spec", nil, &spec))
	assert.Equal(t, "rex", spec.Kind)
	assert.Equal(t, endpoint, spec.RexEndpoint)
	assert.Equal(t, detail.RexSessionID, spec.RexSessionID)
	assert.Equal(t, []string{"env", "REX_SERVER=" + endpoint, "kwt", "rex", "attach", spec.RexBlockID}, spec.Command)

	control, err := rex.Dial(ctx, endpoint)
	require.NoError(t, err)
	defer control.Close()
	tab, err := control.Terminal(ctx, spec.RexBlockID)
	require.NoError(t, err)
	assert.Equal(t, detail.RexSessionID, tab.SessionID)
	assert.Equal(t, "Shell", tab.WindowLabel)
	assert.Equal(t, ws.WorktreePath, tab.Cwd)

	// Deleting the workspace ends its whole Rex session, shell tab included.
	require.Equal(t, http.StatusNoContent, srv.call(http.MethodDelete, "/workspaces/"+ws.ID+"?force=true", nil, nil))
	err = control.Call(ctx, "session.attach", map[string]string{"session_id": detail.RexSessionID}, nil)
	assert.True(t, rex.IsCode(err, "session_not_found"), "%v", err)
}
