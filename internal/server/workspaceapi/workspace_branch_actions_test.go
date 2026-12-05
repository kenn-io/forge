package workspaceapi

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
)

func TestPushProjectWorkspaceOnExecutionWorker(t *testing.T) {
	t.Parallel()
	database := dbtest.Open(t)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "example", LocalPath: t.TempDir()})
	require.NoError(t, err)
	require.NoError(t, database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "project-workspace", ProjectID: project.ID, RepoName: project.DisplayName,
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("feature"),
		GitHeadRef: "feature", WorktreePath: t.TempDir(), Status: "ready",
	}))
	handler := New(Deps{
		DB: database, Workspaces: workspacetest.NewManager(t, database, t.TempDir()),
		ExecutionWorker: config.ExecutionWorker{Enabled: true, BrokerSocket: filepath.Join(t.TempDir(), "broker.sock")},
	})
	t.Cleanup(func() { _ = handler.Shutdown(context.Background()) })

	_, err = handler.pushWorkspaceBranch(t.Context(), &workspaceBranchActionInput{ID: "project-workspace"})
	var problem *httpapi.ProblemError
	require.ErrorAs(t, err, &problem)
	assert.Equal(t, http.StatusBadRequest, problem.Status)
	assert.Equal(t, httpapi.CodeUnsupportedCapability, problem.Code)
}

func TestRevealWorkspaceOpensWorkspacePath(t *testing.T) { //nolint:paralleltest // writes package variable revealWorkspacePath
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	manager := workspacetest.NewManager(t, database, t.TempDir())
	path := t.TempDir()
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-reveal", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypePullRequest,
		ItemNumber: 1, WorktreePath: path, Status: "ready",
	}))
	h := New(Deps{DB: database, Workspaces: manager})
	previous := revealWorkspacePath
	t.Cleanup(func() { revealWorkspacePath = previous })
	var opened string
	revealWorkspacePath = func(_ context.Context, got string) error {
		opened = got
		return nil
	}

	_, err := h.revealWorkspace(t.Context(), &revealWorkspaceInput{ID: "ws-reveal"})

	require.NoError(err)
	assert.Equal(path, opened)
}

func TestLaunchSpecBranchActionMapsHubOutage(t *testing.T) {
	t.Parallel()
	err := workspaceBranchActionProblem(&workspace.LaunchSpecRefreshError{
		Cause: providerplane.ErrHubUnavailable,
	})

	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(t, ok)
	assert.Equal(t, httpapi.CodeHubUnavailable, problem.Code)
}

func TestBranchActionMapsMissingGitCredential(t *testing.T) {
	t.Parallel()
	err := workspaceBranchActionProblem(gitclone.ErrCredentialUnavailable)

	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(t, ok)
	assert.Equal(t, httpapi.CodeGitCredentialUnavailable, problem.Code)
}
