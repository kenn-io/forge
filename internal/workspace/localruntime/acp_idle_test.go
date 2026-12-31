package localruntime

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/ptyowner"
)

const testACPIdleTimeout = 300 * time.Millisecond

// idleACPChat launches a chat whose owner parks it after testACPIdleTimeout
// and returns the manager, the chat, its fixture directory, and its exits.
func idleACPChat(t *testing.T) (*Manager, SessionInfo, string, chan SessionInfo) {
	t.Helper()
	dir := t.TempDir()
	executable, err := os.Executable()
	require.NoError(t, err)
	exits := make(chan SessionInfo, 4)
	manager := newACPTestManager(t, Options{
		ACPSessionsDir:   filepath.Join(dir, "acp"),
		AgentActivityDir: filepath.Join(dir, "activity"),
		ACPIdleTimeout:   testACPIdleTimeout, //nolint:kennlint // deadlinetest: idle chat expiry is the result under test; activity must postpone it
		OnSessionExit:    func(info SessionInfo) { exits <- info },
		Targets:          ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Env: acpFixtureEnv(dir, nil), Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil),
	})
	info, err := manager.Launch(t.Context(), "workspace", dir, "chat")
	require.NoError(t, err)
	return manager, info, dir, exits
}

func agentPID(t *testing.T, dir string) int {
	t.Helper()
	return fixturePID(t, dir, "pid")
}

// fixturePID reads the process ID a fixture process recorded in dir.
func fixturePID(t *testing.T, dir, name string) int {
	t.Helper()
	pidText, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	pid, err := strconv.Atoi(string(pidText))
	require.NoError(t, err)
	return pid
}

// An idle chat nobody views parks itself: the agent stops, the chat is not an
// exit, and restoring it loads the saved session with its transcript.
func TestACPOwnerParksIdleUnviewedChat(t *testing.T) {
	t.Parallel()
	manager, info, dir, exits := idleACPChat(t)
	chat, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	// Viewing the chat keeps it from parking until the test has read it.
	_, unsubscribe := chat.Subscribe()
	t.Cleanup(unsubscribe)
	require.NoError(t, chat.Command(ACPCommand{Type: "prompt", Text: "remember", ID: "kept"}))
	require.Eventually(t, func() bool { state := publishedACPState(t, chat); return !state.Busy && len(state.Messages) == 2 }, 5*time.Second, 10*time.Millisecond)
	pid := agentPID(t, dir)
	unsubscribe()

	var parked SessionInfo
	require.Eventually(t, func() bool {
		select {
		case parked = <-exits:
			return true
		default:
			return false
		}
	}, 10*time.Second, 10*time.Millisecond, "the idle chat was not parked")
	assert := assert.New(t)
	assert.Equal(SessionStatusParked, parked.Status)
	assert.False(manager.Exited(info.Key), "a parked chat must stay restorable")
	_, recorded := manager.ParkedSession(info.Key)
	assert.True(recorded, "the runtime records the chat as parked")
	assert.Empty(manager.ListSessions("workspace"))
	require.Eventually(t, func() bool { return !processAlive(pid) }, 5*time.Second, 10*time.Millisecond, "parking must stop the agent")
	reports := agentactivity.NewStore(filepath.Join(dir, "activity")).LiveReportsForWorkspace(dir, []string{info.Key})
	require.Len(t, reports, 1, "a parked chat keeps its activity report")
	assert.Equal(agentactivity.StateDone, reports[0].State)

	// Restoring waits until the parked owner's backend is gone. The restore
	// checks reloading a parked chat, not re-parking it under the short test
	// timeout while unviewed.
	manager.acpIdleTimeout = 0
	require.NoError(t, restoreACPChat(manager, info, dir))
	resumed, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	_, recorded = manager.ParkedSession(info.Key)
	assert.False(recorded, "a reloaded chat is no longer parked")
	state := publishedACPState(t, resumed)
	require.Len(t, state.Messages, 2)
	assert.Equal("kept", state.Messages[0].SubmissionID)
	assert.True(state.Connected)
	sessions, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(t, err)
	assert.Equal("session/new\nsession/load\n", string(sessions))
}

