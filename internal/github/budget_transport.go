package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"go.kenn.io/forge/githubapp"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

type (
	syncBudgetKey                        struct{}
	archiveSyncBudgetKey                 struct{}
	archiveAttemptAllowanceKey           struct{}
	archiveProviderAttemptReservationKey struct{}
	backgroundResponseTimeoutKey         struct{}
	repoResponseTimeoutKey               struct{}
	requestPaceKey                       struct{}
)

const backgroundResponseTimeout = 2 * time.Minute

func withBackgroundResponseTimeout(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundResponseTimeoutKey{}, true)
}

// withRequestPace makes every provider request under ctx, including pages and
// authentication retries, wait for its turn under pace.
func withRequestPace(ctx context.Context, pace *rate.Limiter) context.Context {
	return context.WithValue(ctx, requestPaceKey{}, pace)
}

// archiveAttemptAllowance is a shared, mutable counter of the provider capacity
// an admitted archive request is still allowed to consume. Headerless providers
// debit one unit per wire attempt. GitHub transports reserve the resource's
// largest observed same-window attempt cost and reconcile larger response
// deltas, so SDK and authentication retries cannot outrun live quota headroom.
type archiveAttemptAllowance struct {
	remaining atomic.Int64
	// liveFloor is the local sync budget this request leaves to live work.
	liveFloor int
	provider  *archiveProviderAttemptConfig
}

type archiveProviderAttemptConfig struct {
	identity  IdentityKey
	resources []QuotaResource
}

type archiveProviderAttemptReservation struct {
	allowance *archiveAttemptAllowance
	before    QuotaPool
	cost      int
	quota     quotaReservation
}

// WithArchiveAttemptAllowance attaches a per-request wire-attempt allowance to
// ctx alongside the archive-budget marker. Admission sets attempts to the
// admitted archive cost so the ceiling enforced at admission is also enforced
// atomically at every wire attempt. Live sync spends the same local budget
// while the request runs, so every attempt also leaves liveFloor of that
// budget unspent.
func WithArchiveAttemptAllowance(ctx context.Context, attempts, liveFloor int) context.Context {
	allowance := &archiveAttemptAllowance{liveFloor: liveFloor}
	allowance.remaining.Store(int64(attempts))
	return context.WithValue(ctx, archiveAttemptAllowanceKey{}, allowance)
}

// WithArchiveProviderAttemptAllowance adds live provider-pool enforcement to
// the admitted allowance. quotaTransport reserves capacity before every wire
// attempt and updates the effective cost from response headers.
func WithArchiveProviderAttemptAllowance(
	ctx context.Context,
	attempts int,
	identity IdentityKey,
	resources []QuotaResource,
) context.Context {
	allowance := &archiveAttemptAllowance{
		provider: &archiveProviderAttemptConfig{
			identity: identity, resources: slices.Clone(resources),
		},
	}
	allowance.remaining.Store(int64(attempts))
	return context.WithValue(ctx, archiveAttemptAllowanceKey{}, allowance)
}

// ConsumeArchiveAttemptAllowance reserves one wire attempt from the archive
// allowance in ctx. It returns true when the attempt is permitted and false
// once the allowance is exhausted, in which case the caller must refuse the
// attempt without any upstream I/O. Contexts without an allowance — every live
// (non-archive) request — always permit the attempt.
func ConsumeArchiveAttemptAllowance(ctx context.Context) bool {
	allowance, ok := ctx.Value(archiveAttemptAllowanceKey{}).(*archiveAttemptAllowance)
	if !ok {
		return true
	}
	if reserved, _ := ctx.Value(archiveProviderAttemptReservationKey{}).(*archiveAttemptAllowance); reserved == allowance {
		return true
	}
	return allowance.consume(1)
}

func (a *archiveAttemptAllowance) consume(cost int) bool {
	for {
		remaining := a.remaining.Load()
		if cost <= 0 || remaining < int64(cost) {
			return false
		}
		if a.remaining.CompareAndSwap(remaining, remaining-int64(cost)) {
			return true
		}
	}
}

func (a *archiveAttemptAllowance) debit(cost int) {
	for cost > 0 {
		remaining := a.remaining.Load()
		next := max(remaining-int64(cost), 0)
		if a.remaining.CompareAndSwap(remaining, next) {
			return
		}
	}
}

