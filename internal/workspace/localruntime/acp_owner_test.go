package localruntime

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/rpc"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/ptyowner"
	ptyownerruntime "go.kenn.io/forge/internal/ptyowner/runtime"
)

// ACPExitDuringCommand lets the owner report exit before its command reply.
type ACPExitDuringCommand struct {
	started chan struct{}
	release chan struct{}
}

func (o *ACPExitDuringCommand) Command(_ ACPCommand, _ *ACPCommandReply) error {
	close(o.started)
	<-o.release
	return nil
}

func (o *ACPExitDuringCommand) Watch(_ ACPWatch, reply *ACPUpdate) error {
	<-o.started
	*reply = ACPUpdate{Exited: true, ExitCode: 7}
	return nil
}

func TestACPAttachmentDrainsCommandReplyBeforeNaturalExit(t *testing.T) {
	require := require.New(t)
	owner := &ACPExitDuringCommand{started: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() { close(owner.release) })
	server := rpc.NewServer()
	require.NoError(server.RegisterName("ACP", owner))
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { _ = clientConn.Close(); _ = serverConn.Close() })
	go server.ServeConn(serverConn)
	attachment := &acpAttachment{client: rpc.NewClient(clientConn), done: make(chan struct{})}
	commandDone := make(chan error, 1)
	go func() { commandDone <- attachment.Command(ACPCommand{Type: "prompt", Text: "exit"}) }()
	watchDone := make(chan struct{})
	go func() { attachment.watch(); close(watchDone) }()
	select {
	case <-watchDone:
	case <-time.After(5 * time.Second):
		require.FailNow("attachment did not observe the agent exit")
	}
	select {
	case <-attachment.Done():
		require.FailNow("attachment closed before the accepted command's reply")
	default:
	}
	owner.release <- struct{}{}
	select {
	case err := <-commandDone:
		require.NoError(err)
	case <-time.After(5 * time.Second):
		require.FailNow("accepted command lost its reply")
	}
	select {
	case <-attachment.Done():
	case <-time.After(5 * time.Second):
		require.FailNow("attachment stayed open after the final reply")
	}
	assert.Equal(t, 7, attachment.ExitCode())
}

// exitedChat stands in for a chat whose agent exited and whose viewers have
// drained.
type exitedChat struct {
	ACPChat
	done chan struct{}
}

func (c exitedChat) Done() <-chan struct{} { return c.done }
func (exitedChat) ExitCode() int           { return 7 }
func (exitedChat) Parked() bool            { return false }

// A runtime read attaches the workspace's chats. One can land after a chat's
// session saw its agent exit but before the exit is recorded. The read must
// leave the session for the exit to be recorded; otherwise the daemon never
// sees the chat exit and serves it from its saved session forever.
func TestRestoreDuringChatExitKeepsTheExit(t *testing.T) {
	require := require.New(t)
	manager := NewManager(Options{ACPSessionsDir: t.TempDir()})
	t.Cleanup(manager.Shutdown)
	done := make(chan struct{})
	close(done)
	info := SessionInfo{
		Key: "chat", WorkspaceID: "workspace", TargetKey: "chat", Kind: LaunchTargetACP, Status: SessionStatusRunning,
	}
	s := &session{info: info, acp: exitedChat{done: done}, done: make(chan struct{})}
	manager.mu.Lock()
	manager.storeSessionLocked(info.Key, s)
	manager.mu.Unlock()

	// watchSession's first step: the session reports how it ended.
	exited := s.watch()
	err := manager.RestoreRuntimeSessions(t.Context(), []RestoredRuntimeSession{{
		WorkspaceID: info.WorkspaceID, SessionKey: info.Key, TargetKey: info.TargetKey,
		Kind: LaunchTargetACP, AttachOnly: true,
	}})
	require.ErrorIs(err, ErrACPNotRunning)
	// watchSession's next step records the exit.
	require.True(manager.removeExitedSession(exited, s), "the read took the exiting session")
	require.True(manager.Exited(info.Key))
	require.Empty(manager.ListSessions(info.WorkspaceID))
}

func TestStopDormantACPStopsChatWhoseOwnerDied(t *testing.T) {
	require := require.New(t)
	manager := newACPTestManager(t, Options{ACPSessionsDir: t.TempDir()})
	paths, err := ptyowner.NewSessionPaths(manager.acpSessionsDir, "chat")
	require.NoError(err)
	require.NoError(os.MkdirAll(paths.Dir, 0o700))
	data, err := json.Marshal(acpOwnerConfig{Info: SessionInfo{WorkspaceID: "workspace", Key: "chat"}})
	require.NoError(err)
	require.NoError(os.WriteFile(filepath.Join(paths.Dir, "config.json"), data, 0o600))
	require.NoError(os.WriteFile(manager.acpSessionPath("chat"), []byte("{}"), 0o600))
	require.NoError(os.MkdirAll(filepath.Dir(paths.Socket), 0o700))
	if paths.SocketDir != "" {
		t.Cleanup(func() { _ = os.RemoveAll(paths.SocketDir) })
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: paths.Socket, Net: "unix"})
	require.NoError(err)
	listener.SetUnlinkOnClose(false)
	require.NoError(listener.Close())

	require.NoError(manager.StopDormantACP(t.Context(), "workspace", "chat"))
	assert.NoFileExists(t, manager.acpSessionPath("chat"))
}

