package workspacetest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/ptysize"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

const workspaceRuntimeHelperMarker = "kenn-forge-workspace-runtime-helper"

var rustPtyManagerBuild struct {
	once sync.Once
	path string
	out  []byte
	err  error
}

func TestWorkspaceCreatesRustPtyManagerSessionE2E(t *testing.T) { //nolint:paralleltest // t.Setenv writes TMPDIR through setLongUnixTempDirForTest
	requirePTYAvailable(t)

	require := require.New(t)
	assert := assert.New(t)

	managerPath := buildRustPtyManagerForTest(t)
	ptyOwnerDir := longRustPtyOwnerDirForTest(t)
	setLongUnixTempDirForTest(t)
	cfg := &config.Config{
		Tmux: config.Tmux{
			Command: []string{filepath.Join(t.TempDir(), "missing-tmux")},
		},
	}
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerDir:                        ptyOwnerDir,
		PtyOwnerManagerPath:                managerPath,
		PtyOwnerCommand:                    rustPtyManagerShellCommandForTest(),
	})
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, fixture.client)
	cleanupPtyOwnerWorkspace(t, ptyOwnerDir, ws.TmuxSession)

	stored, err := fixture.database.GetWorkspace(ctx, ws.ID)
	require.NoError(err)
	require.NotNil(stored)
	assert.Equal(workspace.TerminalBackendPtyOwner, stored.TerminalBackend)

	ts := httptest.NewServer(fixture.server)
	t.Cleanup(ts.Close)
	conn, _, err := workspaceTerminalDialWithQuery(
		ctx, ts.URL, ws.ID, "cols=120&rows=30",
	)
	require.NoError(err)
	defer conn.Close(websocket.StatusNormalClosure, "done")

	if runtime.GOOS == "windows" {
		workspaceTerminalConnWriteRead(
			t, ctx, conn, "rust-owner-one\r", "echo:rust-owner-one",
		)
	} else {
		workspaceTerminalConnWriteRead(
			t, ctx, conn, "printf 'rust-owner-%s\\n' one\r", "rust-owner-one",
		)
		require.NoError(conn.Write(
			ctx,
			websocket.MessageText,
			[]byte(`{"type":"resize","cols":133,"rows":37}`),
		))
		workspaceTerminalConnWriteRead(
			t, ctx, conn,
			"size=$(stty size); printf 'size:%s\\n' \"$size\"\r",
			"size:37 133",
		)
	}

	require.NoError(conn.Close(websocket.StatusNormalClosure, "done"))
	deleteWorkspaceForPtyOwnerTest(t, ctx, fixture, ws.ID)

	_, err = os.Stat(filepath.Join(ptyOwnerDir, ws.TmuxSession))
	assert.True(os.IsNotExist(err))
}

func TestWorkspaceRuntimeLaunchesRustPtyManagerSessionE2E(t *testing.T) { //nolint:paralleltest // t.Setenv writes TMPDIR through setLongUnixTempDirForTest
	requirePTYAvailable(t)

	require := require.New(t)
	assert := assert.New(t)

	managerPath := buildRustPtyManagerForTest(t)
	ptyOwnerDir := longRustPtyOwnerDirForTest(t)
	setLongUnixTempDirForTest(t)
	disableTmuxAgentSessions := false
	cfg := &config.Config{
		Agents: []config.Agent{{
			Key:     "helper",
			Label:   "Helper",
			Command: workspaceRuntimeHelperCommand("echo"),
		}},
		Tmux: config.Tmux{
			Command:       []string{filepath.Join(t.TempDir(), "missing-tmux")},
			AgentSessions: &disableTmuxAgentSessions,
		},
	}
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerDir:                        ptyOwnerDir,
		PtyOwnerManagerPath:                managerPath,
	})
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, fixture.client)
	cleanupPtyOwnerWorkspace(t, ptyOwnerDir, ws.TmuxSession)

	launchResp, err := fixture.client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{TargetKey: "helper"}})
	require.NoError(err)
	require.Equal(http.StatusOK, launchResp.StatusCode, string(launchResp.Body))
	require.NotNil(launchResp.JSON200)
	session := launchResp.JSON200
	cleanupPtyOwnerWorkspace(t, ptyOwnerDir, session.Key)
	assert.Equal("helper", session.TargetKey)
	assert.Equal(string(localruntime.SessionStatusRunning), session.Status)

	ts := httptest.NewServer(fixture.server)
	t.Cleanup(ts.Close)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") +
		"/ws/v1/workspaces/" + ws.ID +
		"/runtime/sessions/" + session.Key + "/terminal?cols=80&rows=24"
	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	defer conn.Close(websocket.StatusNormalClosure, "done")

	workspaceTerminalConnWriteRead(t, ctx, conn, "ping\r", "echo:ping")

	stopResp, err := fixture.client.HTTP.StopWorkspaceRuntimeSessionWithResponse(ctx, &generated.StopWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.StopWorkspaceRuntimeSessionPath{ID: ws.ID, SessionKey: session.Key}})
	require.NoError(err)
	require.Equal(http.StatusNoContent, stopResp.StatusCode)
	deleteWorkspaceForPtyOwnerTest(t, ctx, fixture, ws.ID)
}

