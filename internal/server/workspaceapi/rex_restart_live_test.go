package workspaceapi

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kwt/rex"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// liveRexServer is a private Rex server a test can restart, keeping its saved
// sessions as a host's server does across an upgrade or a crash.
type liveRexServer struct {
	binary, socket, stateDir, configDir string
	cmd                                 *exec.Cmd
}

func startLiveRexServer(t *testing.T) *liveRexServer {
	t.Helper()
	binary := os.Getenv("KENN_FORGE_LIVE_REX_BINARY")
	if binary == "" {
		t.Skip("requires a Rex binary to run a private server")
	}
	// A Unix socket path has a short length limit.
	socketDir, err := os.MkdirTemp("", "kf-rex-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	server := &liveRexServer{
		binary: binary, socket: filepath.Join(socketDir, "s.sock"),
		stateDir: t.TempDir(), configDir: t.TempDir(),
	}
	server.start(t)
	t.Cleanup(func() { server.stop(t) })
	return server
}

func (s *liveRexServer) endpoint() string { return workspace.RexEndpoint(s.socket) }

func (s *liveRexServer) start(t *testing.T) {
	t.Helper()
	s.cmd = exec.Command(s.binary, "server", "run", //nolint:noctx // the server outlives the call that starts it
		"--listen", "unix://"+s.socket, "--state-dir", s.stateDir)
	// The host's Rex configuration, such as its resume rules, stays out.
	s.cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+s.configDir)
	require.NoError(t, s.cmd.Start())
	require.Eventually(t, func() bool {
		client, err := rex.Dial(t.Context(), s.endpoint())
		if err != nil {
			return false
		}
		_ = client.Close()
		return true
	}, 10*time.Second, 20*time.Millisecond)
}

func (s *liveRexServer) stop(t *testing.T) {
	t.Helper()
	if s.cmd == nil {
		return
	}
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	_ = s.cmd.Wait()
	s.cmd = nil
}

// restart stops the server cleanly and starts it again on its saved state.
func (s *liveRexServer) restart(t *testing.T) {
	t.Helper()
	s.stop(t)
	s.start(t)
}

