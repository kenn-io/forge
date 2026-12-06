package workspaceapi

import (
	"context"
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
				ID: "ws-rex-restart-" + string(rune('a'+i)), Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widgets",
				ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("work/rex"), GitHeadRef: "work/rex",
				WorkspaceBranch: "work/rex", WorktreePath: worktree, Status: "ready", TmuxSession: "forge-rex-restart",
				TerminalBackend: workspace.TerminalBackendRex, ExternalWorktree: true,
			}
			require.NoError(database.InsertWorkspace(ctx, ws))
			workspaces := workspacetest.NewManager(t, database, t.TempDir())
			workspaces.SetRexConfig(workspace.TerminalBackendRex, server.endpoint())
			t.Cleanup(func() { _, _ = workspaces.Delete(context.WithoutCancel(ctx), ws.ID, true, nil) })
			// daemon builds one Forge start's runtime and handler.
			daemon := func() (*localruntime.Manager, *Handler) {
				var handler *Handler
				runtime, started := newIdleRuntimeDaemon(t, ws.ID, Deps{DB: database, Workspaces: workspaces}, localruntime.Options{
					Targets: []localruntime.LaunchTarget{
						{Key: "agent", Label: "Agent", Kind: localruntime.LaunchTargetAgent, Available: true, Command: []string{agent}},
					},
					TmuxEnvironmentDir:             t.TempDir(),
					RexSessions:                    workspaces,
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
			if !tt.forgeWatching {
				runtime.Shutdown()
			}

			server.restart(t)
			if tt.forgeWatching {
				// The attachment finds a new server, so the agent is lost, not
				// finished, and waits for the next start.
				require.Eventually(func() bool {
					exited, ok := runtime.ExitedSession(launched.Key)
					return ok && exited.RexRestarted
				}, 15*time.Second, 20*time.Millisecond)
				assert.Equal(before.RexBlockID, stored().RexBlockID, "the lost agent is kept for recovery")
				runtime.Shutdown()
			}
			// Rex restored the terminal with a shell where the agent was.
			running, err := localruntime.RexBlockRunning(ctx, server.endpoint(), launched.RexSessionID, launched.RexBlockID)
			require.NoError(err)
			require.True(running)

			runtime, handler = daemon()
			require.NoError(handler.RestoreRuntimeSessions(ctx))

			resumed := stored()
			assert.NotEqual(before.RexBlockID, resumed.RexBlockID)
			assert.NotEqual(before.RexInstanceID, resumed.RexInstanceID)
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