func TestWorkspaceRuntimeResizeOwnerFollowsLatestDeliberateClientE2E(t *testing.T) { //nolint:paralleltest // t.Setenv writes TMPDIR through setLongUnixTempDirForTest
	if runtime.GOOS == "windows" {
		t.Skip("stty-based terminal size probe requires a Unix PTY")
	}
	requirePTYAvailable(t)
	require := require.New(t)

	managerPath := buildRustPtyManagerForTest(t)
	ptyOwnerDir := longRustPtyOwnerDirForTest(t)
	setLongUnixTempDirForTest(t)
	disableTmuxAgentSessions := false
	cfg := &config.Config{
		Agents: []config.Agent{{
			Key:     "shell-size",
			Label:   "Shell size",
			Command: []string{"/bin/sh"},
		}},
		Tmux: config.Tmux{
			Command:       []string{filepath.Join(t.TempDir(), "missing-tmux")},
			AgentSessions: &disableTmuxAgentSessions,
		},
	}
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerDir:                        ptyOwnerDir,
		PtyOwnerManagerPath:                managerPath,
	})
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, fixture.client)
	cleanupPtyOwnerWorkspace(t, ptyOwnerDir, ws.TmuxSession)

	launchResp, err := fixture.client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{TargetKey: "shell-size"}})
	require.NoError(err)
	require.Equal(http.StatusOK, launchResp.StatusCode, string(launchResp.Body))
	require.NotNil(launchResp.JSON200)
	session := launchResp.JSON200
	cleanupPtyOwnerWorkspace(t, ptyOwnerDir, session.Key)

	ts := httptest.NewServer(fixture.server)
	t.Cleanup(ts.Close)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") +
		"/ws/v1/workspaces/" + ws.ID +
		"/runtime/sessions/" + session.Key + "/terminal"
	first, resp, err := websocket.Dial(
		ctx, wsURL+"?cols=80&rows=24&resize_active=1", nil,
	)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	defer first.Close(websocket.StatusNormalClosure, "done")
	second, resp, err := websocket.Dial(
		ctx, wsURL+"?cols=100&rows=30&resize_active=1", nil,
	)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	defer second.Close(websocket.StatusNormalClosure, "done")

	require.NoError(second.Write(
		ctx,
		websocket.MessageText,
		[]byte(`{"type":"claim_resize","cols":100,"rows":30}`),
	))
	workspaceTerminalConnWriteRead(
		t, ctx, second,
		"size=$(stty size); printf 'second-size:%s\\n' \"$size\"\r",
		"second-size:30 100",
	)

	require.NoError(first.Write(
		ctx,
		websocket.MessageText,
		[]byte(`{"type":"resize","cols":120,"rows":40}`),
	))
	workspaceTerminalConnWriteRead(
		t, ctx, second,
		"size=$(stty size); printf 'still-second:%s\\n' \"$size\"\r",
		"still-second:30 100",
	)

	require.NoError(first.Write(
		ctx,
		websocket.MessageText,
		[]byte(`{"type":"claim_resize","cols":120,"rows":40}`),
	))
	workspaceTerminalConnWriteRead(
		t, ctx, first,
		"size=$(stty size); printf 'first-size:%s\\n' \"$size\"\r",
		"first-size:40 120",
	)

	stopResp, err := fixture.client.HTTP.StopWorkspaceRuntimeSessionWithResponse(ctx, &generated.StopWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.StopWorkspaceRuntimeSessionPath{ID: ws.ID, SessionKey: session.Key}})
	require.NoError(err)
	require.Equal(http.StatusNoContent, stopResp.StatusCode)
	deleteWorkspaceForPtyOwnerTest(t, ctx, fixture, ws.ID)
}

func TestWorkspaceRuntimeSessionTerminalWebSocketE2E(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		basePath string
	}{
		{name: "root"},
		{name: "prefixed", basePath: "/kenn-forge/"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runParallelWorkspacePTYTest(t)

			require := require.New(t)
			disableTmuxAgentSessions := false
			cfg := &config.Config{
				BasePath: test.basePath,
				Agents: []config.Agent{{
					Key:     "helper",
					Label:   "Helper",
					Command: workspaceRuntimeHelperCommand("echo"),
				}},
				Tmux: config.Tmux{AgentSessions: &disableTmuxAgentSessions},
			}
			fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
				DisableWorkspaceBackgroundMonitors: true,
				HostCheckAllowLoopbackAnyPort:      true,
				PtyOwnerInProcess:                  true,
			})
			ctx := t.Context()
			ws := createReadyWorkspace(t, ctx, fixture.client)

			launchResp, err := fixture.client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{
				TargetKey: "helper",
			}})
			require.NoError(err)
			require.Equal(http.StatusOK, launchResp.StatusCode)
			require.NotNil(launchResp.JSON200)
			session := launchResp.JSON200

			ts := httptest.NewServer(fixture.server)
			t.Cleanup(ts.Close)
			wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + strings.TrimSuffix(test.basePath, "/") +
				"/ws/v1/workspaces/" + ws.ID +
				"/runtime/sessions/" + session.Key + "/terminal"
			conn, resp, err := websocket.Dial(ctx, wsURL, nil)
			if err != nil && resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			require.NoError(err)
			defer conn.Close(websocket.StatusNormalClosure, "done")

			workspaceTerminalConnWriteRead(t, ctx, conn, "ping\n", "echo:ping")
		})
	}
}

