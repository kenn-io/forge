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
	workspaces.SetRexConfig(workspace.TerminalBackendRex, workspace.RexEndpoint(link))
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
			RexSessions:                    workspaces,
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