func reserveArchiveProviderAttempt(
	req *http.Request,
	registry *QuotaRegistry,
	identity IdentityKey,
	resource QuotaResource,
) (*http.Request, archiveProviderAttemptReservation, bool) {
	if registry == nil || identity.Principal == "" {
		return req, archiveProviderAttemptReservation{}, true
	}
	allowance, ok := req.Context().Value(archiveAttemptAllowanceKey{}).(*archiveAttemptAllowance)
	if !ok || allowance.provider == nil {
		return req, archiveProviderAttemptReservation{}, true
	}
	config := allowance.provider
	resources := []QuotaResource{resource}
	if identity == config.identity {
		resources = config.resources
	}
	quota, allowed := registry.reserveArchiveAttempt(
		identity, resources, resource,
	)
	if !allowed {
		return req, archiveProviderAttemptReservation{}, false
	}
	cost := quota.cost
	if !allowance.consume(cost) {
		registry.releaseArchiveReservation(quota)
		return req, archiveProviderAttemptReservation{}, false
	}
	reservation := archiveProviderAttemptReservation{
		allowance: allowance, before: quota.pool, cost: cost, quota: quota,
	}
	ctx := context.WithValue(
		req.Context(), archiveProviderAttemptReservationKey{}, allowance,
	)
	return req.Clone(ctx), reservation, true
}

func reconcileArchiveProviderAttempt(
	reservation archiveProviderAttemptReservation,
	registry *QuotaRegistry,
	header http.Header,
	isolated bool,
) {
	if reservation.allowance == nil {
		return
	}
	actualCost := reservation.cost
	if observed, ok := rateFromQuotaHeaders(header); ok {
		// Any response with valid quota headers means the provider answered
		// this attempt, including same-window responses whose Remaining is
		// higher than before.Remaining due to out-of-order delivery or counter
		// lag under concurrent traffic. Keeping the reservation would leak it
		// until the window resets.
		registry.releaseArchiveReservation(reservation.quota)
		sameWindow := compareQuotaWindow(
			observed.Reset.UTC(), reservation.before.ResetAt,
		) == 0
		if isolated && sameWindow && observed.Remaining < reservation.before.Remaining {
			actualCost = max(
				actualCost,
				reservation.before.Remaining-observed.Remaining,
			)
		}
	} else {
		registry.moveArchiveReservationToUnconfirmed(reservation.quota)
	}
	if actualCost > reservation.cost {
		reservation.allowance.debit(actualCost - reservation.cost)
	}
}

// WithSyncBudget marks a context so that HTTP calls made with
// it count against the sync budget. Background sync and UI-initiated
// refreshes use it to account for provider calls.
func WithSyncBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, syncBudgetKey{}, true)
}

type backgroundDiscoveryKey struct{}

// WithBackgroundDiscovery marks repository discovery that nobody is waiting on,
// so a GitLab pause holds it without charging it to the sync budget.
func WithBackgroundDiscovery(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundDiscoveryKey{}, true)
}

type userRefreshKey struct{}

// WithUserRefresh marks refresh work requested by the UI while retaining its sync budget.
func WithUserRefresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, userRefreshKey{}, true)
}

func IsSyncBudgetContext(ctx context.Context) bool {
	_, ok := ctx.Value(syncBudgetKey{}).(bool)
	return ok
}

type essentialSyncBudgetKey struct{}

// WithEssentialSyncBudget marks a context whose counted requests may spend
// the budget's essential reserve. Only the list fetches that discover new
// and closed items use it: they are the sync's source of truth, and optional
// work (detail refreshes, fast-sync, archive) must not be able to starve
// them within the configured ceiling.
func WithEssentialSyncBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, essentialSyncBudgetKey{}, true)
}

// WithoutEssentialSyncBudget demotes a context back to optional spend. List
// implementations use it for per-item enrichment lookups nested inside an
// essential list fetch, so enrichment cannot drain the discovery reserve.
func WithoutEssentialSyncBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, essentialSyncBudgetKey{}, false)
}

func IsEssentialSyncBudgetContext(ctx context.Context) bool {
	essential, ok := ctx.Value(essentialSyncBudgetKey{}).(bool)
	return ok && essential
}

func WithArchiveSyncBudget(ctx context.Context) context.Context {
	ctx = platformgithub.WithSequentialReads(ctx)
	return context.WithValue(WithSyncBudget(ctx), archiveSyncBudgetKey{}, true)
}

func IsArchiveSyncBudgetContext(ctx context.Context) bool {
	_, ok := ctx.Value(archiveSyncBudgetKey{}).(bool)
	return ok
}

