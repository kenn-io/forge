package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	gh "github.com/google/go-github/v93/github"
	gitlab "gitlab.com/gitlab-org/api/client-go/v3"

	"go.kenn.io/forge/githubapp"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitealike"
)

const (
	providerRateLimited  = "rate limit exceeded"
	providerUnreachable  = "the provider could not be reached"
	providerServerError  = "the provider returned a server error"
	providerUnauthorized = "the provider rejected the credential"
	providerForbidden    = "the provider denied access"

	// providerStartRetryInitial is the first wait after a transient start
	// failure that names no retry time; each later failure doubles it.
	providerStartRetryInitial = 30 * time.Second
	providerStartRetryMax     = 15 * time.Minute
	// providerStartResetMax caps a provider-directed wait, matching the cap
	// on GitHub App token mint retries.
	providerStartResetMax = time.Hour
)

// errProviderHostRestartRequired reports that the configuration changed a
// setting wired at startup, which reloads keep from applying until restart.
var errProviderHostRestartRequired = errors.New("provider host settings changed since startup")

// providerStartFailure is the verdict on why a provider host failed to start.
type providerStartFailure struct {
	// transient reports a failure that can clear without a configuration
	// change: a rate limit, a network failure, or a provider server error.
	transient bool
	// reason is shown to users, so it never quotes the provider's response.
	reason string
	// resetAt is the provider's own retry time, when it gave one.
	resetAt time.Time
}

func classifyProviderStartFailure(err error, now time.Time) providerStartFailure {
	if errors.Is(err, tokenauth.ErrMissingToken) {
		return providerStartFailure{reason: "no credential is available"}
	}
	if errors.Is(err, errProviderHostRestartRequired) {
		return providerStartFailure{reason: "its settings changed"}
	}
	if rateErr, ok := errors.AsType[*gh.RateLimitError](err); ok {
		return providerStartFailure{
			transient: true, reason: providerRateLimited,
			resetAt: rateErr.Rate.Reset.UTC(),
		}
	}
	if abuseErr, ok := errors.AsType[*gh.AbuseRateLimitError](err); ok {
		failure := providerStartFailure{transient: true, reason: providerRateLimited}
		if abuseErr.RetryAfter != nil {
			failure.resetAt = now.Add(*abuseErr.RetryAfter)
		}
		return failure
	}
	if statusErr, ok := errors.AsType[*githubapp.StatusError](err); ok {
		if resetAt := statusErr.RetryDeadline(now); !resetAt.IsZero() {
			return providerStartFailure{transient: true, reason: providerRateLimited, resetAt: resetAt}
		}
		return classifyProviderStatus(statusErr.StatusCode)
	}
	if responseErr, ok := errors.AsType[*gh.ErrorResponse](err); ok && responseErr.Response != nil {
		return classifyProviderStatus(responseErr.Response.StatusCode)
	}
	if httpErr, ok := errors.AsType[*gitealike.HTTPError](err); ok {
		return classifyProviderStatus(httpErr.StatusCode)
	}
	if platformErr, ok := errors.AsType[*platform.Error](err); ok &&
		platformErr.Code == platform.ErrCodeRateLimited {
		failure := providerStartFailure{transient: true, reason: providerRateLimited}
		if platformErr.ResetAt != nil {
			failure.resetAt = *platformErr.ResetAt
		}
		return failure
	}
	if status := gitlab.StatusCode(err); status != 0 {
		return classifyProviderStatus(status)
	}
	if platform.Unreachable(err) {
		return providerStartFailure{transient: true, reason: providerUnreachable}
	}
	return providerStartFailure{reason: "it failed to start"}
}

func classifyProviderStatus(status int) providerStartFailure {
	switch {
	case status == http.StatusTooManyRequests:
		return providerStartFailure{transient: true, reason: providerRateLimited}
	case status >= http.StatusInternalServerError:
		return providerStartFailure{transient: true, reason: providerServerError}
	case status == http.StatusUnauthorized:
		return providerStartFailure{reason: providerUnauthorized}
	case status == http.StatusForbidden:
		return providerStartFailure{reason: providerForbidden}
	default:
		return providerStartFailure{reason: "it failed to start"}
	}
}

// nextProviderStartAttempt is when to try a transient failure again: the
// provider's reset time when it gave one, otherwise a doubling wait.
func nextProviderStartAttempt(now time.Time, failure providerStartFailure, failures int) time.Time {
	if failure.resetAt.After(now) {
		if limit := now.Add(providerStartResetMax); failure.resetAt.After(limit) {
			return limit
		}
		return failure.resetAt
	}
	wait := providerStartRetryInitial
	for range failures {
		wait *= 2
		if wait >= providerStartRetryMax {
			return now.Add(providerStartRetryMax)
		}
	}
	return now.Add(wait)
}

