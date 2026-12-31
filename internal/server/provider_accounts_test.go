package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/operationapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/secrettest"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/tangled"
)

func TestConnectAccountStartsHostDuringReload(t *testing.T) {
	t.Run("forgejo", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Chmod(dir, 0o700))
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
		srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string, string) (string, error) {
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

type accountConnectProbeClient struct {
	*serverfake.MockGH
	err   error
	calls int
}

func (c *accountConnectProbeClient) ProbeWriteCredential(context.Context) error {
	c.calls++
	return c.err
}

func TestConnectGitHubAccountReportsMissingWriteIdentity(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprintf("bound=%t", bound), func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.Chmod(dir, 0o700))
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
			srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string, string) (string, error) {
				return "user", nil
			}, func(context.Context, *config.Config, string, string) error { return nil })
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

func TestConnectGitHubAccountClearsCachedWriteCredential(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	tokenPath := filepath.Join(dir, "provider-tokens", "github-github.com.token")
	content := fmt.Sprintf("data_dir = %q\n%s\n[[platforms]]\ntype = \"github\"\nhost = \"github.com\"\ntoken_file = %q\n", dir, serverfake.DefaultTestConfigContent, tokenPath)
	srv, _, _, syncer := setupTestServerWithConfigContent(t, content, &serverfake.MockGH{})
	srv.tokenSources = tokenauth.NewSourceSet(tokenauth.Options{})
	client := &accountConnectProbeClient{MockGH: &serverfake.MockGH{}, err: tokenauth.ErrMissingToken}
	route := &ghclient.Route{Key: ghclient.RouteKey{Host: "github.com"}, Client: client, WriteIdentity: ghclient.IdentityKey{Host: "github.com", Principal: "user:123"}}
	router, err := ghclient.NewHostRouter("github.com", route)
	require.NoError(t, err)
	syncer.SetGitHubRouters(map[string]*ghclient.HostRouter{"github.com": router})
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string, string) (string, error) {
		return "user", nil
	}, func(context.Context, *config.Config, string, string) error { return nil })
	repo := db.Repo{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget"}
	require.Equal(t, operationapi.AvailabilityCodeMissingWriteCredential, srv.WriteCredentialGateForRepo(repo).Code)
	require.Equal(t, operationapi.AvailabilityCodeMissingWriteCredential, srv.WriteCredentialGateForRepo(repo).Code)
	require.Equal(t, 1, client.calls)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"github","host":"github.com","token":"example-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	client.err = nil
	require.Empty(t, srv.WriteCredentialGateForRepo(repo).Code)
	require.Equal(t, 2, client.calls)
}