func TestACPAttachmentReadsFinalTranscriptUntilSubscribersDetach(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	c := launchRequestChat(t)
	_, unsubscribe := c.chat.Subscribe()
	t.Cleanup(unsubscribe)
	_, unsubscribeSecond := c.chat.Subscribe()
	t.Cleanup(unsubscribeSecond)
	require.NoError(c.chat.Command(ACPCommand{Type: "prompt", Text: "remember", ID: "final-read"}))
	before := c.awaitIdle()
	require.NotEmpty(before.Messages)
	pidText, err := os.ReadFile(filepath.Join(c.dir, "pid"))
	require.NoError(err)
	pid, err := strconv.Atoi(string(pidText))
	require.NoError(err)
	process, err := os.FindProcess(pid)
	require.NoError(err)
	defer process.Release()
	require.NoError(process.Kill())
	c.awaitState(func(state ACPState) bool { return !state.Connected })
	select {
	case <-c.chat.Done():
		require.FailNow("discovery removed the chat before final delivery")
	default:
	}
	assert.NotEmpty(c.manager.ListSessions("workspace"), "runtime polls retain the draining chat")
	unsubscribeSecond()
	data, err := c.chat.Snapshot()
	require.NoError(err)
	var state ACPState
	require.NoError(json.Unmarshal(data, &state))
	assert.False(state.Connected)
	assert.Equal(before.Messages, state.Messages)
	changes, err := decodedACPUpdates(t, c.chat, 0)
	require.NoError(err)
	assert.False(changes.Connected)
	assert.False(changes.More)
	assert.Equal(before.Messages, changes.Messages)
	data, err = c.chat.History("", 1)
	require.NoError(err)
	var history map[string]ACPHistory
	require.NoError(json.Unmarshal(data, &history))
	assert.Equal(before.Messages[len(before.Messages)-1:], history["history"].Messages)
	data, err = c.chat.Page(0, 1)
	require.NoError(err)
	require.NoError(json.Unmarshal(data, &state))
	assert.Equal(before.Messages[:1], state.Messages)
	assert.True(c.owner.HasState(c.info.Key), "the owner still serves the attached viewer")
	unsubscribe()
	require.Eventually(func() bool { return !c.owner.HasState(c.info.Key) }, 10*time.Second, 10*time.Millisecond,
		"the owner exits once its final viewer detaches")
}

func TestACPStopDuringFinalDrainRemovesSavedSession(t *testing.T) {
	require := require.New(t)
	c := launchRequestChat(t)
	_, unsubscribe := c.chat.Subscribe()
	t.Cleanup(unsubscribe)
	require.NoError(c.chat.Command(ACPCommand{Type: "prompt", Text: "remember", ID: "final-stop"}))
	c.awaitIdle()
	pidText, err := os.ReadFile(filepath.Join(c.dir, "pid"))
	require.NoError(err)
	pid, err := strconv.Atoi(string(pidText))
	require.NoError(err)
	process, err := os.FindProcess(pid)
	require.NoError(err)
	defer process.Release()
	require.NoError(process.Kill())
	c.awaitState(func(state ACPState) bool { return !state.Connected })
	paths, err := ptyowner.NewSessionPaths(c.manager.acpSessionsDir, c.info.Key)
	require.NoError(err)
	require.Eventually(func() bool { _, err := os.Stat(paths.Socket); return errors.Is(err, os.ErrNotExist) }, 5*time.Second, time.Millisecond)
	require.FileExists(c.manager.acpSessionPath(c.info.Key))
	require.NotEmpty(c.manager.ListSessions("workspace"))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.NoError(c.manager.Stop(ctx, "workspace", c.info.Key))
	require.Empty(c.manager.ListSessions("workspace"))
	require.NoFileExists(c.manager.acpSessionPath(c.info.Key))
	select {
	case <-c.chat.Done():
	default:
		require.FailNow("stop left the attachment alive")
	}
	require.Eventually(func() bool { return !c.owner.HasState(c.info.Key) }, 10*time.Second, 10*time.Millisecond)
}

func TestACPOwnerSurvivesDaemonShutdown(t *testing.T) {
	for _, backend := range []string{"ptyowner", "tmux"} {
		t.Run(backend, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
			t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
			dir := t.TempDir()
			t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", dir)
			executable, err := os.Executable()
			require.NoError(err)
			options := Options{ACPSessionsDir: filepath.Join(dir, "acp"), ACPPreferencesPath: filepath.Join(dir, "preferences.json")}
			var command []string
			var fixture *TmuxRuntimeFixture
			if backend == "tmux" {
				if privateTmuxOwner == nil {
					t.Skip("private tmux unavailable")
				}
				tmux, err := exec.LookPath("tmux")
				require.NoError(err)
				command = privateTmuxOwner.Command(t, tmux)
				fixture = NewTmuxRuntimeFixture(t, command)
			}
			options.Targets = ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, command, nil)
			options = withTestPtyOwnerRuntime(t, options)
			first := newACPTestManager(t, options, fixture)
			info, err := first.Launch(t.Context(), "workspace", dir, "chat")
			require.NoError(err)
			agent, err := first.ACP("workspace", info.Key)
			require.NoError(err)
			require.NoError(agent.Command(ACPCommand{Type: "config", ID: "model", Value: "deep"}))
			require.NoError(agent.Command(ACPCommand{Type: "prompt", Text: "permission", ID: "accepted"}))
			var state ACPState
			require.Eventually(func() bool {
				data, err := agent.Snapshot()
				return err == nil && json.Unmarshal(data, &state) == nil && len(state.Permissions) == 1
			}, 5*time.Second, 10*time.Millisecond)
			permission := state.Permissions[0]
			pidText, err := os.ReadFile(filepath.Join(dir, "pid"))
			require.NoError(err)
			pid, err := strconv.Atoi(string(pidText))
			require.NoError(err)
			process, err := os.FindProcess(pid)
			require.NoError(err)

			first.Shutdown()
			require.NoError(process.Signal(syscall.Signal(0)), "daemon shutdown must leave the agent alive")
			// The peer produces new output while no daemon is attached.
			require.NoError(os.WriteFile(filepath.Join(dir, "continue"), nil, 0o600))
			require.Eventually(func() bool { _, err := os.Stat(filepath.Join(dir, "continued")); return err == nil }, 5*time.Second, 10*time.Millisecond)
			second := newACPTestManager(t, options, fixture)
			assert.Empty(second.ListSessions("workspace"), "constructing the daemon must not attach ACP")
			require.NoError(second.RestoreRuntimeSessions(t.Context(), []RestoredRuntimeSession{{WorkspaceID: "workspace", SessionKey: info.Key, TargetKey: "chat", Kind: LaunchTargetACP, TmuxSession: info.TmuxSession, CWD: dir, CreatedAt: info.CreatedAt}}))
			reattached, err := second.ACP("workspace", info.Key)
			require.NoError(err)
			var data []byte
			require.Eventually(func() bool {
				var err error
				data, err = reattached.Snapshot()
				return err == nil && json.Unmarshal(data, &state) == nil && bytes.Contains(data, []byte("output while detached"))
			}, 5*time.Second, 10*time.Millisecond)
			assert.True(state.Busy)
			assert.Equal([]ACPPermission{permission}, state.Permissions)
			assert.Equal("deep", acpOptionValue(t, reattached, "model"))
			assert.Contains(string(data), "output while detached")
			assert.Equal("accepted", state.Messages[0].SubmissionID)
			require.NoError(reattached.Command(ACPCommand{Type: "prompt", Text: "permission", ID: "accepted"}), "retry must acknowledge the existing turn")
			require.NoError(reattached.Command(ACPCommand{Type: "permission", ID: permission.ID, OptionID: "allow"}))
			require.Eventually(func() bool {
				data, err := reattached.Snapshot()
				return err == nil && json.Unmarshal(data, &state) == nil && !state.Busy && len(state.Permissions) == 0
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(process.Signal(syscall.Signal(0)), "permission must complete in the original process")
			require.NoError(second.Stop(t.Context(), "workspace", info.Key))
			if backend == "tmux" {
				// Tmux removes the session after the owner exits following its stop reply.
				require.Eventually(func() bool {
					return errors.Is(second.requireTmuxSession(t.Context(), info.TmuxSession), ErrSessionNotFound)
				}, 5*time.Second, 10*time.Millisecond)
			}
			require.Eventually(func() bool { return process.Signal(syscall.Signal(0)) != nil }, 5*time.Second, 10*time.Millisecond, "explicit stop must stop the agent")
		})
	}
}

