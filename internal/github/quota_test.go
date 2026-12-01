package github

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	quotaTestApp  = IdentityKey{Host: "github.com", Principal: "installation:42"}
	quotaTestUser = IdentityKey{Host: "github.com", Principal: "user:7"}
)

func TestQuotaRegistryScopesObservationsByCredentialAndResource(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	registry := NewQuotaRegistry()
	reset := time.Date(2026, 7, 24, 18, 0, 0, 0, time.UTC)

	registry.ObserveHeaders(quotaTestApp, QuotaResourceREST,
		quotaTestHeaders(15000, 14900, reset))
	registry.ObserveHeaders(quotaTestUser, QuotaResourceREST,
		quotaTestHeaders(5000, 4900, reset))
	registry.ObserveHeaders(quotaTestApp, QuotaResourceGraphQL,
		quotaTestHeaders(10000, 9900, reset))

	appREST, ok := registry.Get(quotaTestApp, QuotaResourceREST)
	require.True(ok)
	userREST, ok := registry.Get(quotaTestUser, QuotaResourceREST)
	require.True(ok)
	appGraphQL, ok := registry.Get(quotaTestApp, QuotaResourceGraphQL)
	require.True(ok)

	assert.Equal(15000, appREST.Limit)
	assert.Equal(14900, appREST.Remaining)
	assert.Equal(5000, userREST.Limit)
	assert.Equal(4900, userREST.Remaining)
	assert.Equal(10000, appGraphQL.Limit)
	assert.Equal(9900, appGraphQL.Remaining)
	assert.Equal(reset, appGraphQL.ResetAt)
}

func TestQuotaRegistryIncompleteHeadersPreserveLastProviderFacts(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	registry := NewQuotaRegistry()
	reset := time.Date(2026, 7, 24, 18, 0, 0, 0, time.UTC)
	registry.ObserveHeaders(quotaTestUser, QuotaResourceREST,
		quotaTestHeaders(5000, 4321, reset))

	registry.ObserveHeaders(quotaTestUser, QuotaResourceREST, http.Header{})

	pool, ok := registry.Get(quotaTestUser, QuotaResourceREST)
	require.True(t, ok)
	assert.Equal(5000, pool.Limit)
	assert.Equal(4321, pool.Remaining)
	assert.Equal(reset, pool.ResetAt)
	assert.Equal(2, pool.Requests)
}

func TestQuotaRegistryReserveRequiresEveryKnownPool(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	registry := NewQuotaRegistry()
	reset := time.Now().UTC().Add(time.Hour)
	registry.UpdateSnapshot(quotaTestApp, QuotaResourceREST,
		Rate{Limit: 15000, Remaining: 1000, Reset: reset})

	unknown := registry.CheckReserve(
		quotaTestApp,
		[]QuotaResource{QuotaResourceREST, QuotaResourceGraphQL}, 10, RateReserveBuffer,
	)
	assert.False(unknown.Allowed)
	assert.False(unknown.Known)

	registry.UpdateSnapshot(quotaTestApp, QuotaResourceGraphQL,
		Rate{Limit: 10000, Remaining: RateReserveBuffer + 9, Reset: reset})
	insufficient := registry.CheckReserve(
		quotaTestApp,
		[]QuotaResource{QuotaResourceREST, QuotaResourceGraphQL}, 10, RateReserveBuffer,
	)
	assert.False(insufficient.Allowed)
	assert.True(insufficient.Known)
	assert.Equal(reset, *insufficient.ResetAt)

	registry.UpdateSnapshot(quotaTestApp, QuotaResourceGraphQL,
		Rate{Limit: 10000, Remaining: RateReserveBuffer + 10, Reset: reset})
	allowed := registry.CheckReserve(
		quotaTestApp,
		[]QuotaResource{QuotaResourceREST, QuotaResourceGraphQL}, 10, RateReserveBuffer,
	)
	assert.True(allowed.Allowed)
	assert.True(allowed.Known)
}

func TestQuotaRegistryTreatsExpiredProviderWindowAsUnknown(t *testing.T) {
	t.Parallel()

	registry := NewQuotaRegistry()
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 0, Reset: time.Now().UTC().Add(-time.Second),
	})

	availability := registry.CheckReserve(
		quotaTestUser, []QuotaResource{QuotaResourceREST}, 1, RateReserveBuffer,
	)

	assert.False(t, availability.Allowed)
	assert.False(t, availability.Known)
	assert.Nil(t, availability.ResetAt)
}

