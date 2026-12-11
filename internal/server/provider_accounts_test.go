package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/accountsapi"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

func TestConnectAccountStartsHostDuringReload(t *testing.T) {
	t.Run("forgejo", func(t *testing.T) {
		dir := t.TempDir()
		content := fmt.Sprintf("data_dir = %q\n%s\n[[repos]]\nowner = \"group\"\nname = \"project\"\nplatform = \"forgejo\"\nplatform_host = \"code.example.org\"\n", dir, serverfake.DefaultTestConfigContent)
		var calls int
		sources := tokenauth.NewSourceSet(tokenauth.Options{GitHubCLI: func(context.Context, string) (string, error) {
			calls++
			return "", nil
		}})
		sources.Upsert(tokenauth.Descriptor{Key: tokenauth.Key{Platform: "github", Host: "github.com"}, Candidates: []tokenauth.Candidate{{Kind: tokenauth.SourceKindGitHubCLI, Host: "github.com"}}})
		srv, _, cfgPath, syncer := setupTestServerWithConfigContentAndOptions(t, content, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true, TokenSources: sources})
		require.Same(t, &srv.configReloadMu, srv.accountsAPI.Lock)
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
		srv.viewerLoginCache = map[string]authapi.ViewerLoginCacheEntry{"forgejo\x00code.example.org\x00provider-host": {}}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"forgejo","host":"code.example.org","token":"example-token"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Host = "127.0.0.1:8091"
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		require.Empty(t, srv.viewerLoginCache)
		require.Contains(t, res.Body.String(), `"ready":true`)
		require.Equal(t, 1, starts)
		require.Zero(t, calls)
		listReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/accounts", nil)
		listReq.Host = "127.0.0.1:8091"
		srv.ServeHTTP(httptest.NewRecorder(), listReq)
		require.Positive(t, calls)
		loaded, err := config.Load(cfgPath)
		require.NoError(t, err)
		require.False(t, srv.bootCfgSnapshot.RestartRequiredFor(loaded))
	})

	t.Run("github", testGitHubAccountStartsHostDuringReload)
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

func TestConnectGitHubAccountIgnoresUnrelatedPendingRestart(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "provider-tokens", "github-github.com.token")
	content := fmt.Sprintf("data_dir = %q\n%s\n[[platforms]]\ntype = \"github\"\nhost = \"github.com\"\ntoken_file = %q\n", dir, serverfake.DefaultTestConfigContent, tokenPath)
	srv, _, _, syncer := setupTestServerWithConfigContent(t, content, &serverfake.MockGH{})
	srv.tokenSources = tokenauth.NewSourceSet(tokenauth.Options{})
	route := &ghclient.Route{
		Key:           ghclient.RouteKey{Host: "github.com"},
		Client:        &serverfake.MockGH{},
		WriteIdentity: ghclient.IdentityKey{Host: "github.com", Principal: "user:123"},
	}
	router, err := ghclient.NewHostRouter("github.com", route)
	require.NoError(t, err)
	syncer.SetGitHubRouters(map[string]*ghclient.HostRouter{"github.com": router})
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(context.Context, *config.Config, string, string) error { return nil })
	srv.cfgMu.Lock()
	srv.cfg.SyncInterval = "37m"
	srv.cfgMu.Unlock()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"github","host":"github.com","token":"example-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), `"restartRequired":false`)
}

func TestConnectGitHubAccountReportsRestartWithoutRouter(t *testing.T) {
	dir := t.TempDir()
	content := fmt.Sprintf("data_dir = %q\n%s\n", dir, serverfake.DefaultTestConfigContent)
	srv, _, _, syncer := setupTestServerWithConfigContent(t, content, &serverfake.MockGH{})
	srv.tokenSources = tokenauth.NewSourceSet(tokenauth.Options{})
	syncer.SetGitHubRouters(map[string]*ghclient.HostRouter{})
	srv.SetProviderAccountConnector(
		func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil },
		func(context.Context, *config.Config, string, string) error { return nil },
	)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"github","host":"github.com","token":"example-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), `"restartRequired":true`)
}

func TestConnectAccountReportsRestartWhenHostFailsToStart(t *testing.T) {
	dir := t.TempDir()
	content := fmt.Sprintf("data_dir = %q\n%s\n[[repos]]\nowner = \"group\"\nname = \"project\"\nplatform = \"forgejo\"\nplatform_host = \"code.example.org\"\n", dir, serverfake.DefaultTestConfigContent)
	srv, _, _, _ := setupTestServerWithConfigContent(t, content, &serverfake.MockGH{})
	srv.SetProviderAccountConnector(
		func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil },
		func(context.Context, *config.Config, string, string) error { return errors.New("start failed") },
	)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"forgejo","host":"code.example.org","token":"example-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), `"restartRequired":true`)
}

func TestStartCredentialedHostsAppliesCloneHTTPPolicy(t *testing.T) {
	for _, allow := range []bool{false, true} {
		t.Run(fmt.Sprintf("allow=%t", allow), func(t *testing.T) {
			dir := t.TempDir()
			content := fmt.Sprintf("data_dir = %q\n%s\n", dir, serverfake.DefaultTestConfigContent)
			clones := gitclone.New(t.TempDir(), nil)
			srv, _, cfgPath, syncer := setupTestServerWithConfigContentAndOptions(t, content, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true, Clones: clones})
			srv.SetProviderAccountConnector(nil, func(_ context.Context, _ *config.Config, kind, host string) error {
				provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.Kind(kind), Host: host}}
				return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
			})
			clones.SetAllowInsecureHTTP("gitea", "git.example.org", !allow)
			content += fmt.Sprintf("[[platforms]]\ntype = \"gitea\"\nhost = \"git.example.org\"\nallow_insecure = %t\n", allow)
			require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))
			require.True(t, srv.configreload.ApplyConfigChange(t.Context()).Valid)
			require.Equal(t, allow, clones.AllowsInsecureHTTP("gitea", "git.example.org"))
		})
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