// providerHostRecovery starts provider hosts that failed to start with the
// others. Each failed host gets one loop, so attempts for a host never
// overlap; a host whose failure cannot clear on its own stays unavailable.
type providerHostRecovery struct {
	database *db.DB
	// withConfig runs fn with the current configuration while settings saves
	// and reloads wait, so a host is built and published from one consistent
	// configuration and a budget ceiling saved meanwhile reaches its budgets.
	withConfig func(ctx context.Context, fn func(*config.Config) error) error
	// restartRequired reports whether cfg changed a setting that wires the
	// host at startup. The current configuration carries credentials rotated
	// during the outage; a change that needs a restart keeps the host down.
	restartRequired func(cfg *config.Config, kind platform.Kind, host string) bool
	set             *tokenauth.SourceSet
	factories       map[string]providerFactory
	resolver        github.IdentityResolver
	syncer          *github.Syncer
	quota           *github.QuotaRegistry
	git             *gitStartup
	// onStarted runs after a host joins the syncer, to resolve and sync the
	// repositories it serves.
	onStarted func(ctx context.Context, kind platform.Kind, host string)
	now       func() time.Time
	// wait blocks until at or ctx ends and reports whether at was reached.
	wait func(ctx context.Context, at time.Time) bool

	mu sync.Mutex
	// rateTrackers are the trackers of started hosts, flushed at shutdown.
	rateTrackers []*github.RateTracker
}

func (r *providerHostRecovery) validateAccount(ctx context.Context, cfg *config.Config, kind, host, owner, token string) (string, error) {
	if kind == "github" {
		return r.validateGitHubAccount(ctx, host, owner, token)
	}
	factory := r.factories[kind]
	if factory == nil {
		return "", fmt.Errorf("unsupported provider %q", kind)
	}
	input := providerFactoryInput{host: host, tokenSource: github.StaticTokenSource(token)}
	for _, p := range cfg.Platforms {
		if p.Type == kind && p.Host == host {
			input.baseURL, input.allowInsecure = p.BaseURL, p.AllowInsecure
			break
		}
	}
	client, err := factory(ctx, input)
	if err != nil {
		return "", accountLookupError(kind, host, err)
	}
	resolver, ok := client.provider.(platform.AuthenticatedUserResolver)
	if !ok {
		return "", errors.New("provider does not support account lookup")
	}
	login, err := resolver.AuthenticatedUser(ctx, platform.RepoRef{})
	if err != nil {
		return "", accountLookupError(kind, host, err)
	}
	return login, nil
}

// Never include provider text in the response or log. Both can outlive the token.
func accountLookupError(kind, host string, err error) error {
	message := "Forge could not verify the token. Check the host, its certificate, and the token, then try again."
	switch classifyProviderStartFailure(err, time.Now()).reason {
	case providerUnauthorized:
		message = "The provider rejected the token (401). Check that it is correct and has not expired."
	case providerForbidden:
		message = "The provider denied access (403). Check the token's permissions."
	case providerRateLimited:
		message = "The provider's rate limit was exceeded. Try again later."
	case providerServerError:
		message = "The provider returned a server error. Try again later."
	case providerUnreachable:
		message = "Forge could not reach the provider. Check the host and your network connection."
	}
	_, certError := errors.AsType[*tls.CertificateVerificationError](err)
	logger := slog.Default()
	if status := accountLookupStatus(err); status != 0 {
		logger = logger.With("status", status)
	}
	logger.Warn("account validation failed", "platform", kind, "host", host, "reason", message, "certificate_error", certError)
	return httpapi.BadRequest(httpapi.CodeBadRequest, message, nil)
}

func accountLookupStatus(err error) int {
	if e, ok := errors.AsType[*gh.ErrorResponse](err); ok && e.Response != nil {
		return e.Response.StatusCode
	}
	if e, ok := errors.AsType[*gh.RateLimitError](err); ok && e.Response != nil {
		return e.Response.StatusCode
	}
	if e, ok := errors.AsType[*gh.AbuseRateLimitError](err); ok && e.Response != nil {
		return e.Response.StatusCode
	}
	if e, ok := errors.AsType[*gitealike.HTTPError](err); ok {
		return e.StatusCode
	}
	return gitlab.StatusCode(err)
}

func (r *providerHostRecovery) validateGitHubAccount(ctx context.Context, host, owner, token string) (string, error) {
	resolver := r.resolver
	if resolver == nil {
		resolver = github.HTTPIdentityResolver{}
	}
	identity, _, err := resolver.ResolvePAT(ctx, host, github.StaticTokenSource(token))
	if err != nil {
		return "", accountLookupError("github", host, err)
	}
	// An organization token may belong to another GitHub user, as one in
	// config.toml may.
	if owner == "" && r.git != nil {
		r.git.routesMu.RLock()
		route := r.git.githubRoutes[tokenauth.Key{Platform: "github", Host: host}]
		r.git.routesMu.RUnlock()
		if route.identityBound && route.writeIdentity.Principal != "" && route.writeIdentity != identity.Key {
			return "", httpapi.Conflict(httpapi.CodeConflict, "This token belongs to a different GitHub account, so Forge did not save it. To switch accounts, update the GitHub credential Forge uses at startup before restarting.", nil)
		}
	}
	return identity.Login, nil
}

