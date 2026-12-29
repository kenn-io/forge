package workspaceapi

import (
	"context"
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
	handler := New(Deps{DB: database, Workspaces: workspacetest.NewManager(t, database, t.TempDir())})
	t.Cleanup(func() { assert.NoError(handler.Shutdown(context.WithoutCancel(t.Context()))) })
	// With every probe slot taken, a scheduled probe stays pending.
	for range cap(handler.workspaceEnrichmentSlots) {
		handler.workspaceEnrichmentSlots <- struct{}{}
	}
	pending := func() bool {
		handler.workspaceEnrichmentMu.Lock()
		defer handler.workspaceEnrichmentMu.Unlock()
		_, ok := handler.workspaceEnrichmentPending["ws"]
		return ok
	}

	observed, err := handler.getWorkspace(t.Context(), &getWorkspaceDetailInput{ID: "ws", Changes: true})
	require.NoError(err)
	require.NotNil(observed.Body.Changes)
	assert.Equal("unavailable", observed.Body.Changes.Reason)
	assert.False(pending())

	ordinary, err := handler.getWorkspace(t.Context(), &getWorkspaceDetailInput{ID: "ws"})
	require.NoError(err)
	assert.Nil(ordinary.Body.Changes)
	assert.True(pending())
}