// A restarted Rex restores an agent's terminal with a shell in the agent's
// place. Forge closes that shell and resumes the conversation, whether it was
// down during the restart or saw it happen.
func TestLiveRexAgentLostToARexRestart(t *testing.T) {
	tests := []struct {
		name          string
		forgeWatching bool
	}{
		{name: "while Forge was down"},
		{name: "while Forge was running", forgeWatching: true},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			require := require.New(t)
			server := startLiveRexServer(t)
			agent := filepath.Join(t.TempDir(), "agent")
			require.NoError(os.WriteFile(agent, []byte(`#!/bin/sh
printf 'agent-ready %s\n' "$*"
exec sleep 600
`), 0o700))
			database := dbtest.Open(t)
			worktree := t.TempDir()
			ws := &db.Workspace{
				ID: "ws-rex-restart-" + string(rune('a'+i)), Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widgets",
				ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("work/rex"), GitHeadRef: "work/rex",
				WorkspaceBranch: "work/rex", WorktreePath: worktree, Status: "ready", TmuxSession: "forge-rex-restart",
				TerminalBackend: workspace.TerminalBackendRex, ExternalWorktree: true,
			}
			require.NoError(database.InsertWorkspace(ctx, ws))
			workspaces := workspacetest.NewManager(t, database, t.TempDir())
			workspaces.SetTerminalConfig(workspace.TerminalBackendRex, server.endpoint())
			t.Cleanup(func() { _, _ = workspaces.Delete(context.WithoutCancel(ctx), ws.ID, true, nil) })
			// daemon builds one Forge start's runtime and handler.
			daemon := func() (*localruntime.Manager, *Handler) {
				var handler *Handler
				runtime, started := newIdleRuntimeDaemon(t, ws.ID, Deps{DB: database, Workspaces: workspaces}, localruntime.Options{
					Targets: []localruntime.LaunchTarget{
						{Key: "agent", Label: "Agent", Kind: localruntime.LaunchTargetAgent, Available: true, Command: []string{agent}},
					},
					TmuxEnvironmentDir:             t.TempDir(),
					WorkspaceTerminal:              workspaces.WorkspaceTerminal,
					DetachSessionsForServerRestart: true,
					OnSessionExit:                  func(info localruntime.SessionInfo) { handler.HandleRuntimeSessionExit(info) },
				})
				handler = started
				return runtime, handler
			}
			stored := func() db.WorkspaceRuntimeSession {
				rows, err := database.ListWorkspaceRuntimeSessions(ctx, ws.ID)
				require.NoError(err)
				require.Len(rows, 1)
				return rows[0]
			}

			runtime, handler := daemon()
			launched, err := runtime.Launch(ctx, ws.ID, worktree, "agent")
			require.NoError(err)
			require.NoError(handler.recordRuntimeSession(ctx, ws.ID, launched, "session"))
			_, err = database.RecordWorkspaceRuntimeConversation(ctx, launched.Key, "claude", "conversation-1")
			require.NoError(err)
			before := stored()
			require.NotEmpty(before.RexInstanceID)
			var beforeTab *localruntime.Attachment
			if !tt.forgeWatching {
				runtime.Shutdown()
			} else {
				beforeTab, err = runtime.AttachSession(ws.ID, launched.Key)
				require.NoError(err)
				defer beforeTab.Close()
			}

			server.restart(t)
			if beforeTab != nil {
				<-beforeTab.Done
				require.True(beforeTab.RecoverableDetach(),
					"an attachment open across a Rex restart detaches reconnectably instead of sending an exit")
			}
			if !tt.forgeWatching {
				// Rex restored the terminal with a shell where the agent was.
				running, err := localruntime.RexBlockRunning(ctx, server.endpoint(), launched.RexSessionID, launched.RexBlockID)
				require.NoError(err)
				require.True(running)

				runtime, handler = daemon()
				require.NoError(handler.RestoreRuntimeSessions(ctx))
			}

			var resumed db.WorkspaceRuntimeSession
			require.Eventually(func() bool {
				resumed = stored()
				return resumed.RexBlockID != before.RexBlockID && resumed.RexInstanceID != before.RexInstanceID
			}, 15*time.Second, 20*time.Millisecond, "the agent is resumed on the new Rex server")
			control, err := rex.Dial(ctx, server.endpoint())
			require.NoError(err)
			defer control.Close()
			_, err = control.Terminal(ctx, before.RexBlockID)
			require.ErrorIs(err, rex.ErrTerminalNotFound, "the restored shell is closed")
			tab, err := runtime.AttachSession(ws.ID, launched.Key)
			require.NoError(err)
			defer tab.Close()
			var seen strings.Builder
			require.Eventually(func() bool {
				select {
				case chunk := <-tab.Output:
					seen.Write(chunk)
				default:
				}
				return strings.Contains(seen.String(), "conversation-1")
			}, 10*time.Second, 10*time.Millisecond, "the agent resumes its conversation")
		})
	}
}

