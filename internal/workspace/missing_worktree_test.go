package workspace

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
)

func TestMissingWorktreeWarnsOnceAndResumes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		itemType   string
		associated *int
	}{
		{name: "issue", itemType: db.WorkspaceItemTypeIssue},
		{name: "kata", itemType: db.WorkspaceItemTypeKataTask},
		{name: "linked issue", itemType: db.WorkspaceItemTypeIssue, associated: new(42)},
		{name: "pull request", itemType: db.WorkspaceItemTypePullRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			d := openTestDB(t)
			repoID := seedRepo(t, d, "github.com", "acme", "widget")
			work := setupMonitorRepo(t)
			runWorkspaceTestGit(t, work, "checkout", "-b", "feature/remote-head")
			runWorkspaceTestGit(t, work, "push", "-u", "origin", "feature/remote-head")
			head, err := gitHeadSHA(t.Context(), work)
			require.NoError(err)
			seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", head, "https://github.com/acme/widget.git")
			runWorkspaceTestGit(t, work, "remote", "set-url", "origin", "git@github.com:acme/widget.git")
			number := 7
			if tc.itemType == db.WorkspaceItemTypePullRequest {
				number = 42
			}
			ws := &db.Workspace{
				ID: "ws-missing", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
				ItemType: tc.itemType, ItemNumber: number, AssociatedPRNumber: tc.associated,
				GitHeadRef: "feature/remote-head", WorktreePath: work, Status: "ready",
			}
			if tc.itemType == db.WorkspaceItemTypeKataTask {
				metadata := db.WorkspaceKataMetadata{DaemonID: "local", ProjectUID: "project-1", IssueUID: "issue-1"}
				ws.ItemKey = db.KataWorkspaceItemKey(metadata)
				ws.KataMetadata = &metadata
			}
			require.NoError(d.InsertWorkspace(t.Context(), ws))
			monitor := NewPRMonitor(d)
			observer := NewPushedHeadObserver(d, newWorkspaceTestManager(t, d, t.TempDir()), monitor)
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			gone := work + "-gone"
			require.NoError(os.Rename(work, gone))
			for range 60 {
				_, err := monitor.RunOnce(t.Context())
				require.NoError(err)
				for range 12 {
					_, err = observer.RunOnce(t.Context())
					require.NoError(err)
				}
			}
			require.Equal(1, strings.Count(logs.String(), "ws-missing"), logs.String())
			require.Contains(logs.String(), work)
			require.NoError(os.Rename(gone, work))
			if tc.associated == nil && tc.itemType != db.WorkspaceItemTypePullRequest {
				updates, err := monitor.RunOnce(t.Context())
				require.NoError(err)
				require.Len(updates, 1)
			} else {
				_, err := monitor.RunOnce(t.Context())
				require.NoError(err)
				require.NoError(os.WriteFile(filepath.Join(work, "change.txt"), []byte("change\n"), 0o644))
				runWorkspaceTestGit(t, work, "add", ".")
				runWorkspaceTestGit(t, work, "commit", "-m", "change")
				runWorkspaceTestGit(t, work, "remote", "set-url", "origin", filepath.Join(filepath.Dir(work), "remote.git"))
				runWorkspaceTestGit(t, work, "push", "origin", "feature/remote-head")
				runWorkspaceTestGit(t, work, "remote", "set-url", "origin", "git@github.com:acme/widget.git")
				result, err := observer.RunOnce(t.Context())
				require.NoError(err)
				require.Len(result.HeadChanges, 1)
			}
			// Let the observer see the restored folder before it disappears again.
			_, err = observer.RunOnce(t.Context())
			require.NoError(err)
			require.NoError(os.Rename(work, gone))
			_, err = monitor.RunOnce(t.Context())
			require.NoError(err)
			_, err = observer.RunOnce(t.Context())
			require.NoError(err)
			require.Equal(2, strings.Count(logs.String(), "ws-missing"), logs.String())
		})
	}
}

func TestMissingWorktreeObserverClearsMonitorWarning(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	seedRepo(t, d, "github.com", "acme", "widget")
	work := setupMonitorRepo(t)
	insertMonitorWorkspace(t, d, work, nil)
	monitor := NewPRMonitor(d)
	observer := NewPushedHeadObserver(d, newWorkspaceTestManager(t, d, t.TempDir()), monitor)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	gone := work + "-gone"
	require.NoError(os.Rename(work, gone))
	_, err := monitor.RunOnce(t.Context())
	require.NoError(err)
	require.NoError(os.Rename(gone, work))
	_, err = observer.RunOnce(t.Context())
	require.NoError(err)
	require.NoError(os.Rename(work, gone))
	_, err = monitor.RunOnce(t.Context())
	require.NoError(err)
	require.Equal(2, strings.Count(logs.String(), "workspace worktree folder missing"))
}