func TestWorkspaceRuntimeSessionTerminalSkipsAltScreenReplayE2E(t *testing.T) {
	runParallelWorkspacePTYTest(t)

	require := require.New(t)
	assert := assert.New(t)
	disableTmuxAgentSessions := false
	cfg := &config.Config{Agents: []config.Agent{{
		Key:     "helper",
		Label:   "Helper",
		Command: workspaceRuntimeHelperCommand("altscreen"),
	}}, Tmux: config.Tmux{AgentSessions: &disableTmuxAgentSessions}}
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerInProcess:                  true,
	})
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, fixture.client)

	launchResp, err := fixture.client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{
		TargetKey: "helper",
	}})
	require.NoError(err)
	require.Equal(http.StatusOK, launchResp.StatusCode)
	require.NotNil(launchResp.JSON200)
	session := launchResp.JSON200

	ts := httptest.NewServer(fixture.server)
	t.Cleanup(ts.Close)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") +
		"/ws/v1/workspaces/" + ws.ID +
		"/runtime/sessions/" + session.Key + "/terminal"

	primingConn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	workspaceTerminalConnWriteRead(t, ctx, primingConn, "prime\n", "codex screen")
	require.NoError(primingConn.Close(websocket.StatusNormalClosure, "primed"))

	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	defer conn.Close(websocket.StatusNormalClosure, "done")

	type terminalRead struct {
		typ  websocket.MessageType
		data []byte
		err  error
	}
	reads := make(chan terminalRead, 1)
	readOnce := func() {
		go func() {
			typ, data, readErr := conn.Read(t.Context())
			reads <- terminalRead{typ: typ, data: data, err: readErr}
		}()
	}
	readOnce()
	select {
	case read := <-reads:
		require.NoError(read.err)
		require.Empty(
			string(read.data),
			"late attach must not replay stale alternate-screen output",
		)
	case <-time.After(100 * time.Millisecond): //nolint:kennlint // deadlinetest: shows the event does not happen; a late attach must receive no stale alternate-screen replay
	}

	require.NoError(conn.Write(
		ctx, websocket.MessageBinary, []byte("paint\n"),
	))
	var got strings.Builder
	deadline := time.After(5 * time.Second)
	for {
		select {
		case read := <-reads:
			require.NoError(read.err)
			if read.typ == websocket.MessageBinary {
				got.Write(read.data)
			}
			if strings.Contains(got.String(), "live:paint") {
				break
			}
			readOnce()
			continue
		case <-deadline:
			require.Contains(got.String(), "live:paint")
		}
		break
	}
	assert.NotContains(got.String(), "codex screen")
	require.Contains(got.String(), "live:paint")
}

func TestWorkspaceRuntimeSessionTerminalAppliesInitialSizeE2E(t *testing.T) {
	runParallelWorkspacePTYTest(t)

	require := require.New(t)
	// This intentionally goes through the generated HTTP client, the real
	// httptest server, and the terminal websocket rather than attaching to
	// localruntime directly. The helper exits quickly after printing the
	// observed PTY size, so receiving size:41:177 exercises the full path
	// that must preserve final terminal output before the exit frame wins.
	disableTmuxAgentSessions := false
	cfg := &config.Config{Agents: []config.Agent{{
		Key:     "helper",
		Label:   "Helper",
		Command: workspaceRuntimeHelperCommand("size"),
	}}, Tmux: config.Tmux{AgentSessions: &disableTmuxAgentSessions}}
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerInProcess:                  true,
	})
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, fixture.client)

	launchResp, err := fixture.client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{
		TargetKey: "helper",
	}})
	require.NoError(err)
	require.Equal(http.StatusOK, launchResp.StatusCode)
	require.NotNil(launchResp.JSON200)
	session := launchResp.JSON200

	ts := httptest.NewServer(fixture.server)
	t.Cleanup(ts.Close)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") +
		"/ws/v1/workspaces/" + ws.ID +
		"/runtime/sessions/" + session.Key +
		"/terminal?cols=177&rows=41"
	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	defer conn.Close(websocket.StatusNormalClosure, "done")

	workspaceTerminalConnWriteRead(t, ctx, conn, "size\n", "size:41:177")
}

func TestWorkspacePtyOwnerTitleMarksWorkspaceWorkingE2E(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("workspace clone fixture uses Unix-style local remotes")
	}
	runParallelWorkspacePTYTest(t)
	requirePTYAvailable(t)

	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	ptyOwnerDir := filepath.Join(dir, "pty-owner")
	cfg := &config.Config{
		Tmux:  config.Tmux{Command: []string{filepath.Join(dir, "missing-tmux")}},
		Shell: config.Shell{Command: []string{"/bin/sh"}},
	}
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerDir:                        ptyOwnerDir,
		PtyOwnerInProcess:                  true,
	})
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, fixture.client)
	cleanupPtyOwnerWorkspace(t, ptyOwnerDir, ws.TmuxSession)

	ts := httptest.NewServer(fixture.server)
	t.Cleanup(ts.Close)

	conn, _, err := workspaceTerminalDialWithQuery(ctx, ts.URL, ws.ID, "")
	require.NoError(err)
	defer conn.Close(websocket.StatusNormalClosure, "done")
	workspaceTerminalConnWriteRead(
		t, ctx, conn, "stty -echo\r"+`/bin/sh -c 'printf "%s\n" $((40+2))'`+"\r", "42",
	)
	// The spinner glyph is sent as printf octal escapes (\342\240\264
	// is "⠴") so the typed line stays pure ASCII. Raw multibyte bytes
	// written to an interactive shell are interpreted by readline as
	// meta editing commands when the host has no UTF-8 locale set,
	// scrambling the command before it runs. The session still emits
	// the real multibyte title for the pty owner to track.
	workspaceTerminalConnWriteRead(
		t, ctx, conn,
		"printf 'title-sent\\n'; "+
			"printf '\\033]0;\\342\\240\\264 t3code-b5014b03\\007'\r",
		"t3code-b5014b03",
	)

	var got *generated.WorkspaceResponse
	require.Eventually(func() bool {
		resp, err := fixture.client.HTTP.GetWorkspaceWithResponse(ctx, &generated.GetWorkspaceRequestOptions{PathParams: &generated.GetWorkspacePath{ID: ws.ID}})
		if err != nil || resp.StatusCode != http.StatusOK || resp.JSON200 == nil {
			return false
		}
		got = resp.JSON200
		return got.TmuxWorking &&
			got.TmuxActivitySource == workspaceapi.TmuxActivitySourceTitle &&
			got.TmuxPaneTitle != nil
	}, 6*time.Second, 50*time.Millisecond)
	require.NotNil(got)
	assert.True(got.TmuxWorking)
	assert.Equal(workspaceapi.TmuxActivitySourceTitle, got.TmuxActivitySource)
	require.NotNil(got.TmuxPaneTitle)
	assert.Equal("⠴ t3code-b5014b03", *got.TmuxPaneTitle)
}