// A chat parks only once parking it loses nothing and nobody views it.
func TestACPParkIfIdleKeepsChatsInUse(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		use  func(*ACP)
	}{
		{name: "no session load", use: func(a *ACP) { a.loadSession = false }},
		{name: "running turn", use: func(a *ACP) { a.state.Busy = true }},
		{name: "queued prompt", use: func(a *ACP) { a.state.Queue = []ACPQueuedPrompt{{}} }},
		{name: "pending permission", use: func(a *ACP) { a.state.Permissions = []ACPPermission{{}} }},
		{name: "pending question", use: func(a *ACP) { a.state.Elicitations = []ACPElicitation{{}} }},
		{name: "open in a browser", use: func(a *ACP) { a.viewing() }},
		{name: "just closed in a browser", use: func(a *ACP) { a.viewedAt = now }},
		{name: "just used", use: func(a *ACP) { a.usedAt = now }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &ACP{
				state:       ACPState{Connected: true},
				loadSession: true,
				recordPath:  filepath.Join(t.TempDir(), "session.json"),
				subscribers: make(map[chan struct{}]struct{}),
			}
			tc.use(agent)
			assert.False(t, agent.parkIfIdle(now, time.Minute))
			assert.True(t, agent.state.Connected)
		})
	}
}

// An owner whose state directory was removed can never be reached again, so
// it stops its agent even while a turn waits.
func TestACPOwnerStopsWhenItsStateIsRemoved(t *testing.T) {
	t.Parallel()
	manager, info, dir, _ := idleACPChat(t)
	chat, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	_, unsubscribe := chat.Subscribe()
	defer unsubscribe()
	require.NoError(t, chat.Command(ACPCommand{Type: "prompt", Text: "permission"}))
	require.Eventually(t, func() bool { return len(publishedACPState(t, chat).Permissions) == 1 }, 5*time.Second, 10*time.Millisecond)
	pid := agentPID(t, dir)
	ownerPID := fixturePID(t, dir, "parent-pid")
	paths, err := ptyowner.NewSessionPaths(filepath.Join(dir, "acp"), info.Key)
	require.NoError(t, err)
	// Removing the state hides this session from the manager's cleanup.
	if paths.SocketDir != "" {
		t.Cleanup(func() { _ = os.RemoveAll(paths.SocketDir) })
	}
	// The owner can be saving into the directory while it is removed.
	require.Eventually(t, func() bool { return os.RemoveAll(paths.Dir) == nil }, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { return !processAlive(pid) }, 10*time.Second, 10*time.Millisecond)
	// Cleanup cannot stop an owner whose state is gone, and the owner writes
	// activity reports until it exits.
	require.Eventually(t, func() bool { return !processAlive(ownerPID) }, 10*time.Second, 10*time.Millisecond)
}

// Parking disconnects the chat under the turn lock, so a prompt that arrives
// afterwards is refused unsent rather than accepted and lost.
func TestACPParkRefusesLaterPrompts(t *testing.T) {
	record := filepath.Join(t.TempDir(), "session.json")
	agent := &ACP{state: ACPState{Connected: true}, loadSession: true, recordPath: record, subscribers: make(map[chan struct{}]struct{})}
	now := time.Now()
	agent.usedAt = now.Add(-time.Minute)
	assert.False(t, agent.parkIfIdle(now, 2*time.Minute), "a recently used chat must not park")
	require.True(t, agent.parkIfIdle(now, time.Minute))
	assert.FileExists(t, record, "parking saves the session first")
	assert.ErrorIs(t, agent.Command(ACPCommand{Type: "prompt", Text: "late", ID: "late"}), ErrACPAgentUnavailable)
}

// Attaching a daemon to a running owner resets its idle clock so startup I/O
// or a slow restore cannot park the chat mid-attach.
func TestACPBindRefreshesIdleClock(t *testing.T) {
	stale := time.Now().Add(-2 * time.Minute)
	newAgent := func() (*ACP, *acpOwnerRPC) {
		agent := &ACP{
			state:       ACPState{Connected: true},
			loadSession: true,
			recordPath:  filepath.Join(t.TempDir(), "session.json"),
			usedAt:      stale,
			subscribers: make(map[chan struct{}]struct{}),
		}
		return agent, &acpOwnerRPC{agent: agent, proxy: &acpMCPProxy{}}
	}
	agent, service := newAgent()
	require.NoError(t, service.Bind(ACPMCPBinding{}, &struct{}{}))
	assert.False(t, agent.parkIfIdle(time.Now(), time.Minute), "binding a daemon must postpone idle parking")

	rejected, rejectedService := newAgent()
	require.Error(t, rejectedService.Bind(ACPMCPBinding{URL: "not-a-url"}, &struct{}{}))
	assert.True(t, rejected.parkIfIdle(time.Now(), time.Minute), "a failed bind must not postpone idle parking")
}