// The saved transcript is the conversation of record after a reload. The
// agent's history replay is dropped, and an agent that cannot load sessions
// continues the conversation in a new session instead of failing to start.
func TestACPReloadsSavedSessionOnlyAfterOwnerExit(t *testing.T) {
	for _, tc := range []struct {
		name       string
		noLoad     string
		sessions   string
		noticeText string
		park       bool
	}{
		{name: "load", sessions: "session/new\nsession/load\n"},
		{name: "idle park", sessions: "session/new\nsession/load\n", park: true},
		{name: "no load capability", noLoad: "1", sessions: "session/new\nsession/new\n", noticeText: "cannot reload its previous session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KENN_FORGE_ACP_NO_LOAD", tc.noLoad)
			testACPReloadsSavedSession(t, tc.sessions, tc.noticeText, tc.park)
		})
	}
}

// An agent that stores a session only at its first prompt cannot load one that
// never received a prompt. Such a chat holds no agent context, so it starts a
// new session instead of failing every start. A chat the agent answered still
// refuses, because a new session would silently lose that context.
func TestACPReloadOfSessionTheAgentNeverStored(t *testing.T) {
	for _, prompted := range []bool{false, true} {
		t.Run(fmt.Sprintf("prompted=%t", prompted), func(t *testing.T) {
			t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
			t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
			t.Setenv("KENN_FORGE_ACP_LOAD_NOT_FOUND", "1")
			dir := t.TempDir()
			t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", dir)
			executable, err := os.Executable()
			require.NoError(t, err)
			owner := &ptyowner.Client{Root: filepath.Join(t.TempDir(), "pty-owner"), InProcess: true, ExitGrace: testOwnerExitGrace}
			options := Options{ACPSessionsDir: filepath.Join(dir, "acp"), PtyOwnerRuntime: ptyownerruntime.New(owner, nil), Targets: ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)}
			first := newACPTestManager(t, options)
			info, err := first.Launch(t.Context(), "workspace", dir, "chat")
			require.NoError(t, err)
			agent, err := first.ACP("workspace", info.Key)
			require.NoError(t, err)
			if prompted {
				require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "remember", ID: "saved-submission"}))
				require.Eventually(t, func() bool {
					data, err := agent.Snapshot()
					var state ACPState
					return err == nil && json.Unmarshal(data, &state) == nil && !state.Busy && len(state.Messages) == 2
				}, 5*time.Second, 10*time.Millisecond)
			}
			require.True(t, first.ACPReloadable(info.Key))
			first.Shutdown()
			pidText, err := os.ReadFile(filepath.Join(dir, "pid"))
			require.NoError(t, err)
			pid, err := strconv.Atoi(string(pidText))
			require.NoError(t, err)
			process, err := os.FindProcess(pid)
			require.NoError(t, err)
			require.NoError(t, process.Kill())
			require.Eventually(t, func() bool { return !owner.HasState(info.Key) }, 10*time.Second, 10*time.Millisecond)
			if !prompted {
				// The agent gives the new session its own ID.
				saved := savedACPSession(t, first, info.Key)
				saved.SessionID = "stale-session"
				writeSavedACPSession(t, first, info.Key, saved)
			}

			second := newACPTestManager(t, options)
			err = restoreACPChat(second, info, dir)
			log, logErr := os.ReadFile(filepath.Join(dir, "sessions"))
			require.NoError(t, logErr)
			if prompted {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "Resource not found")
				assert.Equal(t, "session/new\nsession/load\n", string(log), "a chat the agent answered must not start a new session")
				assert.FileExists(t, second.acpSessionPath(info.Key))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "session/new\nsession/load\nsession/new\n", string(log))
			resumed, err := second.ACP("workspace", info.Key)
			require.NoError(t, err)
			data, err := resumed.Snapshot()
			require.NoError(t, err)
			var state ACPState
			require.NoError(t, json.Unmarshal(data, &state))
			assert.True(t, state.Connected)
			assert.Empty(t, state.Error)
			assert.Empty(t, state.Notices, "a session with no agent context loses nothing")
			assert.Equal(t, []ACPCommandInfo{{Name: "fresh", Description: "Fresh session command"}}, state.Commands, "commands the new session announces before its ID is known are current")
			// The chat works: its first prompt runs in the new session.
			require.NoError(t, resumed.Command(ACPCommand{Type: "prompt", Text: "remember", ID: "first-submission"}))
			require.Eventually(t, func() bool {
				data, err := resumed.Snapshot()
				var state ACPState
				return err == nil && json.Unmarshal(data, &state) == nil && !state.Busy && len(state.Messages) == 2
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, second.Detach("workspace", info.Key))
		})
	}
}

