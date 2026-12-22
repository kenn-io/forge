package workspacetest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestWorkspaceChangeObservation(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	fixture := setupWorkspaceServerFixture(t, nil)
	ws := createReadyWorkspace(t, t.Context(), fixture.client)
	dir := ws.WorktreePath
	read := func(query string) map[string]any {
		t.Helper()
		req := newWorkspaceFixtureRequest(t, http.MethodGet, "/api/v1/workspaces/"+ws.ID+query, nil)
		rr := httptest.NewRecorder()
		fixture.server.ServeHTTP(rr, req)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		var response map[string]any
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &response))
		return response
	}
	assert := assert.New(t)
	clean := read("?changes=true")["changes"].(map[string]any)
	assert.Equal([]any{}, clean["paths"])
	gitfixture.Run(t, dir, "mv", "base.txt", "renamed.txt")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "renamed.txt"), []byte("modified\n"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "dir"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "dir", "new file"), nil, 0o600))
	ordinary := read("")
	assert.NotContains(ordinary, "changes")
	index := workspaceGitOutput(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
	require.NoError(t, os.WriteFile(index+".lock", []byte("held"), 0o600))
	before, err := os.ReadFile(index)
	require.NoError(t, err)
	requested := read("?changes=true")
	after, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.Equal(before, after)
	require.NoError(t, os.Remove(index+".lock"))
	require.Contains(t, requested, "changes")
	obs := requested["changes"].(map[string]any)
	assert.Equal(gitfixture.SHA(t, dir, "HEAD"), obs["head"])
	assert.Equal([]any{"base.txt", "dir/new file", "renamed.txt"}, obs["paths"])
	assert.Equal(ordinary["tmux_session"], requested["tmux_session"])
}
