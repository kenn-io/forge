package ratelimit

import (
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cenkalti/backoff/v7"

	platformpkg "go.kenn.io/forge/platform"

	"go.kenn.io/forge/internal/db"
)

const RateReserveBuffer = 200

// persistDelay bounds how far the persisted row trails memory: the first change
// after a write schedules the next write this far out, and every change in
// between rides along with it.
const persistDelay = 10 * time.Second

type throttleStep struct {
	floor  float64
	factor int
}

var throttleSteps = []throttleStep{
	{0.50, 1},
	{0.25, 2},
	{0.10, 4},
	{0.00, 8},
}

// RateTracker records per-provider/host API request counts and rate limit
// state in memory. Request-path calls never touch the database; changed state
// is written to SQLite out of band for cross-restart visibility.
type RateTracker struct {
	mu            sync.Mutex
	db            *db.DB
	platform      string
	platformHost  string
	ratePrincipal string
	apiType       string
	count         int
	hourStart     time.Time
	remaining     int
	limit         int
	resetAt       *time.Time
	lastRolledAt  time.Time // prevents repeated rolls
	onWindowReset func()
	localBackoff  *backoff.ExponentialBackOff
	localRetryAt  time.Time
	throttleUntil time.Time

	// dirty marks state the database has not seen yet. flushMu orders writes
	// so an older snapshot never lands after a newer one.
	dirty   atomic.Bool
	flushMu sync.Mutex
}

// NewPlatformRateTracker creates a tracker for the given provider, host, and API type.
// It hydrates from DB if a row exists for the current hour.
func NewPlatformRateTracker(
	database *db.DB,
	platformName, platformHost, ratePrincipal, apiType string,
) *RateTracker {
	platformName = normalizedRatePlatform(platformName)
	rt := &RateTracker{
		db:            database,
		platform:      platformName,
		platformHost:  platformHost,
		ratePrincipal: strings.TrimSpace(ratePrincipal),
		apiType:       apiType,
		remaining:     -1,
		limit:         -1,
		hourStart:     truncateHour(time.Now().UTC()),
	}
	rt.hydrate()
	database.BeforeClose(rt.Flush)
	return rt
}

func (rt *RateTracker) hydrate() {
	row, err := rt.db.GetPlatformRateLimit(
		rt.platform, rt.platformHost, rt.ratePrincipal, rt.apiType,
	)
	if err != nil || row == nil {
		return
	}
	if row.ThrottleRetryAt != nil && time.Now().Before(*row.ThrottleRetryAt) {
		rt.throttleUntil = row.ThrottleRetryAt.UTC()
	}
	if row.RateResetAt != nil {
		if !time.Now().Before(*row.RateResetAt) {
			return // provider window expired
		}
	} else {
		now := truncateHour(time.Now().UTC())
		if row.HourStart.Before(now) {
			return // clock-hour expired, no provider data
		}
	}
	rt.count = row.RequestsHour
	rt.hourStart = row.HourStart
	rt.remaining = row.RateRemaining
	rt.limit = row.RateLimit
	rt.resetAt = row.RateResetAt
	if rt.remaining == 0 && rt.limit <= 0 && rt.resetAt == nil {
		rt.advanceLocalCooldown(time.Now().UTC())
	}
}

// Provider returns the provider name this tracker is scoped to.
func (rt *RateTracker) Provider() string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.platform
}

// PlatformHost returns the provider host this tracker is scoped to.
func (rt *RateTracker) PlatformHost() string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.platformHost
}

// Principal returns the identity whose capacity this tracker represents.
func (rt *RateTracker) Principal() string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.ratePrincipal
}

// APIType returns the API bucket type this tracker is scoped to.
func (rt *RateTracker) APIType() string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.apiType
}

// BucketKey returns the process-local map key for this provider/host bucket.
func (rt *RateTracker) BucketKey() string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return RateBucketKey(rt.platform, rt.platformHost, rt.ratePrincipal)
}