// When Rex restarts while Forge is running, sibling agents in the same
// workspace all resume right away, and an agent with no saved conversation
// closes its restored shell and is forgotten.
func TestLiveRexRestartRecoversMultipleAgentsAndForgetsUnresumableOne(t *testing.T) {
	ctx := t.Context()
	require := require.New(t)
	server := startLiveRexServer(t)
	agent := filepath.Join(t.TempDir(), "agent")
	require.NoError(os.WriteFile(agent, []byte(`#!/bin/sh
printf 'agent-ready %s\n' "$*"
exec sleep 600
`), 0o700))
	database := dbtest.Open(t)
	worktree := t.TempDir()
	ws := &db.Workspace{
		ID: "ws-rex-restart-multi", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widgets",
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("work/rex-multi"), GitHeadRef: "work/rex-multi",
		WorkspaceBranch: "work/rex-multi", WorktreePath: worktree, Status: "ready", TmuxSession: "forge-rex-restart-multi",
		TerminalBackend: workspace.TerminalBackendRex, ExternalWorktree: true,
	}
	require.NoError(database.InsertWorkspace(ctx, ws))
	workspaces := workspacetest.NewManager(t, database, t.TempDir())
	workspaces.SetTerminalConfig(workspace.TerminalBackendRex, server.endpoint())
	t.Cleanup(func() { _, _ = workspaces.Delete(context.WithoutCancel(ctx), ws.ID, true, nil) })

	var handler *Handler
	runtime, started := newIdleRuntimeDaemon(t, ws.ID, Deps{DB: database, Workspaces: workspaces}, localruntime.Options{
		Targets: []localruntime.LaunchTarget{
			{Key: "agent", Label: "Agent", Kind: localruntime.LaunchTargetAgent, Available: true, Command: []string{agent}},
		},
		TmuxEnvironmentDir:             t.TempDir(),
		WorkspaceTerminal:              workspaces.WorkspaceTerminal,
		DetachSessionsForServerRestart: true,
		OnSessionExit:                  func(info localruntime.SessionInfo) { handler.HandleRuntimeSessionExit(info) },
	})
	handler = started

	launch := func(conversationID string) localruntime.SessionInfo {
		launched, err := runtime.Launch(ctx, ws.ID, worktree, "agent")
		require.NoError(err)
		require.NoError(handler.recordRuntimeSession(ctx, ws.ID, launched, "session"))
		if conversationID != "" {
			_, err = database.RecordWorkspaceRuntimeConversation(ctx, launched.Key, "claude", conversationID)
			require.NoError(err)
		}
		return launched
	}
	first := launch("conversation-a")
	second := launch("conversation-b")
	unresumable := launch("")

	server.restart(t)

	require.Eventually(func() bool {
		rows, err := database.ListWorkspaceRuntimeSessions(ctx, ws.ID)
		if err != nil || len(rows) != 2 {
			return false
		}
		resumed := make(map[string]db.WorkspaceRuntimeSession, len(rows))
		for _, row := range rows {
			resumed[row.SessionKey] = row
		}
		a, okA := resumed[first.Key]
		b, okB := resumed[second.Key]
		return okA && okB &&
			a.RexBlockID != first.RexBlockID && a.RexInstanceID != first.RexInstanceID &&
			b.RexBlockID != second.RexBlockID && b.RexInstanceID != second.RexInstanceID
	}, 15*time.Second, 20*time.Millisecond, "both resumable agents recover and the unresumable one is forgotten")

	control, err := rex.Dial(ctx, server.endpoint())
	require.NoError(err)
	defer control.Close()
	for _, oldBlock := range []string{first.RexBlockID, second.RexBlockID, unresumable.RexBlockID} {
		_, err = control.Terminal(ctx, oldBlock)
		require.ErrorIs(err, rex.ErrTerminalNotFound, "restored shell %s is closed", oldBlock)
	}
	for _, tc := range []struct {
		key, conversation string
	}{
		{key: first.Key, conversation: "conversation-a"},
		{key: second.Key, conversation: "conversation-b"},
	} {
		tab, err := runtime.AttachSession(ws.ID, tc.key)
		require.NoError(err)
		var seen strings.Builder
		require.Eventually(func() bool {
			select {
			case chunk := <-tab.Output:
				seen.Write(chunk)
			default:
			}
			return strings.Contains(seen.String(), tc.conversation)
		}, 10*time.Second, 10*time.Millisecond)
		tab.Close()
	}
}