func TestWorkspacePtyOwnerBypassesAvailableTmuxE2E(t *testing.T) {
	runParallelWorkspacePTYTest(t)
	if len(workspaceTestTmuxCommand) == 0 {
		t.Skip("tmux is required")
	}
	require := require.New(t)
	ctx := t.Context()
	owner := &ptyowner.Client{Root: t.TempDir()}
	cfg := &config.Config{
		Terminal: config.Terminal{Backend: config.TerminalBackendPtyOwner},
		Agents: []config.Agent{{
			Key: "helper", Label: "Helper", Command: workspaceRuntimeHelperCommand("echo"),
		}},
	}
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerDir:                        owner.Root,
		PtyOwnerInProcess:                  true,
	})
	ws := createReadyWorkspace(t, ctx, fixture.client)
	cleanupPtyOwnerWorkspace(t, owner.Root, ws.TmuxSession)
	require.NoError(owner.Ping(ctx, ws.TmuxSession))

	for _, target := range []string{string(localruntime.LaunchTargetPlainShell), "helper"} {
		resp, err := fixture.client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx,
			&generated.LaunchWorkspaceRuntimeSessionRequestOptions{
				PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID},
				Body:       &generated.LaunchWorkspaceRuntimeSessionInputBody{TargetKey: target},
			})
		require.NoError(err)
		require.Equal(http.StatusOK, resp.StatusCode, string(resp.Body))
		require.NotNil(resp.JSON200)
		cleanupPtyOwnerWorkspace(t, owner.Root, resp.JSON200.Key)
		require.NoError(owner.Ping(ctx, resp.JSON200.Key), target)
	}
}

func TestWorkspaceRuntimePlainShellUsesPtyOwnerWhenTmuxUnavailableE2E(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses /bin/sh")
	}
	runParallelWorkspacePTYTest(t)

	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	ptyOwnerDir := filepath.Join(dir, "pty-owner")
	cfg := &config.Config{
		Tmux:  config.Tmux{Command: []string{filepath.Join(dir, "missing-tmux")}},
		Shell: config.Shell{Command: []string{"/bin/sh"}},
	}
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerDir:                        ptyOwnerDir,
		PtyOwnerInProcess:                  true,
	})
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, fixture.client)

	launchResp, err := fixture.client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{
		TargetKey: string(localruntime.LaunchTargetPlainShell),
	}})
	require.NoError(err)
	require.Equal(http.StatusOK, launchResp.StatusCode, string(launchResp.Body))
	require.NotNil(launchResp.JSON200)
	session := launchResp.JSON200
	cleanupPtyOwnerWorkspace(t, ptyOwnerDir, session.Key)
	assert.Equal(string(localruntime.LaunchTargetPlainShell), session.TargetKey)
	assert.Equal(string(localruntime.SessionStatusRunning), session.Status)

	paths, err := ptyowner.NewSessionPaths(ptyOwnerDir, session.Key)
	require.NoError(err)
	_, err = os.Stat(paths.StatePath)
	require.NoError(err)

	storedTmux, err := fixture.database.ListWorkspaceRuntimeTmuxSessions(ctx, ws.ID)
	require.NoError(err)
	assert.Empty(storedTmux)

	ts := httptest.NewServer(fixture.server)
	t.Cleanup(ts.Close)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") +
		"/ws/v1/workspaces/" + ws.ID +
		"/runtime/sessions/" + session.Key + "/terminal?cols=80&rows=24"
	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	defer conn.Close(websocket.StatusNormalClosure, "done")

	workspaceTerminalConnWriteRead(
		t, ctx, conn, "printf 'pty-owner-shell\\n'\r", "pty-owner-shell",
	)
}

func TestRustPtyManagerSharesConcurrentAttachmentsE2E(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses /bin/sh")
	}
	requirePTYAvailable(t)
	runParallelWorkspacePTYTest(t)

	require := require.New(t)

	managerPath := buildRustPtyManagerForTest(t)
	ptyOwnerDir := longRustPtyOwnerDirForTest(t)
	session := "kenn-forge-rust-concurrent"
	command := []string{
		"sh", "-c",
		"printf ready; while IFS= read -r line; do echo got:$line; done",
	}
	client := ptyowner.Client{
		Root:        ptyOwnerDir,
		ManagerPath: managerPath,
		Command:     command,
	}
	require.NoError(client.Ensure(t.Context(), session, t.TempDir()))
	t.Cleanup(func() {
		_ = client.Stop(context.WithoutCancel(t.Context()), session)
	})

	first, err := client.Attach(
		t.Context(), session,
		ptysize.Geometry{Cols: 120, Rows: 30},
	)
	require.NoError(err)
	defer first.Close()
	require.Contains(
		readPtyOwnerOutputUntil(t, first.Output, "ready"),
		"ready",
	)
	require.NoError(first.Write([]byte("before-second\r")))
	require.Contains(
		readPtyOwnerOutputUntil(t, first.Output, "got:before-second"),
		"got:before-second",
	)

	second, err := client.Attach(
		t.Context(), session,
		ptysize.Geometry{Cols: 100, Rows: 20},
	)
	require.NoError(err)
	defer second.Close()
	require.Contains(
		readPtyOwnerOutputUntil(t, second.Output, "got:before-second"),
		"got:before-second",
	)
	for _, input := range []*ptyowner.Attachment{first, second} {
		marker := "from-first"
		if input == second {
			marker = "from-second"
		}
		require.NoError(input.Write([]byte(marker + "\r")))
		for _, output := range []*ptyowner.Attachment{first, second} {
			require.Contains(
				readPtyOwnerOutputUntil(t, output.Output, "got:"+marker),
				"got:"+marker,
			)
		}
	}

	first.Close()
	require.NoError(second.Write([]byte("after-close\r")))
	require.Contains(
		readPtyOwnerOutputUntil(t, second.Output, "got:after-close"),
		"got:after-close",
	)
	second.Close()
	third, err := client.Attach(
		t.Context(), session,
		ptysize.Geometry{Cols: 80, Rows: 24},
	)
	require.NoError(err)
	defer third.Close()
	require.NoError(third.Write([]byte("after-reconnect\r")))
	require.Contains(
		readPtyOwnerOutputUntil(t, third.Output, "got:after-reconnect"),
		"got:after-reconnect",
	)
}