func TestQuotaRegistryPacingWindowUsesSmallestLimitAndLatestReset(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 0, 0, 0, time.UTC)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	restReset := now.Add(55 * time.Minute)
	graphQLReset := now.Add(50 * time.Minute)
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 4500, Reset: restReset,
	})
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceGraphQL, Rate{
		Limit: 10000, Remaining: 9000, Reset: graphQLReset,
	})

	window, ok := registry.PacingWindow(
		quotaTestUser, []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)

	require.True(ok)
	assert.Equal(5000, window.Limit)
	assert.Equal(4500, window.Remaining)
	assert.Equal(restReset, window.ResetAt)
}

func TestQuotaRegistryPacingWindowTracksStaggeredResourceResets(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 0, 0, 0, time.UTC)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	restReset := now.Add(5 * time.Minute)
	graphQLReset := now.Add(30 * time.Minute)
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 4500, Reset: restReset,
	})
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceGraphQL, Rate{
		Limit: 5000, Remaining: 4500, Reset: graphQLReset,
	})

	window, ok := registry.PacingWindow(
		quotaTestUser, []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)
	require.True(ok)
	assert.Equal(restReset, window.Resources[QuotaResourceREST].ResetAt)
	assert.Equal(graphQLReset, window.Resources[QuotaResourceGraphQL].ResetAt)

	// Advancing only the earlier REST pool changes the combined maximum while
	// GraphQL still belongs to its original window.
	nextRESTReset := now.Add(31 * time.Minute)
	now = restReset.Add(time.Second)
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 5000, Reset: nextRESTReset,
	})
	window, ok = registry.PacingWindow(
		quotaTestUser, []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)
	require.True(ok)
	assert.Equal(nextRESTReset, window.ResetAt)
	assert.Equal(nextRESTReset, window.Resources[QuotaResourceREST].ResetAt)
	assert.Equal(graphQLReset, window.Resources[QuotaResourceGraphQL].ResetAt)
}

func TestQuotaRegistryPacingWindowRequiresEveryCurrentPool(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 0, 0, 0, time.UTC)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 4500, Reset: now.Add(time.Hour),
	})

	_, ok := registry.PacingWindow(
		quotaTestUser, []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)
	assert.False(ok)

	registry.UpdateSnapshot(quotaTestUser, QuotaResourceGraphQL, Rate{
		Limit: 5000, Remaining: 4500, Reset: now.Add(-time.Second),
	})
	_, ok = registry.PacingWindow(
		quotaTestUser, []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)
	assert.False(ok)
}

// TestQuotaTransportAttributesEachChainToItsBoundIdentity pins the split-auth
// attribution rule: a route's read chain spends its App installation pool
// while its mutation/notification chain spends the user's, so one credential's
// usage can never be billed to the other.
func TestQuotaTransportAttributesEachChainToItsBoundIdentity(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	registry := NewQuotaRegistry()
	respond := func(limit, remaining int) platform.RoundTripFunc {
		return func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: quotaTestHeaders(
					limit, remaining, time.Now().UTC().Add(time.Hour),
				),
				Body:    io.NopCloser(strings.NewReader("{}")),
				Request: req,
			}, nil
		}
	}
	readChain := &quotaTransport{
		base: respond(15000, 14999), registry: registry,
		identity: quotaTestApp, resource: QuotaResourceREST,
	}
	writeChain := &quotaTransport{
		base: respond(5000, 4999), registry: registry,
		identity: quotaTestUser, resource: QuotaResourceREST,
	}

	readReq, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, "https://api.github.com/repos/acme/widget", nil,
	)
	require.NoError(err)
	resp, err := readChain.RoundTrip(readReq)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(err)

	writeReq, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, "https://api.github.com/notifications", nil,
	)
	require.NoError(err)
	resp, err = writeChain.RoundTrip(writeReq)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(err)

	app, ok := registry.Get(quotaTestApp, QuotaResourceREST)
	require.True(ok)
	user, ok := registry.Get(quotaTestUser, QuotaResourceREST)
	require.True(ok)
	assert.Equal(14999, app.Remaining)
	assert.Equal(4999, user.Remaining)
}

