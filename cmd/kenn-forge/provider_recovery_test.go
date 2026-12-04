package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/githubapp"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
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
	key      string
	syncer   *github.Syncer
	recovery *providerHostRecovery
	waits    []time.Time
	started  []string
}

// newRecoveryHarness prepares the provider plane the way serve does and marks
// key starting; runInitial then makes the background start attempts.
func newRecoveryHarness(
	t *testing.T, cfg *config.Config, key string, resolver github.IdentityResolver, now time.Time,
) *recoveryHarness {
	t.Helper()
	require.NoError(t, cfg.Validate())
	database := dbtest.Open(t)
	set := tokenauth.NewSourceSet(tokenauth.Options{})
	planes, err := prepareServeControlPlanes(t.Context(), database, cfg, set, defaultProviderFactories())
	require.NoError(t, err)
	require.Contains(t, planes.PendingHosts, key)
	h := &recoveryHarness{cfg: cfg, key: key}
	h.syncer = github.NewSyncerWithRegistry(
		planes.Provider.registry, database, nil, nil, time.Minute,
		planes.Provider.rateTrackers, planes.Provider.budgets,
	)
	t.Cleanup(h.syncer.Stop)
	h.recovery = &providerHostRecovery{
		database: database, withConfig: currentConfig(cfg), restartRequired: restartRequiredSince(cfg),
		set: set, factories: defaultProviderFactories(), resolver: resolver,
		syncer: h.syncer, quota: planes.Provider.quotaRegistry, git: planes.GitRoutes,
		now: func() time.Time { return now },
		wait: func(_ context.Context, at time.Time) bool {
			h.waits = append(h.waits, at)
			return true
		},
		onStarted: func(_ context.Context, kind platform.Kind, host string) {
			h.started = append(h.started, providerHostKey(string(kind), host))
			// The syncer never starts here, so mirror main's onStarted
			// without a running syncer and lift the host's startup gate.
			h.syncer.ClearProviderHostOutage(kind, host)
		},
	}
	h.recovery.markStarting(key)
	return h
}

// runInitial makes the host's background start attempts as serve does,
// calling afterFirst once the first attempt's outcome is recorded.
func (h *recoveryHarness) runInitial(t *testing.T, afterFirst func()) {
	t.Helper()
	h.recovery.runInitial(t.Context(), h.key, afterFirst)
}

// startDegraded prepares the provider plane the way serve does, with one
// GitHub host whose identity lookups follow resolver.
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
	return newRecoveryHarness(t, cfg, providerHostKey("github", "github.com"), resolver, now)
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

	var firstOutage github.ProviderHostOutage
	var firstHasOutage bool
	var firstCapsErr error
	h.runInitial(t, func() {
		firstOutage, firstHasOutage = h.syncer.ProviderHostOutage(platform.KindGitHub, "github.com")
		_, firstCapsErr = h.syncer.ProviderCapabilities(platform.KindGitHub, "github.com")
	})

	require.True(firstHasOutage)
	assert.Equal(github.ProviderHostOutage{Reason: "rate limit exceeded", RetryAt: reset}, firstOutage,
		"a rate limit clears on its own, so the host is retried")
	require.ErrorIs(firstCapsErr, platform.ErrProviderNotConfigured)
	assert.Equal([]time.Time{reset}, h.waits, "the retry waits for the provider's reset time")
	caps, err := h.syncer.ProviderCapabilities(platform.KindGitHub, "github.com")
	require.NoError(err)
	assert.True(caps.MergeMutation)
	_, err = h.syncer.SyncRegistry().MergeRequestReader(platform.KindGitHub, "github.com")
	require.NoError(err, "sync reads see the started host")
	assert.NotNil(h.syncer.GitHubRouters()["github.com"])
	_, ok := h.syncer.ProviderHostOutage(platform.KindGitHub, "github.com")
	assert.False(ok)
	assert.Equal([]string{h.key}, h.started)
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

	h.runInitial(t, func() {})

	assert.Equal([]time.Time{now.Add(30 * time.Second), now.Add(time.Minute)}, h.waits)
	_, err := h.syncer.ProviderCapabilities(platform.KindGitHub, "github.com")
	require.NoError(err)
}