func TestWorkspacePtyOwnerTerminalSharesConcurrentAttachmentsE2E(t *testing.T) {
	runParallelWorkspacePTYTest(t)

	require := require.New(t)

	dir := t.TempDir()
	ptyOwnerDir := filepath.Join(dir, "pty-owner")
	cfg := &config.Config{
		Tmux:  config.Tmux{Command: []string{filepath.Join(dir, "missing-tmux")}},
		Shell: config.Shell{Command: []string{"/bin/sh"}},
	}
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerDir:                        ptyOwnerDir,
		PtyOwnerInProcess:                  true,
	})
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, fixture.client)
	cleanupPtyOwnerWorkspace(t, ptyOwnerDir, ws.TmuxSession)

	ts := httptest.NewServer(fixture.server)
	t.Cleanup(ts.Close)

	first, _, err := workspaceTerminalDialWithQuery(ctx, ts.URL, ws.ID, "cols=91&rows=27")
	require.NoError(err)
	defer first.Close(websocket.StatusNormalClosure, "done")
	workspaceTerminalConnWriteRead(
		t, ctx, first, "shared_owner=phone; printf 'owner:%s\\n' \"$shared_owner\"\n", "owner:phone",
	)

	second, _, err := workspaceTerminalDialWithQuery(ctx, ts.URL, ws.ID, "")
	require.NoError(err)
	defer second.Close(websocket.StatusNormalClosure, "done")
	workspaceTerminalConnWriteRead(
		t, ctx, second, "printf 'shared:%s\\n' \"$shared_owner\"\n", "shared:phone",
	)

	workspaceTerminalConnWriteRead(
		t, ctx, second, "size=$(stty size); printf 'shared-size:%s\\n' \"$size\"\n", "shared-size:27 91",
	)
	require.NoError(second.Write(ctx, websocket.MessageText, []byte(`{"type":"claim_resize","cols":100,"rows":32}`)))
	workspaceTerminalConnWriteRead(
		t, ctx, second, "size=$(stty size); printf 'visible-size:%s\\n' \"$size\"\n", "visible-size:32 100",
	)

	require.NoError(first.Close(websocket.StatusNormalClosure, "done"))
	workspaceTerminalConnWriteRead(
		t, ctx, second, "printf 'remaining:%s\\n' \"$shared_owner\"\n", "remaining:phone",
	)
	require.NoError(second.Close(websocket.StatusNormalClosure, "done"))
	third := workspaceTerminalDialEventually(t, ctx, ts.URL, ws.ID)
	defer third.Close(websocket.StatusNormalClosure, "done")
	workspaceTerminalConnWriteRead(
		t, ctx, third, "printf 'reopened:%s\\n' \"$shared_owner\"\n", "reopened:phone",
	)
}

