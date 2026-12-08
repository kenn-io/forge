package localruntime

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenkalti/backoff/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kwt/rex"

	"go.kenn.io/forge/internal/ptysize"
)

func TestProbeRexExplainsWhyRexIsUnavailable(t *testing.T) {
	offline := "unix://" + filepath.Join(t.TempDir(), "offline.sock")
	tests := []struct {
		name       string
		configured string
		server     rex.Server
		findErr    error
		wantState  RexState
		wantDetail string
	}{
		{name: "rex command missing", findErr: rex.ErrNotInstalled, wantState: RexStateNotInstalled, wantDetail: "Install Rex 1.0.1 or later"},
		{name: "server stopped", findErr: errors.Join(rex.ErrNotRunning, errors.New("no socket")), wantState: RexStateNotRunning, wantDetail: "rex server start"},
		{name: "discovery failed", findErr: errors.New("rex whoami printed unreadable JSON"), wantState: RexStateUnreachable, wantDetail: "unreadable JSON"},
		{name: "discovered server on another machine", server: rex.Server{Endpoint: "https://rex.example.test"}, wantState: RexStateUnreachable, wantDetail: "not a local socket"},
		{name: "discovered socket does not answer", server: rex.Server{Endpoint: offline}, wantState: RexStateUnreachable, wantDetail: "offline.sock"},
		{name: "configured socket does not answer", configured: offline, findErr: errors.New("discovery must not run"), wantState: RexStateUnreachable, wantDetail: "offline.sock"},
		{name: "configured value is not a socket path", configured: "relative.sock", wantState: RexStateUnreachable, wantDetail: "absolute socket path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := findRexServer
			t.Cleanup(func() { findRexServer = original })
			findRexServer = func(context.Context) (rex.Server, error) { return tt.server, tt.findErr }

			status := ProbeRex(t.Context(), tt.configured)

			assert.Equal(t, tt.wantState, status.State)
			assert.Contains(t, status.Detail, tt.wantDetail)

			_, err := ResolveRexEndpoint(t.Context(), tt.configured)
			unavailable, ok := errors.AsType[*RexUnavailableError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tt.wantState, unavailable.Status.State)
			assert.Equal(t, status.Detail, unavailable.Error())
		})
	}
}

func TestSanitizeRexLabelFitsRexLimits(t *testing.T) {
	assert.Equal(t, "forge · acme/widget · fix tabs", SanitizeRexLabel("  forge · acme/widget ·\tfix\ntabs\x1b "))
	long := SanitizeRexLabel(strings.Repeat("é", 200))
	assert.Equal(t, strings.Repeat("é", 128), long)
}

func fastRexReattach(t *testing.T) {
	t.Helper()
	original := newRexReattachBackOff
	t.Cleanup(func() { newRexReattachBackOff = original })
	newRexReattachBackOff = func() backoff.BackOff { return backoff.NewConstantBackOff(time.Millisecond) }
}

func TestRexPTYReattachesUntilRexReportsTheProgramEnded(t *testing.T) {
	fastRexReattach(t)
	exitStatus := 3
	// Each attach is one connection: two drop, then the program exits.
	attaches := []struct {
		exit *int
		err  error
	}{
		{err: rex.ErrDisconnected},
		{err: errors.New("cannot reach the Rex server")},
		{exit: &exitStatus},
	}
	// Each reattach first checks the terminal. One check fails, as it would
	// while the Rex server is briefly unreachable.
	probes := []error{nil, errors.New("cannot reach the Rex server"), nil}
	var sizes []rex.Size
	pty := attachRexPTY(rexTerminal{
		attach: func(_ context.Context, opts rex.AttachOptions) (*int, error) {
			next := attaches[0]
			attaches = attaches[1:]
			sizes = append(sizes, opts.Size)
			_, _ = opts.Out.Write([]byte("painted\n"))
			return next.exit, next.err
		},
		probe: func(context.Context) (rexBlock, error) {
			err := probes[0]
			probes = probes[1:]
			return rexBlock{running: err == nil, instance: "instance-a"}, err
		},
	}, "instance-a")
	require.NoError(t, pty.Resize(ptysize.Geometry{Cols: 90, Rows: 33}))

	var painted, notices int
	for chunk := range pty.Output() {
		painted += strings.Count(string(chunk), "painted")
		notices += strings.Count(string(chunk), "Lost the connection to Rex")
	}
	<-pty.Done()

	assert.Equal(t, 3, painted, "each reconnect repaints the terminal")
	assert.Equal(t, 2, notices, "each lost attachment says so once, however long Rex stays unreachable")
	assert.Equal(t, 3, pty.ExitCode())
	assert.Empty(t, attaches)
	assert.Empty(t, probes)
	assert.Equal(t, rex.Size{Columns: 90, Rows: 33}, sizes[len(sizes)-1], "a reconnect starts at the size last requested")
}