func TestConnectGitHubAccountIgnoresUnrelatedPendingRestart(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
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
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string, string) (string, error) {
		return "user", nil
	}, func(context.Context, *config.Config, string, string) error { return nil })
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
	require.NoError(t, os.Chmod(dir, 0o700))
	content := fmt.Sprintf("data_dir = %q\n%s\n", dir, serverfake.DefaultTestConfigContent)
	srv, _, _, syncer := setupTestServerWithConfigContent(t, content, &serverfake.MockGH{})
	srv.tokenSources = tokenauth.NewSourceSet(tokenauth.Options{})
	syncer.SetGitHubRouters(map[string]*ghclient.HostRouter{})
	srv.SetProviderAccountConnector(
		func(context.Context, *config.Config, string, string, string, string) (string, error) {
			return "user", nil
		},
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
	require.NoError(t, os.Chmod(dir, 0o700))
	content := fmt.Sprintf("data_dir = %q\n%s\n[[repos]]\nowner = \"group\"\nname = \"project\"\nplatform = \"forgejo\"\nplatform_host = \"code.example.org\"\n", dir, serverfake.DefaultTestConfigContent)
	srv, _, _, _ := setupTestServerWithConfigContent(t, content, &serverfake.MockGH{})
	srv.SetProviderAccountConnector(
		func(context.Context, *config.Config, string, string, string, string) (string, error) {
			return "user", nil
		},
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
			require.NoError(t, os.Chmod(dir, 0o700))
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
	require.NoError(t, os.Chmod(dir, 0o700))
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
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string, string) (string, error) {
		return "user", nil
	}, func(_ context.Context, _ *config.Config, kind, host string) error {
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

func TestConnectAccountSucceedsWhileAnotherCredentialIsBroken(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	tokenPath := filepath.Join(dir, "existing.token")
	require.NoError(t, os.WriteFile(tokenPath, nil, 0o600))
	content := fmt.Sprintf("data_dir = %q\n%s\n[[platforms]]\ntype = \"github\"\nhost = \"github.com\"\ntoken_file = %q\n", dir, serverfake.DefaultTestConfigContent, tokenPath)
	sources := tokenauth.NewSourceSet(tokenauth.Options{})
	srv, _, cfgPath, syncer := setupTestServerWithConfigContentAndOptions(t, content, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true, TokenSources: sources})
	for _, plan := range srv.cfg.ProviderTokenSources() {
		sources.Upsert(plan.Descriptor)
	}
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string, string) (string, error) {
		return "user", nil
	}, func(_ context.Context, _ *config.Config, kind, host string) error {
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
	res := connect("second.example.org")
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.True(t, slices.ContainsFunc(srv.cfg.Platforms, func(p config.PlatformConfig) bool {
		return p.Type == "forgejo" && p.Host == "second.example.org" && p.TokenFile != ""
	}))
	before, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	syncer.SetArchiveService(&reloadArchiveLifecycleRecorder{err: errors.New("archive store unavailable")})
	res = connect("third.example.org")
	require.Equal(t, http.StatusBadRequest, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), "archive store unavailable")
	after, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestProviderAccountsReportRejectedToken(t *testing.T) {
	setToken := func(name, token string) tokenauth.Candidate {
		t.Setenv(name, token)
		return tokenauth.Candidate{Kind: tokenauth.SourceKindEnv, EnvName: name}
	}
	cli := rand.Text()
	sources := tokenauth.NewSourceSet(tokenauth.Options{GitHubCLI: func(context.Context, string) (string, error) { return cli, nil }})
	hostToken, orgToken := setToken("REJECTED_TEST_HOST", rand.Text()), setToken("REJECTED_TEST_ORG", "")
	hostKey := tokenauth.Key{Platform: "github", Host: "github.com"}
	orgKey := tokenauth.Key{Platform: "github", Host: "github.com", Scope: "owner:example"}
	sources.Upsert(tokenauth.Descriptor{Key: hostKey, Candidates: []tokenauth.Candidate{hostToken}})
	org := sources.Upsert(tokenauth.Descriptor{Key: orgKey, Candidates: []tokenauth.Candidate{orgToken, hostToken}})
	srv, _, _, _ := setupTestServerWithConfig(t)
	srv.tokenSources = sources

	reject := func(t *testing.T, source tokenauth.Source) {
		t.Helper()
		rt := platform.AuthTransport{Source: source, SetHeader: platform.BearerAuthHeader, RetryOnUnauthorized: true, Base: platform.RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
		})}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+source.Descriptor().Key.Host+"/user", nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
	check := func(reason string) {
		t.Helper()
		accounts, _ := srv.providerAccounts(hostKey.Platform, hostKey.Host)
		require.Len(t, accounts, 1)
		require.True(t, accounts[0].Credential)
		require.Equal(t, reason == "", accounts[0].Ready)
		require.Equal(t, reason, accounts[0].Reason)
	}

	reject(t, org) // empty org token falls back to the host's
	check("Token rejected")
	setToken("REJECTED_TEST_HOST", "rejected-test-host-new") // replaced outside the page, before any sync
	check("")
	setToken("REJECTED_TEST_ORG", "rejected-test-org")
	reject(t, org) // an org's own token doesn't blame the host's
	check("")

	// The host's source caches the CLI token; sync renews it through the org's source.
	cliCandidate := tokenauth.Candidate{Kind: tokenauth.SourceKindGitHubCLI, Host: "github.com"}
	sources.Upsert(tokenauth.Descriptor{Key: hostKey, Candidates: []tokenauth.Candidate{cliCandidate}})
	sources.Upsert(tokenauth.Descriptor{Key: orgKey, Candidates: []tokenauth.Candidate{cliCandidate}})
	check("")
	reject(t, org)
	check("Token rejected")
	cli = "rejected-test-cli-new"
	check("")

	t.Run("enterprise with only organization tokens", func(t *testing.T) {
		key := tokenauth.Key{Platform: "github", Host: "github.example.org"}
		provider := &serverfake.ApiTestGitLabProvider{Ref: platform.RepoRef{Platform: platform.KindGitHub, Host: key.Host, Owner: "example", Name: "widgets", Key: platform.RepositoryIDKey(123)}}
		require.NoError(t, srv.syncer.AddProviderHost(platform.KindGitHub, key.Host, ghclient.ProviderHostWiring{Providers: []platform.Provider{provider}}))
		owner := key
		owner.Scope = "owner:example"
		source := sources.Upsert(tokenauth.Descriptor{Key: owner, Candidates: []tokenauth.Candidate{setToken("ENTERPRISE_ORG", rand.Text())}})
		require.True(t, srv.providerAccount(key).Ready)

		reject(t, source)
		account := srv.providerAccount(key)
		require.False(t, account.Credential)
		require.False(t, account.Ready)
		require.Equal(t, "Token rejected", account.Reason)

		owner.Scope = "owner:other"
		sources.Upsert(tokenauth.Descriptor{Key: owner, Candidates: []tokenauth.Candidate{setToken("ENTERPRISE_OTHER", rand.Text())}})
		account = srv.providerAccount(key)
		require.True(t, account.Ready)
		require.Empty(t, account.Reason)
	})
}