// startDegradedGitea prepares the provider plane the way serve does, with one
// Gitea host served by handler and authenticated with GITEA_TOKEN.
func startDegradedGitea(t *testing.T, handler http.Handler, now time.Time) *recoveryHarness {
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
	return newRecoveryHarness(t, cfg, providerHostKey("gitea", "gitea.test"), nil, now)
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

	var firstOutage github.ProviderHostOutage
	var firstHasOutage bool
	h.runInitial(t, func() {
		firstOutage, firstHasOutage = h.syncer.ProviderHostOutage(platform.KindGitea, "gitea.test")
	})

	require.True(firstHasOutage)
	assert.Equal("the provider returned a server error", firstOutage.Reason)
	assert.Equal([]time.Time{now.Add(30 * time.Second)}, h.waits)
	_, err := h.syncer.SyncRegistry().RepositoryReader(platform.KindGitea, "gitea.test")
	require.NoError(err)
	_, ok := h.syncer.ProviderHostOutage(platform.KindGitea, "gitea.test")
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

	h.runInitial(t, func() {
		h.recovery.withConfig = currentConfig(&current)
	})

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
	// Stop after a few attempts so a regression fails instead of retrying the
	// unreachable moved host forever.
	h.recovery.wait = func(_ context.Context, at time.Time) bool {
		h.waits = append(h.waits, at)
		return len(h.waits) <= 3
	}

	h.runInitial(t, func() {
		h.recovery.withConfig = currentConfig(&current)
	})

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

	h.runInitial(t, func() {
		h.recovery.withConfig = currentConfig(&current)
	})

	require.NotEmpty(h.syncer.Budgets())
	for rateKey, budget := range h.syncer.Budgets() {
		assert.Equal(1200, budget.Limit(), rateKey)
	}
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

	h.runInitial(t, func() {})

	assert.Empty(h.waits, "a rejected credential needs a configuration change")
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

func TestProviderHostStartPreservesReloadedCredentialDuringSlowProbe(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()

	var seenAuth atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/version" {
			_, _ = io.WriteString(w, `{"version":"1.22.0"}`)
			return
		}
		seenAuth.Store(r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"id":1,"name":"widget","full_name":"team/widget","owner":{"login":"team"},"default_branch":"main"}`)
	}))
	t.Cleanup(upstream.Close)

	const host = "gitea.example.test"
	oldTokenFile := filepath.Join(t.TempDir(), "old.token")
	newTokenFile := filepath.Join(t.TempDir(), "new.token")
	require.NoError(os.WriteFile(oldTokenFile, []byte("old-token\n"), 0o600))
	require.NoError(os.WriteFile(newTokenFile, []byte("reloaded-token\n"), 0o600))

	cfg := &config.Config{
		Platforms: []config.PlatformConfig{{
			Type:          "gitea",
			Host:          host,
			BaseURL:       upstream.URL,
			AllowInsecure: true,
			TokenFile:     oldTokenFile,
		}},
		Repos: []config.Repo{{
			Platform: "gitea", PlatformHost: host, Owner: "team", Name: "widget",
		}},
	}
	database := dbtest.Open(t)
	set := tokenauth.NewSourceSet(tokenauth.Options{})
	registry, err := platform.NewRegistry()
	require.NoError(err)
	syncer := github.NewSyncerWithRegistry(registry, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)

	var withConfigCalls int
	recovery := &providerHostRecovery{
		database: database,
		withConfig: func(_ context.Context, fn func(*config.Config) error) error {
			withConfigCalls++
			if err := fn(cfg); err != nil {
				return err
			}
			// Inject a live config reload right after the first withConfig
			// snapshot and before buildHost calls providerTokenSources. Real
			// UpdateTokenSourcesForReload only updates keys already registered
			// in SourceSet, and buildHost must reuse that live source via
			// Ensure without overwriting it from the pre-reload snapshot.
			if withConfigCalls == 1 {
				cfg.Platforms[0].TokenFile = newTokenFile
				for _, plan := range cfg.ProviderTokenSources() {
					if _, ok := set.Get(plan.Descriptor.Key); ok {
						set.Upsert(plan.Descriptor)
					}
				}
			}
			return nil
		},
		restartRequired: restartRequiredSince(cfg),
		set:             set,
		factories:       defaultProviderFactories(),
		syncer:          syncer,
		quota:           github.NewQuotaRegistry(),
		onStarted:       func(context.Context, platform.Kind, string) {},
	}
	key := providerHostKey("gitea", host)

	require.NoError(recovery.start(ctx, key))

	provider, err := syncer.SyncRegistry().Provider(platform.KindGitea, host)
	require.NoError(err, "started gitea host must be registered on syncer")
	reader, ok := provider.(platform.RepositoryReader)
	require.True(ok, "gitea provider must implement RepositoryReader")
	_, err = reader.GetRepository(ctx, platform.RepoRef{
		Platform: platform.KindGitea, Host: host, Owner: "team", Name: "widget",
	})
	require.NoError(err)
	assert.Equal("token reloaded-token", seenAuth.Load(), "published host must use the reloaded credential instead of the pre-reload snapshot")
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
		wantError bool
	}{
		{name: "no running identity"},
		{name: "same account", principal: "user:7"},
		{name: "different account", principal: "user:8", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := github.IdentityKey{}
			if tc.principal != "" {
				identity = github.IdentityKey{Host: "github.com", Principal: tc.principal}
			}
			routes.githubRoutes[key] = gitCredentialRoute{identityBound: true, writeIdentity: identity}
			calls.Store(0)
			_, err := recovery.validateAccount(t.Context(), &config.Config{}, "github", "github.com", "example-token")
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

func TestDelayedStartupProbeFailureDoesNotOverwriteRegisteredHost(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()

	const host = "gitea-race.example.test"
	key := providerHostKey("gitea", host)

	t.Setenv("GITEA_RACE_PROBE_TOKEN", "bad-initial-token")

	probeStarted := make(chan struct{})
	var probeStartedOnce sync.Once
	releaseProbe := make(chan struct{})
	var releaseProbeOnce sync.Once
	unblockProbe := func() {
		releaseProbeOnce.Do(func() { close(releaseProbe) })
	}
	t.Cleanup(unblockProbe)

	giteaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") == "token bad-initial-token" {
			probeStartedOnce.Do(func() { close(probeStarted) })
			select {
			case <-releaseProbe:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"token rejected"}`))
			return
		}
		_, _ = w.Write([]byte(`{"version":"1.26.0"}`))
	}))
	t.Cleanup(giteaServer.Close)

	cfg := &config.Config{
		Platforms: []config.PlatformConfig{{
			Type:          "gitea",
			Host:          host,
			BaseURL:       giteaServer.URL,
			AllowInsecure: true,
			TokenEnv:      "GITEA_RACE_PROBE_TOKEN",
		}},
		Repos: []config.Repo{{
			Platform:     "gitea",
			PlatformHost: host,
			Owner:        "acme",
			Name:         "widget",
		}},
	}

	database := dbtest.Open(t)
	tokenSources := tokenauth.NewSourceSet(tokenauth.Options{})
	routes, err := buildGitStartup(cfg, tokenSources)
	require.NoError(err)
	registry, err := platform.NewRegistry()
	require.NoError(err)
	syncer := github.NewSyncerWithRegistry(registry, database, nil, nil, 5*time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)

	var reloadMu sync.Mutex
	recovery := &providerHostRecovery{
		database:  database,
		set:       tokenSources,
		factories: defaultProviderFactories(),
		syncer:    syncer,
		git:       routes,
		now:       time.Now,
		wait:      waitUntil,
		withConfig: func(_ context.Context, fn func(*config.Config) error) error {
			reloadMu.Lock()
			defer reloadMu.Unlock()
			return fn(cfg)
		},
		restartRequired: func(*config.Config, platform.Kind, string) bool { return false },
		onStarted:       func(context.Context, platform.Kind, string) {},
	}
	recovery.markStarting(key)

	attemptDone := make(chan struct{})
	go recovery.runInitial(ctx, key, func() { close(attemptDone) })

	select {
	case <-probeStarted:
	case <-time.After(5 * time.Second):
		require.FailNow("initial startup probe did not start")
	}

	// While the initial probe is blocked and about to return a permanent 401,
	// simulate an account connection/reload saving a working credential and
	// publishing the host under the same config-reload lock.
	t.Setenv("GITEA_RACE_PROBE_TOKEN", "good-connected-token")
	reloadMu.Lock()
	registerProviderHostTokenSources(cfg, tokenSources, key)
	publishErr := recovery.publish(ctx, cfg, key)
	reloadMu.Unlock()
	require.NoError(publishErr)

	_, err = syncer.Registry().Provider(platform.KindGitea, host)
	require.NoError(err, "host must be registered after account connect")
	_, hasOutageBefore := syncer.ProviderHostOutage(platform.KindGitea, host)
	require.False(hasOutageBefore, "host outage must be cleared after publish")

	// Let the delayed initial probe finish with its stale permanent failure.
	unblockProbe()
	select {
	case <-attemptDone:
	case <-time.After(5 * time.Second):
		require.FailNow("initial startup probe did not finish")
	}

	_, err = syncer.Registry().Provider(platform.KindGitea, host)
	require.NoError(err, "registered host must stay registered")
	outage, hasOutage := syncer.ProviderHostOutage(platform.KindGitea, host)
	assert.False(hasOutage, "delayed startup probe failure must not overwrite registered host with outage %+v", outage)
}