func TestRexPTYEndsWhenRexConfirmsTheTerminalIsGone(t *testing.T) {
	fastRexReattach(t)
	attached := 0
	pty := attachRexPTY(rexTerminal{
		attach: func(context.Context, rex.AttachOptions) (*int, error) {
			attached++
			return nil, rex.ErrDisconnected
		},
		probe: func(context.Context) (rexBlock, error) { return rexBlock{}, nil },
	}, "")

	<-pty.Done()

	assert.Equal(t, 1, attached)
	assert.Equal(t, -1, pty.ExitCode(), "an unobserved exit has no status")
	assert.ErrorIs(t, pty.Write([]byte("x")), errRexTerminalClosed)
}

func TestRexPTYDetachStopsReattachingWithoutEndingTheProgram(t *testing.T) {
	fastRexReattach(t)
	attached := make(chan struct{})
	probed := false
	pty := attachRexPTY(rexTerminal{
		attach: func(ctx context.Context, _ rex.AttachOptions) (*int, error) {
			close(attached)
			<-ctx.Done()
			return nil, nil
		},
		probe: func(context.Context) (rexBlock, error) {
			probed = true
			return rexBlock{running: true}, nil
		},
	}, "")
	<-attached

	pty.Close()
	<-pty.Done()

	assert.False(t, probed)
	assert.Equal(t, -1, pty.ExitCode())
}

// A restarted Rex restores an agent's terminal with a shell in its place.
// Reattaching would show that shell as the agent, so the program has ended,
// lost with its server, and its session reports why. Existing attachments mark
// the detach recoverable so open panes stay put while live recovery resumes the
// conversation; a normal agent exit still ends attachments normally.
func TestRexAgentEndsWhenItsServerRestarted(t *testing.T) {
	fastRexReattach(t)
	tests := []struct {
		name              string
		restarted         bool
		wantExitCode      int
		wantRecoverDetach bool
	}{
		{
			name:              "Rex server restart detaches attachments reconnectably",
			restarted:         true,
			wantExitCode:      -1,
			wantRecoverDetach: true,
		},
		{
			name:              "normal agent exit closes attachments as exited",
			restarted:         false,
			wantExitCode:      0,
			wantRecoverDetach: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exits := make(chan SessionInfo, 1)
			m := NewManager(Options{OnSessionExit: func(info SessionInfo) { exits <- info }})
			t.Cleanup(m.Shutdown)
			release := make(chan struct{})
			attached := 0
			exitZero := 0
			pty := attachRexPTY(rexTerminal{
				attach: func(context.Context, rex.AttachOptions) (*int, error) {
					attached++
					<-release
					if tt.restarted {
						return nil, rex.ErrDisconnected
					}
					return &exitZero, nil
				},
				probe: func(context.Context) (rexBlock, error) {
					return rexBlock{running: true, instance: "instance-b"}, nil
				},
			}, "instance-a")
			info := SessionInfo{
				Key: "ws-1_agent", WorkspaceID: "ws-1", TargetKey: "agent", Kind: LaunchTargetAgent,
				RexSessionID: "session:a", RexBlockID: "block:a", RexInstanceID: "instance-a",
			}
			session := newRexSession(info, pty)
			m.mu.Lock()
			m.storeSessionLocked(info.Key, session)
			m.mu.Unlock()
			attachment, err := m.AttachSession("ws-1", info.Key)
			require.NoError(t, err)
			defer attachment.Close()
			go m.watchSession(session)

			close(release)
			for range attachment.Output {
			}
			assert.Equal(t, tt.wantRecoverDetach, attachment.RecoverableDetach(),
				"output EOF must already reflect whether the detach is recoverable")
			<-attachment.Done
			assert.Equal(t, tt.wantRecoverDetach, attachment.RecoverableDetach())
			exited := <-exits

			assert.Equal(t, 1, attached, "the restored shell is never attached")
			assert.Equal(t, tt.restarted, exited.RexRestarted)
			require.NotNil(t, exited.ExitCode)
			assert.Equal(t, tt.wantExitCode, *exited.ExitCode)
		})
	}
}

