package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/accountsapi"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	"go.kenn.io/kit/stacktest"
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

func TestConnectAccountStartsHostDuringReload(t *testing.T) {
	t.Run("forgejo", func(t *testing.T) {
		dir := t.TempDir()
		content := fmt.Sprintf("data_dir = %q\n%s\n[[repos]]\nowner = \"group\"\nname = \"project\"\nplatform = \"forgejo\"\nplatform_host = \"code.example.org\"\n", dir, serverfake.DefaultTestConfigContent)
		srv, _, cfgPath, syncer := setupTestServerWithConfigContent(t, content, &serverfake.MockGH{})
		provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "code.example.org", Owner: "group", Name: "project", Key: platform.RepositoryIDKey(123)}}
		starts := 0
		srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(_ context.Context, _ *config.Config, kind, host string) error {
			starts++
			return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
		})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"forgejo","host":"code.example.org","token":"example-token"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Host = "127.0.0.1:8091"
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		require.Contains(t, res.Body.String(), `"ready":true`)
		require.Equal(t, 1, starts)
		loaded, err := config.Load(cfgPath)
		require.NoError(t, err)
		require.False(t, srv.bootCfgSnapshot.RestartRequiredFor(loaded))
	})

	t.Run("github", testGitHubAccountStartsHostDuringReload)
}

func TestConnectAccountAppliesCloneHTTPPolicy(t *testing.T) {
	dir := t.TempDir()
	content := fmt.Sprintf("data_dir = %q\n%s\n[[platforms]]\ntype = \"gitea\"\nhost = \"git.example.org\"\nbase_url = \"http://git.example.org\"\nallow_insecure = true\n", dir, serverfake.DefaultTestConfigContent)
	clones := gitclone.New(t.TempDir(), nil)
	srv, _, _, syncer := setupTestServerWithConfigContentAndOptions(t, content, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true, Clones: clones})
	srv.configreload.Clones = clones
	provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.KindGitea, Host: "git.example.org"}}
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(_ context.Context, _ *config.Config, kind, host string) error {
		return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
	})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"gitea","host":"git.example.org","token":"example-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.True(t, clones.AllowsInsecureHTTP("gitea", "git.example.org"))
}

func TestRetrySavedAccountStartsHostAfterOutage(t *testing.T) {
	srv, _, _, syncer := setupTestServerWithConfig(t)
	var available atomic.Bool
	provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "code.example.org"}}
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(_ context.Context, _ *config.Config, kind, host string) error {
		if !available.Load() {
			return errors.New("host unavailable")
		}
		return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
	})
	request := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Host = "127.0.0.1:8091"
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		return res
	}
	saved := request("/api/v1/accounts", `{"kind":"forgejo","host":"code.example.org","token":"example-token"}`)
	require.Equal(t, http.StatusOK, saved.Code, saved.Body.String())
	require.Contains(t, saved.Body.String(), `"ready":false`)
	available.Store(true)
	retried := request("/api/v1/accounts/retry", "")
	require.Equal(t, http.StatusOK, retried.Code, retried.Body.String())
	require.Contains(t, retried.Body.String(), `"ready":true`)
}

func TestConcurrentAccountConnectionsPreserveBothHosts(t *testing.T) {
	srv, _, cfgPath, syncer := setupTestServerWithConfig(t)
	started, release := make(chan struct{}), make(chan struct{})
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(_ context.Context, _ *config.Config, kind, host string) error {
		if host == "one.example.org" {
			close(started)
			<-release
		}
		provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.Kind(kind), Host: host}}
		return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
	})
	results := make(chan int, 2)
	connect := func(host string) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(fmt.Sprintf(`{"kind":"forgejo","host":%q,"token":"example-token"}`, host)))
		req.Header.Set("Content-Type", "application/json")
		req.Host = "127.0.0.1:8091"
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		results <- res.Code
	}
	go connect("one.example.org")
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		stacktest.Dump(t)
		require.FailNow(t, "first host did not start")
	}
	go connect("two.example.org")
	close(release)
	for range 2 {
		select {
		case code := <-results:
			require.Equal(t, http.StatusOK, code)
		case <-time.After(10 * time.Second):
			stacktest.Dump(t)
			require.FailNow(t, "connection did not finish")
		}
	}
	loaded, err := config.Load(cfgPath)
	require.NoError(t, err)
	for _, host := range []string{"one.example.org", "two.example.org"} {
		require.Contains(t, loaded.Platforms, config.PlatformConfig{Type: "forgejo", Host: host, TokenFile: filepath.Join(loaded.DataDir, "provider-tokens", "forgejo-"+host+".token")})
	}
}

func TestProviderAccountsReportsMissingHostCredentials(t *testing.T) {
	for _, kind := range []platform.Kind{platform.KindGitLab, platform.KindForgejo, platform.KindGitea} {
		t.Run(string(kind), func(t *testing.T) {
			srv, _, _, syncer := setupTestServerWithConfig(t)
			provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: kind, Host: "code.example.org"}}
			require.NoError(t, syncer.AddProviderHost(kind, "code.example.org", ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}}))
			srv.tokenSources = tokenauth.NewSourceSet(tokenauth.Options{})
			srv.tokenSources.Upsert(tokenauth.Descriptor{Key: tokenauth.Key{Platform: string(kind), Host: "code.example.org"}})
			accounts, _ := srv.providerAccounts()
			require.Contains(t, accounts, accountsapi.Account{Kind: string(kind), Host: "code.example.org", Ready: false})
		})
	}
}

func TestProviderAccountWaitsForGitHubAppWriteIdentityRestart(t *testing.T) {
	srv, _, _, _ := setupTestServerWithConfig(t)
	boot := &config.Config{GitHubApps: []config.GitHubAppConfig{{Host: "github.com", AppID: 1, PrivateKeyPath: "/keys/app.pem", InstallationID: 2, InstallationAccount: "team", RepositorySelection: "all"}}}
	srv.bootCfgSnapshot = configreload.SnapshotStartupConfig(boot)
	changed := configreload.CloneReloadedConfig(boot)
	changed.SetPlatformTokenFile("github", "github.com", "/tokens/github")
	srv.cfg = &changed
	accounts, _ := srv.providerAccounts()
	require.Contains(t, accounts, accountsapi.Account{Kind: "github", Host: "github.com", Ready: false, Reason: "Restart Forge to use the connected token.", RestartRequired: true})
}

func testGitHubAccountStartsHostDuringReload(t *testing.T) {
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
	listReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/accounts", nil)
	listReq.Host = "127.0.0.1:8091"
	listRes := httptest.NewRecorder()
	srv.ServeHTTP(listRes, listReq)
	require.Contains(t, listRes.Body.String(), `"ready":false`)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"github","host":"github.com","token":"example-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), `"ready":true`)
	loaded, err := config.Load(path)
	require.NoError(t, err)
	require.False(t, srv.bootCfgSnapshot.RestartRequiredFor(loaded))
}