func testACPReloadsSavedSession(t *testing.T, sessions, noticeText string, park bool) {
	t.Helper()
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	dir := t.TempDir()
	t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", dir)
	executable, err := os.Executable()
	require.NoError(t, err)
	owner := &ptyowner.Client{Root: filepath.Join(t.TempDir(), "pty-owner"), InProcess: true, ExitGrace: testOwnerExitGrace}
	options := Options{ACPSessionsDir: filepath.Join(dir, "acp"), ParkedDir: filepath.Join(dir, "parked"), PtyOwnerRuntime: ptyownerruntime.New(owner, nil), Targets: ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)}
	first := newACPTestManager(t, options)
	info, err := first.Launch(t.Context(), "workspace", dir, "chat")
	require.NoError(t, err)
	agent, err := first.ACP("workspace", info.Key)
	require.NoError(t, err)
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "remember", ID: "saved-submission"}))
	// The owner saves the transcript when the turn ends.
	require.Eventually(t, func() bool {
		data, err := agent.Snapshot()
		var state ACPState
		return err == nil && json.Unmarshal(data, &state) == nil && !state.Busy && len(state.Messages) == 2
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, noticeText == "", first.ACPReloadable(info.Key), "only an agent that can load sessions is reloadable")
	if park {
		// A mark that cannot be written stops nothing.
		marker, err := first.parkedPath(info.Key)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Join(marker, "blocked"), 0o700))
		require.Error(t, first.Park(t.Context(), "workspace", info.Key))
		assert.Len(t, first.ListSessions("workspace"), 1, "an unmarked chat must keep running")
		require.NoError(t, os.RemoveAll(marker))
		// Idle parking stops the owner; the saved session must survive it.
		require.NoError(t, first.Park(t.Context(), "workspace", info.Key))
		acpPaths, err := ptyowner.NewSessionPaths(filepath.Join(dir, "acp"), info.Key)
		require.NoError(t, err)
		assert.NoFileExists(t, acpPaths.Socket, "an owner acknowledges a stop only once its socket is gone")
		assert.Empty(t, first.ListSessions("workspace"))
		assert.False(t, first.Exited(info.Key), "a parked session must stay restorable")
	} else {
		first.Shutdown()
		pidText, err := os.ReadFile(filepath.Join(dir, "pid"))
		require.NoError(t, err)
		pid, err := strconv.Atoi(string(pidText))
		require.NoError(t, err)
		process, err := os.FindProcess(pid)
		require.NoError(t, err)
		require.NoError(t, process.Kill())
	}
	require.Eventually(t, func() bool { return !owner.HasState(info.Key) }, 10*time.Second, 10*time.Millisecond)
	second := newACPTestManager(t, options)
	assert.Equal(t, park, second.Parked(t.Context(), "workspace", info.Key))
	require.NoError(t, second.RestoreRuntimeSessions(t.Context(), []RestoredRuntimeSession{{WorkspaceID: "workspace", SessionKey: info.Key, TargetKey: "chat", Kind: LaunchTargetACP, CWD: dir, CreatedAt: info.CreatedAt}}))
	resumed, err := second.ACP("workspace", info.Key)
	require.NoError(t, err)
	data, err := resumed.Snapshot()
	require.NoError(t, err)
	assert := assert.New(t)
	var state ACPState
	require.NoError(t, json.Unmarshal(data, &state))
	require.Len(t, state.Messages, 2, "the replay must not duplicate the saved transcript")
	assert.Equal("saved-submission", state.Messages[0].SubmissionID)
	assert.Equal("remember", state.Messages[0].Text)
	assert.Equal("Hello workspace", state.Messages[1].Text)
	assert.NotContains(string(data), "restored answer")
	// A new session in place of the saved one is a notice, not an error.
	assert.Empty(state.Error)
	if noticeText == "" {
		assert.Empty(state.Notices)
		// Commands the agent advertises during the reload are current state,
		// not replayed history.
		assert.Equal([]ACPCommandInfo{{Name: "review", Description: "Review changes"}}, state.Commands)
	} else {
		require.Len(t, state.Notices, 1)
		assert.Contains(state.Notices[0], noticeText)
	}
	log, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(t, err)
	assert.Equal(sessions, string(log))
	require.NoError(t, resumed.Command(ACPCommand{Type: "prompt", Text: "remember", ID: "saved-submission"}))
	require.NoError(t, second.Detach("workspace", info.Key))
	require.NoError(t, second.StopDormantACP(t.Context(), "workspace", info.Key))
	require.NoError(t, second.StopDormantACP(t.Context(), "workspace", info.Key), "a stopped owner's socket is gone, so stopping again finds it dead")
	require.Eventually(t, func() bool { _, err := second.ACP("workspace", info.Key); return err != nil }, time.Second, 10*time.Millisecond)
}

// This helper is used by the subprocess restart test. It exits the daemon
// process itself, leaving its tmux-owned ACP connection running.
func TestACPDaemonHelper(t *testing.T) {
	if os.Getenv("KENN_FORGE_ACP_DAEMON_FIXTURE") != "1" {
		return
	}
	var cfg struct {
		Root string
		Tmux []string
	}
	if err := json.Unmarshal([]byte(os.Getenv("KENN_FORGE_ACP_DAEMON_CONFIG")), &cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	executable, _ := os.Executable()
	manager := NewManager(Options{ACPSessionsDir: filepath.Join(cfg.Root, "acp"), ACPOwnerCommand: []string{executable, "-test.run=^TestACPOwnerHelper$", "--"}, Targets: ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, cfg.Tmux, nil)})
	info, err := manager.Launch(t.Context(), "workspace", cfg.Root, "chat")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	agent, _ := manager.ACP("workspace", info.Key)
	if err := agent.Command(ACPCommand{Type: "prompt", Text: "permission", ID: "before-exit"}); err != nil {
		os.Exit(2)
	}
	require.Eventually(t, func() bool {
		data, err := agent.Snapshot()
		var state ACPState
		return err == nil && json.Unmarshal(data, &state) == nil && len(state.Permissions) == 1
	}, 5*time.Second, 10*time.Millisecond)
	manager.Shutdown()
	data, _ := json.Marshal(info)
	if err := os.WriteFile(filepath.Join(cfg.Root, "runtime.json"), data, 0o600); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestACPReattachesAfterDaemonProcessExits(t *testing.T) {
	if privateTmuxOwner == nil {
		t.Skip("private tmux unavailable")
	}
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	t.Setenv("KENN_FORGE_ACP_OWNER_FIXTURE", "1")
	t.Setenv("KENN_FORGE_ACP_DAEMON_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	tmux, err := exec.LookPath("tmux")
	require.NoError(t, err)
	command := privateTmuxOwner.Command(t, tmux)
	dir := t.TempDir()
	t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", dir)
	cfg, err := json.Marshal(struct {
		Root string
		Tmux []string
	}{dir, command})
	require.NoError(t, err)
	t.Setenv("KENN_FORGE_ACP_DAEMON_CONFIG", string(cfg))
	options := Options{ACPSessionsDir: filepath.Join(dir, "acp")}
	// Manager cleanup stops the agent before tmux reaps its owner. Register
	// this first so the owner exits before TempDir removes files it can write.
	var ownerProcess *os.Process
	t.Cleanup(func() {
		if ownerProcess != nil {
			defer ownerProcess.Release()
			require.Eventually(t, func() bool { return ownerProcess.Signal(syscall.Signal(0)) != nil }, 10*time.Second, 10*time.Millisecond, "ACP owner must exit before TempDir cleanup")
		}
	})
	fixture := NewTmuxRuntimeFixture(t, command)
	second := newACPTestManager(t, options, fixture)
	helper := exec.CommandContext(t.Context(), executable, "-test.run=^TestACPDaemonHelper$")
	output, err := helper.CombinedOutput()
	require.NoError(t, err, string(output))
	data, err := os.ReadFile(filepath.Join(dir, "runtime.json"))
	require.NoError(t, err)
	var info SessionInfo
	require.NoError(t, json.Unmarshal(data, &info))
	ownerPID, err := exec.CommandContext(t.Context(), command[0], append(slices.Clone(command[1:]), "display-message", "-p", "-t", info.TmuxSession, "#{pane_pid}")...).Output()
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(ownerPID)))
	require.NoError(t, err)
	ownerProcess, err = os.FindProcess(pid)
	require.NoError(t, err)
	require.NoError(t, second.RestoreRuntimeSessions(t.Context(), []RestoredRuntimeSession{{WorkspaceID: info.WorkspaceID, SessionKey: info.Key, TargetKey: info.TargetKey, Kind: info.Kind, TmuxSession: info.TmuxSession, CWD: dir, CreatedAt: info.CreatedAt}}))
	agent, err := second.ACP("workspace", info.Key)
	require.NoError(t, err)
	data, err = agent.Snapshot()
	require.NoError(t, err)
	assert := assert.New(t)
	assert.Contains(string(data), "before-exit")
	assert.Contains(string(data), "Allow once")
	sessions, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(t, err)
	assert.Equal("session/new\n", string(sessions))
	assert.NotContains(string(data), "restored answer")
}

