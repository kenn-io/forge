package workspaceapi

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func TestLiveRexShellTabSurvivesRexBeingDownAtStartup(t *testing.T) {
	socket := os.Getenv("KENN_FORGE_LIVE_REX_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Rex server sharing the test filesystem")
	}
	ctx := t.Context()
	require := require.New(t)
	assert := assert.New(t)
	// The workspace reaches Rex through a link, so removing the link takes Rex
	// away from Forge while the shell keeps running.
	link := filepath.Join(t.TempDir(), "rex.sock")
	require.NoError(os.Symlink(socket, link))
	database := dbtest.Open(t)
	worktree := t.TempDir()
	ws := &db.Workspace{
		ID: "ws-rex-outage", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widgets",
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("work/rex"), GitHeadRef: "work/rex",
		WorkspaceBranch: "work/rex", WorktreePath: worktree, Status: "ready", TmuxSession: "forge-rex-outage",
		TerminalBackend: workspace.TerminalBackendRex, ExternalWorktree: true,
	}
	require.NoError(database.InsertWorkspace(ctx, ws))
	workspaces := workspacetest.NewManager(t, database, t.TempDir())
	workspaces.SetTerminalConfig(workspace.TerminalBackendRex, workspace.RexEndpoint(link))
	t.Cleanup(func() {
		_ = os.Remove(link)
		_ = os.Symlink(socket, link)
		_, _ = workspaces.Delete(context.WithoutCancel(ctx), ws.ID, true, nil)
	})
	daemon := func() (*localruntime.Manager, *Handler) {
		return newIdleRuntimeDaemon(t, ws.ID, Deps{DB: database, Workspaces: workspaces}, localruntime.Options{
			Targets: []localruntime.LaunchTarget{
				{Key: "plain_shell", Label: "Shell", Kind: localruntime.LaunchTargetPlainShell, Available: true, Command: []string{"/bin/sh"}},
			},
			TmuxEnvironmentDir:             t.TempDir(),
			WorkspaceTerminal:              workspaces.WorkspaceTerminal,
			DetachSessionsForServerRestart: true,
		})
	}
	attached := func(runtime *localruntime.Manager, key string) bool {
		return slices.ContainsFunc(runtime.ListSessions(ws.ID), func(info localruntime.SessionInfo) bool { return info.Key == key })
	}
	running := func(blockID string) bool {
		shell, err := database.WorkspaceRexShell(ctx, ws.ID)
		require.NoError(err)
		alive, err := localruntime.RexBlockRunning(ctx, workspace.RexEndpoint(socket), shell.SessionID, blockID)
		require.NoError(err)
		return alive
	}
	stored := func() []db.WorkspaceRuntimeSession {
		rows, err := database.ListWorkspaceRuntimeSessions(ctx, ws.ID)
		require.NoError(err)
		return rows
	}

	runtime, handler := daemon()
	shell, err := runtime.Launch(ctx, ws.ID, worktree, "plain_shell")
	require.NoError(err)
	require.NoError(handler.recordRuntimeSession(ctx, ws.ID, shell, "session"))

	// The workspace's working indicator samples the tab's output as well as the
	// base shell's, as it does for a tmux session.
	sampled, err := workspaces.TmuxSessionsForWorkspace(ctx, ws.ID, ws.TmuxSession)
	require.NoError(err)
	require.Equal([]string{ws.TmuxSession, "rex:" + shell.RexBlockID}, sampled)
	tab, err := runtime.AttachSession(ws.ID, shell.Key)
	require.NoError(err)
	require.NoError(tab.Write([]byte("echo tab-output-$((40 + 2))\r")))
	require.Eventually(func() bool {
		pane, err := workspaces.TerminalPaneSnapshot(ctx, ws, sampled[1])
		return err == nil && strings.Contains(pane.Output, "tab-output-42")
	}, 10*time.Second, 50*time.Millisecond)
	base, err := workspaces.TerminalPaneSnapshot(ctx, ws, ws.TmuxSession)
	require.NoError(err)
	assert.NotContains(base.Output, "tab-output-42")
	tab.Close()
	runtime.Shutdown()

	// Forge starts while Rex is unreachable. The tab's record stays.
	require.NoError(os.Remove(link))
	runtime, handler = daemon()
	require.NoError(handler.RestoreRuntimeSessions(ctx))
	assert.False(attached(runtime, shell.Key))
	require.Len(stored(), 1)

	// Stopping the tab cannot reach Rex, so Forge keeps the record of a
	// program that is still running.
	_, err = workspaces.StopStoredRuntimeSessionByKey(ctx, ws.ID, shell.Key)
	require.ErrorContains(err, "stop Rex terminal")
	require.Len(stored(), 1)
	assert.True(running(shell.RexBlockID))

	// Rex returns. The periodic pass attaches the same shell without a restart.
	require.NoError(os.Symlink(socket, link))
	require.NoError(handler.restoreRuntimeSessions(ctx, true))
	require.True(attached(runtime, shell.Key))
	sessions := runtime.ListSessions(ws.ID)
	require.Len(sessions, 1)
	assert.Equal(shell.RexBlockID, sessions[0].RexBlockID)

	// A stored tab with no live attachment still ends its program in Rex.
	require.NoError(runtime.Detach(ws.ID, shell.Key))
	_, err = workspaces.StopStoredRuntimeSessionByKey(ctx, ws.ID, shell.Key)
	require.NoError(err)
	assert.Empty(stored())
	assert.False(running(shell.RexBlockID))

	// The workspace's own shell is untouched.
	baseShell, err := database.WorkspaceRexShell(ctx, ws.ID)
	require.NoError(err)
	control, err := rex.Dial(ctx, workspace.RexEndpoint(socket))
	require.NoError(err)
	defer control.Close()
	terminal, err := control.Terminal(ctx, baseShell.BlockID)
	require.NoError(err)
	assert.Equal("Workspace", terminal.Label)
}