// A [[platforms]] host whose optional token is missing has not started yet;
// config reloads must not read that as a startup-bound change, which they
// detect by tokenauth.ErrMissingToken (configreload.startCredentialedHosts).
func TestPublishOptionalHostWithoutCredentialReportsMissingToken(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	const host = "gitea.example.test"
	cfg := &config.Config{
		Platforms: []config.PlatformConfig{{
			Type: "gitea", Host: host, BaseURL: "https://gitea.example.test",
			TokenEnv: "FORGE_UNSET_GITEA_TOKEN",
		}},
	}
	t.Setenv("FORGE_UNSET_GITEA_TOKEN", "")
	database := dbtest.Open(t)
	set := tokenauth.NewSourceSet(tokenauth.Options{})
	registry, err := platform.NewRegistry()
	require.NoError(err)
	syncer := github.NewSyncerWithRegistry(registry, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	routes, err := buildGitStartup(cfg, set)
	require.NoError(err)
	recovery := &providerHostRecovery{
		database: database, set: set, factories: defaultProviderFactories(),
		syncer: syncer, quota: github.NewQuotaRegistry(), git: routes,
	}

	err = recovery.publish(t.Context(), cfg, providerHostKey("gitea", host))

	require.ErrorIs(err, tokenauth.ErrMissingToken)
	_, err = syncer.Registry().Provider(platform.KindGitea, host)
	require.ErrorIs(err, platform.ErrProviderNotConfigured)
	_, hasOutage := syncer.ProviderHostOutage(platform.KindGitea, host)
	assert.False(hasOutage)
}

// startProviderHostsOnce prepares the provider plane the way serve does and
// makes one background start attempt per configured host, recording each
// failure as serve's recovery does without retrying. It returns the syncer
// and the start error of each host that failed.
func startProviderHostsOnce(
	t *testing.T, cfg *config.Config, set *tokenauth.SourceSet,
	factories map[string]providerFactory, resolver github.IdentityResolver,
) (*github.Syncer, map[string]error) {
	t.Helper()
	database := dbtest.Open(t)
	planes, err := prepareServeControlPlanes(t.Context(), database, cfg, set, factories)
	require.NoError(t, err)
	syncer := github.NewSyncerWithRegistry(
		planes.Provider.registry, database, nil, nil, time.Minute,
		planes.Provider.rateTrackers, planes.Provider.budgets,
	)
	t.Cleanup(syncer.Stop)
	recovery := &providerHostRecovery{
		database: database, withConfig: currentConfig(cfg), restartRequired: restartRequiredSince(cfg),
		set: set, factories: factories, resolver: resolver,
		syncer: syncer, quota: planes.Provider.quotaRegistry, git: planes.GitRoutes,
		now: time.Now,
		onStarted: func(_ context.Context, kind platform.Kind, host string) {
			syncer.ClearProviderHostOutage(kind, host)
		},
	}
	failures := make(map[string]error)
	for _, key := range planes.PendingHosts {
		recovery.markStarting(key)
		if err := recovery.start(t.Context(), key); err != nil {
			failures[key] = err
			recovery.recordFailure(t.Context(), key, err, 0)
		}
	}
	return syncer, failures
}
