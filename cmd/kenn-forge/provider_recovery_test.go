package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gitlab "gitlab.com/gitlab-org/api/client-go/v3"

	"go.kenn.io/forge/githubapp"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitealike"
)

// scriptedIdentityResolver fails its first calls with errs, in order, and
// resolves the configured token's identity after that.
type scriptedIdentityResolver struct {
	errs  []error
	calls *atomic.Int32
	token *string
}

func (r scriptedIdentityResolver) ResolvePAT(
	ctx context.Context, host string, source tokenauth.Source,
) (github.GitHubIdentity, string, error) {
	call := int(r.calls.Add(1)) - 1
	if call < len(r.errs) {
		return github.GitHubIdentity{}, "", r.errs[call]
	}
	token, err := source.Token(tokenauth.WithMutationAuth(ctx))
	if err != nil {
		return github.GitHubIdentity{}, "", err
	}
	if r.token != nil {
		*r.token = token
	}
	return github.GitHubIdentity{Key: github.IdentityKey{Host: host, Principal: "user:7"}}, token, nil
}

func identityLookupResponse(status int) *http.Response {
	return &http.Response{
		StatusCode: status,
		Request: &http.Request{
			Method: http.MethodGet,
			URL:    &url.URL{Scheme: "https", Host: "api.github.com", Path: "/user"},
		},
	}
}

type recoveryHarness struct {
	cfg      *config.Config
	syncer   *github.Syncer
	recovery *providerHostRecovery
	waits    []time.Time
	started  []string
	failures map[string]error
}

// startDegraded boots the provider plane the way serve does, with one GitHub
// host whose identity lookups follow resolver.
func startDegraded(t *testing.T, resolver github.IdentityResolver, now time.Time) *recoveryHarness {
	t.Helper()
	t.Setenv("ORG_A_TOKEN", "synthetic-token")
	cfg := &config.Config{
		SyncInterval: "5m", Host: "127.0.0.1", Port: 8091, BasePath: "/",
		Activity: config.Activity{ViewMode: "flat", TimeRange: "7d"},
		Repos:    []config.Repo{{Owner: "org-a", Name: "one"}},
		GitHubOwnerTokens: []config.GitHubOwnerTokenConfig{{
			Host: "github.com", Owner: "org-a", TokenEnv: "ORG_A_TOKEN",
		}},
	}
	require.NoError(t, cfg.Validate())
	database := dbtest.Open(t)
	set := tokenauth.NewSourceSet(tokenauth.Options{})
	planes, err := buildServeControlPlanes(
		t.Context(), database, cfg, set, defaultProviderFactories(), resolver, false,
	)
	require.NoError(t, err)
	control := planes.Provider
	h := &recoveryHarness{cfg: cfg, failures: planes.HostFailures}
	h.syncer = github.NewSyncerWithRegistry(
		control.registry, database, nil, nil, time.Minute,
		control.rateTrackers, control.budgets,
	)
	h.recovery = &providerHostRecovery{
		database: database, withConfig: currentConfig(cfg), restartRequired: restartRequiredSince(cfg), set: set,
		factories: defaultProviderFactories(), resolver: resolver,
		syncer: h.syncer, quota: control.quotaRegistry, git: planes.GitRoutes,
		now: func() time.Time { return now },
		wait: func(_ context.Context, at time.Time) bool {
			h.waits = append(h.waits, at)
			return true
		},
		onStarted: func(_ context.Context, kind platform.Kind, host string) {
			h.started = append(h.started, providerHostKey(string(kind), host))
		},
	}
	return h
}