func quotaTestHeaders(limit, remaining int, reset time.Time) http.Header {
	return http.Header{
		"X-Ratelimit-Limit":     []string{strconv.Itoa(limit)},
		"X-Ratelimit-Remaining": []string{strconv.Itoa(remaining)},
		"X-Ratelimit-Reset":     []string{strconv.FormatInt(reset.Unix(), 10)},
	}
}

// An unknown resource must not hide a known-exhausted one. Background callers
// treat unknown quota as permission to proceed, so if REST is at its reserve
// while GraphQL has never been observed, admitting the work would spend REST
// past the reserve held for foreground mutations.
func TestQuotaAvailabilityUnknownResourceDoesNotMaskExhaustedResource(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	registry := NewQuotaRegistry()
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 200, Reset: time.Now().UTC().Add(time.Hour),
	})

	availability := registry.CheckReserve(
		quotaTestUser,
		[]QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
		1,
		200,
	)

	assert.False(availability.Allowed)
	assert.False(availability.Known, "the GraphQL pool has not been observed")
	assert.True(availability.Exhausted, "the REST pool is known to be at its reserve")
	assert.False(availability.AllowedOrUnobserved(),
		"an unobserved GraphQL pool must not admit work the REST reserve forbids")
}

// With nothing observed at all, background work still proceeds: response
// headers are what populate the registry in the first place.
func TestQuotaAvailabilityFullyUnobservedAllowsBackgroundWork(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	registry := NewQuotaRegistry()

	availability := registry.CheckReserve(
		quotaTestUser, []QuotaResource{QuotaResourceREST}, 1, 200,
	)

	assert.False(availability.Allowed)
	assert.False(availability.Known)
	assert.False(availability.Exhausted)
	assert.True(availability.AllowedOrUnobserved())
}

// The quota registry lives only in memory, so a restart starts it empty while
// the rate tracker rehydrates the same credential's pool from SQLite. Treating
// that as unobserved would admit background work against a reserve the
// persisted state already says is spent -- and the /rate_limit refresh that
// would repopulate the registry is exactly what fails when a credential is in
// trouble.
func TestBackgroundAdmissionUsesPersistedTrackerWhenRegistryIsEmpty(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	bucket := RateBucketKey("github", "github.com", "user:7")
	tracker := NewRateTracker(database, "github.com", "user:7", "rest")
	tracker.UpdateFromSnapshot(Rate{
		Limit: 5000, Remaining: RateReserveBuffer,
		Reset: time.Now().UTC().Add(time.Hour),
	})
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	router, err := NewHostRouter("github.com", &Route{
		Key: RouteKey{Host: "github.com", Owner: "acme"}, Client: &mockClient{},
		ReadIdentity: identity, WriteIdentity: identity,
	})
	require.NoError(err)
	syncer := withProviderHosts(&Syncer{
		quotaRegistry: NewQuotaRegistry(),
	}, providerHostState{
		routers:      map[string]*HostRouter{"github.com": router},
		rateTrackers: map[string]*RateTracker{bucket: tracker},
	})

	assert.True(
		syncer.backgroundReserveExhausted(repo, QuotaResourceREST, false),
		"a persisted pool at its reserve must not read as unobserved")
}

// A persisted window that has already elapsed describes a quota that has since
// reset, so it must not hold back work the provider would now accept.
func TestBackgroundAdmissionIgnoresPersistedTrackerPastItsResetWindow(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	bucket := RateBucketKey("github", "github.com", "user:7")
	tracker := NewRateTracker(database, "github.com", "user:7", "rest")
	tracker.UpdateFromSnapshot(Rate{
		Limit: 5000, Remaining: RateReserveBuffer,
		Reset: time.Now().UTC().Add(time.Hour),
	})
	tracker.SetResetAtForTesting(time.Now().UTC().Add(-time.Minute))
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	router, err := NewHostRouter("github.com", &Route{
		Key: RouteKey{Host: "github.com", Owner: "acme"}, Client: &mockClient{},
		ReadIdentity: identity, WriteIdentity: identity,
	})
	require.NoError(err)
	syncer := withProviderHosts(&Syncer{
		quotaRegistry: NewQuotaRegistry(),
	}, providerHostState{
		routers:      map[string]*HostRouter{"github.com": router},
		rateTrackers: map[string]*RateTracker{bucket: tracker},
	})

	assert.False(
		syncer.backgroundReserveExhausted(repo, QuotaResourceREST, false),
		"an elapsed persisted window cannot speak for the current quota")
}

