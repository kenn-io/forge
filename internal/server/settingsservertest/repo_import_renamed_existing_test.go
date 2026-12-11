package settingsservertest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/server/repoapi"
	"go.kenn.io/forge/internal/testutil"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	servertest "go.kenn.io/forge/internal/testutil/servertest"
)

// A repository was renamed and is already configured under its current name.
// Adding it from a link that still uses the old name must open the repository
// under its current name instead of answering "already configured", which
// every retry would repeat.
func TestBulkAddReposRenamedRepositoryAlreadyConfigured(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)

	mock := &serverfake.MockGH{
		GetRepositoryFn: func(_ context.Context, owner, repo string) (*gh.Repository, error) {
			// GitHub redirects the old name to the renamed repository.
			return &gh.Repository{
				ID:       new(int64(4242)),
				Name:     new("new-name"),
				Owner:    &gh.User{Login: new(owner)},
				Archived: new(false),
			}, nil
		},
	}
	srv, _, _, _ := servertest.SetupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "new-name"
`, mock)

	rr := testutil.DoJSON(t, srv, http.MethodPost, "/api/v1/repos/bulk", map[string]any{
		"repos": []map[string]string{
			{"provider": "github", "host": "github.com", "owner": "acme", "name": "old-name", "repo_path": "acme/old-name"},
		},
	})
	require.Equal(http.StatusCreated, rr.Code, rr.Body.String())
	var body repoapi.BulkAddReposResult
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &body))
	require.Len(body.Added, 1)
	require.Equal("new-name", body.Added[0].Name)
	require.Equal("acme/new-name", body.Added[0].RepoPath)
}
