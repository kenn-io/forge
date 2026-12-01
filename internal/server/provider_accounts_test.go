package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

func TestValidateProviderAccountDoesNotHoldConfigLock(t *testing.T) {
	srv, _, _, _ := setupTestServerWithConfig(t)
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) {
		require.True(t, srv.cfgMu.TryLock())
		srv.cfgMu.Unlock()
		return "user", nil
	}, nil)
	_, err := srv.validateProviderAccount(t.Context(), "forgejo", "code.example.org", "token")
	require.NoError(t, err)
}

func TestProviderAccountsRouteIsWired(t *testing.T) {
	srv, _, _, _ := setupTestServerWithConfig(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
	req.Host = "127.0.0.1:8091"
	response := httptest.NewRecorder()
	srv.ServeHTTP(response, req)
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), "github.com")
}

func TestConnectAccountStartsHostDuringReload(t *testing.T) {
	dir := t.TempDir()
	content := fmt.Sprintf("data_dir = %q\n%s\n[[repos]]\nowner = \"group\"\nname = \"project\"\nplatform = \"forgejo\"\nplatform_host = \"code.example.org\"\n", dir, serverfake.DefaultTestConfigContent)
	srv, _, cfgPath, syncer := setupTestServerWithConfigContent(t, content, &serverfake.MockGH{})
	provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "code.example.org", Owner: "group", Name: "project", Key: platform.RepositoryIDKey(123)}}
	gitlab := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.KindGitLab, Host: "git.example.org", Owner: "team", Name: "service", Key: platform.RepositoryIDKey(456)}}
	starts := 0
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(_ context.Context, _ *config.Config, kind, host string) error {
		starts++
		if kind == "gitlab" {
			return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{gitlab}})
		}
		return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"forgejo","host":"code.example.org","token":"example-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), `"ready":true`)
	require.Equal(t, 1, starts)
	_, err := syncer.RepositoryReader(platform.KindForgejo, "code.example.org")
	require.NoError(t, err)
	found := false
	for _, repo := range syncer.TrackedRepos() {
		if repo.Platform == platform.KindForgejo && repo.PlatformHost == "code.example.org" {
			found = true
		}
	}
	require.True(t, found)

	t.Setenv("FORGE_TEST_ACCOUNT_SOURCE", "example-token")
	srv.tokenSources = tokenauth.NewSourceSet(tokenauth.Options{})
	source := srv.tokenSources.Upsert(tokenauth.Descriptor{Key: tokenauth.Key{Platform: "forgejo", Host: "code.example.org"}, Candidates: []tokenauth.Candidate{{Kind: tokenauth.SourceKindEnv, EnvName: "FORGE_TEST_ACCOUNT_SOURCE"}}})
	_, err = source.Token(t.Context())
	require.NoError(t, err)
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
	listReq.Host = "127.0.0.1:8091"
	listRes := httptest.NewRecorder()
	srv.ServeHTTP(listRes, listReq)
	require.Contains(t, listRes.Body.String(), `"source":"Environment variable"`)
	require.NotContains(t, listRes.Body.String(), "example-token")

	loaded, err := config.Load(cfgPath)
	require.NoError(t, err)
	require.False(t, srv.bootCfgSnapshot.RestartRequiredFor(loaded))

	path := filepath.Join(dir, "hand-edited.token")
	require.NoError(t, os.WriteFile(path, []byte("example-token"), 0o600))
	loaded.SetPlatformTokenFile("gitlab", "git.example.org", path)
	loaded.Repos = append(loaded.Repos, config.Repo{Platform: "gitlab", PlatformHost: "git.example.org", Owner: "team", Name: "service"})
	require.NoError(t, loaded.Validate())
	require.NoError(t, loaded.Save(cfgPath))
	srv.configreload.HandleConfigFileChanged()
	_, err = syncer.RepositoryReader(platform.KindGitLab, "git.example.org")
	require.NoError(t, err)
	require.Equal(t, 2, starts)
	require.False(t, srv.bootCfgSnapshot.RestartRequiredFor(loaded))
}

func TestAdoptProviderHostConcurrentSettingsRead(t *testing.T) {
	boot := &config.Config{}
	srv := &Server{bootCfgSnapshot: configreload.SnapshotStartupConfig(boot)}
	candidate := configreload.CloneReloadedConfig(boot)
	candidate.SetPlatformTokenFile("forgejo", "code.example.org", "/tokens/forgejo")
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 100 {
			srv.configReloadMu.Lock()
			srv.AdoptProviderHost(&candidate, "forgejo", "code.example.org")
			srv.configReloadMu.Unlock()
		}
	})
	wg.Go(func() {
		for range 100 {
			srv.ProviderHostRestartRequired(&candidate, "forgejo", "code.example.org")
		}
	})
	wg.Wait()
	require.False(t, srv.ProviderHostRestartRequired(&candidate, "forgejo", "code.example.org"))
}

func TestGitHubAccountStartsHostDuringReload(t *testing.T) {
	t.Setenv("KENN_FORGE_GITHUB_TOKEN", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := fmt.Sprintf("data_dir = %q\nsync_interval = \"5m\"\nhost = \"127.0.0.1\"\nport = 8091\n", dir)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	cfg, err := config.Load(path)
	require.NoError(t, err)
	database := dbtest.Open(t)
	provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.KindGitHub, Host: "github.com", Owner: "acme", Name: "widgets", Key: platform.RepositoryIDKey(123)}}
	registry, err := platform.NewRegistry(provider)
	require.NoError(t, err)
	syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	sources := tokenauth.NewSourceSet(tokenauth.Options{})
	for _, plan := range cfg.ProviderTokenSources() {
		sources.Upsert(plan.Descriptor)
	}
	srv := NewWithConfig(database, syncer, nil, nil, cfg, path, ServerOptions{HostCheckAllowLoopbackAnyPort: true, TokenSources: sources})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(_ context.Context, _ *config.Config, kind, host string) error {
		return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
	})
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
	listReq.Host = "127.0.0.1:8091"
	listRes := httptest.NewRecorder()
	srv.ServeHTTP(listRes, listReq)
	require.Contains(t, listRes.Body.String(), `"ready":false`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"github","host":"github.com","token":"example-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), `"ready":true`)
	_, err = syncer.RepositoryReader(platform.KindGitHub, "github.com")
	require.NoError(t, err)
	loaded, err := config.Load(path)
	require.NoError(t, err)
	require.False(t, srv.bootCfgSnapshot.RestartRequiredFor(loaded))
}
