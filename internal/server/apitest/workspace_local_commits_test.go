package apitest

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
)

func TestWorkspaceLocalOnlyCommitsDecodesRepeatedIDsAndSkipDirty(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	repo := gitfixture.DivergenceWorktree(t)
	database := dbtest.Open(t)
	syncer := ghclient.NewSyncer(nil, database, nil, defaultTestRepos, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := servertest.New(t, database, syncer, nil, "/", nil, server.ServerOptions{WorktreeDir: t.TempDir()})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(srv.Shutdown(ctx))
	})
	project, err := database.CreateProject(ctx, db.CreateProjectInput{DisplayName: "widget", LocalPath: repo})
	require.NoError(err)

	ids := []string{"clean", "dirty"}
	paths := map[string]string{}
	for _, id := range ids {
		paths[id] = filepath.Join(t.TempDir(), id)
		gitfixture.Run(t, repo, "worktree", "add", paths[id], "-b", id, "main")
		require.NoError(os.WriteFile(filepath.Join(paths[id], id), []byte(id+"\n"), 0o644))
		gitfixture.Run(t, paths[id], "add", id)
		gitfixture.Run(t, paths[id], "commit", "-m", id)
		require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
			ID: id, ProjectID: project.ID, RepoName: "widget",
			ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey(id),
			GitHeadRef: id, WorkspaceBranch: id, WorktreePath: paths[id], Status: "ready",
		}))
	}
	require.NoError(os.WriteFile(filepath.Join(paths["dirty"], "uncommitted"), nil, 0o644))
	client := setupTestClient(t, srv)

	count := func(skipDirty bool) int64 {
		response, err := client.HTTP.GetWorkspaceLocalOnlyCommitsWithResponse(ctx,
			&generated.GetWorkspaceLocalOnlyCommitsRequestOptions{
				Query: &generated.GetWorkspaceLocalOnlyCommitsQuery{ID: ids, SkipDirty: &skipDirty},
			})
		require.NoError(err)
		require.Equal(http.StatusOK, response.StatusCode)
		require.NotNil(response.JSON200)
		return int64(response.JSON200.Count)
	}

	assert.Equal(int64(2), count(false))
	assert.Equal(int64(1), count(true))
}