// RecordRequest increments the hourly request counter.
func (rt *RateTracker) RecordRequest() {
	rt.mu.Lock()
	resetFn := rt.rollIfNeeded()
	rt.count++
	rt.markDirty()
	rt.mu.Unlock()

	if resetFn != nil {
		resetFn()
	}
}

// SetOnWindowReset registers a callback invoked when a provider
// rate limit window reset is detected. The callback runs with
// the tracker's mutex released.
func (rt *RateTracker) SetOnWindowReset(fn func()) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.onWindowReset = fn
}

// UpdateFromRate updates remaining/limit/reset from provider response data. If
// the reset time moved forward, the provider started a new rate window and the
// request counter resets to stay aligned with that window.
func (rt *RateTracker) UpdateFromRate(rate platformpkg.Rate) {
	rt.updateFromRate(rate, 1, false)
}

// UpdateFromSnapshot updates remaining/limit/reset from provider snapshot data
// that does not itself represent a counted API request.
func (rt *RateTracker) UpdateFromSnapshot(rate platformpkg.Rate) {
	rt.updateFromRate(rate, 0, true)
}

func (rt *RateTracker) updateFromRate(
	rate platformpkg.Rate,
	resetWindowCount int,
	resetExpiredWindow bool,
) {
	rt.mu.Lock()
	now := time.Now().UTC()
	if rate.ThrottleUntil.After(rt.throttleUntil) {
		rt.throttleUntil = rate.ThrottleUntil.UTC()
		rt.markDirty()
	}
	if !rate.ThrottleUntil.IsZero() && rate.Limit == 0 && rate.Remaining == 0 && rate.Reset.IsZero() {
		rt.mu.Unlock()
		return
	}
	// A zero reset means the provider response carried no reset time. Store it
	// as nil (unknown), never as a non-nil zero timestamp: the tracker's
	// nil-for-unknown contract is what makes ShouldBackoff fall back to its
	// documented delay and keeps ArchiveSpendCeiling at zero. A non-nil year-one
	// reset would instead look like an already-expired window and release
	// archive surplus that no provider ever justified.
	var resetPtr *time.Time
	if !rate.Reset.IsZero() {
		resetTime := rate.Reset.UTC()
		resetPtr = &resetTime
	}
	// Detect provider window reset: remaining increases AND the
	// previous resetAt has passed (proving the old window ended).
	// Both conditions are required to avoid false resets from
	// out-of-order responses within the same window.
	var windowReset bool
	expiredWindow := rt.resetAt != nil && !now.Before(*rt.resetAt)
	if expiredWindow && (resetExpiredWindow ||
		rt.remaining >= 0 && rate.Remaining > rt.remaining) {
		rt.count = resetWindowCount
		rt.hourStart = now
		windowReset = true
	}
	fn := rt.onWindowReset
	rt.remaining = rate.Remaining
	rt.limit = rate.Limit
	rt.resetAt = resetPtr
	if rate.Remaining == 0 && rate.Limit <= 0 && rate.Reset.IsZero() {
		rt.advanceLocalCooldown(now)
	} else {
		rt.localBackoff = nil
		rt.localRetryAt = time.Time{}
	}
	rt.markDirty()
	rt.mu.Unlock()

	if windowReset && fn != nil {
		fn()
	}
}

// advanceLocalCooldown is called with mu held (or during construction).
// This is retry policy, not a claim about the provider's quota/reset window.
func (rt *RateTracker) advanceLocalCooldown(now time.Time) {
	if rt.localBackoff == nil {
		rt.localBackoff = backoff.NewExponentialBackOff()
		rt.localBackoff.InitialInterval = time.Minute
		rt.localBackoff.Multiplier = 2
		rt.localBackoff.MaxInterval = 5 * time.Minute
		rt.localBackoff.RandomizationFactor = 0
		rt.localBackoff.Reset()
	}
	rt.localRetryAt = now.Add(rt.localBackoff.NextBackOff())
}

