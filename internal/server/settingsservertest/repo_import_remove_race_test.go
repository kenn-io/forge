package settingsservertest

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/testutil"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	servertest "go.kenn.io/forge/internal/testutil/servertest"
)

func TestBulkAddRestoresRepositoryRemovedDuringResolution(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	var block atomic.Bool
	mock := &serverfake.MockGH{
		GetRepositoryFn: func(ctx context.Context, owner, repo string) (*gh.Repository, error) {
			if block.Load() && repo == "old-name" {
				started <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return &gh.Repository{ID: new(int64(4242)), Name: new("new-name"), Owner: &gh.User{Login: new(owner)}, Archived: new(false)}, nil
		},
	}
	srv, _, cfgPath, syncer := servertest.SetupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "old-name"
`, mock)
	block.Store(true)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/repos/bulk", bytes.NewBufferString(`{"repos":[{"provider":"github","owner":"acme","name":"old-name"}]}`))
		req.Host = "127.0.0.1:8091"
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		done <- rr
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		require.FailNow("bulk validation did not start")
	}
	rr := testutil.DoJSON(t, srv, http.MethodDelete, "/api/v1/repo/gh/acme/old-name", nil)
	require.Equal(http.StatusNoContent, rr.Code, rr.Body.String())
	block.Store(false)
	releaseOnce.Do(func() { close(release) })
	select {
	case rr = <-done:
		require.Equal(http.StatusCreated, rr.Code, rr.Body.String())
	case <-time.After(5 * time.Second):
		require.FailNow("bulk add did not finish")
	}
	cfg, err := config.Load(cfgPath)
	require.NoError(err)
	require.Len(cfg.Repos, 1)
	require.Equal("new-name", cfg.Repos[0].Name)
	require.True(syncer.IsTrackedRepo("acme", "new-name"))
}