// An agent can end while Forge is down. Rex keeps its terminal, so the next
// start can tell a conversation that finished from an agent that was killed.
func TestLiveRexAgentThatEndedWhileForgeWasDown(t *testing.T) {
	socket := os.Getenv("KENN_FORGE_LIVE_REX_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Rex server sharing the test filesystem")
	}
	// The agent ends as the line it reads says.
	agent := filepath.Join(t.TempDir(), "agent")
	require.NoError(t, os.WriteFile(agent, []byte(`#!/bin/sh
printf 'agent-ready\n'
IFS= read -r line
case "$line" in
  *finish*) exit 0 ;;
  *) kill -TERM $$ ;;
esac
`), 0o700))
	tests := []struct {
		name         string
		line         string
		rejectForget bool
		wantRows     int
	}{
		{name: "a finished conversation is forgotten", line: "finish", wantRows: 0},
		{name: "a killed agent is kept for recovery", line: "die", wantRows: 1},
		{name: "a finished conversation Forge failed to forget is forgotten next start", line: "finish", rejectForget: true, wantRows: 0},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			require := require.New(t)
			database := dbtest.Open(t)
			worktree := t.TempDir()
			ws := &db.Workspace{
				ID: "ws-rex-ended-" + string(rune('a'+i)), Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widgets",
				ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("work/rex"), GitHeadRef: "work/rex",
				WorkspaceBranch: "work/rex", WorktreePath: worktree, Status: "ready", TmuxSession: "forge-rex-ended",
				TerminalBackend: workspace.TerminalBackendRex, ExternalWorktree: true,
			}
			require.NoError(database.InsertWorkspace(ctx, ws))
			workspaces := workspacetest.NewManager(t, database, t.TempDir())
			workspaces.SetTerminalConfig(workspace.TerminalBackendRex, workspace.RexEndpoint(socket))
			t.Cleanup(func() { _, _ = workspaces.Delete(context.WithoutCancel(ctx), ws.ID, true, nil) })
			daemon := func() (*localruntime.Manager, *Handler) {
				return newIdleRuntimeDaemon(t, ws.ID, Deps{DB: database, Workspaces: workspaces}, localruntime.Options{
					Targets: []localruntime.LaunchTarget{
						{Key: "agent", Label: "Agent", Kind: localruntime.LaunchTargetAgent, Available: true, Command: []string{agent}},
					},
					TmuxEnvironmentDir:             t.TempDir(),
					WorkspaceTerminal:              workspaces.WorkspaceTerminal,
					DetachSessionsForServerRestart: true,
				})
			}

			runtime, handler := daemon()
			launched, err := runtime.Launch(ctx, ws.ID, worktree, "agent")
			require.NoError(err)
			require.NoError(handler.recordRuntimeSession(ctx, ws.ID, launched, "session"))
			_, err = database.RecordWorkspaceRuntimeConversation(ctx, launched.Key, "claude", "conversation-1")
			require.NoError(err)
			tab, err := runtime.AttachSession(ws.ID, launched.Key)
			require.NoError(err)
			var seen strings.Builder
			require.Eventually(func() bool {
				select {
				case chunk := <-tab.Output:
					seen.Write(chunk)
				default:
				}
				return strings.Contains(seen.String(), "agent-ready")
			}, 10*time.Second, 10*time.Millisecond)
			tab.Close()
			runtime.Shutdown()

			// Forge is down. The agent ends, seen only by Rex.
			shell, err := database.WorkspaceRexShell(ctx, ws.ID)
			require.NoError(err)
			control, err := rex.Dial(ctx, shell.Endpoint)
			require.NoError(err)
			defer control.Close()
			require.NoError(control.Call(ctx, "session.attach", map[string]string{"session_id": shell.SessionID}, nil))
			require.NoError(control.BlockCall(ctx, shell.SessionID, launched.RexBlockID, "write", map[string]string{"data": tt.line + "\r"}, nil))
			require.Eventually(func() bool {
				running, err := localruntime.RexBlockRunning(ctx, shell.Endpoint, shell.SessionID, launched.RexBlockID)
				return err == nil && !running
			}, 10*time.Second, 20*time.Millisecond)
			_, err = control.Terminal(ctx, launched.RexBlockID)
			require.NoError(err, "Rex keeps the ended agent's terminal until Forge has read its exit")

			if tt.rejectForget {
				_, err = database.WriteDB().ExecContext(ctx, `CREATE TRIGGER reject_runtime_forget
					BEFORE DELETE ON forge_workspace_runtime_sessions
					BEGIN SELECT RAISE(ABORT, 'reject forget'); END`)
				require.NoError(err)
				_, handler = daemon()
				require.Error(handler.RestoreRuntimeSessions(ctx))
				rows, err := database.ListWorkspaceRuntimeSessions(ctx, ws.ID)
				require.NoError(err)
				require.Len(rows, 1)
				_, err = control.Terminal(ctx, launched.RexBlockID)
				require.NoError(err, "the ended terminal outlives a record Forge could not forget")
				_, err = database.WriteDB().ExecContext(ctx, `DROP TRIGGER reject_runtime_forget`)
				require.NoError(err)
			}

			_, handler = daemon()
			require.NoError(handler.RestoreRuntimeSessions(ctx))

			rows, err := database.ListWorkspaceRuntimeSessions(ctx, ws.ID)
			require.NoError(err)
			require.Len(rows, tt.wantRows)
			// The ended terminal is not left behind in the workspace's Rex session.
			_, err = control.Terminal(ctx, launched.RexBlockID)
			require.ErrorIs(err, rex.ErrTerminalNotFound)
		})
	}
}