// ShouldBackoff returns the remaining provider wait or local cooldown. Unknown
// quota exhaustion uses a bounded 1/2/4/5-minute cooldown; known quota without a
// reset retains its existing 60-second retry policy.
func (rt *RateTracker) ShouldBackoff() (bool, time.Duration) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if wait := time.Until(rt.throttleUntil); wait > 0 {
		if localWait := time.Until(rt.localRetryAt); localWait > wait {
			wait = localWait
		} else if rt.localRetryAt.IsZero() && rt.remaining == 0 {
			quotaWait := 60 * time.Second
			if rt.resetAt != nil {
				quotaWait = time.Until(*rt.resetAt)
			}
			if quotaWait > wait {
				wait = quotaWait
			}
		}
		return true, wait
	}
	if !rt.localRetryAt.IsZero() {
		wait := time.Until(rt.localRetryAt)
		if wait <= 0 {
			return false, 0
		}
		return true, wait
	}
	if rt.remaining != 0 {
		return false, 0
	}
	if rt.resetAt == nil {
		return true, 60 * time.Second
	}
	wait := time.Until(*rt.resetAt)
	if wait <= 0 {
		return false, 0
	}
	return true, wait
}

// ThrottleFactor returns a multiplier (1, 2, 4, or 8) based on
// how much remaining quota is left relative to the limit.
func (rt *RateTracker) ThrottleFactor() int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.isQuotaStale() {
		return 1
	}
	pct := float64(rt.remaining) / float64(rt.limit)
	for _, s := range throttleSteps {
		if pct > s.floor {
			return s.factor
		}
	}
	return throttleSteps[len(throttleSteps)-1].factor
}

// Throttled reports whether a server-directed deadline is active.
func (rt *RateTracker) Throttled() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return time.Now().Before(rt.throttleUntil)
}

// ThrottleUntil returns the last server-directed deadline, even after it has
// expired, so deferred discovery can wait again if a later 429 extends it.
func (rt *RateTracker) ThrottleUntil() time.Time {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.throttleUntil
}

// IsPaused reports an active throttle or fresh quota at or below the reserve.
func (rt *RateTracker) IsPaused() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if time.Now().Before(rt.throttleUntil) {
		return true
	}
	if !rt.localRetryAt.IsZero() {
		return time.Now().Before(rt.localRetryAt)
	}
	if rt.isQuotaStale() {
		return false
	}
	return rt.remaining <= RateReserveBuffer
}

// Remaining returns the last known remaining request count.
func (rt *RateTracker) Remaining() int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.remaining
}

// RateLimit returns the last known rate limit.
func (rt *RateTracker) RateLimit() int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.limit
}

// Known returns true if we have received at least one rate
// limit response with a positive limit value.
func (rt *RateTracker) Known() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.limit > 0
}

// RequestsThisHour returns the number of requests recorded in
// the current hour window.
func (rt *RateTracker) RequestsThisHour() int {
	rt.mu.Lock()
	resetFn := rt.rollIfNeeded()
	count := rt.count
	rt.mu.Unlock()

	if resetFn != nil {
		resetFn()
	}
	return count
}

// ResetAt returns a copy of the reset time, or nil if unknown.
func (rt *RateTracker) ResetAt() *time.Time {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.resetAt == nil {
		return nil
	}
	t := *rt.resetAt
	return &t
}

// RetryAt reports the effective deadline for active gates. ResetAt remains the
// unmodified provider observation.
func (rt *RateTracker) RetryAt() *time.Time {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	now := time.Now()
	deadline := rt.throttleUntil
	if rt.localRetryAt.After(now) && rt.localRetryAt.After(deadline) {
		deadline = rt.localRetryAt
	}
	if rt.resetAt != nil && (!deadline.After(now) || !rt.isQuotaStale() && rt.remaining <= RateReserveBuffer && rt.resetAt.After(deadline)) {
		deadline = *rt.resetAt
	}
	if deadline.IsZero() || !deadline.After(now) && rt.resetAt == nil {
		return nil
	}
	return new(deadline)
}

// SetResetAtForTesting overrides the reset time for tests that need to exercise
// window rollover behavior without sleeping.
func (rt *RateTracker) SetResetAtForTesting(resetAt time.Time) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.resetAt = &resetAt
}