func TestWorkspaceRuntimeLaunchMultipleAndStopOneE2E(t *testing.T) {
	runParallelWorkspacePTYTest(t)

	require := require.New(t)
	assert := assert.New(t)
	disableTmuxAgentSessions := false
	cfg := &config.Config{Agents: []config.Agent{{
		Key:     "helper",
		Label:   "Helper",
		Command: workspaceRuntimeHelperCommand("echo"),
	}}, Tmux: config.Tmux{AgentSessions: &disableTmuxAgentSessions}}
	fixture := setupWorkspaceServerFixture(t, cfg)
	client := fixture.client
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, client)

	firstResp, err := client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{
		TargetKey: "helper",
	}})
	require.NoError(err)
	require.Equal(http.StatusOK, firstResp.StatusCode)
	require.NotNil(firstResp.JSON200)
	first := firstResp.JSON200

	secondResp, err := client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{
		TargetKey: "helper",
	}})
	require.NoError(err)
	require.Equal(http.StatusOK, secondResp.StatusCode)
	require.NotNil(secondResp.JSON200)
	second := secondResp.JSON200
	assert.NotEqual(first.Key, second.Key)
	assert.True(isRuntimeSessionKeyForWorkspace(ws.ID, first.Key))
	assert.True(isRuntimeSessionKeyForWorkspace(ws.ID, second.Key))
	assert.Equal("Helper", first.Label)
	assert.Equal("Helper 2", second.Label)
	assert.Equal(string(localruntime.SessionStatusRunning), first.Status)

	renameResp, err := client.HTTP.RenameWorkspaceRuntimeSessionWithResponse(ctx, &generated.RenameWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.RenameWorkspaceRuntimeSessionPath{ID: ws.ID, SessionKey: second.Key}, Body: &generated.RenameWorkspaceRuntimeSessionInputBody{Label: "Review helper"}})
	require.NoError(err)
	require.Equal(http.StatusOK, renameResp.StatusCode, string(renameResp.Body))
	require.NotNil(renameResp.JSON200)
	assert.Equal(second.Key, renameResp.JSON200.Key)
	assert.Equal("Review helper", renameResp.JSON200.Label)

	listResp, err := client.HTTP.GetWorkspaceRuntimeWithResponse(ctx, &generated.GetWorkspaceRuntimeRequestOptions{PathParams: &generated.GetWorkspaceRuntimePath{ID: ws.ID}})
	require.NoError(err)
	require.Equal(http.StatusOK, listResp.StatusCode)
	require.NotNil(listResp.JSON200)
	require.NotNil(listResp.JSON200.Sessions)
	require.Len(listResp.JSON200.Sessions, 2)
	assert.Equal(first.Key, listResp.JSON200.Sessions[0].Key)
	assert.Equal("Helper", listResp.JSON200.Sessions[0].Label)
	assert.Equal("Review helper", listResp.JSON200.Sessions[1].Label)

	stopResp, err := client.HTTP.StopWorkspaceRuntimeSessionWithResponse(ctx, &generated.StopWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.StopWorkspaceRuntimeSessionPath{ID: ws.ID, SessionKey: first.Key}})
	require.NoError(err)
	require.Equal(http.StatusNoContent, stopResp.StatusCode)

	afterStopResp, err := client.HTTP.GetWorkspaceRuntimeWithResponse(ctx, &generated.GetWorkspaceRuntimeRequestOptions{PathParams: &generated.GetWorkspaceRuntimePath{ID: ws.ID}})
	require.NoError(err)
	require.Equal(http.StatusOK, afterStopResp.StatusCode)
	require.NotNil(afterStopResp.JSON200)
	require.NotNil(afterStopResp.JSON200.Sessions)
	require.Len(afterStopResp.JSON200.Sessions, 1)
	assert.Equal(second.Key, afterStopResp.JSON200.Sessions[0].Key)
}

func TestWorkspaceRuntimeNaturalAgentExitRemovesSessionE2E(t *testing.T) {
	runParallelWorkspacePTYTest(t)

	require := require.New(t)
	assert := assert.New(t)
	disableTmuxAgentSessions := false
	cfg := &config.Config{Agents: []config.Agent{{
		Key:     "helper",
		Label:   "Helper",
		Command: workspaceRuntimeHelperCommand("quick-exit"),
	}}, Tmux: config.Tmux{AgentSessions: &disableTmuxAgentSessions}}
	fixture := setupWorkspaceServerFixture(t, cfg)
	client := fixture.client
	database := fixture.database
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, client)

	launchResp, err := client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{
		TargetKey: "helper",
	}})
	require.NoError(err)
	require.Equal(http.StatusOK, launchResp.StatusCode, string(launchResp.Body))
	require.NotNil(launchResp.JSON200)

	// The exit deletes the row through SQLite's single writer, which can sit
	// behind other commits for seconds on a busy race runner. A delete that
	// gave up would leave the row for good, so a longer wait still catches it.
	require.Eventually(func() bool {
		runtimeResp, runtimeErr := client.HTTP.GetWorkspaceRuntimeWithResponse(ctx, &generated.GetWorkspaceRuntimeRequestOptions{PathParams: &generated.GetWorkspaceRuntimePath{ID: ws.ID}})
		if runtimeErr != nil ||
			runtimeResp.StatusCode != http.StatusOK ||
			runtimeResp.JSON200 == nil ||
			runtimeResp.JSON200.Sessions == nil ||
			len(runtimeResp.JSON200.Sessions) != 0 {
			return false
		}
		stored, storedErr := database.ListWorkspaceRuntimeSessions(ctx, ws.ID)
		return storedErr == nil && len(stored) == 0
	}, 10*time.Second, 20*time.Millisecond)
	assert.NotEmpty(launchResp.JSON200.Key)
}

// TestWorkspaceRuntimePlainShellTerminalWebSocketE2E exercises the runtime
// session websocket path end-to-end with a custom Shell.Command. Hardened
// deployments (e.g. systemd services with SystemCallFilter=~@privileged) need
// the override so that zsh's startup setresuid is not SIGSYS'd by the parent's
// seccomp filter; this test guards both the websocket route and the
// config.Shell.Command -> manager.Options.ShellCommand wiring.
func TestWorkspaceRuntimePlainShellTerminalWebSocketE2E(t *testing.T) {
	runParallelWorkspacePTYTest(t)

	require := require.New(t)
	cfg := &config.Config{
		Shell: config.Shell{
			Command: workspaceRuntimeHelperCommand("echo"),
		},
	}
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerInProcess:                  true,
	})
	client := fixture.client
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, client)

	launchResp, err := client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{
		TargetKey: string(localruntime.LaunchTargetPlainShell),
	}})
	if launchResp != nil && (err != nil || launchResp.StatusCode != http.StatusOK) {
		t.Logf("runtime launch status=%d context=%v error=%v response=%s",
			launchResp.StatusCode, ctx.Err(), err, launchResp.Body)
	}
	require.NoError(err)
	require.Equal(http.StatusOK, launchResp.StatusCode, string(launchResp.Body))
	require.NotNil(launchResp.JSON200)
	shell := launchResp.JSON200

	ts := httptest.NewServer(fixture.server)
	t.Cleanup(ts.Close)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") +
		"/ws/v1/workspaces/" + ws.ID +
		"/runtime/sessions/" + shell.Key + "/terminal?cols=80&rows=24"
	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	defer conn.Close(websocket.StatusNormalClosure, "done")

	workspaceTerminalConnWriteRead(t, ctx, conn, "ping\n", "echo:ping")
}