func TestRateLimitedGitHubHostStartsAfterReset(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	reset := now.Add(4 * time.Minute)
	calls := &atomic.Int32{}
	h := startDegraded(t, scriptedIdentityResolver{calls: calls, errs: []error{
		&gh.RateLimitError{
			Rate:     gh.Rate{Reset: gh.Timestamp{Time: reset}},
			Response: identityLookupResponse(http.StatusForbidden), //nolint:bodyclose // identityLookupResponse constructs metadata with a nil body.
			Message:  "API rate limit exceeded",
		},
	}}, now)
	key := providerHostKey("github", "github.com")
	require.Contains(h.failures, key)

	loop := h.recovery.begin(key, h.failures[key])
	require.NotNil(loop, "a rate limit clears on its own, so the host is retried")
	outage, ok := h.syncer.ProviderHostOutage(platform.KindGitHub, "github.com")
	require.True(ok)
	assert.Equal(github.ProviderHostOutage{Reason: "rate limit exceeded", RetryAt: reset}, outage)
	_, err := h.syncer.ProviderCapabilities(platform.KindGitHub, "github.com")
	require.ErrorIs(err, platform.ErrProviderNotConfigured)

	loop(t.Context())

	assert.Equal([]time.Time{reset}, h.waits, "the retry waits for the provider's reset time")
	caps, err := h.syncer.ProviderCapabilities(platform.KindGitHub, "github.com")
	require.NoError(err)
	assert.True(caps.MergeMutation)
	_, err = h.syncer.SyncRegistry().MergeRequestReader(platform.KindGitHub, "github.com")
	require.NoError(err, "sync reads see the started host")
	assert.NotNil(h.syncer.GitHubRouters()["github.com"])
	_, ok = h.syncer.ProviderHostOutage(platform.KindGitHub, "github.com")
	assert.False(ok)
	assert.Equal([]string{key}, h.started)
}

func TestUnreachableGitHubHostRetriesWithGrowingWaits(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	unreachable := &url.Error{Op: "Get", URL: "https://api.github.com/user", Err: &net.OpError{
		Op: "dial", Net: "tcp", Err: errors.New("connection refused"),
	}}
	calls := &atomic.Int32{}
	h := startDegraded(t, scriptedIdentityResolver{calls: calls, errs: []error{
		unreachable, unreachable,
	}}, now)
	key := providerHostKey("github", "github.com")

	loop := h.recovery.begin(key, h.failures[key])
	require.NotNil(loop)
	loop(t.Context())

	assert.Equal([]time.Time{now.Add(30 * time.Second), now.Add(time.Minute)}, h.waits)
	_, err := h.syncer.ProviderCapabilities(platform.KindGitHub, "github.com")
	require.NoError(err)
}

type giteaHarness struct {
	cfg      *config.Config
	key      string
	syncer   *github.Syncer
	recovery *providerHostRecovery
	waits    []time.Time
	failures map[string]error
}

// startDegradedGitea boots the provider plane the way serve does, with one
// Gitea host served by handler and authenticated with GITEA_TOKEN.
func startDegradedGitea(t *testing.T, handler http.Handler, now time.Time) *giteaHarness {
	t.Helper()
	fake := httptest.NewServer(handler)
	t.Cleanup(fake.Close)
	cfg := &config.Config{
		SyncInterval: "5m", Host: "127.0.0.1", Port: 8091, BasePath: "/",
		Activity: config.Activity{ViewMode: "flat", TimeRange: "7d"},
		Platforms: []config.PlatformConfig{{
			Type: "gitea", Host: "gitea.test", BaseURL: fake.URL,
			AllowInsecure: true, TokenEnv: "GITEA_TOKEN",
		}},
		Repos: []config.Repo{{
			Owner: "team", Name: "service", Platform: "gitea", PlatformHost: "gitea.test",
		}},
	}
	require.NoError(t, cfg.Validate())
	database := dbtest.Open(t)
	set := tokenauth.NewSourceSet(tokenauth.Options{})
	planes, err := buildServeControlPlanes(
		t.Context(), database, cfg, set, defaultProviderFactories(), nil, false,
	)
	require.NoError(t, err)
	h := &giteaHarness{
		cfg: cfg, key: providerHostKey("gitea", "gitea.test"), failures: planes.HostFailures,
	}
	require.Contains(t, h.failures, h.key)
	h.syncer = github.NewSyncerWithRegistry(
		planes.Provider.registry, database, nil, nil, time.Minute,
		planes.Provider.rateTrackers, planes.Provider.budgets,
	)
	h.recovery = &providerHostRecovery{
		database: database, withConfig: currentConfig(cfg), restartRequired: restartRequiredSince(cfg),
		set: set, factories: defaultProviderFactories(),
		syncer: h.syncer, quota: planes.Provider.quotaRegistry, git: planes.GitRoutes,
		now: func() time.Time { return now },
		wait: func(_ context.Context, at time.Time) bool {
			h.waits = append(h.waits, at)
			return true
		},
		onStarted: func(context.Context, platform.Kind, string) {},
	}
	return h
}

