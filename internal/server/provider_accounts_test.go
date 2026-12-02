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
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	"go.kenn.io/kit/stacktest"
)

func TestConnectAccountStartsHostDuringReload(t *testing.T) {
	t.Run("forgejo", func(t *testing.T) {
		dir := t.TempDir()
		content := fmt.Sprintf("data_dir = %q\n%s\n[[repos]]\nowner = \"group\"\nname = \"project\"\nplatform = \"forgejo\"\nplatform_host = \"code.example.org\"\n", dir, serverfake.DefaultTestConfigContent)
		sources := tokenauth.NewSourceSet(tokenauth.Options{})
		srv, _, cfgPath, syncer := setupTestServerWithConfigContentAndOptions(t, content, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true, TokenSources: sources})
		provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "code.example.org", Owner: "group", Name: "project", Key: platform.RepositoryIDKey(123)}}
		starts := 0
		srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) {
			require.True(t, srv.cfgMu.TryLock())
			srv.cfgMu.Unlock()
			return "user", nil
		}, func(_ context.Context, cfg *config.Config, kind, host string) error {
			for _, plan := range cfg.ProviderTokenSources() {
				sources.Upsert(plan.Descriptor)
			}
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

func TestConnectAccountSkipsUnrelatedProviderCredentials(t *testing.T) {
	var calls int
	sources := tokenauth.NewSourceSet(tokenauth.Options{GitHubCLI: func(context.Context, string) (string, error) {
		calls++
		return "", nil
	}})
	srv, _, _, syncer := setupTestServerWithConfigContentAndOptions(t, serverfake.DefaultTestConfigContent, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true, TokenSources: sources})
	sources.Upsert(tokenauth.Descriptor{Key: tokenauth.Key{Platform: "github", Host: "github.com"}, Candidates: []tokenauth.Candidate{{Kind: tokenauth.SourceKindGitHubCLI, Host: "github.com"}}})
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(_ context.Context, _ *config.Config, kind, host string) error {
		provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.Kind(kind), Host: host}}
		return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
	})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"forgejo","host":"code.example.org","token":"example-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Zero(t, calls)
	listReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/accounts", nil)
	listReq.Host = "127.0.0.1:8091"
	srv.ServeHTTP(httptest.NewRecorder(), listReq)
	require.Positive(t, calls)
}

func TestConnectGitHubAccountReportsMissingWriteIdentity(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprintf("bound=%t", bound), func(t *testing.T) {
			dir := t.TempDir()
			tokenPath := filepath.Join(dir, "provider-tokens", "github-github.com.token")
			content := fmt.Sprintf("data_dir = %q\n%s\n[[platforms]]\ntype = \"github\"\nhost = \"github.com\"\ntoken_file = %q\n", dir, serverfake.DefaultTestConfigContent, tokenPath)
			srv, _, _, syncer := setupTestServerWithConfigContent(t, content, &serverfake.MockGH{})
			srv.tokenSources = tokenauth.NewSourceSet(tokenauth.Options{})
			route := &ghclient.Route{Key: ghclient.RouteKey{Host: "github.com"}, Client: &serverfake.MockGH{}}
			if bound {
				route.WriteIdentity = ghclient.IdentityKey{Host: "github.com", Principal: "user:123"}
			}
			router, err := ghclient.NewHostRouter("github.com", route)
			require.NoError(t, err)
			syncer.SetGitHubRouters(map[string]*ghclient.HostRouter{"github.com": router})
			srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(context.Context, *config.Config, string, string) error { return nil })
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"github","host":"github.com","token":"example-token"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Host = "127.0.0.1:8091"
			res := httptest.NewRecorder()
			srv.ServeHTTP(res, req)
			require.Equal(t, http.StatusOK, res.Code, res.Body.String())
			require.Contains(t, res.Body.String(), fmt.Sprintf(`"restartRequired":%t`, !bound))
		})
	}
}

func TestStartCredentialedHostsAppliesCloneHTTPPolicy(t *testing.T) {
	dir := t.TempDir()
	content := fmt.Sprintf("data_dir = %q\n%s\n", dir, serverfake.DefaultTestConfigContent)
	clones := gitclone.New(t.TempDir(), nil)
	srv, _, cfgPath, syncer := setupTestServerWithConfigContentAndOptions(t, content, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true, Clones: clones})
	srv.SetProviderAccountConnector(nil, func(_ context.Context, _ *config.Config, kind, host string) error {
		provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.Kind(kind), Host: host}}
		return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
	})
	require.False(t, clones.AllowsInsecureHTTP("gitea", "git.example.org"))
	content += "[[platforms]]\ntype = \"gitea\"\nhost = \"git.example.org\"\nbase_url = \"http://git.example.org\"\nallow_insecure = true\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))
	require.True(t, srv.configreload.ApplyConfigChange(t.Context()).Valid)
	require.True(t, clones.AllowsInsecureHTTP("gitea", "git.example.org"))
}