// A fresh shell can launch after PTY EOF before the previous process is reaped.
func TestWorkspaceRuntimePlainShellAfterExitStartsFreshE2E(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses /bin/sh")
	}
	runParallelWorkspacePTYTest(t)
	require := require.New(t)
	assert := assert.New(t)
	cfg := &config.Config{
		Tmux: config.Tmux{
			Command: []string{filepath.Join(t.TempDir(), "missing-tmux")},
		},
		Shell: config.Shell{
			Command: workspaceRuntimeHelperCommand("pty-close-on-input-then-sleep"),
		},
	}
	ptyOwnerDir := filepath.Join(t.TempDir(), "pty-owner")
	fixture := setupWorkspaceServerFixture(t, cfg, server.ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
		HostCheckAllowLoopbackAnyPort:      true,
		PtyOwnerDir:                        ptyOwnerDir,
		PtyOwnerInProcess:                  true,
	})
	client := fixture.client
	srv := fixture.server
	ctx := t.Context()
	ws := createReadyWorkspace(t, ctx, client)

	firstLaunchResp, err := client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{
		TargetKey: string(localruntime.LaunchTargetPlainShell),
	}})
	require.NoError(err)
	require.Equal(
		http.StatusOK, firstLaunchResp.StatusCode, string(firstLaunchResp.Body),
	)
	require.NotNil(firstLaunchResp.JSON200)
	first := firstLaunchResp.JSON200
	firstCreatedAt := first.CreatedAt
	cleanupPtyOwnerWorkspace(t, ptyOwnerDir, first.Key)

	// Attach + drain to drive the helper through exit, then ensure
	// the next shell open does not reuse the session that just
	// reported an exit frame to the frontend.
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") +
		"/ws/v1/workspaces/" + ws.ID +
		"/runtime/sessions/" + first.Key + "/terminal?cols=80&rows=24"
	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(err)
	require.NoError(conn.Write(ctx, websocket.MessageBinary, []byte("exit\n")))
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		typ, data, readErr := conn.Read(readCtx)
		if readErr != nil {
			require.Failf(
				"never received exit frame",
				"read err before exit frame: %v", readErr,
			)
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg struct {
			Type string `json:"type"`
		}
		require.NoError(json.Unmarshal(data, &msg))
		require.Equal("exited", msg.Type)
		break
	}
	conn.Close(websocket.StatusNormalClosure, "done")

	// Inside the zombie window: helper still sleeping, so cmd.Wait
	// hasn't returned and watchSession hasn't run.
	secondLaunchResp, err := client.HTTP.LaunchWorkspaceRuntimeSessionWithResponse(ctx, &generated.LaunchWorkspaceRuntimeSessionRequestOptions{PathParams: &generated.LaunchWorkspaceRuntimeSessionPath{ID: ws.ID}, Body: &generated.LaunchWorkspaceRuntimeSessionInputBody{
		TargetKey: string(localruntime.LaunchTargetPlainShell),
	}})
	require.NoError(err)
	require.Equal(
		http.StatusOK, secondLaunchResp.StatusCode, string(secondLaunchResp.Body),
	)
	require.NotNil(secondLaunchResp.JSON200)
	second := secondLaunchResp.JSON200
	assert.NotEqual(
		firstCreatedAt, second.CreatedAt,
		"second shell launch must return a fresh session, not the zombie",
	)
	assert.Equal(string(localruntime.SessionStatusRunning), second.Status)
}

func readPtyOwnerOutputUntil(
	t *testing.T,
	output <-chan []byte,
	needle string,
) string {
	t.Helper()

	deadline := time.After(2 * time.Second)
	var builder strings.Builder
	for {
		select {
		case chunk, ok := <-output:
			if !ok {
				return builder.String()
			}
			builder.Write(chunk)
			if strings.Contains(builder.String(), needle) {
				return builder.String()
			}
		case <-deadline:
			require.New(t).Failf(
				"timed out waiting for output",
				"wanted %q in %q", needle, builder.String(),
			)
		}
	}
}

func isRuntimeSessionKeyForWorkspace(workspaceID string, key string) bool {
	suffix := strings.TrimPrefix(key, workspaceID+"_")
	return suffix != key &&
		len(suffix) == 16 &&
		strings.IndexFunc(suffix, func(r rune) bool {
			return !strings.ContainsRune("0123456789abcdef", r)
		}) == -1
}

func deleteWorkspaceForPtyOwnerTest(
	t *testing.T,
	ctx context.Context,
	fixture workspaceServerFixture,
	workspaceID string,
) {
	t.Helper()

	force := true
	resp, err := fixture.client.HTTP.DeleteWorkspaceWithResponse(ctx, &generated.DeleteWorkspaceRequestOptions{PathParams: &generated.DeleteWorkspacePath{ID: workspaceID}, Query: &generated.DeleteWorkspaceQuery{Force: &force}})
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

func requirePTYAvailable(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("pty unavailable in this test environment: %v", err)
	}
	_ = ptmx.Close()
	_ = tty.Close()
}

func rustPtyManagerShellCommandForTest() []string {
	if runtime.GOOS == "windows" {
		return workspaceRuntimeHelperCommand("echo")
	}
	return []string{"/bin/sh"}
}