// budgetTransport wraps an http.RoundTripper and increments a
// SyncBudget for every RoundTrip invocation whose request
// context carries the sync-budget key. This captures paginated
// pages and GraphQL calls made during background sync without
// counting user-initiated server actions or GitHub REST 304
// responses that do not spend primary provider quota.
//
// Transparent retries inside net/http.Transport are not visible
// to RoundTripper wrappers and are not counted.
type budgetTransport struct {
	base    http.RoundTripper
	budget  *SyncBudget
	tracker *RateTracker
}

type syncBudgetExhaustedError struct {
	resetAt time.Time
}

func newSyncBudgetExhaustedError(resetAt time.Time) error {
	return &syncBudgetExhaustedError{resetAt: resetAt.UTC()}
}

func (e *syncBudgetExhaustedError) Error() string {
	return platform.ErrSyncBudgetExhausted.Error()
}

func (e *syncBudgetExhaustedError) Unwrap() error {
	return platform.ErrSyncBudgetExhausted
}

func WrapSyncBudgetTransport(base http.RoundTripper, budget *SyncBudget) http.RoundTripper {
	return &budgetTransport{base: base, budget: budget}
}

// WrapGitLabSyncBudgetTransport also pauses background work after a GitLab 429.
func WrapGitLabSyncBudgetTransport(base http.RoundTripper, budget *SyncBudget, tracker *RateTracker) http.RoundTripper {
	return &budgetTransport{base: base, budget: budget, tracker: tracker}
}

// archiveAttemptProviderReserved reports whether the attempt in ctx is
// covered by a provider quota reservation. Reserved attempts are metered by
// the quota registry; the local sync budget meters live sync only and must
// not double-count them. Attempts whose chain took no reservation (no quota
// transport for the identity) stay on the local-debit fallback.
func archiveAttemptProviderReserved(ctx context.Context) bool {
	allowance, ok := ctx.Value(archiveAttemptAllowanceKey{}).(*archiveAttemptAllowance)
	if !ok {
		return false
	}
	reserved, _ := ctx.Value(archiveProviderAttemptReservationKey{}).(*archiveAttemptAllowance)
	return reserved == allowance
}

func (t *budgetTransport) RoundTrip(
	req *http.Request,
) (*http.Response, error) {
	if pace, ok := req.Context().Value(requestPaceKey{}).(*rate.Limiter); ok {
		if err := pace.Wait(req.Context()); err != nil {
			return nil, fmt.Errorf("wait for a turn under the request pace: %w", err)
		}
	}
	background := t.tracker != nil && req.Context().Value(userRefreshKey{}) == nil &&
		(IsSyncBudgetContext(req.Context()) || req.Context().Value(backgroundDiscoveryKey{}) != nil)
	if background {
		if until := t.tracker.PausedUntil(); !until.IsZero() {
			return nil, t.rateLimitedError(until)
		}
	}
	if first, ok := req.Context().Value(repoResponseTimeoutKey{}).(*atomic.Pointer[error]); ok {
		if err := first.Load(); err != nil {
			return nil, fmt.Errorf("skipped after earlier timeout: %w", *err)
		}
	}
	if !ConsumeArchiveAttemptAllowance(req.Context()) {
		return nil, platform.ErrArchiveAttemptBudget
	}
	counted := t.budget != nil && IsSyncBudgetContext(req.Context())
	archive := IsArchiveSyncBudgetContext(req.Context())
	if archive && archiveAttemptProviderReserved(req.Context()) {
		counted = false
	}
	kind := syncSpendKind(req.Context())
	var window BudgetWindow
	if counted {
		liveFloor := 0
		if allowance, ok := req.Context().Value(archiveAttemptAllowanceKey{}).(*archiveAttemptAllowance); ok {
			liveFloor = allowance.liveFloor
		}
		var reserved bool
		var resetAt time.Time
		window, reserved, resetAt = t.budget.trySpendForTransport(
			1, kind, IsEssentialSyncBudgetContext(req.Context()), liveFloor,
		)
		if !reserved {
			return nil, newSyncBudgetExhaustedError(resetAt)
		}
	}
	resp, err := roundTripWithBackgroundTimeout(t.base, req)
	if t.tracker != nil && resp != nil && resp.StatusCode == http.StatusTooManyRequests {
		until := gitlabRateLimitDeadline(resp, time.Now())
		t.tracker.Pause(until)
		if background {
			// Given the response, the GitLab client would hold this worker until
			// its own wait ends and then send the request again.
			_ = resp.Body.Close()
			return nil, t.rateLimitedError(until)
		}
	}
	if counted && resp != nil && resp.StatusCode == http.StatusNotModified {
		t.budget.refundKind(window, 1, kind)
	}
	return resp, err
}