// An agent this daemon saw exit on its own is finished: a workspace open that
// lands before the stored record is forgotten must not relaunch it. (An agent
// that dies while no daemon is attached is still restored; see
// TestACPReloadsSavedSessionOnlyAfterOwnerExit.)
func TestACPDoesNotRestoreAnAgentThatExited(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	t.Setenv("KENN_FORGE_ACP_EXIT_ON_PROMPT", "7")
	dir := t.TempDir()
	executable, err := os.Executable()
	require.NoError(t, err)
	exits := make(chan SessionInfo, 1)
	owner := &ptyowner.Client{Root: filepath.Join(t.TempDir(), "pty-owner"), InProcess: true, ExitGrace: testOwnerExitGrace}
	options := Options{
		ACPSessionsDir:  filepath.Join(dir, "acp"),
		PtyOwnerRuntime: ptyownerruntime.New(owner, nil),
		Targets:         ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil),
		OnSessionExit:   func(info SessionInfo) { exits <- info },
	}
	manager := newACPTestManager(t, options)
	info, err := manager.Launch(t.Context(), "workspace", dir, "chat")
	require.NoError(t, err)
	agent, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	// Keep the attachment open until the exit-triggering command is acknowledged.
	_, unsubscribe := agent.Subscribe()
	defer unsubscribe()
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "exit"}))
	unsubscribe()
	select {
	case <-exits:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "ACP exit was not reported")
	}
	assert.Equal(t, 7, agent.ExitCode())
	assert.True(t, manager.Exited(info.Key))
	// The owner is fully gone, as when the reopen comes a moment later.
	require.Eventually(t, func() bool { return !owner.HasState(info.Key) }, 10*time.Second, 10*time.Millisecond)

	err = manager.RestoreRuntimeSessions(t.Context(), []RestoredRuntimeSession{{WorkspaceID: "workspace", SessionKey: info.Key, TargetKey: "chat", Kind: LaunchTargetACP, TmuxSession: info.TmuxSession, CWD: dir, CreatedAt: info.CreatedAt}})
	require.ErrorIs(t, err, ErrSessionUnavailable)
	_, err = manager.ACP("workspace", info.Key)
	assert.Error(t, err, "the exited chat was relaunched")
}

// exitedACPChat launches a chat whose agent exits on its first prompt while
// this manager watches, optionally under supervision. The owner is fully gone
// when it returns.
func exitedACPChat(t *testing.T, supervised bool) (*Manager, SessionInfo, ACPState, string) {
	t.Helper()
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	t.Setenv("KENN_FORGE_ACP_EXIT_ON_PROMPT", "7")
	dir := t.TempDir()
	t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", dir)
	executable, err := os.Executable()
	require.NoError(t, err)
	exits := make(chan SessionInfo, 1)
	owner := &ptyowner.Client{Root: filepath.Join(t.TempDir(), "pty-owner"), InProcess: true, ExitGrace: testOwnerExitGrace}
	manager := newACPTestManager(t, Options{
		ACPSessionsDir:  filepath.Join(dir, "acp"),
		PtyOwnerRuntime: ptyownerruntime.New(owner, nil),
		Targets:         ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil),
		OnSessionExit:   func(info SessionInfo) { exits <- info },
	})
	info, err := manager.Launch(t.Context(), "workspace", dir, "chat")
	require.NoError(t, err)
	agent, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	prompt := ACPCommand{Type: "prompt", Text: "exit", ID: "last"}
	if supervised {
		require.NoError(t, agent.Command(ACPCommand{Type: "supervise", Supervisor: "coordinator"}))
		prompt.Generation = 1
	}
	data, err := agent.Snapshot()
	require.NoError(t, err)
	var state ACPState
	require.NoError(t, json.Unmarshal(data, &state))
	// Keep the attachment open until the exit-triggering command is acknowledged.
	_, unsubscribe := agent.Subscribe()
	defer unsubscribe()
	require.NoError(t, agent.Command(prompt))
	unsubscribe()
	select {
	case <-exits:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "ACP exit was not reported")
	}
	require.Equal(t, 7, agent.ExitCode())
	require.Eventually(t, func() bool { return !owner.HasState(info.Key) }, 10*time.Second, 10*time.Millisecond)
	return manager, info, state, dir
}

// storedACPChat is the daemon's stored record of a launched chat.
func storedACPChat(info SessionInfo, dir string) RestoredRuntimeSession {
	return RestoredRuntimeSession{WorkspaceID: "workspace", SessionKey: info.Key, TargetKey: "chat", Label: "Coordinator task", Kind: LaunchTargetACP, TmuxSession: info.TmuxSession, CWD: dir, CreatedAt: info.CreatedAt}
}

