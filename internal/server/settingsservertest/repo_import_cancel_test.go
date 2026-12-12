package settingsservertest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	servertest "go.kenn.io/forge/internal/testutil/servertest"
	"go.kenn.io/forge/platform"
)

// A client that disconnects after the repository is validated but before it is
// stored must not leave the repository in the config file while the database
// and tracked set lack it. Otherwise every retry answers "already configured"
// for a repository that can't be opened.
func TestBulkAddReposCancelledBeforePersistenceStaysConsistent(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)

	reqCtx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	mock := &serverfake.MockGH{
		GetRepositoryFn: func(_ context.Context, owner, repo string) (*gh.Repository, error) {
			if repo == "api" {
				// The client goes away once validation has answered.
				cancel()
			}
			// Distinct IDs: a shared one makes a config reload treat the two
			// configured repositories as one.
			id := int64(4242)
			if repo == "widget" {
				id = 4243
			}
			return &gh.Repository{
				ID:       new(id),
				Name:     new(repo),
				Owner:    &gh.User{Login: new(owner)},
				Archived: new(false),
			}, nil
		},
	}
	srv, database, cfgPath, syncer := servertest.SetupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
`, mock)

	var body bytes.Buffer
	require.NoError(json.NewEncoder(&body).Encode(map[string]any{
		"repos": []map[string]string{
			{"provider": "github", "host": "github.com", "owner": "acme", "name": "api", "repo_path": "acme/api"},
		},
	}))
	req := httptest.NewRequestWithContext(reqCtx, http.MethodPost, "/api/v1/repos/bulk", &body)
	req.Host = "127.0.0.1:8091"
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(httptest.NewRecorder(), req)

	cfg, err := config.Load(cfgPath)
	require.NoError(err)
	assert.Contains(cfg.Repos, config.Repo{Owner: "acme", Name: "api", Platform: "github"})
	repo, err := database.GetRepositoryByProviderID(t.Context(), platform.RepositoryIdentity{
		Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(4242),
	})
	require.NoError(err)
	require.NotNil(repo)
	assert.True(syncer.IsTrackedRepo("acme", "api"))
}