func TestProviderAccountsCredentialAndAppReadiness(t *testing.T) {
	srv, _, _, _ := setupTestServerWithConfig(t)
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.Chmod(filepath.Dir(path), 0o700))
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
	require.NoError(t, os.Chmod(filepath.Dir(ownerPath), 0o700))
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

func TestConnectOrganizationTokenReachesReloadedConfig(t *testing.T) {
	dir := secrettest.Dir(t)
	content := fmt.Sprintf("data_dir = %q\n%s\n", dir, serverfake.DefaultTestConfigContent)
	srv, _, _, _ := setupTestServerWithConfigContent(t, content, &serverfake.MockGH{})
	srv.tokenSources = tokenauth.NewSourceSet(tokenauth.Options{})
	var owners []string
	srv.SetProviderAccountConnector(
		func(_ context.Context, _ *config.Config, _, _, owner, _ string) (string, error) {
			owners = append(owners, owner)
			return "user", nil
		},
		func(context.Context, *config.Config, string, string) error { return nil },
	)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"kind":"github","host":"github.com","owner":"org-a","token":"org-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:8091"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Contains(t, res.Body.String(), `"restartRequired":true`)
	require.Equal(t, []string{"org-a"}, owners)

	loaded, err := config.Load(srv.cfgPath)
	require.NoError(t, err)
	_, ok := loaded.GitHubOwnerTokenFor("github.com", "org-a")
	require.True(t, ok)
}

func TestUnusedTangledStaysOutOfProviderListings(t *testing.T) {
	require := require.New(t)
	tangledCLI := func(context.Context, string, ...string) ([]byte, error) { return nil, tangled.ErrCLINotInstalled }
	database := dbtest.Open(t)
	client, err := tangled.NewClient("tangled.org", http.DefaultTransport, nil, tangledCLI)
	require.NoError(err)
	registry, err := platform.NewRegistry(client)
	require.NoError(err)
	tracker := ghclient.NewPlatformRateTracker(database, "tangled", "tangled.org", "", "rest")
	syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, nil, time.Minute,
		map[string]*ghclient.RateTracker{tracker.BucketKey(): tracker},
		map[string]*ghclient.SyncBudget{tracker.BucketKey(): ghclient.NewSyncBudget(500)})
	t.Cleanup(syncer.Stop)
	srv := New(database, syncer, nil, "/", &config.Config{}, ServerOptions{})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	listings := func() string {
		var bodies strings.Builder
		for _, path := range []string{"/api/v1/accounts", "/api/v1/rate-limits"} {
			res := httptest.NewRecorder()
			srv.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
			require.Equal(http.StatusOK, res.Code, res.Body.String())
			bodies.WriteString(res.Body.String())
		}
		return bodies.String()
	}
	require.NotContains(listings(), "tangled.org")

	key, err := platform.ParseRepositoryDID("did:plc:repowidgets")
	require.NoError(err)
	syncer.SetRepos([]ghclient.RepoRef{{
		Platform: platform.KindTangled, PlatformHost: "tangled.org",
		Owner: "owner.example", Name: "widgets", RepoPath: "owner.example/widgets", Key: key,
	}})
	accounts := httptest.NewRecorder()
	srv.ServeHTTP(accounts, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/accounts", nil))
	require.NotContains(accounts.Body.String(), "tangled.org", "anonymous access has no account")
	// One rate limit pool and one local ceiling.
	require.Equal(2, strings.Count(listings(), `"tangled.org"`))
}
