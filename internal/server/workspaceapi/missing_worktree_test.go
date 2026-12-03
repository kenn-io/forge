package workspaceapi

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/workspacetest"
)

func TestWorkspaceChecksShareMissingFolderWarning(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	_, err := reposeed.Seed(t.Context(), database, db.GitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	base := t.TempDir()
	path := filepath.Join(base, "missing")
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-missing", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 7, WorktreePath: path, Status: "ready",
	}))
	handler := New(Deps{DB: database, Workspaces: workspacetest.NewManager(t, database, base)})
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	_, err = handler.workspacePushedHeadObserver.RunOnce(t.Context())
	require.NoError(err)
	_, err = handler.workspacePushedHeadObserver.RunOnce(t.Context())
	require.NoError(err)
	_, err = handler.workspacePRMonitor.RunOnce(t.Context())
	require.NoError(err)
	require.Equal(1, strings.Count(logs.String(), "level=WARN"), logs.String())
	require.Contains(logs.String(), "ws-missing")
	require.Contains(logs.String(), path)
}