// If the immediate recovery after a live Rex restart fails to resume the
// agent, the agent stays pending and the next periodic recovery pass retries
// and resumes it without restarting Forge.
func TestLiveRexRestartRetriesOnPeriodicPassAfterFailedResume(t *testing.T) {
	ctx := t.Context()
	require := require.New(t)
	assert := assert.New(t)
	server := startLiveRexServer(t)
	agent := filepath.Join(t.TempDir(), "agent")
	require.NoError(os.WriteFile(agent, []byte(`#!/bin/sh
printf 'agent-ready %s\n' "$*"
exec sleep 600
`), 0o700))
	database := dbtest.Open(t)
	worktree := t.TempDir()
	ws := &db.Workspace{
		ID: "ws-rex-restart-retry", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widgets",
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("work/rex-retry"), GitHeadRef: "work/rex-retry",
		WorkspaceBranch: "work/rex-retry", WorktreePath: worktree, Status: "ready", TmuxSession: "forge-rex-restart-retry",
		TerminalBackend: workspace.TerminalBackendRex, ExternalWorktree: true,
	}
	require.NoError(database.InsertWorkspace(ctx, ws))
	workspaces := workspacetest.NewManager(t, database, t.TempDir())
	workspaces.SetTerminalConfig(workspace.TerminalBackendRex, server.endpoint())
	t.Cleanup(func() { _, _ = workspaces.Delete(context.WithoutCancel(ctx), ws.ID, true, nil) })

	availableTarget := localruntime.LaunchTarget{
		Key: "agent", Label: "Agent", Kind: localruntime.LaunchTargetAgent, Available: true, Command: []string{agent},
	}
	var handler *Handler
	runtime, started := newIdleRuntimeDaemon(t, ws.ID, Deps{DB: database, Workspaces: workspaces}, localruntime.Options{
		Targets:                        []localruntime.LaunchTarget{availableTarget},
		TmuxEnvironmentDir:             t.TempDir(),
		WorkspaceTerminal:              workspaces.WorkspaceTerminal,
		DetachSessionsForServerRestart: true,
		OnSessionExit:                  func(info localruntime.SessionInfo) { handler.HandleRuntimeSessionExit(info) },
	})
	handler = started

	launched, err := runtime.Launch(ctx, ws.ID, worktree, "agent")
	require.NoError(err)
	require.NoError(handler.recordRuntimeSession(ctx, ws.ID, launched, "session"))
	_, err = database.RecordWorkspaceRuntimeConversation(ctx, launched.Key, "claude", "conversation-retry")
	require.NoError(err)

	// The agent's target becomes unavailable, so the recovery right after the
	// restart closes Rex's shell but cannot resume the agent.
	unavailable := availableTarget
	unavailable.Available = false
	runtime.UpdateTargets([]localruntime.LaunchTarget{unavailable})
	server.restart(t)
	control, err := rex.Dial(ctx, server.endpoint())
	require.NoError(err)
	defer control.Close()
	require.Eventually(func() bool {
		_, err := control.Terminal(ctx, launched.RexBlockID)
		return errors.Is(err, rex.ErrTerminalNotFound)
	}, 15*time.Second, 20*time.Millisecond, "the recovery closes the restored shell")
	// The recovery holds the pass lock until its resume fails.
	handler.runtimeRecoveryPassMu.Lock()
	handler.runtimeRecoveryPassMu.Unlock() //nolint:staticcheck // waits for the recovery to finish
	rows, err := database.ListWorkspaceRuntimeSessions(ctx, ws.ID)
	require.NoError(err)
	require.Len(rows, 1)
	assert.Equal(launched.RexBlockID, rows[0].RexBlockID, "the agent is kept for the next pass")

	runtime.UpdateTargets([]localruntime.LaunchTarget{availableTarget})
	require.NoError(handler.restoreRuntimeSessions(ctx, true))
	rows, err = database.ListWorkspaceRuntimeSessions(ctx, ws.ID)
	require.NoError(err)
	require.Len(rows, 1)
	assert.NotEqual(launched.RexBlockID, rows[0].RexBlockID)
	assert.NotEqual(launched.RexInstanceID, rows[0].RexInstanceID)
	tab, err := runtime.AttachSession(ws.ID, launched.Key)
	require.NoError(err)
	defer tab.Close()
	var seen strings.Builder
	require.Eventually(func() bool {
		select {
		case chunk := <-tab.Output:
			seen.Write(chunk)
		default:
		}
		return strings.Contains(seen.String(), "conversation-retry")
	}, 10*time.Second, 10*time.Millisecond)
}
