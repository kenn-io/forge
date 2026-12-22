package workspaceapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/workspacetest"
)

func TestWorkspaceChangesScheduleNoBackgroundProbe(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widgets",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 7,
		GitHeadRef: "feature", WorkspaceBranch: "feature",
		WorktreePath: t.TempDir(), TmuxSession: "ws", Status: "ready",
	}))
	// The handler is never started, so scheduled probes stay pending.
	handler := New(Deps{DB: database, Workspaces: workspacetest.NewManager(t, database, t.TempDir())})

	observed, err := handler.getWorkspace(t.Context(), &getWorkspaceDetailInput{ID: "ws", Changes: true})
	require.NoError(err)
	require.NotNil(observed.Body.Changes)
	assert.Equal("unavailable", observed.Body.Changes.Reason)
	assert.Empty(handler.workspaceEnrichmentPending)

	ordinary, err := handler.getWorkspace(t.Context(), &getWorkspaceDetailInput{ID: "ws"})
	require.NoError(err)
	assert.Nil(ordinary.Body.Changes)
	assert.Contains(handler.workspaceEnrichmentPending, "ws")
}