// Concurrent responses complete out of order, so a header issued earlier can
// arrive after a later one. Within one reset window the provider's remaining
// only falls, and a stale header must not hand back quota already spent.
func TestQuotaRegistryHeadersNeverRaiseRemainingWithinAWindow(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	registry := NewQuotaRegistry()
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	header := func(remaining int, at time.Time) http.Header {
		h := http.Header{}
		h.Set("X-RateLimit-Limit", "5000")
		h.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
		h.Set("X-RateLimit-Reset", strconv.FormatInt(at.Unix(), 10))
		return h
	}

	registry.ObserveHeaders(identity, QuotaResourceREST, header(4000, reset))
	// The straggler was issued before the one above and reports more headroom.
	registry.ObserveHeaders(identity, QuotaResourceREST, header(4200, reset))

	pool, ok := registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(4000, pool.Remaining,
		"a late-arriving older header must not restore spent quota")

	// Once the window has ended, the next one is a fresh quota and replaces
	// the pool outright.
	now := reset.Add(time.Second)
	registry.now = func() time.Time { return now }
	nextReset := now.Add(time.Hour)
	registry.ObserveHeaders(identity, QuotaResourceREST, header(5000, nextReset))
	pool, ok = registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(5000, pool.Remaining)
	assert.True(pool.ResetAt.Equal(nextReset))
}

// GitHub can report more than one live rate-limit window for a credential and
// resource, and answers from each in turn. The pool has to follow the window
// with the least left: a request served from that window is refused when it
// runs out, however much the other one has.
func TestQuotaRegistryFollowsTheTightestLiveWindow(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	now := time.Date(2026, 7, 28, 14, 20, 0, 0, time.UTC)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	busyReset := now.Add(10 * time.Minute)
	quietReset := now.Add(31 * time.Minute)
	observe := func(remaining int, reset time.Time) QuotaPool {
		registry.ObserveHeaders(quotaTestApp, QuotaResourceREST,
			quotaTestHeaders(15000, remaining, reset))
		pool, ok := registry.Get(quotaTestApp, QuotaResourceREST)
		require.True(ok)
		return pool
	}

	pool := observe(9000, busyReset)
	assert.Equal(9000, pool.Remaining)

	// The quiet window resets later, but it is not a newer quota.
	pool = observe(14994, quietReset)
	assert.Equal(9000, pool.Remaining,
		"a window with more room must not hide the one that is nearly spent")
	assert.True(pool.ResetAt.Equal(busyReset))

	pool = observe(8990, busyReset)
	assert.Equal(8990, pool.Remaining,
		"the pool must keep counting down in the window it follows")

	// The quiet window becomes the tighter one, although the pool's own
	// window is still open.
	pool = observe(8000, quietReset)
	assert.Equal(8000, pool.Remaining)
	assert.True(pool.ResetAt.Equal(quietReset))

	// And back, to a window that resets earlier than the pool's.
	pool = observe(7000, busyReset)
	assert.Equal(7000, pool.Remaining)
	assert.True(pool.ResetAt.Equal(busyReset))

	// When the pool's window ends, the other live window is all that is left.
	now = busyReset.Add(time.Second)
	pool = observe(7990, quietReset)
	assert.Equal(7990, pool.Remaining)
	assert.True(pool.ResetAt.Equal(quietReset))
}

// A window with nothing spent reports its reset as an hour after the request,
// so every such reading names a later window than the last. Following them
// would hold the pool at its full limit while the window in use runs down.
func TestQuotaRegistryIgnoresAnUnusedWindowWhileOneIsInUse(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	now := time.Date(2026, 7, 28, 14, 20, 0, 0, time.UTC)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	inUseReset := now.Add(45 * time.Minute)
	registry.ObserveHeaders(quotaTestApp, QuotaResourceGraphQL,
		quotaTestHeaders(10000, 9581, inUseReset))

	for range 3 {
		now = now.Add(time.Minute)
		registry.ObserveHeaders(quotaTestApp, QuotaResourceGraphQL,
			quotaTestHeaders(10000, 10000, now.Add(time.Hour)))
	}
	registry.ObserveHeaders(quotaTestApp, QuotaResourceGraphQL,
		quotaTestHeaders(10000, 7700, inUseReset))

	window, ok := registry.PacingWindow(
		quotaTestApp, []QuotaResource{QuotaResourceGraphQL},
	)
	require.True(ok)
	assert.Equal(7700, window.Remaining)
	// 42 minutes before the in-use window resets, its floor is 7600.
	assert.Equal(100, window.ArchiveHeadroom,
		"archive headroom must come from the window that is being spent")
}