func newAccountRepairServer(t *testing.T, content string) (*Server, string, *ghclient.Syncer) {
	t.Helper()
	sources := tokenauth.NewSourceSet(tokenauth.Options{})
	srv, _, cfgPath, syncer := setupTestServerWithConfigContentAndOptions(t, content, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true, TokenSources: sources})
	for _, plan := range srv.cfg.ProviderTokenSources() {
		sources.Upsert(plan.Descriptor)
	}
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) { return "user", nil }, func(_ context.Context, _ *config.Config, kind, host string) error {
		provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.Kind(kind), Host: host}}
		return syncer.AddProviderHost(platform.Kind(kind), host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}})
	})
	return srv, cfgPath, syncer
}

func platformTokenFile(cfg *config.Config, kind, host string) string {
	for _, p := range cfg.Platforms {
		if p.Type == kind && strings.EqualFold(p.Host, host) {
			return p.TokenFile
		}
	}
	return ""
}

func connectAccountRequest(t *testing.T, srv *Server, kind, host string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(fmt.Sprintf(`{"kind":%q,"host":%q,"token":"example-token"}`, kind, host)))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	return res
}

func TestConnectAccountSucceedsWhileAnotherCredentialIsBroken(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "existing.token")
	require.NoError(t, os.WriteFile(tokenPath, []byte("token"), 0o600))
	content := fmt.Sprintf("data_dir = %q\n%s\n[[platforms]]\ntype = \"github\"\nhost = \"github.com\"\ntoken_file = %q\n", dir, serverfake.DefaultTestConfigContent, tokenPath)
	srv, cfgPath, _ := newAccountRepairServer(t, content)
	first := connectAccountRequest(t, srv, "forgejo", "first.example.org")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	require.NoError(t, os.WriteFile(tokenPath, nil, 0o600))
	res := connectAccountRequest(t, srv, "forgejo", "second.example.org")
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	loaded, err := config.Load(cfgPath)
	require.NoError(t, err)
	require.NotEmpty(t, platformTokenFile(loaded, "forgejo", "second.example.org"))
	require.NotEmpty(t, platformTokenFile(srv.cfg, "forgejo", "second.example.org"))
	listReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/accounts", nil)
	listReq.Host = "127.0.0.1:8091"
	listRes := httptest.NewRecorder()
	srv.ServeHTTP(listRes, listReq)
	var listed struct {
		Accounts []accountsapi.Account `json:"accounts"`
	}
	require.NoError(t, json.Unmarshal(listRes.Body.Bytes(), &listed))
	var github *accountsapi.Account
	for i := range listed.Accounts {
		if listed.Accounts[i].Kind == "github" && listed.Accounts[i].Host == "github.com" {
			github = &listed.Accounts[i]
		}
	}
	require.NotNil(t, github, listRes.Body.String())
	require.False(t, github.Ready)
	require.Equal(t, "no credential is available", github.Reason)
}

func TestConnectAccountRepairsItsOwnBrokenCredential(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "existing.token")
	require.NoError(t, os.WriteFile(tokenPath, nil, 0o600))
	content := fmt.Sprintf("data_dir = %q\n%s\n[[platforms]]\ntype = \"github\"\nhost = \"github.com\"\ntoken_file = %q\n", dir, serverfake.DefaultTestConfigContent, tokenPath)
	srv, cfgPath, _ := newAccountRepairServer(t, content)
	res := connectAccountRequest(t, srv, "github", "github.com")
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	loaded, err := config.Load(cfgPath)
	require.NoError(t, err)
	require.NotEmpty(t, platformTokenFile(loaded, "github", "github.com"))
	listReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/accounts", nil)
	listReq.Host = "127.0.0.1:8091"
	listRes := httptest.NewRecorder()
	srv.ServeHTTP(listRes, listReq)
	var listed struct {
		Accounts []accountsapi.Account `json:"accounts"`
	}
	require.NoError(t, json.Unmarshal(listRes.Body.Bytes(), &listed))
	var github *accountsapi.Account
	for i := range listed.Accounts {
		if listed.Accounts[i].Kind == "github" && listed.Accounts[i].Host == "github.com" {
			github = &listed.Accounts[i]
		}
	}
	require.NotNil(t, github, listRes.Body.String())
	require.True(t, github.Ready)
}

func TestConnectAccountSucceedsWhileOwnerCredentialIsBroken(t *testing.T) {
	dir := t.TempDir()
	content := fmt.Sprintf("data_dir = %q\n%s\n[[github_owner_tokens]]\nowner = \"acme\"\ntoken_file = %q\n", dir, serverfake.DefaultTestConfigContent, filepath.Join(dir, "missing-owner.token"))
	srv, cfgPath, _ := newAccountRepairServer(t, content)
	res := connectAccountRequest(t, srv, "github", "github.com")
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	loaded, err := config.Load(cfgPath)
	require.NoError(t, err)
	require.NotEmpty(t, platformTokenFile(loaded, "github", "github.com"))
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
	sources.Upsert(tokenauth.Descriptor{Key: tokenauth.Key{Platform: "github", Host: "github.com", Scope: "owner:example"}, Candidates: []tokenauth.Candidate{{Kind: tokenauth.SourceKindGitHubApp, AppID: 1, InstallationID: 1, FilePath: filepath.Join(t.TempDir(), "app-key")}}})
	accounts, _ = srv.providerAccounts("", "")
	require.False(t, accounts[0].Credential)
	require.True(t, accounts[0].Ready)
}