type contendedProviderAccountLock struct {
	mu        *sync.Mutex
	contended chan struct{}
}

func (l *contendedProviderAccountLock) Lock() {
	if l.mu.TryLock() {
		return
	}
	l.contended <- struct{}{}
	l.mu.Lock()
}

func (l *contendedProviderAccountLock) Unlock() { l.mu.Unlock() }

func TestConcurrentAccountConnectionsPreserveBothHosts(t *testing.T) {
	srv, _, cfgPath, syncer := setupTestServerWithConfig(t)
	require.Same(t, &srv.configReloadMu, srv.accountsAPI.Lock)
	lock := &contendedProviderAccountLock{mu: &srv.configReloadMu, contended: make(chan struct{}, 1)}
	srv.accountsAPI.Lock = lock
	started, release := make(chan struct{}), make(chan struct{})
	var startedOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(_ context.Context, _ *config.Config, kind, host string) error {
		if host == "one.example.org" {
			startedOnce.Do(func() { close(started) })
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
	select {
	case <-lock.contended:
	case <-time.After(10 * time.Second):
		stacktest.Dump(t)
		require.FailNow(t, "second connection did not contend on the config reload lock")
	}
	unblock()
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
	registry, err := platform.NewRegistry()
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

func TestConnectAccountRejectedReloadPreservesConfig(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "existing.token")
	require.NoError(t, os.WriteFile(tokenPath, []byte("token"), 0o600))
	content := fmt.Sprintf("data_dir = %q\n%s\n[[platforms]]\ntype = \"github\"\nhost = \"github.com\"\ntoken_file = %q\n", dir, serverfake.DefaultTestConfigContent, tokenPath)
	sources := tokenauth.NewSourceSet(tokenauth.Options{})
	srv, _, cfgPath, syncer := setupTestServerWithConfigContentAndOptions(t, content, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true, TokenSources: sources})
	for _, plan := range srv.cfg.ProviderTokenSources() {
		sources.Upsert(plan.Descriptor)
	}
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(_ context.Context, _ *config.Config, kind, host string) error {
		provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.Kind(kind), Host: host}}
		return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
	})
	connect := func(host string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(fmt.Sprintf(`{"kind":"forgejo","host":%q,"token":"example-token"}`, host)))
		req.Header.Set("Content-Type", "application/json")
		req.Host = "127.0.0.1:8091"
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		return res
	}
	first := connect("first.example.org")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	before, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(tokenPath, nil, 0o600))
	res := connect("second.example.org")
	require.Equal(t, http.StatusBadRequest, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), "no token for github host")
	after, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))
}

func TestProviderAccountsCredentialAndAppReadiness(t *testing.T) {
	srv, _, _, _ := setupTestServerWithConfig(t)
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte("token"), 0o600))
	sources := tokenauth.NewSourceSet(tokenauth.Options{})
	sources.Upsert(tokenauth.Descriptor{Key: tokenauth.Key{Platform: "github", Host: "github.com"}, Candidates: []tokenauth.Candidate{{Kind: tokenauth.SourceKindFile, FilePath: path}}})
	srv.tokenSources = sources
	accounts, _ := srv.providerAccounts("", "")
	require.True(t, accounts[0].Credential)
	require.True(t, accounts[0].Ready)
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	accounts, _ = srv.providerAccounts("", "")
	require.False(t, accounts[0].Credential)
	require.False(t, accounts[0].Ready)
	require.Equal(t, "no credential is available", accounts[0].Reason)
	ownerPath := filepath.Join(t.TempDir(), "owner-token")
	require.NoError(t, os.WriteFile(ownerPath, nil, 0o600))
	sources.Upsert(tokenauth.Descriptor{Key: tokenauth.Key{Platform: "github", Host: "github.com", Scope: "owner:example"}, Candidates: []tokenauth.Candidate{{Kind: tokenauth.SourceKindFile, FilePath: ownerPath}}})
	accounts, _ = srv.providerAccounts("", "")
	require.False(t, accounts[0].Credential)
	require.False(t, accounts[0].Ready)
	require.NoError(t, os.WriteFile(ownerPath, []byte("owner-token"), 0o600))
	accounts, _ = srv.providerAccounts("", "")
	require.False(t, accounts[0].Credential)
	require.True(t, accounts[0].Ready)
	sources.Upsert(tokenauth.Descriptor{Key: tokenauth.Key{Platform: "github", Host: "github.com", Scope: "owner:example"}, Candidates: []tokenauth.Candidate{{Kind: tokenauth.SourceKindGitHubApp, InstallationID: 1}}})
	accounts, _ = srv.providerAccounts("", "")
	require.False(t, accounts[0].Credential)
	require.True(t, accounts[0].Ready)
}