// An attempt no response has answered may still be counted by the provider,
// so its reservation has to outlast the pool moving to another live window. It
// ends with the window it was made in.
func TestQuotaRegistryKeepsUnansweredReservationsWhenThePoolChangesWindow(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	now := time.Date(2026, 7, 28, 14, 20, 0, 0, time.UTC)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	firstReset := now.Add(10 * time.Minute)
	tighterReset := now.Add(31 * time.Minute)
	resources := []QuotaResource{QuotaResourceREST}
	registry.ObserveHeaders(quotaTestApp, QuotaResourceREST,
		quotaTestHeaders(15000, 9000, firstReset))
	_, reserved := registry.reserveArchiveAttempt(quotaTestApp, resources, QuotaResourceREST)
	require.True(reserved)

	registry.ObserveHeaders(quotaTestApp, QuotaResourceREST,
		quotaTestHeaders(15000, 8000, tighterReset))
	window, ok := registry.PacingWindow(quotaTestApp, resources)
	require.True(ok)
	assert.Equal(7999, window.Remaining)

	now = firstReset.Add(time.Second)
	window, ok = registry.PacingWindow(quotaTestApp, resources)
	require.True(ok)
	assert.Equal(8000, window.Remaining)
}

// /rate_limit is answered from one of the live windows too, so a snapshot of
// a window with more room says nothing about the one the pool follows.
func TestQuotaRegistrySnapshotOfARoomierWindowDoesNotRaiseThePool(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	now := time.Date(2026, 7, 28, 14, 20, 0, 0, time.UTC)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	busyReset := now.Add(10 * time.Minute)
	quietReset := now.Add(31 * time.Minute)
	registry.ObserveHeaders(quotaTestApp, QuotaResourceREST,
		quotaTestHeaders(15000, 3200, busyReset))

	registry.UpdateSnapshot(quotaTestApp, QuotaResourceREST, Rate{
		Limit: 15000, Remaining: 14994, Reset: quietReset,
	})
	pool, ok := registry.Get(quotaTestApp, QuotaResourceREST)
	require.True(ok)
	assert.Equal(3200, pool.Remaining)
	assert.True(pool.ResetAt.Equal(busyReset))

	// A snapshot of a tighter window is the binding one from then on.
	registry.UpdateSnapshot(quotaTestApp, QuotaResourceREST, Rate{
		Limit: 15000, Remaining: 3100, Reset: quietReset,
	})
	pool, ok = registry.Get(quotaTestApp, QuotaResourceREST)
	require.True(ok)
	assert.Equal(3100, pool.Remaining)
	assert.True(pool.ResetAt.Equal(quietReset))
}

// A response from the previous reset window can arrive after a new-window
// response. Rewinding ResetAt to the old window would make the pool look
// expired -- and an expired pool reads as unobserved, which admits background
// work the newer observation had already ruled out.
func TestQuotaRegistryHeadersFromAnOlderWindowDoNotRewindThePool(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	registry := NewQuotaRegistry()
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	oldReset := time.Now().UTC().Add(-time.Second).Truncate(time.Second)
	newReset := oldReset.Add(time.Hour)
	header := func(remaining int, at time.Time) http.Header {
		h := http.Header{}
		h.Set("X-RateLimit-Limit", "5000")
		h.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
		h.Set("X-RateLimit-Reset", strconv.FormatInt(at.Unix(), 10))
		return h
	}

	registry.ObserveHeaders(identity, QuotaResourceREST, header(4990, newReset))
	// The straggler belongs to the window that has already closed, where far
	// less was left.
	registry.ObserveHeaders(identity, QuotaResourceREST, header(300, oldReset))

	pool, ok := registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(4990, pool.Remaining,
		"a closed window must not overwrite the current one")
	assert.True(pool.ResetAt.Equal(newReset),
		"the pool must not rewind to a window that has already reset")
}