// begin records host's start failure on the syncer. When the failure can
// clear on its own it returns a loop that retries until the host starts.
func (r *providerHostRecovery) begin(key string, err error) func(context.Context) {
	failure := classifyProviderStartFailure(err, r.now())
	if !failure.transient {
		r.markUnavailable(key, failure, time.Time{}, err)
		return nil
	}
	next := nextProviderStartAttempt(r.now(), failure, 0)
	r.markUnavailable(key, failure, next, err)
	return func(ctx context.Context) { r.retry(ctx, key, next) }
}

func (r *providerHostRecovery) retry(ctx context.Context, key string, next time.Time) {
	for failures := 1; ; failures++ {
		if !r.wait(ctx, next) {
			return
		}
		err := r.start(ctx, key)
		if err == nil {
			kind, host := splitProviderHostKey(key)
			slog.Info("provider host started", "platform", kind, "host", host)
			return
		}
		if ctx.Err() != nil {
			return
		}
		failure := classifyProviderStartFailure(err, r.now())
		if !failure.transient {
			r.markUnavailable(key, failure, time.Time{}, err)
			return
		}
		next = nextProviderStartAttempt(r.now(), failure, failures)
		r.markUnavailable(key, failure, next, err)
	}
}

func (r *providerHostRecovery) markUnavailable(
	key string, failure providerStartFailure, retryAt time.Time, err error,
) {
	kind, host := splitProviderHostKey(key)
	r.syncer.SetProviderHostOutage(platform.Kind(kind), host, github.ProviderHostOutage{
		Reason: failure.reason, RetryAt: retryAt,
	})
	if retryAt.IsZero() {
		slog.Warn(
			"provider host unavailable until restart",
			"platform", kind, "host", host, "err", err,
		)
		return
	}
	slog.Warn(
		"provider host unavailable; retrying",
		"platform", kind, "host", host, "retry_at", retryAt, "err", err,
	)
}

// start builds the host's clients as startup does and adds them to the
// running syncer.
func (r *providerHostRecovery) start(ctx context.Context, key string) error {
	kind, host := splitProviderHostKey(key)
	if err := r.withConfig(ctx, func(cfg *config.Config) error {
		if r.restartRequired(cfg, platform.Kind(kind), host) {
			return errProviderHostRestartRequired
		}
		return r.publish(ctx, cfg, key)
	}); err != nil {
		return err
	}
	// Started outside withConfig: resolving repositories takes the reload
	// lock itself.
	r.onStarted(ctx, platform.Kind(kind), host)
	return nil
}

func (r *providerHostRecovery) publish(ctx context.Context, cfg *config.Config, key string) error {
	kind, host := splitProviderHostKey(key)
	if _, err := r.syncer.Registry().Provider(platform.Kind(kind), host); err == nil {
		return nil
	}
	// Degraded resolution matches startup: broken archive credentials leave
	// the ordinary host usable.
	sources, failures, err := providerTokenSources(ctx, cfg, r.set, true, true, key)
	if err != nil {
		return err
	}
	if err := failures[key]; err != nil {
		return err
	}
	if sources[key] == nil {
		return fmt.Errorf("resolve provider host %s: %w", key, tokenauth.ErrMissingToken)
	}
	control, err := buildProviderControlPlaneWithQuota(
		ctx, r.database, cfg, r.set, sources, r.factories, r.resolver, r.quota,
	)
	if err != nil {
		return err
	}
	r.git.ApplyProviderConfig(cfg, r.set, kind, host)
	r.git.ApplyProviderControlPlane(&control)
	if err := r.syncer.AddProviderHost(platform.Kind(kind), host, github.ProviderHostWiring{
		Providers:            control.registry.Providers(),
		RateTrackers:         control.rateTrackers,
		WriteRateTrackers:    control.writeRateTrackers,
		WriteGQLRateTrackers: control.writeGQLRateTrackers,
		Budgets:              control.budgets,
		Fetchers:             control.fetchers,
		Routers:              control.githubRouters,
		RatePrincipalLabels:  control.ratePrincipalLabels,
	}); err != nil {
		return err
	}
	r.mu.Lock()
	r.rateTrackers = append(r.rateTrackers, control.allRateTrackers...)
	r.mu.Unlock()
	return nil
}

// flushRateTrackers writes rate state of started hosts that has not reached
// the database yet.
func (r *providerHostRecovery) flushRateTrackers() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rt := range r.rateTrackers {
		rt.Flush()
	}
}

func waitUntil(ctx context.Context, at time.Time) bool {
	timer := time.NewTimer(time.Until(at))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
