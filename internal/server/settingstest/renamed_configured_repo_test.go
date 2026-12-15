package settingstest

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/server/repoapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/serverfake"
)

func TestBulkAddOldNameOfConfiguredRenamedRepo(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	mock := &serverfake.MockGH{GetRepositoryFn: func(_ context.Context, owner, _ string) (*gh.Repository, error) {
		return &gh.Repository{ID: new(int64(4242)), Name: new("new-name"), Owner: &gh.User{Login: new(owner)}, Archived: new(false)}, nil
	}}
	srv, _, cfgPath := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "old-name"
`, mock)
	before, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	rr := testutil.DoJSON(t, srv, http.MethodPost, "/api/v1/repos/bulk", map[string]any{
		"repos": []map[string]string{{"provider": "github", "host": "github.com", "owner": "acme", "name": "old-name", "repo_path": "acme/old-name"}},
	})
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	var result struct {
		Added []repoapi.AddedRepo `json:"added"`
	}
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&result))
	require.Len(t, result.Added, 1)
	require.Equal(t, "acme", result.Added[0].Owner)
	require.Equal(t, "new-name", result.Added[0].Name)
	after, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
