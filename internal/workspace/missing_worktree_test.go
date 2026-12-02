package workspace

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
)

func TestMissingWorktreeWarnsOnceAndResumes(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	repoID := seedRepo(t, d, "github.com", "acme", "widget")
	work := setupMonitorRepo(t)
	runWorkspaceTestGit(t, work, "checkout", "-b", "feature/remote-head")
	runWorkspaceTestGit(t, work, "push", "-u", "origin", "feature/remote-head")
	head, err := gitHeadSHA(t.Context(), work)
	require.NoError(err)
	runWorkspaceTestGit(t, work, "remote", "set-url", "origin", "git@github.com:acme/widget.git")
	ws := &db.Workspace{
		ID: "ws-missing", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 7, GitHeadRef: "feature/remote-head", WorktreePath: work, Status: "ready",
	}
	require.NoError(d.InsertWorkspace(t.Context(), ws))
	options := PRMonitorOptions{MissingWorktrees: &MissingWorktrees{}}
	monitor := NewPRMonitor(d, options)
	observer := NewPushedHeadObserver(d, newWorkspaceTestManager(t, d, t.TempDir()), options)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	monitorPass := func() { _, err := monitor.RunOnce(t.Context()); require.NoError(err) }
	observerPass := func() { _, err := observer.RunOnce(t.Context()); require.NoError(err) }
	gone := work + "-gone"
	require.NoError(os.Rename(work, gone))
	for range 3 {
		monitorPass()
		observerPass()
	}
	warnings := 1
	require.Equal(warnings, strings.Count(logs.String(), "level=WARN"), logs.String())
	require.Contains(logs.String(), ws.ID)
	require.Contains(logs.String(), work)
	require.NoError(os.Rename(gone, work))
	seedMRWithPlatformHead(t, d, repoID, 42, ws.GitHeadRef, head, "https://github.com/acme/widget.git")
	updates, err := monitor.RunOnce(t.Context())
	require.NoError(err)
	require.Len(updates, 1)
	for range 2 {
		require.NoError(os.Rename(work, gone))
		observerPass()
		observerPass()
		warnings++
		require.Equal(warnings, strings.Count(logs.String(), "level=WARN"), logs.String())
		require.NoError(os.Rename(gone, work))
		observerPass()
	}
}
