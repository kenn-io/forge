package workspaceapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
)

func TestRestoredProjectReconciledOnRegistration(t *testing.T) {
	path := filepath.Join(gitfixture.ScratchDir(t), "restored")
	require.NoError(t, os.MkdirAll(path, 0o755))
	gitfixture.Run(t, path, "init", "--initial-branch=main")
	srv, database := servertest.SetupTestServer(t)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "restored", LocalPath: path})
	require.NoError(t, err)
	require.NoError(t, database.MarkProjectStale(t.Context(), project.ID, time.Now()))
	ts := httptest.NewServer(srv)
	defer ts.Close()
	payload, err := json.Marshal(map[string]string{"local_path": path})
	require.NoError(t, err)
	resp := serverfake.HttpDo(t, ts, http.MethodPost, "/api/v1/projects", payload)
	defer resp.Body.Close()
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	project, err = database.GetProjectByID(t.Context(), project.ID)
	require.NoError(t, err)
	assert.False(t, project.IsStale)
}