// A shell tab has nothing to lose to a restart: Rex restores it as a shell.
func TestRexShellReattachesAfterItsServerRestarted(t *testing.T) {
	fastRexReattach(t)
	exitStatus := 0
	attaches := []*int{nil, &exitStatus}
	m := NewManager(Options{})
	t.Cleanup(m.Shutdown)
	terminal := rexTerminal{
		attach: func(context.Context, rex.AttachOptions) (*int, error) {
			next := attaches[0]
			attaches = attaches[1:]
			if next == nil {
				return nil, rex.ErrDisconnected
			}
			return next, nil
		},
		probe: func(context.Context) (rexBlock, error) {
			return rexBlock{running: true, instance: "instance-b"}, nil
		},
	}
	info := SessionInfo{Kind: LaunchTargetPlainShell, RexInstanceID: "instance-a"}
	pty := attachRexPTY(terminal, rexPTYInstance(info))

	<-pty.Done()

	assert.Empty(t, attaches, "the shell is reattached until it exits")
	assert.Equal(t, 0, pty.ExitCode())
	assert.False(t, pty.Restarted())
}

// rexSessionDuringOutage stores a running Rex session whose server cannot be
// reached to stop it. Sending on exit ends its program with that status.
func rexSessionDuringOutage(t *testing.T, m *Manager) (*rexPTY, chan<- int) {
	t.Helper()
	return rexSessionOnSocket(t, m, filepath.Join(t.TempDir(), "offline.sock"))
}

// rexSessionOnSocket registers a running Rex session whose terminal the test
// controls and whose stop requests go to socket.
func rexSessionOnSocket(t *testing.T, m *Manager, socket string) (*rexPTY, chan<- int) {
	t.Helper()
	exit := make(chan int, 1)
	pty := attachRexPTY(rexTerminal{
		attach: func(ctx context.Context, _ rex.AttachOptions) (*int, error) {
			select {
			case status := <-exit:
				return &status, nil
			case <-ctx.Done():
				return nil, nil
			}
		},
		probe: func(context.Context) (rexBlock, error) { return rexBlock{running: true}, nil },
	}, "")
	t.Cleanup(pty.Close)
	info := SessionInfo{
		Key: "ws-1_tab", WorkspaceID: "ws-1", TargetKey: "agent", Kind: LaunchTargetAgent,
		RexEndpoint:  "unix://" + socket,
		RexSessionID: "session:a", RexBlockID: "block:a",
	}
	session := newRexSession(info, pty)
	m.mu.Lock()
	m.storeSessionLocked(info.Key, session)
	m.mu.Unlock()
	go m.watchSession(session)
	return pty, exit
}

func TestRexStopFailureKeepsTheSessionRunningAndStillReportsItsExit(t *testing.T) {
	exits := make(chan SessionInfo, 1)
	m := NewManager(Options{OnSessionExit: func(info SessionInfo) { exits <- info }})
	t.Cleanup(m.Shutdown)
	pty, exit := rexSessionDuringOutage(t, m)

	err := m.Stop(t.Context(), "ws-1", "ws-1_tab")

	require.ErrorContains(t, err, "cannot reach the Rex server")
	require.NoError(t, pty.ctx.Err(), "a failed stop must leave the session attached")
	sessions := m.ListSessions("ws-1")
	require.Len(t, sessions, 1)
	assert.Equal(t, SessionStatusRunning, sessions[0].Status)

	// The agent later exits by itself. Forge must still learn of it.
	exit <- 4
	select {
	case exited := <-exits:
		require.NotNil(t, exited.ExitCode)
		assert.Equal(t, 4, *exited.ExitCode)
	case <-time.After(5 * time.Second):
		require.Fail(t, "the exit after a failed stop was not reported")
	}
	assert.Empty(t, m.ListSessions("ws-1"))
}