func restoreACPChat(manager *Manager, info SessionInfo, dir string) error {
	return manager.RestoreRuntimeSessions(context.Background(), []RestoredRuntimeSession{storedACPChat(info, dir)})
}

// writeSavedACPSession replaces a chat's saved session with saved as a
// standalone snapshot. A journal extends only the snapshot its owner wrote,
// so the old journal must not apply on top of an edited one.
func writeSavedACPSession(t *testing.T, manager *Manager, key string, saved acpSavedSession) {
	t.Helper()
	saved.Base = ""
	data, err := json.Marshal(saved)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manager.acpSessionPath(key), data, 0o600))
}

func savedACPSession(t *testing.T, manager *Manager, key string) acpSavedSession {
	t.Helper()
	saved, err := manager.readSavedACP(key)
	require.NoError(t, err)
	return saved
}

// A supervised chat is the exception to the exited-session rule: its
// coordinator may restore it after its agent exits on its own, and it resumes
// the same native session in a new agent process.
func TestACPRestoresSupervisedChatAfterItsAgentExits(t *testing.T) {
	manager, info, before, dir := exitedACPChat(t, true)
	require.ErrorIs(t, restoreACPChat(manager, info, dir), ErrSessionUnavailable, "ordinary restoration still skips exited chats")

	require.NoError(t, manager.RestoreSupervisedACP(t.Context(), storedACPChat(info, dir)))
	agent, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	assert.False(t, manager.Exited(info.Key))
	data, err := agent.Snapshot()
	require.NoError(t, err)
	var state ACPState
	require.NoError(t, json.Unmarshal(data, &state))
	assert := assert.New(t)
	assert.NotEmpty(state.RuntimeGeneration)
	assert.NotEqual(before.RuntimeGeneration, state.RuntimeGeneration)
	require.NotNil(t, state.Supervision)
	assert.Equal("coordinator", state.Supervision.Supervisor)
	assert.Equal(uint64(1), state.Supervision.Generation)
	assert.Equal("fixture-session", savedACPSession(t, manager, info.Key).SessionID)
	// The restored chat keeps the identity in the daemon's stored record.
	sessions := manager.ListSessions("workspace")
	require.Len(t, sessions, 1)
	assert.Equal("Coordinator task", sessions[0].Label)
	assert.True(info.CreatedAt.Equal(sessions[0].CreatedAt))

	// A running owner is the chat; restoring again starts no second agent.
	require.NoError(t, manager.RestoreSupervisedACP(t.Context(), storedACPChat(info, dir)))
	again, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	assert.Same(agent.(observedACP).ACPChat, again.(observedACP).ACPChat)
	log, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(t, err)
	assert.Equal("session/new\nsession/load\n", string(log))
}

// A supervised chat never continues in a new native session: an agent that
// cannot reload it refuses to start, by any restore path, and the saved
// session stays for a later attempt.
func TestACPSupervisedChatRefusesAgentThatCannotReload(t *testing.T) {
	t.Setenv("KENN_FORGE_ACP_NO_LOAD", "1")
	manager, info, _, dir := exitedACPChat(t, true)

	err := manager.RestoreSupervisedACP(t.Context(), storedACPChat(info, dir))
	require.ErrorIs(t, err, ErrACPCannotReload)
	_, err = manager.ACP("workspace", info.Key)
	require.ErrorIs(t, err, ErrSessionNotFound)
	assert.True(t, manager.Exited(info.Key))
	saved := savedACPSession(t, manager, info.Key)
	assert.Equal(t, "fixture-session", saved.SessionID)
	require.NotNil(t, saved.State.Supervision)

	// A daemon that never saw the exit restores it the ordinary way.
	manager.Shutdown()
	second := newACPTestManager(t, Options{ACPSessionsDir: manager.acpSessionsDir, Targets: manager.LaunchTargets()})
	require.ErrorIs(t, restoreACPChat(second, info, dir), ErrACPCannotReload)
	assert.FileExists(t, second.acpSessionPath(info.Key))
	log, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(t, err)
	assert.Equal(t, "session/new\n", string(log), "no restore may start a new native session")
}

func TestACPRestoreSupervisedRefusesUnsupervisedChat(t *testing.T) {
	manager, info, _, dir := exitedACPChat(t, false)
	require.ErrorIs(t, manager.RestoreSupervisedACP(t.Context(), storedACPChat(info, dir)), ErrSessionUnavailable)
	other := storedACPChat(info, dir)
	other.WorkspaceID = "other"
	require.ErrorIs(t, manager.RestoreSupervisedACP(t.Context(), other), ErrSessionNotFound)
	_, err := manager.ACP("workspace", info.Key)
	require.ErrorIs(t, err, ErrSessionNotFound)
	assert.True(t, manager.Exited(info.Key))
	log, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(t, err)
	assert.Equal(t, "session/new\n", string(log))
}

// A start failure recorded by an earlier owner belongs to that attempt; it
// must not fail a later restore of an agent that can reload the chat.
func TestACPRestoreSupervisedIgnoresEarlierStartFailure(t *testing.T) {
	manager, info, _, dir := exitedACPChat(t, true)
	paths, err := ptyowner.NewSessionPaths(manager.acpSessionsDir, info.Key)
	require.NoError(t, err)
	startError := filepath.Join(paths.Dir, acpStartErrorFile)
	require.NoError(t, os.WriteFile(startError, []byte("cannot_reload"), 0o600))
	// The daemon reads the record while it waits for the owner's socket.
	t.Setenv("KENN_FORGE_ACP_INITIALIZE_DELAY", "300ms")

	require.NoError(t, manager.RestoreSupervisedACP(t.Context(), storedACPChat(info, dir)))
	_, err = manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	assert.NoFileExists(t, startError)
	log, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(t, err)
	assert.Equal(t, "session/new\nsession/load\n", string(log))
}

// The daemon keeps the stored record of a supervised chat whose agent exits,
// so it asks the saved session whether a coordinator supervises it.
func TestACPReportsWhetherASavedChatIsSupervised(t *testing.T) {
	for _, supervised := range []bool{true, false} {
		t.Run(fmt.Sprintf("supervised=%t", supervised), func(t *testing.T) {
			manager, info, _, _ := exitedACPChat(t, supervised)
			got, err := manager.SupervisedACP("workspace", info.Key)
			require.NoError(t, err)
			assert.Equal(t, supervised, got)

			_, err = manager.SupervisedACP("other-workspace", info.Key)
			require.ErrorIs(t, err, ErrSessionNotFound)
			_, err = manager.SupervisedACP("workspace", "unknown-chat")
			require.ErrorIs(t, err, ErrSessionNotFound)
		})
	}
}