// Reloading an idle chat stops its agent even while a browser views it, and
// the next start loads the same session with its transcript.
func TestACPReloadRestartsAnIdleChatOnItsSession(t *testing.T) {
	t.Parallel()
	manager, info, dir, exits := idleACPChat(t)
	chat, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	_, unsubscribe := chat.Subscribe()
	t.Cleanup(unsubscribe)
	require.NoError(t, chat.Command(ACPCommand{Type: "prompt", Text: "remember", ID: "kept"}))
	require.Eventually(t, func() bool { state := publishedACPState(t, chat); return !state.Busy && len(state.Messages) == 2 }, 5*time.Second, 10*time.Millisecond)
	pid := agentPID(t, dir)

	require.NoError(t, chat.Command(ACPCommand{Type: "reload"}))
	unsubscribe()
	select {
	case parked := <-exits:
		assert.Equal(t, SessionStatusParked, parked.Status)
		assert.True(t, parked.Reloading)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the reloaded chat did not park")
	}
	require.Eventually(t, func() bool { return !processAlive(pid) }, 5*time.Second, 10*time.Millisecond, "reloading must stop the old agent")

	manager.acpIdleTimeout = 0
	require.NoError(t, restoreACPChat(manager, info, dir))
	resumed, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	assert.NotEqual(t, pid, agentPID(t, dir))
	state := publishedACPState(t, resumed)
	require.Len(t, state.Messages, 2)
	assert.Equal(t, "kept", state.Messages[0].SubmissionID)
	sessions, err := os.ReadFile(filepath.Join(dir, "sessions"))
	require.NoError(t, err)
	assert.Equal(t, "session/new\nsession/load\n", string(sessions))
}

// A refused reload leaves the running agent and its chat alone.
func TestACPReloadRefusesAnAgentWaitingForAnAnswer(t *testing.T) {
	t.Parallel()
	manager, info, dir, _ := idleACPChat(t)
	chat, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	_, unsubscribe := chat.Subscribe()
	t.Cleanup(unsubscribe)
	require.NoError(t, chat.Command(ACPCommand{Type: "prompt", Text: "permission", ID: "asks"}))
	require.Eventually(t, func() bool { return len(publishedACPState(t, chat).Permissions) == 1 }, 5*time.Second, 10*time.Millisecond)
	pid := agentPID(t, dir)

	require.ErrorContains(t, chat.Command(ACPCommand{Type: "reload"}), errACPReloadBusy.Error())
	state := publishedACPState(t, chat)
	assert.True(t, state.Connected)
	assert.Len(t, state.Permissions, 1)
	assert.True(t, processAlive(pid))
}

func TestACPParkForReloadRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		use  func(*ACP)
		want error
	}{
		{name: "no session load", use: func(a *ACP) { a.loadSession = false }, want: ErrACPCannotReload},
		{name: "running turn", use: func(a *ACP) { a.state.Busy = true }, want: errACPReloadBusy},
		{name: "queued prompt", use: func(a *ACP) { a.state.Queue = []ACPQueuedPrompt{{}} }, want: errACPReloadBusy},
		{name: "failed save", use: func(a *ACP) { a.recordPath = filepath.Join(filepath.Dir(a.recordPath), "missing", "session.json") }, want: os.ErrNotExist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &ACP{
				state:       ACPState{Connected: true},
				loadSession: true,
				recordPath:  filepath.Join(t.TempDir(), "session.json"),
				subscribers: make(map[chan struct{}]struct{}),
			}
			tc.use(agent)
			require.ErrorIs(t, agent.parkForReload(), tc.want)
			assert.True(t, agent.state.Connected)
			assert.False(t, agent.Parked())
		})
	}
}

// Reloading a chat whose agent is not running never swaps its session for an
// empty one.
func TestDormantACPReloadNeedsALoadableSession(t *testing.T) {
	starts := 0
	chat := newDormantACP(ACPState{}, func() (ACPChat, error) { starts++; return &acpAttachment{}, nil })
	require.ErrorIs(t, chat.Command(ACPCommand{Type: "reload"}), ErrACPCannotReload)
	assert.Zero(t, starts)
	chat.saved.loadSession = true
	require.NoError(t, chat.Command(ACPCommand{Type: "reload"}))
	assert.Equal(t, 1, starts)
}

// A second browser's reload is refused without cancelling the restart the
// first one was promised.
func TestACPReloadRefusesAnOverlappingReload(t *testing.T) {
	t.Parallel()
	manager, info, _, _ := idleACPChat(t)
	chat, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	_, unsubscribe := chat.Subscribe()
	t.Cleanup(unsubscribe)
	attachment := chat.(observedACP).ACPChat.(*acpAttachment)
	attachment.setReloading(true)
	// The owner refuses this one, as it does once the first reload parked it.
	require.NoError(t, chat.Command(ACPCommand{Type: "prompt", Text: "permission", ID: "asks"}))
	require.Eventually(t, func() bool { return len(publishedACPState(t, chat).Permissions) == 1 }, 5*time.Second, 10*time.Millisecond)

	require.Error(t, chat.Command(ACPCommand{Type: "reload"}))
	assert.True(t, attachment.Reloading())
}
