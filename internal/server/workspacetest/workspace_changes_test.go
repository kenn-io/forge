package workspacetest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	read := func(query string, status int) map[string]any {
		t.Helper()
		req := newWorkspaceFixtureRequest(t, http.MethodGet, "/api/v1/workspaces/"+ws.ID+query, nil)
		rr := httptest.NewRecorder()
		fixture.server.ServeHTTP(rr, req)
		require.Equal(t, status, rr.Code, rr.Body.String())
		var response map[string]any
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &response))
		return response
	}
	assert := assert.New(t)
	clean := read("?changes=true", http.StatusOK)["changes"].(map[string]any)
	assert.Equal([]any{}, clean["paths"])
	gitfixture.Run(t, dir, "mv", "base.txt", "renamed.txt")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "renamed.txt"), []byte("modified\n"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "dir"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "dir", "new file"), nil, 0o600))
	ordinary := read("", http.StatusOK)
	assert.NotContains(ordinary, "changes")
	index := workspaceGitOutput(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
	require.NoError(t, os.WriteFile(index+".lock", []byte("held"), 0o600))
	before, err := os.ReadFile(index)
	require.NoError(t, err)
	requested := read("?changes=true", http.StatusOK)
	after, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.Equal(before, after)
	require.NoError(t, os.Remove(index+".lock"))
	require.Contains(t, requested, "changes")
	obs := requested["changes"].(map[string]any)
	base := gitfixture.SHA(t, dir, "HEAD")
	assert.Equal(base, obs["head"])
	assert.Equal([]any{"base.txt", "dir/new file", "renamed.txt"}, obs["paths"])
	assert.NotContains(obs, "patch")
	assert.Equal(ordinary["tmux_session"], requested["tmux_session"])

	gitfixture.Run(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-m", "move")
	obs = read("?changes=true&changes_base="+base, http.StatusOK)["changes"].(map[string]any)
	assert.Equal([]any{"base.txt", "renamed.txt"}, obs["committed_paths"])
	assert.Equal([]any{"dir/new file", "renamed.txt"}, obs["paths"])
	assert.Equal(base, obs["base"])
	obs = read("?changes=true&changes_base="+strings.Repeat("f", 40), http.StatusOK)["changes"].(map[string]any)
	assert.Equal("base_unavailable", obs["base_reason"])
	assert.NotContains(obs, "committed_paths")
	assert.Equal([]any{"dir/new file", "renamed.txt"}, obs["paths"])
	read("?changes=true&changes_base=main", http.StatusBadRequest)
	read("?changes_base="+base, http.StatusBadRequest)
}