// giteaVersionAfterOutage answers the version probe with a 503 first, then
// with a version for requests that carry token.
func giteaVersionAfterOutage(token string) http.Handler {
	calls := &atomic.Int32{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/version" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
			return
		}
		if r.Header.Get("Authorization") != "token "+token {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"1.26.0"}`))
	})
}

func TestGiteaHostStartsAfterServerErrorClears(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	t.Setenv("GITEA_TOKEN", "synthetic-token")
	now := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	h := startDegradedGitea(t, giteaVersionAfterOutage("synthetic-token"), now)

	loop := h.recovery.begin(h.key, h.failures[h.key])
	require.NotNil(loop)
	outage, ok := h.syncer.ProviderHostOutage(platform.KindGitea, "gitea.test")
	require.True(ok)
	assert.Equal("the provider returned a server error", outage.Reason)
	loop(t.Context())

	assert.Equal([]time.Time{now.Add(30 * time.Second)}, h.waits)
	_, err := h.syncer.SyncRegistry().RepositoryReader(platform.KindGitea, "gitea.test")
	require.NoError(err)
	_, ok = h.syncer.ProviderHostOutage(platform.KindGitea, "gitea.test")
	assert.False(ok)
}

func TestRecoveredGiteaHostUsesTokenRotatedDuringOutage(t *testing.T) {
	require := require.New(t)
	t.Setenv("GITEA_TOKEN", "synthetic-old-token")
	t.Setenv("GITEA_ROTATED_TOKEN", "synthetic-new-token")
	now := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	h := startDegradedGitea(t, giteaVersionAfterOutage("synthetic-new-token"), now)
	current := configreload.CloneReloadedConfig(h.cfg)
	current.Platforms[0].TokenEnv = "GITEA_ROTATED_TOKEN"
	h.recovery.withConfig = currentConfig(&current)

	loop := h.recovery.begin(h.key, h.failures[h.key])
	require.NotNil(loop)
	loop(t.Context())

	_, err := h.syncer.SyncRegistry().RepositoryReader(platform.KindGitea, "gitea.test")
	require.NoError(err, "the host starts with the token the reloaded config names")
}

func TestRecoveredHostStaysDownWhenStartupSettingsChanged(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	t.Setenv("GITEA_TOKEN", "synthetic-token")
	now := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	h := startDegradedGitea(t, giteaVersionAfterOutage("synthetic-token"), now)
	current := configreload.CloneReloadedConfig(h.cfg)
	current.Platforms[0].BaseURL = "https://gitea-moved.example.test"
	h.recovery.withConfig = currentConfig(&current)
	// Stop after a few attempts so a regression fails instead of retrying the
	// unreachable moved host forever.
	h.recovery.wait = func(_ context.Context, at time.Time) bool {
		h.waits = append(h.waits, at)
		return len(h.waits) <= 3
	}

	loop := h.recovery.begin(h.key, h.failures[h.key])
	require.NotNil(loop)
	loop(t.Context())

	assert.Len(h.waits, 1, "a change that needs a restart ends the retries")
	outage, ok := h.syncer.ProviderHostOutage(platform.KindGitea, "gitea.test")
	require.True(ok)
	assert.Equal(github.ProviderHostOutage{
		Reason: "its settings changed",
	}, outage)
}

func TestRecoveredHostGetsCurrentBudgetCeiling(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	calls := &atomic.Int32{}
	h := startDegraded(t, scriptedIdentityResolver{calls: calls, errs: []error{
		&gh.RateLimitError{
			Rate:     gh.Rate{Reset: gh.Timestamp{Time: now.Add(time.Minute)}},
			Response: identityLookupResponse(http.StatusForbidden), //nolint:bodyclose // identityLookupResponse constructs metadata with a nil body.
			Message:  "API rate limit exceeded",
		},
	}}, now)
	current := configreload.CloneReloadedConfig(h.cfg)
	current.SyncBudgetPerHour = 1200
	h.recovery.withConfig = currentConfig(&current)
	key := providerHostKey("github", "github.com")

	loop := h.recovery.begin(key, h.failures[key])
	require.NotNil(loop)
	loop(t.Context())

	recovered := 0
	for rateKey, budget := range h.syncer.Budgets() {
		if h.syncer.RateTrackers()[rateKey].Provider() == "github" {
			assert.Equal(1200, budget.Limit(), rateKey)
			recovered++
		}
	}
	require.Positive(recovered)
}

func TestRejectedGitHubCredentialStaysUnavailable(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	calls := &atomic.Int32{}
	h := startDegraded(t, scriptedIdentityResolver{calls: calls, errs: []error{
		&gh.ErrorResponse{
			Response: identityLookupResponse(http.StatusUnauthorized), //nolint:bodyclose // identityLookupResponse constructs metadata with a nil body.
			Message:  "Bad credentials",
		},
	}}, now)
	key := providerHostKey("github", "github.com")

	loop := h.recovery.begin(key, h.failures[key])

	assert.Nil(loop, "a rejected credential needs a configuration change")
	outage, ok := h.syncer.ProviderHostOutage(platform.KindGitHub, "github.com")
	require.True(ok)
	assert.Equal(github.ProviderHostOutage{Reason: "the provider rejected the credential"}, outage)
	assert.Equal(int32(1), calls.Load())
}

func TestClassifyProviderStartFailure(t *testing.T) {
	now := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		err  error
		want providerStartFailure
	}{{
		name: "App token mint rate limited",
		err: &githubapp.StatusError{StatusCode: http.StatusForbidden, Header: http.Header{
			"X-Ratelimit-Remaining": {"0"},
			"X-Ratelimit-Reset":     {"1772618700"},
		}},
		want: providerStartFailure{
			transient: true, reason: "rate limit exceeded",
			resetAt: time.Unix(1772618700, 0).UTC(),
		},
	}, {
		name: "provider server error",
		err:  &githubapp.StatusError{StatusCode: http.StatusBadGateway},
		want: providerStartFailure{transient: true, reason: "the provider returned a server error"},
	}, {
		name: "secondary rate limit",
		err: &gh.AbuseRateLimitError{
			Response:   identityLookupResponse(http.StatusForbidden), //nolint:bodyclose // identityLookupResponse constructs metadata with a nil body.
			RetryAfter: new(90 * time.Second),
		},
		want: providerStartFailure{
			transient: true, reason: "rate limit exceeded", resetAt: now.Add(90 * time.Second),
		},
	}, {
		name: "DNS failure",
		err:  &url.Error{Op: "Get", URL: "https://forge.example.test", Err: &net.DNSError{Err: "no such host", Name: "forge.example.test"}},
		want: providerStartFailure{transient: true, reason: "the provider could not be reached"},
	}, {
		name: "connection closed before a response",
		err:  &url.Error{Op: "Get", URL: "https://forge.example.test", Err: io.EOF},
		want: providerStartFailure{transient: true, reason: "the provider could not be reached"},
	}, {
		name: "missing credential",
		err:  tokenauth.ErrMissingToken,
		want: providerStartFailure{reason: "no credential is available"},
	}, {
		name: "unclassified",
		err:  errors.New("unexpected response"),
		want: providerStartFailure{reason: "it failed to start"},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, classifyProviderStartFailure(tc.err, now))
		})
	}
}

func TestUpstreamClosingConnectionIsRetried(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if !assert.NoError(t, err) {
			return
		}
		_ = conn.Close() // closing before any response is the scenario under test
	}))
	defer upstream.Close()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.URL, nil)
	require.NoError(t, err)
	response, err := upstream.Client().Do(request)
	if response != nil {
		_ = response.Body.Close()
	}
	require.Error(t, err)
	failure := classifyProviderStartFailure(err, time.Now())
	assert.True(t, failure.transient, "an upstream dropping the connection can clear on its own: %v", err)
}

// restartRequiredSince compares against the startup snapshot of boot, as the
// server does.
func restartRequiredSince(boot *config.Config) func(*config.Config, platform.Kind, string) bool {
	snapshot := configreload.SnapshotStartupConfig(boot)
	return func(cfg *config.Config, kind platform.Kind, host string) bool {
		return snapshot.ProviderHostRestartRequired(cfg, string(kind), host)
	}
}

// currentConfig stands in for the server's reload-locked configuration.
func currentConfig(cfg *config.Config) func(context.Context, func(*config.Config) error) error {
	return func(_ context.Context, fn func(*config.Config) error) error { return fn(cfg) }
}

func TestValidateGitHubAccountChecksRunningIdentity(t *testing.T) {
	key := tokenauth.Key{Platform: "github", Host: "github.com"}
	routes := &gitStartup{githubRoutes: map[tokenauth.Key]gitCredentialRoute{}}
	calls := &atomic.Int32{}
	var token string
	recovery := &providerHostRecovery{resolver: scriptedIdentityResolver{calls: calls, token: &token}, git: routes}
	for _, tc := range []struct {
		name      string
		principal string
		owner     string
		wantError bool
	}{
		{name: "no running identity"},
		{name: "same account", principal: "user:7"},
		{name: "different account", principal: "user:8", wantError: true},
		{name: "different account, organization token", principal: "user:8", owner: "org-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := github.IdentityKey{}
			if tc.principal != "" {
				identity = github.IdentityKey{Host: "github.com", Principal: tc.principal}
			}
			routes.githubRoutes[key] = gitCredentialRoute{identityBound: true, writeIdentity: identity}
			calls.Store(0)
			_, err := recovery.validateAccount(t.Context(), &config.Config{}, "github", "github.com", tc.owner, "example-token")
			require.Equal(t, int32(1), calls.Load())
			require.Equal(t, "example-token", token)
			if tc.wantError {
				require.ErrorContains(t, err, "different GitHub account")
				require.ErrorContains(t, err, "did not save")
				require.ErrorContains(t, err, "before restarting")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestLateProviderCredentialRoute(t *testing.T) {
	t.Setenv("FORGE_LATE_TOKEN", "example-token")
	const host = "code.example.org"
	set := tokenauth.NewSourceSet(tokenauth.Options{})
	routes, err := buildGitStartup(&config.Config{}, set)
	require.NoError(t, err)
	manager := gitclone.New(t.TempDir(), routes)
	require.Error(t, manager.RequireCredentialRoute(t.Context(), "forgejo", host, "team", "project"))
	cfg := &config.Config{Platforms: []config.PlatformConfig{{Type: "forgejo", Host: host, TokenEnv: "FORGE_LATE_TOKEN"}}}
	routes.ApplyProviderConfig(cfg, set, "forgejo", host)
	require.NoError(t, manager.RequireCredentialRoute(t.Context(), "forgejo", host, "team", "project"))
	token, err := routes.SourceForRepo("forgejo", host, "team", "project").Token(t.Context())
	require.NoError(t, err)
	require.Equal(t, "example-token", token)
	t.Setenv("FORGE_OTHER_TOKEN", "other-token")
	cfg = &config.Config{Platforms: []config.PlatformConfig{{Type: "forgejo", Host: host, TokenEnv: "FORGE_LATE_TOKEN"}, {Type: "gitlab", Host: host, TokenEnv: "FORGE_OTHER_TOKEN"}}}
	routes.ApplyProviderConfig(cfg, set, "forgejo", host)
	routes.ApplyProviderConfig(cfg, set, "gitlab", host)
	other, err := routes.SourceForRepo("gitlab", host, "team", "project").Token(t.Context())
	require.NoError(t, err)
	require.Equal(t, "other-token", other)
	_, err = routes.FallbackSource(host).Token(t.Context())
	require.ErrorIs(t, err, tokenauth.ErrMissingToken)
}

func TestAccountLookupProviderErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		want   string
	}{
		{401, "401"},
		{403, "permissions"},
		{502, "server error"},
	} {
		err := accountLookupError("gitlab", "gitlab.com", &platform.Error{Provider: platform.KindGitLab, Err: &gitlab.ErrorResponse{StatusCode: tc.status, Message: "private-token"}})
		require.ErrorContains(t, err, tc.want)
		assert.NotContains(t, err.Error(), "private-token")
	}
	// Gitea and Forgejo can reject the token during the initial version request.
	for _, kind := range []string{"gitea", "forgejo"} {
		recovery := &providerHostRecovery{factories: map[string]providerFactory{
			kind: func(context.Context, providerFactoryInput) (providerFactoryOutput, error) {
				return providerFactoryOutput{}, &gitealike.HTTPError{StatusCode: 401, Message: "private-token"}
			},
		}}
		_, err := recovery.validateAccount(t.Context(), &config.Config{}, kind, "code.example.org", "", "private-token")
		require.ErrorContains(t, err, "401")
		assert.NotContains(t, err.Error(), "private-token")
	}
}

func TestValidateAccountLogsLookupFailure(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	var lookedUp atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/version":
			_, _ = io.WriteString(w, `{"version":"1.26.0"}`)
		case "/api/v1/user":
			lookedUp.Store(true)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"provider detail: private-token"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	cfg := &config.Config{Platforms: []config.PlatformConfig{{
		Type: "gitea", Host: "gitea.test", BaseURL: upstream.URL, AllowInsecure: true,
	}}}
	recovery := &providerHostRecovery{factories: defaultProviderFactories()}
	_, err := recovery.validateAccount(t.Context(), cfg, "gitea", "gitea.test", "", "private-token")
	require.True(t, lookedUp.Load())
	require.ErrorContains(t, err, "401")
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), `reason="The provider rejected the token`)
	assert.Contains(t, logs.String(), "status=401")
	assert.Contains(t, logs.String(), "certificate_error=false")
	assert.NotContains(t, logs.String(), "provider detail")
	assert.NotContains(t, logs.String(), "private-token")

	logs.Reset()
	_ = accountLookupError("github", "github.com", &url.Error{Err: &tls.CertificateVerificationError{Err: errors.New("provider detail")}})
	assert.Contains(t, logs.String(), "certificate_error=true")
	assert.NotContains(t, logs.String(), "status=")
	assert.NotContains(t, logs.String(), "provider detail")
}

func TestValidateAccountExplainsLookupFailure(t *testing.T) {
	t.Parallel()
	refused := func(status int) error {
		return &gh.ErrorResponse{
			Response: identityLookupResponse(status), //nolint:bodyclose // identityLookupResponse constructs metadata with a nil body.
			Message:  "private-token",
		}
	}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"invalid token", refused(401), "401"},
		{"permissions", refused(403), "permissions"},
		{"rate limit", &gh.RateLimitError{Message: "private-token"}, "rate limit"},
		{"too many requests", refused(429), "rate limit"},
		{"server error", refused(502), "server error"},
		{"timeout", context.DeadlineExceeded, "network connection"},
		{"unknown", errors.New("private-token"), "its certificate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recovery := &providerHostRecovery{resolver: scriptedIdentityResolver{calls: &atomic.Int32{}, errs: []error{tc.err}}}
			_, err := recovery.validateAccount(t.Context(), &config.Config{}, "github", "github.com", "", "private-token")
			require.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), "private-token")
		})
	}
}