// gitlabRateLimitDeadline picks the end of a 429 wait. GitLab's own reset
// header stands in when Retry-After gives no future time, and a minute when
// neither does. Retry-After: 0 gives no pause.
func gitlabRateLimitDeadline(resp *http.Response, now time.Time) time.Time {
	status := githubapp.StatusError{StatusCode: resp.StatusCode, Header: http.Header{
		"Retry-After":       {resp.Header.Get("Retry-After")},
		"X-Ratelimit-Reset": {resp.Header.Get("RateLimit-Reset")},
	}}
	until := status.RetryDeadline(now)
	if !until.Before(now) {
		return until
	}
	status.Header.Del("Retry-After")
	if until = status.RetryDeadline(now); until.After(now) {
		return until
	}
	return now.Add(time.Minute)
}

// rateLimitedError reports a 429 wait as a duration: error text is saved, and
// the pause deadline must not outlive the process.
func (t *budgetTransport) rateLimitedError(until time.Time) error {
	limited := &platform.Error{
		Code: platform.ErrCodeRateLimited, Provider: platform.KindGitLab, PlatformHost: t.tracker.PlatformHost(),
		Err: errors.New("HTTP 429"),
	}
	if wait := time.Until(until); wait > 0 {
		limited.ResetAt = &until
		limited.Err = fmt.Errorf("HTTP 429, wait %s: %w", wait.Round(time.Second), platform.ErrBackgroundPaused)
	}
	return limited
}

// backgroundCredentialSource bounds token lookup independently of each wire attempt.
type backgroundCredentialSource struct{ platform.CredentialSource }

func (s backgroundCredentialSource) Token(ctx context.Context) (string, error) {
	if ctx.Value(backgroundResponseTimeoutKey{}) == nil {
		return s.CredentialSource.Token(ctx)
	}
	if first, ok := ctx.Value(repoResponseTimeoutKey{}).(*atomic.Pointer[error]); ok {
		if err := first.Load(); err != nil {
			return "", fmt.Errorf("skipped after earlier timeout: %w", *err)
		}
	}
	bounded, cancel := context.WithTimeout(ctx, backgroundResponseTimeout)
	defer cancel()
	token, err := s.CredentialSource.Token(bounded)
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		recordRepoResponseTimeout(ctx, err)
	}
	return token, err
}

func boundedCredentialSource(source platform.CredentialSource) platform.CredentialSource {
	if source == nil {
		return nil
	}
	return backgroundCredentialSource{source}
}

func roundTripWithBackgroundTimeout(base http.RoundTripper, req *http.Request) (*http.Response, error) {
	if req.Context().Value(backgroundResponseTimeoutKey{}) == nil {
		return base.RoundTrip(req)
	}
	ctx, cancel := context.WithCancel(req.Context())
	resp, err := platform.DoWithHeaderTimeout(base.RoundTrip, req.WithContext(ctx), backgroundResponseTimeout, "provider")
	if err != nil {
		cancel()
		if req.Context().Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			recordRepoResponseTimeout(req.Context(), err)
		}
		return nil, err
	}
	resp.Body = &backgroundResponseBody{ReadCloser: resp.Body, cancel: cancel, timeout: backgroundResponseTimeout, ctx: req.Context()}
	return resp, nil
}

// backgroundResponseBody bounds each wait for body bytes, not the time spent
// processing them, so a page that continues to arrive can take any length.
type backgroundResponseBody struct {
	io.ReadCloser
	cancel   context.CancelFunc
	timeout  time.Duration
	ctx      context.Context
	timedOut atomic.Bool
}

func (b *backgroundResponseBody) Read(p []byte) (int, error) {
	wait := time.AfterFunc(b.timeout, func() {
		b.timedOut.Store(true)
		b.cancel()
	})
	n, err := b.ReadCloser.Read(p)
	wait.Stop()
	if b.timedOut.Load() && err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("no provider response body data within %s: %w", b.timeout, context.DeadlineExceeded)
		recordRepoResponseTimeout(b.ctx, err)
	}
	return n, err
}

func recordRepoResponseTimeout(ctx context.Context, err error) {
	if first, ok := ctx.Value(repoResponseTimeoutKey{}).(*atomic.Pointer[error]); ok {
		first.CompareAndSwap(nil, &err)
	}
}

func (b *backgroundResponseBody) Close() error {
	b.cancel()
	return b.ReadCloser.Close()
}