// HourStart returns the start of the current tracking hour.
func (rt *RateTracker) HourStart() time.Time {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.hourStart
}

// isQuotaStale returns true when quota data is unknown or
// expired. Must be called with mu held.
func (rt *RateTracker) isQuotaStale() bool {
	if rt.remaining < 0 || rt.limit <= 0 {
		return true
	}
	if rt.resetAt != nil && !time.Now().Before(*rt.resetAt) {
		return true
	}
	return false
}

// rollIfNeeded resets the counter and quota state when the
// rate window has expired. When the provider's resetAt is known, it
// defines the window; otherwise falls back to clock-hour
// boundaries. Must be called with mu held.
func (rt *RateTracker) rollIfNeeded() func() {
	if rt.resetAt != nil {
		if !time.Now().Before(*rt.resetAt) && !rt.lastRolledAt.Equal(*rt.resetAt) {
			rt.lastRolledAt = *rt.resetAt
			rt.count = 0
			rt.hourStart = time.Now().UTC()
			rt.remaining = -1
			// Keep rt.limit — the account rate cap (e.g. 5000)
			// does not change between windows.
			rt.resetAt = nil
			rt.markDirty()
			return rt.onWindowReset
		}
		return nil
	}
	now := truncateHour(time.Now().UTC())
	if now.After(rt.hourStart) {
		rt.count = 0
		rt.hourStart = now
		rt.remaining = -1
		// Keep rt.limit — same reasoning as above.
		rt.markDirty()
		return rt.onWindowReset
	}
	return nil
}

// markDirty schedules a write of the current state. Only the first change
// after a write arms the timer, so a burst of requests costs one write.
func (rt *RateTracker) markDirty() {
	if rt.dirty.CompareAndSwap(false, true) {
		time.AfterFunc(persistDelay, rt.Flush)
	}
}

// Flush writes the latest state to the database if it changed since the last
// write. It runs from the persist timer and at shutdown, never on the request
// path, and holds mu only to copy the state.
func (rt *RateTracker) Flush() {
	rt.flushMu.Lock()
	defer rt.flushMu.Unlock()
	if !rt.dirty.Swap(false) {
		return
	}
	rt.mu.Lock()
	count, hourStart := rt.count, rt.hourStart
	remaining, limit := rt.remaining, rt.limit
	var resetAt *time.Time
	if rt.resetAt != nil {
		resetAt = new(*rt.resetAt)
	}
	var throttleRetryAt *time.Time
	if time.Now().Before(rt.throttleUntil) {
		throttleRetryAt = new(rt.throttleUntil)
	}
	rt.mu.Unlock()

	err := rt.db.UpsertPlatformRateLimit(
		rt.platform,
		rt.platformHost,
		rt.ratePrincipal,
		rt.apiType,
		count,
		hourStart,
		remaining,
		limit,
		resetAt,
		throttleRetryAt,
	)
	if err != nil {
		slog.Warn("persist rate limit failed",
			"host", rt.platformHost, "err", err,
		)
	}
}

// truncateHour returns t truncated to the start of its hour.
func truncateHour(t time.Time) time.Time {
	return t.Truncate(time.Hour)
}

func normalizedRatePlatform(platformName string) string {
	platformName = strings.ToLower(strings.TrimSpace(platformName))
	if platformName == "" {
		return "github"
	}
	return platformName
}

// RateBucketKey returns the process-local key for a provider identity bucket.
func RateBucketKey(platformName, platformHost, ratePrincipal string) string {
	platformName = normalizedRatePlatform(platformName)
	platformHost = strings.ToLower(strings.TrimSpace(platformHost))
	ratePrincipal = strings.TrimSpace(ratePrincipal)
	if ratePrincipal == "host" {
		if platformName == "github" {
			return platformHost
		}
		return platformName + ":" + platformHost
	}
	return strings.Join([]string{
		platformName, platformHost, ratePrincipal,
	}, "\x00")
}