// An agent that finishes while Forge watches it is forgotten, and its kept
// terminal is closed only after its record is gone. If the delete fails, the
// terminal keeps the exit, and the next start forgets the agent rather than
// resuming its finished conversation.
func TestLiveRexAgentThatFinishesWhileForgeWatches(t *testing.T) {
	socket := os.Getenv("KENN_FORGE_LIVE_REX_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Rex server sharing the test filesystem")
	}
	agent := filepath.Join(t.TempDir(), "agent")
	require.NoError(t, os.WriteFile(agent, []byte("#!/bin/sh\nprintf 'agent-ready\\n'\nIFS= read -r line\nexit 0\n"), 0o700))
	tests := []struct {
		name         string
		rejectForget bool
		// recordAfterExit records the row only after the exit was handled, as
		// when a fast agent exits before its launch finishes.
		recordAfterExit bool
	}{
		{name: "forgotten at once"},
		{name: "forgotten next start after a failed delete", rejectForget: true},
		{name: "forgotten once a late record lands", recordAfterExit: true},
	}
	for i, tt := range tests {
		rejectForget := tt.rejectForget
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			require := require.New(t)
			database := dbtest.Open(t)
			worktree := t.TempDir()
			ws := &db.Workspace{
				ID: "ws-rex-watched-" + string(rune('a'+i)), Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widgets",
				ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("work/rex"), GitHeadRef: "work/rex",
				WorkspaceBranch: "work/rex", WorktreePath: worktree, Status: "ready", TmuxSession: "forge-rex-watched",
				TerminalBackend: workspace.TerminalBackendRex, ExternalWorktree: true,
			}
			require.NoError(database.InsertWorkspace(ctx, ws))
			workspaces := workspacetest.NewManager(t, database, t.TempDir())
			workspaces.SetTerminalConfig(workspace.TerminalBackendRex, workspace.RexEndpoint(socket))
			t.Cleanup(func() { _, _ = workspaces.Delete(context.WithoutCancel(ctx), ws.ID, true, nil) })
			handled := make(chan struct{}, 1)
			var handler *Handler
			daemon := func() (*localruntime.Manager, *Handler) {
				return newIdleRuntimeDaemon(t, ws.ID, Deps{DB: database, Workspaces: workspaces}, localruntime.Options{
					Targets: []localruntime.LaunchTarget{
						{Key: "agent", Label: "Agent", Kind: localruntime.LaunchTargetAgent, Available: true, Command: []string{agent}},
					},
					TmuxEnvironmentDir:             t.TempDir(),
					WorkspaceTerminal:              workspaces.WorkspaceTerminal,
					DetachSessionsForServerRestart: true,
					OnSessionExit: func(info localruntime.SessionInfo) {
						handler.HandleRuntimeSessionExit(info)
						handled <- struct{}{}
					},
				})
			}

			var runtime *localruntime.Manager
			runtime, handler = daemon()
			launched, err := runtime.Launch(ctx, ws.ID, worktree, "agent")
			require.NoError(err)
			if !tt.recordAfterExit {
				require.NoError(handler.recordRuntimeSession(ctx, ws.ID, launched, "session"))
				_, err = database.RecordWorkspaceRuntimeConversation(ctx, launched.Key, "claude", "conversation-1")
				require.NoError(err)
			}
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
				return strings.Contains(seen.String(), "agent-ready")
			}, 10*time.Second, 10*time.Millisecond)
			shell, err := database.WorkspaceRexShell(ctx, ws.ID)
			require.NoError(err)
			control, err := rex.Dial(ctx, shell.Endpoint)
			require.NoError(err)
			defer control.Close()
			require.NoError(control.Call(ctx, "session.attach", map[string]string{"session_id": shell.SessionID}, nil))

			if rejectForget {
				_, err = database.WriteDB().ExecContext(ctx, `CREATE TRIGGER reject_runtime_forget
					BEFORE DELETE ON forge_workspace_runtime_sessions
					BEGIN SELECT RAISE(ABORT, 'reject forget'); END`)
				require.NoError(err)
			}
			// The agent finishes while Forge is attached.
			require.NoError(tab.Write([]byte("done\r")))
			select {
			case <-handled:
			case <-time.After(10 * time.Second):
				require.Fail("the agent's exit was not handled")
			}
			if tt.recordAfterExit {
				// The exit found no row to delete, so the terminal keeps the
				// exit until the late record is reconciled.
				_, err = control.Terminal(ctx, launched.RexBlockID)
				require.NoError(err, "the kept terminal outlives an exit that found no record to forget")
				require.NoError(handler.recordRuntimeSession(ctx, ws.ID, launched, "session"))
				handler.forgetRecordedRuntimeSessionIfExited(ctx, launched)
			}
			rows, err := database.ListWorkspaceRuntimeSessions(ctx, ws.ID)
			require.NoError(err)
			_, termErr := control.Terminal(ctx, launched.RexBlockID)
			if !rejectForget {
				require.Empty(rows)
				require.ErrorIs(termErr, rex.ErrTerminalNotFound, "the kept terminal is closed once the record is gone")
				return
			}
			require.Len(rows, 1)
			require.NoError(termErr, "the kept terminal outlives a record Forge could not forget")

			// Forge restarts. The terminal still shows a normal exit, so the
			// finished agent is forgotten, not resumed.
			runtime.Shutdown()
			_, err = database.WriteDB().ExecContext(ctx, `DROP TRIGGER reject_runtime_forget`)
			require.NoError(err)
			_, handler = daemon()
			require.NoError(handler.RestoreRuntimeSessions(ctx))
			rows, err = database.ListWorkspaceRuntimeSessions(ctx, ws.ID)
			require.NoError(err)
			require.Empty(rows)
			_, err = control.Terminal(ctx, launched.RexBlockID)
			require.ErrorIs(err, rex.ErrTerminalNotFound)
		})
	}
}
