//go:build unix

package workspaceapi

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// A page view while startup recovery is still busy counts toward idle time,
// since the daemon serves HTTP before recovery finishes.
func TestIdleRuntimeRecordsViewsWhileStartupRecoveryRuns(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	ws := &db.Workspace{
		ID: "ws-view", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("work/view"), GitHeadRef: "work/view",
		WorkspaceBranch: "work/view", WorktreePath: t.TempDir(), Status: "ready",
	}
	require.NoError(database.InsertWorkspace(ctx, ws))

	// The first tmux listing, startup's orphan reap, holds recovery until
	// the test releases it.
	dir := t.TempDir()
	entered := filepath.Join(dir, "entered")
	release := filepath.Join(dir, "release")
	require.NoError(syscall.Mkfifo(entered, 0o600))
	require.NoError(syscall.Mkfifo(release, 0o600))
	fakeTmux := filepath.Join(dir, "tmux")
	require.NoError(os.WriteFile(fakeTmux, []byte(
		"#!/bin/sh\n"+
			"if [ \"$1\" = list-sessions ] && mkdir "+filepath.Join(dir, "held")+" 2>/dev/null; then\n"+
			"  : > "+entered+"\n"+
			"  cat "+release+" >/dev/null 2>&1\n"+
			"fi\n"+
			"exit 0\n",
	), 0o755))

	workspaces := workspacetest.NewManager(t, database, t.TempDir())
	workspaces.SetTmuxCommand([]string{fakeTmux})
	rt := localruntime.NewManager(localruntime.Options{TmuxCommand: []string{fakeTmux}, ParkedDir: t.TempDir()})
	t.Cleanup(rt.Shutdown)
	viewedAt := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	handler := New(Deps{
		DB: database, Workspaces: workspaces, Runtime: rt,
		Now:    func() time.Time { return viewedAt },
		Config: ConfigSnapshot{IdleRuntimeStopAfter: time.Hour},
	})
	t.Cleanup(func() { _ = handler.Shutdown(context.WithoutCancel(t.Context())) })
	// Frees a held listing if the test fails before releasing it.
	t.Cleanup(func() {
		if f, err := os.OpenFile(release, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
	})

	handler.StartStartupRecovery(true, time.Minute)
	_, err := os.ReadFile(entered)
	require.NoError(err)
	_, err = handler.GetWorkspaceRuntimeService(ctx, ws.ID, true)
	require.NoError(err)
	require.NoError(os.WriteFile(release, nil, 0o600))
	handler.lifecycleMu.Lock()
	done := handler.startupRestoreDone
	handler.lifecycleMu.Unlock()
	<-done

	handler.idle.Load().save()
	saved, err := rt.IdleActivity()
	require.NoError(err)
	assert.Equal(t, map[string]time.Time{ws.ID: viewedAt}, saved,
		"a page view during startup recovery must start the workspace's idle clock")
}