// A taken-over chat belongs to people, though it keeps its supervision
// record. Like any person's chat, its record is not kept for a coordinator's
// restore after its agent exits.
func TestACPTakenOverChatIsNotSupervised(t *testing.T) {
	manager, info, _, dir := exitedACPChat(t, true)
	saved := savedACPSession(t, manager, info.Key)
	require.NotNil(t, saved.State.Supervision)
	saved.State.Supervision.TakenOver = true
	writeSavedACPSession(t, manager, info.Key, saved)

	supervised, err := manager.SupervisedACP("workspace", info.Key)
	require.NoError(t, err)
	assert.False(t, supervised)
	require.ErrorIs(t, manager.RestoreSupervisedACP(t.Context(), storedACPChat(info, dir)), ErrSessionUnavailable)
}

// parkedACPChat launches a chat under tmux or ptyowner and parks it, so its
// saved session waits for the next owner. dir holds the agent's session log.
func parkedACPChat(t *testing.T, useTmux bool) (*Manager, SessionInfo, string, []string) {
	t.Helper()
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	dir := t.TempDir()
	t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", dir)
	executable, err := os.Executable()
	require.NoError(t, err)
	var tmuxCommand []string
	if useTmux {
		if privateTmuxOwner == nil {
			t.Skip("private tmux unavailable")
		}
		tmux, err := exec.LookPath("tmux")
		require.NoError(t, err)
		tmuxCommand = privateTmuxOwner.Command(t, tmux)
	}
	owner := &ptyowner.Client{Root: filepath.Join(t.TempDir(), "pty-owner"), InProcess: true, ExitGrace: testOwnerExitGrace}
	manager := newACPTestManager(t, Options{
		ACPSessionsDir:  filepath.Join(dir, "acp"),
		ParkedDir:       filepath.Join(dir, "parked"),
		PtyOwnerRuntime: ptyownerruntime.New(owner, nil),
		Targets:         ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, tmuxCommand, nil),
	}, NewTmuxRuntimeFixture(t, tmuxCommand))
	info, err := manager.Launch(t.Context(), "workspace", dir, "chat")
	require.NoError(t, err)
	require.Equal(t, useTmux, info.TmuxSession != "")
	require.NoError(t, manager.Park(t.Context(), "workspace", info.Key))
	require.Eventually(t, func() bool {
		if useTmux {
			return errors.Is(manager.requireTmuxSession(t.Context(), info.TmuxSession), ErrSessionNotFound)
		}
		return !owner.HasState(info.Key)
	}, 10*time.Second, 10*time.Millisecond)
	return manager, info, dir, tmuxCommand
}

func acpSessionLog(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(t, err)
	return string(data)
}

// An owner that runs but does not listen yet, as one still starting after the
// daemon that launched it stopped waiting, is the chat: reopening attaches it
// once it listens instead of failing or starting a second agent.
func TestACPRestoreWaitsForAStartingOwner(t *testing.T) {
	for _, useTmux := range []bool{false, true} {
		t.Run(fmt.Sprintf("tmux=%t", useTmux), func(t *testing.T) {
			manager, info, dir, _ := parkedACPChat(t, useTmux)
			t.Setenv("KENN_FORGE_ACP_INITIALIZE_DELAY", "1s")
			target, err := manager.target("chat")
			require.NoError(t, err)
			launch, err := manager.acpLaunchCommand(t.Context(), target, "workspace", info.Key, dir, nil)
			require.NoError(t, err)
			if !useTmux {
				backend, err := manager.ptyOwnerRuntime.Start(t.Context(), info.Key, dir, launch.Command, nil, nil)
				require.NoError(t, err)
				backend.Close()
			}
			paths, err := ptyowner.NewSessionPaths(manager.acpSessionsDir, info.Key)
			require.NoError(t, err)
			_, err = net.Dial("unix", paths.Socket)
			require.Error(t, err, "the owner must still be starting when the chat reopens")

			require.NoError(t, restoreACPChat(manager, info, dir))
			_, err = manager.ACP("workspace", info.Key)
			require.NoError(t, err)
			assert.Equal(t, "session/new\nsession/load\n", acpSessionLog(t, dir))
		})
	}
}

// Reopening never starts a second agent beside an owner process that still
// runs: one that stays silent fails the reopen, and a replacement loads the
// saved session only once that process is gone.
func TestACPRestoreStartsNoSecondOwnerBesideARunningOne(t *testing.T) {
	for _, useTmux := range []bool{false, true} {
		t.Run(fmt.Sprintf("tmux=%t", useTmux), func(t *testing.T) {
			manager, info, dir, tmuxCommand := parkedACPChat(t, useTmux)
			// A process that never listens stands in for the owner. It exits
			// on its own once the test creates gate.
			gate := filepath.Join(t.TempDir(), "gate")
			silent := []string{"sh", "-c", `while [ ! -e "$0" ]; do sleep 0.05; done`, gate}
			if useTmux {
				output, err := exec.CommandContext(t.Context(), tmuxCommand[0], append(slices.Clone(tmuxCommand[1:]), append([]string{"new-session", "-d", "-s", info.TmuxSession}, silent...)...)...).CombinedOutput()
				require.NoError(t, err, string(output))
			} else {
				backend, err := manager.ptyOwnerRuntime.Start(t.Context(), info.Key, dir, silent, nil, nil)
				require.NoError(t, err)
				backend.Close()
			}

			// The silent process neither listens nor exits before the gate
			// opens, so this deadline only ends the wait early.
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond) //nolint:kennlint // deadlinetest: the owner stays silent for the whole wait, so the deadline decides nothing
			defer cancel()
			err := manager.RestoreRuntimeSessions(ctx, []RestoredRuntimeSession{storedACPChat(info, dir)})
			require.ErrorIs(t, err, ErrACPOwnerUnresponsive)
			_, err = manager.ACP("workspace", info.Key)
			require.ErrorIs(t, err, ErrSessionNotFound)
			assert.Equal(t, "session/new\n", acpSessionLog(t, dir), "no agent may start while the owner process runs")

			restored := make(chan error, 1)
			go func() { restored <- restoreACPChat(manager, info, dir) }()
			require.NoError(t, os.WriteFile(gate, nil, 0o600))
			require.NoError(t, <-restored)
			_, err = manager.ACP("workspace", info.Key)
			require.NoError(t, err)
			assert.Equal(t, "session/new\nsession/load\n", acpSessionLog(t, dir))
		})
	}
}