func TestRexFailedStopReportsAnExitItRacedWith(t *testing.T) {
	exits := make(chan SessionInfo, 1)
	m := NewManager(Options{OnSessionExit: func(info SessionInfo) { exits <- info }})
	t.Cleanup(m.Shutdown)
	// A Rex server that accepts the stop request and never answers it.
	socket := filepath.Join(t.TempDir(), "rex.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	pending := make(chan net.Conn, 1)
	go func() {
		if conn, err := listener.Accept(); err == nil {
			pending <- conn
		}
	}()
	_, exit := rexSessionOnSocket(t, m, socket)
	session, ok := m.session("ws-1", "ws-1_tab")
	require.True(t, ok)

	stopped := make(chan error, 1)
	go func() { stopped <- m.Stop(t.Context(), "ws-1", "ws-1_tab") }()
	conn := <-pending
	// The agent exits by itself while the stop is still unanswered.
	exit <- 4
	<-session.done
	require.NoError(t, conn.Close())

	require.Error(t, <-stopped)
	select {
	case exited := <-exits:
		require.NotNil(t, exited.ExitCode)
		assert.Equal(t, 4, *exited.ExitCode)
	case <-time.After(5 * time.Second):
		require.Fail(t, "the exit during a failed stop was not reported")
	}
	assert.Empty(t, m.ListSessions("ws-1"))
}

func TestStopWorkspaceLetsGoOfRexSessionsItCannotStop(t *testing.T) {
	m := NewManager(Options{})
	t.Cleanup(m.Shutdown)
	pty, _ := rexSessionDuringOutage(t, m)
	// StopWorkspace gives up only when its context ends.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	m.StopWorkspace(ctx, "ws-1")

	require.NoError(t, ctx.Err(), "stopping the workspace waited on a terminal Rex could not stop")
	require.ErrorIs(t, pty.ctx.Err(), context.Canceled)
	assert.Empty(t, m.ListSessions("ws-1"))
}

func TestRestoreAllowsOnlyMatchingRexRestartedGeneration(t *testing.T) {
	createdAt := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	offline := "unix://" + filepath.Join(t.TempDir(), "offline.sock")
	tests := []struct {
		name      string
		exited    SessionInfo
		restored  RestoredRuntimeSession
		wantBlock bool
	}{
		{
			name: "matching restarted Rex agent proceeds to probe Rex",
			exited: SessionInfo{
				Key: "ws-1_a", WorkspaceID: "ws-1", TargetKey: "agent",
				Kind: LaunchTargetAgent, RexBlockID: "block:a", RexInstanceID: "inst-a",
				RexRestarted: true, CreatedAt: createdAt,
			},
			restored: RestoredRuntimeSession{
				WorkspaceID: "ws-1", SessionKey: "ws-1_a", TargetKey: "agent",
				Kind: LaunchTargetAgent, Rex: RexSession{Endpoint: offline, SessionID: "sess:a"},
				RexBlockID: "block:a", RexInstanceID: "inst-a", CreatedAt: createdAt,
			},
		},
		{
			name: "different generation is still refused",
			exited: SessionInfo{
				Key: "ws-1_a", WorkspaceID: "ws-1", TargetKey: "agent",
				Kind: LaunchTargetAgent, RexBlockID: "block:a", RexInstanceID: "inst-a",
				RexRestarted: true, CreatedAt: createdAt,
			},
			restored: RestoredRuntimeSession{
				WorkspaceID: "ws-1", SessionKey: "ws-1_a", TargetKey: "agent",
				Kind: LaunchTargetAgent, Rex: RexSession{Endpoint: offline, SessionID: "sess:a"},
				RexBlockID: "block:a", RexInstanceID: "inst-a", CreatedAt: createdAt.Add(time.Second),
			},
			wantBlock: true,
		},
		{
			name: "ordinary Rex agent exit is still refused",
			exited: SessionInfo{
				Key: "ws-1_a", WorkspaceID: "ws-1", TargetKey: "agent",
				Kind: LaunchTargetAgent, RexBlockID: "block:a", RexInstanceID: "inst-a",
				RexRestarted: false, CreatedAt: createdAt,
			},
			restored: RestoredRuntimeSession{
				WorkspaceID: "ws-1", SessionKey: "ws-1_a", TargetKey: "agent",
				Kind: LaunchTargetAgent, Rex: RexSession{Endpoint: offline, SessionID: "sess:a"},
				RexBlockID: "block:a", RexInstanceID: "inst-a", CreatedAt: createdAt,
			},
			wantBlock: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewManager(Options{})
			t.Cleanup(m.Shutdown)
			m.mu.Lock()
			m.exited[tt.exited.Key] = tt.exited
			m.mu.Unlock()

			err := m.RestoreRuntimeSessions(t.Context(), []RestoredRuntimeSession{tt.restored})
			require.ErrorIs(t, err, ErrSessionUnavailable)
			if tt.wantBlock {
				assert.ErrorContains(t, err, "already exited")
			} else {
				assert.NotContains(t, err.Error(), "already exited")
				assert.ErrorContains(t, err, "offline.sock")
			}
		})
	}
}
