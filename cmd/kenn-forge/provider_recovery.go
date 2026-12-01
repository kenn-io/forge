package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	gh "github.com/google/go-github/v93/github"

	"go.kenn.io/forge/githubapp"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitealike"
)

const (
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
	resetAt           time.Time
	missingCredential bool
}

func classifyProviderStartFailure(err error, now time.Time) providerStartFailure {
	if errors.Is(err, tokenauth.ErrMissingToken) {
		return providerStartFailure{reason: "no credential is available", missingCredential: true}
	}
	if errors.Is(err, errProviderHostRestartRequired) {
		return providerStartFailure{reason: "its settings changed"}
	}
	if rateErr, ok := errors.AsType[*gh.RateLimitError](err); ok {
		return providerStartFailure{
			transient: true, reason: "rate limit exceeded",
			resetAt: rateErr.Rate.Reset.UTC(),
		}
	}
	if abuseErr, ok := errors.AsType[*gh.AbuseRateLimitError](err); ok {
		failure := providerStartFailure{transient: true, reason: "rate limit exceeded"}
		if abuseErr.RetryAfter != nil {
			failure.resetAt = now.Add(*abuseErr.RetryAfter)
		}
		return failure
	}
	if statusErr, ok := errors.AsType[*githubapp.StatusError](err); ok {
		if resetAt := statusErr.RetryDeadline(now); !resetAt.IsZero() {
			return providerStartFailure{transient: true, reason: "rate limit exceeded", resetAt: resetAt}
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
		failure := providerStartFailure{transient: true, reason: "rate limit exceeded"}
		if platformErr.ResetAt != nil {
			failure.resetAt = *platformErr.ResetAt
		}
		return failure
	}
	if platform.Unreachable(err) {
		return providerStartFailure{transient: true, reason: "the provider could not be reached"}
	}
	return providerStartFailure{reason: "it failed to start"}
}

func classifyProviderStatus(status int) providerStartFailure {
	switch {
	case status == http.StatusTooManyRequests:
		return providerStartFailure{transient: true, reason: "rate limit exceeded"}
	case status >= http.StatusInternalServerError:
		return providerStartFailure{transient: true, reason: "the provider returned a server error"}
	case status == http.StatusUnauthorized:
		return providerStartFailure{reason: "the provider rejected the credential"}
	case status == http.StatusForbidden:
		return providerStartFailure{reason: "the provider denied access"}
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
	adoptStarted    func(cfg *config.Config, kind platform.Kind, host string) bool
	canAdopt        func(cfg *config.Config, kind platform.Kind, host string) bool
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
	pending      map[string]bool
	reloadRetry  map[string]bool
}

func (r *providerHostRecovery) validateAccount(ctx context.Context, cfg *config.Config, kind, host, token string) (string, error) {
	if kind == "github" {
		resolver := r.resolver
		if resolver == nil {
			resolver = github.HTTPIdentityResolver{}
		}
		identity, _, err := resolver.ResolvePAT(ctx, host, github.StaticTokenSource(token))
		return identity.Login, err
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
		return "", err
	}
	resolver, ok := client.provider.(platform.AuthenticatedUserResolver)
	if !ok {
		return "", fmt.Errorf("provider does not support account lookup")
	}
	return resolver.AuthenticatedUser(ctx, platform.RepoRef{})
}

// begin records host's start failure on the syncer. When the failure can
// clear on its own it returns a loop that retries until the host starts.
func (r *providerHostRecovery) begin(key string, err error) func(context.Context) {
	failure := classifyProviderStartFailure(err, r.now())
	if !failure.transient {
		r.markUnavailable(key, failure, time.Time{}, err)
		return nil
	}
	r.mu.Lock()
	if r.pending == nil {
		r.pending = make(map[string]bool)
	}
	if r.pending[key] {
		r.mu.Unlock()
		return nil
	}
	r.pending[key] = true
	r.mu.Unlock()
	next := nextProviderStartAttempt(r.now(), failure, 0)
	r.markUnavailable(key, failure, next, err)
	return func(ctx context.Context) {
		defer func() { r.mu.Lock(); delete(r.pending, key); delete(r.reloadRetry, key); r.mu.Unlock() }()
		r.retry(ctx, key, next)
	}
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
		next = time.Time{}
		if failure.transient {
			next = nextProviderStartAttempt(r.now(), failure, failures)
		}
		if !r.markRetryFailure(ctx, key, failure, next, err) || !failure.transient {
			return
		}
	}
}

// markRetryFailure serializes the outage update with account connections.
func (r *providerHostRecovery) markRetryFailure(ctx context.Context, key string, failure providerStartFailure, next time.Time, cause error) bool {
	kind, host := splitProviderHostKey(key)
	marked := false
	err := r.withConfig(ctx, func(*config.Config) error {
		if _, err := r.syncer.Registry().Provider(platform.Kind(kind), host); err == nil {
			return nil
		}
		r.markUnavailable(key, failure, next, cause)
		marked = true
		return nil
	})
	return err == nil && marked
}

func (r *providerHostRecovery) markUnavailable(
	key string, failure providerStartFailure, retryAt time.Time, err error,
) {
	kind, host := splitProviderHostKey(key)
	r.syncer.SetProviderHostOutage(platform.Kind(kind), host, github.ProviderHostOutage{
		Reason: failure.reason, RetryAt: retryAt, MissingCredential: failure.missingCredential,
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
	alreadyStarted := false
	if err := r.withConfig(ctx, func(cfg *config.Config) error {
		if _, err := r.syncer.Registry().Provider(platform.Kind(kind), host); err == nil {
			alreadyStarted = true
			return nil
		}
		r.mu.Lock()
		reloadRetry := r.reloadRetry[key]
		r.mu.Unlock()
		if !reloadRetry && r.restartRequired(cfg, platform.Kind(kind), host) {
			return errProviderHostRestartRequired
		}
		if reloadRetry && r.canAdopt != nil && !r.canAdopt(cfg, platform.Kind(kind), host) {
			return errProviderHostRestartRequired
		}
		if err := r.publish(ctx, cfg, key); err != nil {
			return err
		}
		if reloadRetry && r.adoptStarted != nil && !r.adoptStarted(cfg, platform.Kind(kind), host) {
			return errProviderHostRestartRequired
		}
		return nil
	}); err != nil {
		return err
	}
	// Started outside withConfig: resolving repositories takes the reload
	// lock itself.
	if !alreadyStarted {
		r.onStarted(ctx, platform.Kind(kind), host)
	}
	return nil
}

func (r *providerHostRecovery) publish(ctx context.Context, cfg *config.Config, key string) (result error) {
	// Resolving a candidate updates shared sources. Restore existing descriptors
	// if any later step prevents the candidate from being published.
	previous := make(map[tokenauth.Key]tokenauth.Descriptor)
	for _, plan := range cfg.ProviderTokenSources() {
		for _, desc := range []tokenauth.Descriptor{plan.Descriptor, plan.ArchiveDescriptor} {
			if providerHostKey(desc.Key.Platform, desc.Key.Host) != key {
				continue
			}
			if source, ok := r.set.Get(desc.Key); ok {
				previous[desc.Key] = source.Descriptor()
			}
		}
	}
	defer func() {
		if result != nil {
			for _, desc := range previous {
				r.set.Upsert(desc)
			}
		}
	}()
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
	r.git.ApplyProviderControlPlane(&control)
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