// A delayed /rate_limit response can land after the window it describes has
// closed. Rewinding to it would make the pool read as expired, and expired
// reads as unobserved.
func TestQuotaRegistrySnapshotFromAnOlderWindowDoesNotRewindThePool(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	registry := NewQuotaRegistry()
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	oldReset := time.Now().UTC().Add(-time.Second).Truncate(time.Second)
	newReset := oldReset.Add(time.Hour)

	registry.UpdateSnapshot(identity, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 4990, Reset: newReset,
	})
	registry.UpdateSnapshot(identity, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 300, Reset: oldReset,
	})

	pool, ok := registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(4990, pool.Remaining)
	assert.True(pool.ResetAt.Equal(newReset))
}

// The reserve is evaluated on the snapshot cadence, not per repository, per
// queue item, or per page. Inside one window every consumer answers from the
// same decision, so a pool that moves mid-window is not observed until the
// window turns.
func TestBackgroundReserveIsEvaluatedOncePerCadenceWindow(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	registry := NewQuotaRegistry()
	reset := time.Now().UTC().Add(time.Hour)
	registry.UpdateSnapshot(identity, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 4000, Reset: reset,
	})
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	router, err := NewHostRouter("github.com", &Route{
		Key: RouteKey{Host: "github.com", Owner: "acme"}, Client: &mockClient{},
		ReadIdentity: identity, WriteIdentity: identity,
	})
	require.NoError(err)
	clock := time.Now().UTC()
	syncer := withProviderHosts(&Syncer{
		quotaRegistry: registry,
		now:           func() time.Time { return clock },
	}, providerHostState{
		routers: map[string]*HostRouter{"github.com": router},
	})

	assert.False(syncer.backgroundReserveExhausted(
		repo, QuotaResourceREST, false))

	registry.UpdateSnapshot(identity, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: RateReserveBuffer, Reset: reset,
	})
	assert.False(
		syncer.backgroundReserveExhausted(repo, QuotaResourceREST, false),
		"the verdict holds for the window rather than being re-derived")

	clock = clock.Add(rateLimitSnapshotRefreshInterval)
	assert.True(
		syncer.backgroundReserveExhausted(repo, QuotaResourceREST, false),
		"the window turning is what picks up the new pool")
}

// A snapshot refresh replaces the numbers the cached verdict was computed from,
// so the refresh itself must drop the verdict rather than leave it to age out.
// This is what puts the reserve on the snapshot's cadence rather than merely on
// the same interval.
func TestSnapshotRefreshDropsTheCachedReserveVerdict(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	bucket := RateBucketKey("github", "github.com", "user:7")
	tracker := NewRateTracker(database, "github.com", "user:7", "rest")
	registry := NewQuotaRegistry()
	reset := time.Now().UTC().Add(time.Hour)
	registry.UpdateSnapshot(identity, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 4000, Reset: reset,
	})
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	// The refresh reports a credential that has reached its reserve.
	client := &credentialRateLimitSnapshotMockClient{
		mockClient: &mockClient{},
		appSnapshot: &platformgithub.RateLimitSnapshot{
			Core: &Rate{Limit: 5000, Remaining: RateReserveBuffer, Reset: reset},
		},
	}
	router, err := NewHostRouter("github.com", &Route{
		Key: RouteKey{Host: "github.com", Owner: "acme"}, Client: client,
		ReadIdentity: identity, WriteIdentity: identity,
	})
	require.NoError(err)
	syncer := withProviderHosts(&Syncer{
		clients:                  registryFromGitHubClients(map[string]Client{"github.com": client}),
		quotaRegistry:            registry,
		rateLimitSnapshotRefresh: make(map[string]time.Time),
		now:                      time.Now,
	}, providerHostState{
		routers:      map[string]*HostRouter{"github.com": router},
		rateTrackers: map[string]*RateTracker{bucket: tracker},
	})
	require.False(
		syncer.backgroundReserveExhausted(repo, QuotaResourceREST, false),
		"the credential starts with headroom",
	)

	syncer.RefreshRateLimitSnapshots(t.Context())

	assert.True(
		syncer.backgroundReserveExhausted(repo, QuotaResourceREST, false),
		"a fresh snapshot must take effect without waiting out the window")
}