// startPtyOwnerProcess runs command in the chat's ptyowner session, standing in
// for the chat's owner process.
func startPtyOwnerProcess(t *testing.T, manager *Manager, info SessionInfo, dir string, command ...string) {
	t.Helper()
	backend, err := manager.ptyOwnerRuntime.Start(t.Context(), info.Key, dir, command, nil, nil)
	require.NoError(t, err)
	backend.Close()
}

// stalledACPOwner accepts ACP owner calls and never answers them.
type stalledACPOwner struct{ release chan struct{} }

func (o *stalledACPOwner) Snapshot(_ struct{}, _ *OldACPUpdate) error {
	<-o.release
	return errors.New("released")
}

// lateACPOwnerDelay is how long a stand-in owner waits before it listens. The
// chat dials once right away, so this delay puts the owner's first answer in
// the chat's wait for a starting owner.
const lateACPOwnerDelay = 300 * time.Millisecond

// An owner that listens but never answers is as unresponsive as one that never
// listens, whether it starts listening during the chat's wait for it or was
// listening before the chat started. The chat start ends on its own attach
// timeout, since a real start has no caller deadline, and no second agent
// starts beside the owner.
func TestACPRestoreReportsAnOwnerThatListensButNeverAnswers(t *testing.T) {
	manager, late, dir, _ := parkedACPChat(t, false)
	listening, err := manager.Launch(t.Context(), "workspace", dir, "chat")
	require.NoError(t, err)
	require.NoError(t, manager.Park(t.Context(), "workspace", listening.Key))
	require.Eventually(t, func() bool { return manager.PtyOwnerGone(t.Context(), "workspace", listening.Key) }, 10*time.Second, 10*time.Millisecond)

	gate := filepath.Join(t.TempDir(), "gate")
	t.Cleanup(func() { _ = os.WriteFile(gate, nil, 0o600) })
	owner := &stalledACPOwner{release: make(chan struct{})}
	t.Cleanup(func() { close(owner.release) })
	serve := func(info SessionInfo) {
		paths, err := ptyowner.NewSessionPaths(manager.acpSessionsDir, info.Key)
		require.NoError(t, err)
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", paths.Socket)
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		serveACPOwner(t, listener, owner)
	}
	restore := func(info SessionInfo) <-chan error {
		restored := make(chan error, 1)
		go func() {
			restored <- manager.RestoreRuntimeSessions(t.Context(), []RestoredRuntimeSession{storedACPChat(info, dir)})
		}()
		return restored
	}
	for _, info := range []SessionInfo{late, listening} {
		startPtyOwnerProcess(t, manager, info, dir, "sh", "-c", `while [ ! -e "$0" ]; do sleep 0.05; done`, gate)
	}
	serve(listening)
	// Only the restores below run on the short timeout. Neither owner ever
	// answers, so a slow machine cannot turn it into a different outcome.
	attach := acpAttachTimeout
	t.Cleanup(func() { acpAttachTimeout = attach })
	acpAttachTimeout = 5 * time.Second
	restoredListening := restore(listening)
	restoredLate := restore(late)
	time.Sleep(lateACPOwnerDelay) //nolint:kennlint // sleeptest: the late owner must start listening after the chat's first dial
	serve(late)

	// Allow scheduling overhead while requiring each start to use one attach timeout.
	watchdog := time.After(acpAttachTimeout + 10*time.Second)
	for name, restored := range map[string]<-chan error{"late": restoredLate, "listening": restoredListening} {
		select {
		case err := <-restored:
			require.ErrorIs(t, err, ErrACPOwnerUnresponsive, name)
		case <-watchdog:
			require.FailNowf(t, "chat start hung", "the %s owner's chat start did not end on its attach timeout", name)
		}
	}
	for _, info := range []SessionInfo{late, listening} {
		_, err := manager.ACP("workspace", info.Key)
		require.ErrorIs(t, err, ErrSessionNotFound)
	}
	assert.Equal(t, "session/new\nsession/new\n", acpSessionLog(t, dir), "no agent may start while the owner process runs")
}

// An owner process that writes more output than its attachment buffers and
// then exits is gone, so the chat starts a replacement that loads the saved
// session.
func TestACPRestoreReplacesANoisyOwnerOnceItExits(t *testing.T) {
	manager, info, dir, _ := parkedACPChat(t, false)
	startPtyOwnerProcess(t, manager, info, dir, "sh", "-c", `i=0; while [ $i -lt 200 ]; do echo "line $i"; sleep 0.005; i=$((i+1)); done`)

	require.NoError(t, restoreACPChat(manager, info, dir))
	_, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	assert.Equal(t, "session/new\nsession/load\n", acpSessionLog(t, dir))
}

// An owner from an older Forge version that finishes starting while the chat
// waits for it is upgraded like one that was already listening.
func TestACPRestoreUpgradesAnOlderOwnerThatFinishesStartingLate(t *testing.T) {
	manager, info, dir, _ := parkedACPChat(t, false)
	require.True(t, manager.ACPReloadable(info.Key))
	gate := filepath.Join(t.TempDir(), "gate")
	t.Cleanup(func() { _ = os.WriteFile(gate, nil, 0o600) })
	startPtyOwnerProcess(t, manager, info, dir, "sh", "-c", `while [ ! -e "$0" ]; do sleep 0.05; done`, gate)
	paths, err := ptyowner.NewSessionPaths(manager.acpSessionsDir, info.Key)
	require.NoError(t, err)

	restored := make(chan error, 1)
	go func() { restored <- restoreACPChat(manager, info, dir) }()
	time.Sleep(lateACPOwnerDelay) //nolint:kennlint // sleeptest: the owner must start listening after the chat's first dial
	// The old owner's process exits once it parks.
	old := serveOldACPOwner(t, paths.Socket, ACPOwnerProtocol-1, `{"messages":[{"role":"user","text":"remember"}],"busy":false,"connected":true}`, func() { _ = os.WriteFile(gate, nil, 0o600) })

	require.NoError(t, <-restored)
	assert.Equal(t, int32(1), old.parks.Load())
	_, err = manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	assert.Equal(t, "session/new\nsession/load\n", acpSessionLog(t, dir))
}