func buildRustPtyManagerForTest(t *testing.T) string {
	t.Helper()

	cargo, err := exec.LookPath("cargo")
	if err != nil {
		t.Skip("cargo not available")
	}
	if err := procutil.Command(cargo, "--version").Run(); err != nil {
		t.Skipf("cargo not usable: %v", err)
	}
	rustPtyManagerBuild.once.Do(func() {
		root := repoRootForPtyOwnerTest(t)
		cmd := procutil.Command(cargo, "build", "-p", "kenn-forge-pty-manager")
		cmd.Dir = root
		rustPtyManagerBuild.out, rustPtyManagerBuild.err = cmd.CombinedOutput()
		rustPtyManagerBuild.path = filepath.Join(
			root, "target", "debug", "kenn-forge-pty-manager",
		)
		if runtime.GOOS == "windows" {
			rustPtyManagerBuild.path += ".exe"
		}
	})
	require.NoError(t, rustPtyManagerBuild.err, string(rustPtyManagerBuild.out))
	return rustPtyManagerBuild.path
}

func repoRootForPtyOwnerTest(t *testing.T) string {
	t.Helper()

	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(root, "Cargo.toml"))
	require.NoError(t, err)
	return root
}

func longRustPtyOwnerDirForTest(t *testing.T) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), strings.Repeat("long-owner-root-", 8))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	return dir
}

func setLongUnixTempDirForTest(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	dir := filepath.Join(t.TempDir(), strings.Repeat("long-temp-root-", 8))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	t.Setenv("TMPDIR", dir)
}

func cleanupPtyOwnerWorkspace(
	t *testing.T,
	ptyOwnerDir string,
	session string,
) {
	t.Helper()
	t.Cleanup(func() {
		_ = (&ptyowner.Client{Root: ptyOwnerDir}).Stop(
			context.WithoutCancel(t.Context()), session,
		)
	})
}

func workspaceTerminalConnWriteRead(
	t *testing.T,
	ctx context.Context,
	conn *websocket.Conn,
	input string,
	needle string,
) {
	t.Helper()

	require.NoError(t, conn.Write(
		ctx, websocket.MessageBinary, []byte(input),
	))
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var got strings.Builder
	for {
		typ, data, readErr := conn.Read(readCtx)
		if readErr != nil {
			break
		}
		if typ != websocket.MessageBinary {
			continue
		}
		got.Write(data)
		if strings.Contains(got.String(), needle) {
			return
		}
	}
	require.Contains(t, got.String(), needle)
}

func workspaceTerminalDialWithQuery(
	ctx context.Context,
	serverURL string,
	workspaceID string,
	query string,
) (*websocket.Conn, int, error) {
	wsURL := "ws" + strings.TrimPrefix(serverURL, "http") +
		"/api/v1/workspaces/" + workspaceID + "/terminal"
	if query != "" {
		wsURL += "?" + query
	}
	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	return conn, status, err
}

func workspaceTerminalDialEventually(
	t *testing.T,
	ctx context.Context,
	serverURL string,
	workspaceID string,
) *websocket.Conn {
	t.Helper()

	var conn *websocket.Conn
	require.Eventually(t, func() bool {
		var err error
		conn, _, err = workspaceTerminalDialWithQuery(
			ctx, serverURL, workspaceID, "",
		)
		if err != nil && conn != nil {
			conn.Close(websocket.StatusNormalClosure, "done")
		}
		return err == nil
	}, 2*time.Second, 20*time.Millisecond)
	return conn
}

func workspaceRuntimeHelperCommand(mode string) []string {
	return []string{
		os.Args[0],
		"-test.run=TestWorkspaceRuntimeHelperProcess",
		"--",
		workspaceRuntimeHelperMarker,
		mode,
	}
}

func TestWorkspaceRuntimeHelperProcess(t *testing.T) { //nolint:paralleltest // subprocess entry point; owns the helper process's stdio and lifetime
	args := os.Args
	sep := slices.Index(args, "--")
	if sep < 0 || len(args) <= sep+2 || args[sep+1] != workspaceRuntimeHelperMarker {
		return
	}
	switch args[sep+2] {
	case "echo":
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err == nil {
			fmt.Print("echo:" + line)
		}
		for {
			time.Sleep(time.Hour) //nolint:kennlint // sleeptest: keeps the PTY helper subprocess alive after its input closes
		}
	case "altscreen":
		reader := bufio.NewReader(os.Stdin)
		_, err := reader.ReadString('\n')
		if err != nil {
			for {
				time.Sleep(time.Hour) //nolint:kennlint // sleeptest: keeps the PTY helper subprocess alive after its input closes
			}
		}
		fmt.Print("\x1b[?1049h\x1b[Hcodex screen")
		line, err := reader.ReadString('\n')
		if err == nil {
			fmt.Print("\x1b[Hlive:" + line)
		}
		for {
			time.Sleep(time.Hour) //nolint:kennlint // sleeptest: keeps the PTY helper subprocess alive after its input closes
		}
	case "size":
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err == nil {
			rows, cols, sizeErr := pty.Getsize(os.Stdin)
			if sizeErr == nil {
				fmt.Printf("size:%d:%d:%s", rows, cols, line)
			}
		}
		return
	case "quick-exit":
		os.Exit(7)
	case "pty-close-on-input-then-sleep":
		_, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			os.Exit(2)
		}
		signal.Ignore(syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
		_ = os.Stdin.Close()
		_ = os.Stdout.Close()
		_ = os.Stderr.Close()
		time.Sleep(2 * time.Second) //nolint:kennlint // sleeptest: holds the exited shell process while a fresh shell launches after PTY EOF
		os.Exit(7)
	default:
		require.Failf(t, "unknown helper mode", "mode %q", args[sep+2])
	}
}