// Archive headroom is computed per pool — remaining minus that pool's own
// reserve — and the window carries the minimum. Taking min(limit) and
// min(remaining) from different pools would understate a larger pool's
// reserve and admit spend below its floor.
func TestQuotaRegistryPacingWindowArchiveHeadroomIsPerPool(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 0, 0, 0, time.UTC)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	reset := now.Add(30 * time.Minute)
	// Halfway through the window REST's floor is 9000, halfway between its
	// limit and its limit/5 reserve, and GraphQL's is 3000. REST sits exactly
	// on its own floor; GraphQL has plenty.
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 15000, Remaining: 9000, Reset: reset,
	})
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceGraphQL, Rate{
		Limit: 5000, Remaining: 4800, Reset: reset,
	})

	window, ok := registry.PacingWindow(
		quotaTestUser, []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)

	require.True(ok)
	assert.Zero(window.ArchiveHeadroom)

	// With REST above its floor, GraphQL's headroom (4800-3000) binds.
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 15000, Remaining: 14000, Reset: reset,
	})
	window, ok = registry.PacingWindow(
		quotaTestUser, []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)
	require.True(ok)
	assert.Equal(1800, window.ArchiveHeadroom)
}

// The pacing window carries each pool's own limit, remaining, headroom, and
// reset so callers can attribute the binding constraint and the recovery time
// to the pool that owns them.
// Archive work may take only what live sync has left unused so far in the
// window. Its floor falls from the whole limit when the window opens to the
// archive reserve at the reset, so the same remaining quota is out of reach
// early in the hour and available later.
func TestQuotaRegistryArchiveFloorFallsThroughTheWindow(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	reset := time.Date(2026, 7, 28, 19, 0, 0, 0, time.UTC)
	now := reset.Add(-time.Hour)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	resources := []QuotaResource{QuotaResourceREST}
	registry.UpdateSnapshot(quotaTestApp, QuotaResourceREST, Rate{
		Limit: 15000, Remaining: 12000, Reset: reset,
	})
	headroomWith := func(left time.Duration) int {
		now = reset.Add(-left)
		window, ok := registry.PacingWindow(quotaTestApp, resources)
		require.True(ok)
		return window.ArchiveHeadroom
	}

	assert.Equal(-3000, headroomWith(time.Hour),
		"a fresh window holds everything back for live sync")
	assert.Equal(0, headroomWith(45*time.Minute))
	assert.Equal(3000, headroomWith(30*time.Minute))
	assert.Equal(6000, headroomWith(15*time.Minute))

	// The floor ends at the archive reserve, never below it.
	registry.UpdateSnapshot(quotaTestApp, QuotaResourceREST, Rate{
		Limit: 15000, Remaining: 3000, Reset: reset,
	})
	assert.Equal(0, headroomWith(time.Millisecond))
}

// A pool short of headroom recovers as its floor falls, usually long before
// the reset. The retry time has to say so, or archive work would sit out the
// rest of every window it was once refused in.
func TestQuotaPacingWindowRetriesWhenTheFloorHasMadeRoom(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 15, 0, 0, time.UTC)
	reset := now.Add(45 * time.Minute)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	resources := []QuotaResource{QuotaResourceREST}
	// 45 minutes before the reset the floor is 4000, so headroom is -200. It
	// falls 4000 an hour, and a request costing 26 needs it 226 lower.
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 3800, Reset: reset,
	})
	window, ok := registry.PacingWindow(quotaTestUser, resources)
	require.True(ok)
	assert.WithinDuration(
		now.Add(203*time.Second), window.ArchiveRetryAt(26, now), time.Second,
	)

	// Below the reserve itself, only the reset brings quota back.
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 5000, Remaining: 900, Reset: reset,
	})
	window, ok = registry.PacingWindow(quotaTestUser, resources)
	require.True(ok)
	assert.Equal(reset, window.ArchiveRetryAt(26, now))
}

func TestQuotaRegistryPacingWindowExposesPerResourcePools(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 0, 0, 0, time.UTC)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	restReset := now.Add(10 * time.Minute)
	graphQLReset := now.Add(30 * time.Minute)
	// Ten minutes before its reset REST's floor is 5000; thirty minutes
	// before its own, GraphQL's is 3000.
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceREST, Rate{
		Limit: 15000, Remaining: 5000, Reset: restReset,
	})
	registry.UpdateSnapshot(quotaTestUser, QuotaResourceGraphQL, Rate{
		Limit: 5000, Remaining: 4800, Reset: graphQLReset,
	})

	window, ok := registry.PacingWindow(
		quotaTestUser, []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)

	require.True(ok)
	rest := window.Resources[QuotaResourceREST]
	assert.Equal(15000, rest.Limit)
	assert.Equal(5000, rest.Remaining)
	assert.Zero(rest.Headroom)
	assert.Equal(restReset, rest.ResetAt)
	graphQL := window.Resources[QuotaResourceGraphQL]
	assert.Equal(5000, graphQL.Limit)
	assert.Equal(4800, graphQL.Remaining)
	assert.Equal(1800, graphQL.Headroom)
	assert.Equal(graphQLReset, graphQL.ResetAt)
}

func TestQuotaTransportGraphQLRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		header  string
		blocked bool
	}{
		{"forbidden", http.StatusForbidden, "120", true},
		{"too many requests", http.StatusTooManyRequests, "120", true},
		{"ok", http.StatusOK, "120", true},
		{"service unavailable", http.StatusServiceUnavailable, "120", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			registry := NewQuotaRegistry()
			registry.SetClock(func() time.Time { return now })
			calls := 0
			base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Retry-After": {tc.header}, "X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(time.Hour).Unix(), 10)}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			})
			a := &quotaTransport{base: base, registry: registry, identity: quotaTestApp, resource: QuotaResourceGraphQL}
			b := &quotaTransport{base: base, registry: registry, identity: quotaTestUser, resource: QuotaResourceGraphQL}
			req, err := http.NewRequestWithContext(WithSyncBudget(t.Context()), http.MethodGet, "https://example.com", nil)
			require.NoError(t, err)
			restReq := req.WithContext(withQuotaResource(req.Context(), QuotaResourceREST))
			resp, err := a.RoundTrip(restReq)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			calls = 0
			resp, err = a.RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			resp, err = a.RoundTrip(req)
			if tc.blocked {
				require.ErrorIs(t, err, platform.ErrRateLimited)
				var rateErr *platform.Error
				require.ErrorAs(t, err, &rateErr)
				assert.Equal(t, quotaTestApp.Host, rateErr.PlatformHost)
				assert.Equal(t, 1, calls)
			} else {
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
			}
			resp, err = b.RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			unmarkedReq := req.WithContext(t.Context())
			resp, err = a.RoundTrip(unmarkedReq)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			refreshReq := req.WithContext(WithUserRefresh(req.Context()))
			resp, err = a.RoundTrip(refreshReq)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
		})
	}
}

func TestQuotaRegistryGraphQLRetryAfterDeadlines(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		header string
		want   time.Time
	}{
		{"seconds", "120", now.Add(120 * time.Second)},
		{"http date", now.Add(time.Hour).Format(http.TimeFormat), now.Add(time.Hour)},
		{"past", now.Add(-time.Hour).Format(http.TimeFormat), time.Time{}},
		{"invalid", "invalid", time.Time{}},
		{"missing", "", time.Time{}},
		{"long", "63072000", now.Add(63072000 * time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := NewQuotaRegistry()
			registry.SetClock(func() time.Time { return now })
			registry.observeGraphQLWait(quotaTestApp, http.Header{"Retry-After": {tc.header}, "X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(time.Hour).Unix(), 10)}}, http.StatusForbidden)
			assert.Equal(t, tc.want, registry.graphQLWait(quotaTestApp))
			if tc.name == "seconds" {
				registry.observeGraphQLWait(quotaTestApp, http.Header{"Retry-After": {"30"}}, http.StatusTooManyRequests)
				assert.Equal(t, tc.want, registry.graphQLWait(quotaTestApp))
				clock := now.Add(119 * time.Second)
				registry.SetClock(func() time.Time { return clock })
				assert.Equal(t, tc.want, registry.graphQLWait(quotaTestApp))
				clock = clock.Add(time.Second)
				assert.True(t, registry.graphQLWait(quotaTestApp).IsZero())
			}
		})
	}
}
