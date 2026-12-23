package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

// countingRoundTripper records wire attempts and returns a fixed status so a
// test can prove exactly how many attempts reached the underlying transport.
type countingRoundTripper struct {
	calls  atomic.Int64
	status int
}

func (c *countingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return &http.Response{
		StatusCode: c.status,
		Body:       io.NopCloser(strings.NewReader("")),
		Header:     make(http.Header),
		Request:    req,
	}, nil
}

func TestArchiveAttemptAllowanceRefusesBeyondAdmittedCeiling(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	base := &countingRoundTripper{status: http.StatusInternalServerError}
	budget := NewSyncBudget(100)
	transport := WrapSyncBudgetTransport(base, budget)
	ctx := WithArchiveAttemptAllowance(WithArchiveSyncBudget(t.Context()), 2, 0)

	for attempt := 1; attempt <= 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			defer resp.Body.Close()
		}
		require.NoError(err)
		assert.Equal(http.StatusInternalServerError, resp.StatusCode)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
	require.NoError(err)
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	assert.Nil(resp)
	require.ErrorIs(err, platform.ErrArchiveAttemptBudget)

	assert.Equal(int64(2), base.calls.Load())
	assert.Equal(2, budget.ArchiveSpent())
	assert.Equal(2, budget.Spent())
}

func TestArchiveAttemptAllowanceBoundsAuthRetries(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	base := &countingRoundTripper{status: http.StatusUnauthorized}
	budget := NewSyncBudget(100)
	// budgetTransport sits beneath AuthTransport, exactly as the production
	// clients layer it, so an authentication retry is a second wire attempt
	// that must draw from the same admitted allowance.
	authRT := platform.AuthTransport{
		Source:              newMutableRuntimeAuthTokenSource("first-token"),
		Base:                WrapSyncBudgetTransport(base, budget),
		SetHeader:           platform.BearerAuthHeader,
		RetryOnUnauthorized: true,
	}
	ctx := WithArchiveAttemptAllowance(WithArchiveSyncBudget(t.Context()), 1, 0)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
	require.NoError(err)

	resp, err := authRT.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	assert.Nil(resp)
	require.ErrorIs(err, platform.ErrArchiveAttemptBudget)
	// The initial attempt spent the only admitted unit; the authentication
	// retry was refused locally without a second wire attempt.
	assert.Equal(int64(1), base.calls.Load())
	assert.Equal(1, budget.ArchiveSpent())
}

func TestArchiveAttemptAllowanceLeavesLiveContextsUnbounded(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	base := &countingRoundTripper{status: http.StatusInternalServerError}
	budget := NewSyncBudget(100)
	transport := WrapSyncBudgetTransport(base, budget)
	// A live sync context carries no attempt allowance, so its retries are
	// never refused by the archive ceiling.
	ctx := WithSyncBudget(t.Context())

	for range 5 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			defer resp.Body.Close()
		}
		require.NoError(err)
		assert.Equal(http.StatusInternalServerError, resp.StatusCode)
	}
	assert.Equal(int64(5), base.calls.Load())
	assert.Zero(budget.ArchiveSpent())
	assert.Equal(5, budget.Spent())
}

func TestArchiveProviderAttemptAllowanceUsesObservedQuotaCost(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	registry := NewQuotaRegistry()
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for _, resource := range []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL} {
		registry.UpdateSnapshot(identity, resource, Rate{
			Limit: 5000, Remaining: 1003, Reset: reset,
		})
	}
	var calls atomic.Int32
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, 1001, reset),
			Request:    req,
		}, nil
	})
	budget := NewSyncBudget(100)
	transport := &quotaTransport{
		base: WrapSyncBudgetTransport(base, budget), registry: registry,
		identity: identity, resource: QuotaResourceREST,
	}
	ctx := WithArchiveProviderAttemptAllowance(
		WithArchiveSyncBudget(t.Context()),
		3,
		identity,
		[]QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
	require.NoError(err)
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(err)

	req, err = http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
	require.NoError(err)
	resp, err = transport.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	assert.Nil(resp)
	require.ErrorIs(err, platform.ErrArchiveAttemptBudget)

	assert.Equal(int32(1), calls.Load())
	assert.Zero(budget.ArchiveSpent())
	pool, ok := registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(1001, pool.Remaining)
	assert.Equal(2, pool.AttemptCost)
	window, ok := registry.PacingWindow(
		identity, []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)
	require.True(ok)
	assert.Equal(1001, window.Remaining)
}

func TestArchiveProviderQuotaCostPersistsAcrossAdmissions(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	resources := []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, Rate{
			Limit: 5000, Remaining: 5000, Reset: reset,
		})
	}
	window, ok := registry.PacingWindow(identity, resources)
	require.True(ok)
	budget := NewSyncBudget(100000)
	assert.Equal(5000, window.Remaining)

	var calls atomic.Int32
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		header := http.Header{}
		if calls.Add(1) == 1 {
			header = quotaTestHeaders(5000, 4998, reset)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     header,
			Request:    req,
		}, nil
	})
	transport := &quotaTransport{
		base: WrapSyncBudgetTransport(base, budget), registry: registry,
		identity: identity, resource: QuotaResourceREST,
	}
	ctx := WithArchiveProviderAttemptAllowance(
		WithArchiveSyncBudget(t.Context()),
		1200,
		identity,
		resources,
	)
	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
	)
	require.NoError(err)
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(err)

	window, ok = registry.PacingWindow(identity, resources)
	require.True(ok)
	assert.Equal(4998, window.Remaining)

	// A later admission reserves the learned two-unit cost. Even if its
	// response omits quota headers, that reserved cost must persist beyond the
	// request-local allowance.
	ctx = WithArchiveProviderAttemptAllowance(
		WithArchiveSyncBudget(t.Context()),
		1198,
		identity,
		resources,
	)
	req, err = http.NewRequestWithContext(
		ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
	)
	require.NoError(err)
	resp, err = transport.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(err)

	window, ok = registry.PacingWindow(identity, resources)
	require.True(ok)
	assert.Equal(4996, window.Remaining)
}

func TestArchiveProviderHeaderlessReservationsProtectReserveAcrossAdmissions(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	resources := []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, Rate{
			Limit: 5000, Remaining: ArchiveProviderReserve(5000) + 1, Reset: reset,
		})
	}
	window, ok := registry.PacingWindow(identity, resources)
	require.True(ok)
	budget := NewSyncBudget(100000)
	assert.Equal(ArchiveProviderReserve(5000)+1, window.Remaining)

	var calls atomic.Int32
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     http.Header{},
			Request:    req,
		}, nil
	})
	transport := &quotaTransport{
		base: WrapSyncBudgetTransport(base, budget), registry: registry,
		identity: identity, resource: QuotaResourceREST,
	}
	request := func() error {
		ctx := WithArchiveProviderAttemptAllowance(
			WithArchiveSyncBudget(t.Context()),
			1,
			identity,
			resources,
		)
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
		)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			defer resp.Body.Close()
		}
		return err
	}

	require.NoError(request())
	window, ok = registry.PacingWindow(identity, resources)
	require.True(ok)
	assert.Equal(ArchiveProviderReserve(5000), window.Remaining)
	pool, ok := registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(1, pool.Reserved)
	require.ErrorIs(request(), platform.ErrArchiveAttemptBudget)
	assert.Equal(int32(1), calls.Load())
}

func TestArchiveProviderAttemptAllowanceResetsObservedCostWithQuotaWindow(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	firstReset := now.Add(30 * time.Minute)
	nextReset := firstReset.Add(time.Hour)
	for _, resource := range []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL} {
		registry.UpdateSnapshot(identity, resource, Rate{
			Limit: 5000, Remaining: 1010, Reset: firstReset,
		})
	}
	currentReset := firstReset
	currentRemaining := 1008
	var calls atomic.Int32
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, currentRemaining, currentReset),
			Request:    req,
		}, nil
	})
	budget := NewSyncBudget(100)
	transport := &quotaTransport{
		base: WrapSyncBudgetTransport(base, budget), registry: registry,
		identity: identity, resource: QuotaResourceREST,
	}
	ctx := WithArchiveProviderAttemptAllowance(
		WithArchiveSyncBudget(t.Context()),
		3,
		identity,
		[]QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)
	request := func() error {
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
		)
		if err != nil {
			return err
		}
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			defer resp.Body.Close()
		}
		return err
	}

	require.NoError(request())
	pool, ok := registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(2, pool.AttemptCost)

	now = firstReset.Add(time.Second)
	for _, resource := range []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL} {
		registry.UpdateSnapshot(identity, resource, Rate{
			Limit: 5000, Remaining: 1010, Reset: nextReset,
		})
	}
	currentReset = nextReset
	currentRemaining = 1009
	require.NoError(request())

	pool, ok = registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(1, pool.AttemptCost)
	assert.Equal(int32(2), calls.Load())
}

// GitHub can answer one credential from a second live rate-limit window. Such
// a response does not show what this attempt cost: its window's spend so far
// belongs to every request that window has served. Charging it to the attempt
// made every later archive request reserve that much and stop at once.
func TestArchiveProviderAttemptIsNotChargedAnotherWindowsSpend(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	followedReset := now.Add(10 * time.Minute)
	otherReset := now.Add(45 * time.Minute)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	identity := IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, Rate{
			Limit: 5000, Remaining: 4000, Reset: followedReset,
		})
	}

	var calls atomic.Int32
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		// The other window has served 1,600 points of earlier requests.
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, 3400-int(calls.Add(1)), otherReset),
			Request:    req,
		}, nil
	})
	transport := &quotaTransport{
		base: WrapSyncBudgetTransport(base, NewSyncBudget(100000)), registry: registry,
		identity: identity, resource: QuotaResourceREST,
	}
	ctx := WithArchiveProviderAttemptAllowance(
		WithArchiveSyncBudget(t.Context()), 3, identity, resources,
	)
	for range 3 {
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
		)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		require.NoError(err, "one attempt must cost the admission one attempt")
		resp.Body.Close()
	}

	pool, ok := registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(1, pool.AttemptCost)
	assert.Equal(3397, pool.Remaining, "the tighter window is the one to pace against")
	assert.Equal(0, pool.Reserved)
}

// The reservation covers an attempt until a response accounts for it. A
// response from a live window other than the pool's does that as well: the
// attempt was counted there, and the pool's own window never sees it.
func TestArchiveProviderReservationIsReleasedByAResponseFromAnotherWindow(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	otherReset := now.Add(10 * time.Minute)
	followedReset := now.Add(45 * time.Minute)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	identity := IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, Rate{
			Limit: 5000, Remaining: 3000, Reset: followedReset,
		})
	}

	var calls atomic.Int32
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		// The answering window resets sooner and has more room.
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, 4500-int(calls.Add(1)), otherReset),
			Request:    req,
		}, nil
	})
	transport := &quotaTransport{
		base: WrapSyncBudgetTransport(base, NewSyncBudget(100000)), registry: registry,
		identity: identity, resource: QuotaResourceREST,
	}
	for range 20 {
		ctx := WithArchiveProviderAttemptAllowance(
			WithArchiveSyncBudget(t.Context()), 2, identity, resources,
		)
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
		)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		require.NoError(err)
		resp.Body.Close()
	}

	pool, ok := registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(3000, pool.Remaining)
	assert.Equal(0, pool.Reserved,
		"answered attempts must not stay reserved until the window ends")
}

func TestArchiveProviderAttemptAllowanceRechecksEveryRequiredPool(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	registry := NewQuotaRegistry()
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for _, resource := range []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL} {
		registry.UpdateSnapshot(identity, resource, Rate{
			Limit: 5000, Remaining: 210, Reset: reset,
		})
	}
	var calls atomic.Int32
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, 209, reset),
			Request:    req,
		}, nil
	})
	budget := NewSyncBudget(100)
	transport := &quotaTransport{
		base: WrapSyncBudgetTransport(base, budget), registry: registry,
		identity: identity, resource: QuotaResourceREST,
	}
	ctx := WithArchiveProviderAttemptAllowance(
		WithArchiveSyncBudget(t.Context()),
		10,
		identity,
		[]QuotaResource{QuotaResourceREST, QuotaResourceGraphQL},
	)

	// Concurrent GraphQL work reaches the reserve after admission but before
	// this REST attempt.
	registry.UpdateSnapshot(identity, QuotaResourceGraphQL, Rate{
		Limit: 5000, Remaining: RateReserveBuffer, Reset: reset,
	})
	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
	)
	require.NoError(err)
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	assert.Nil(resp)
	require.ErrorIs(err, platform.ErrArchiveAttemptBudget)
	assert.Zero(calls.Load())
	assert.Zero(budget.ArchiveSpent())
}

// GitHub's reset header can name a second later or earlier between responses
// in one window. Treating that second as a new window inflated the learned
// attempt cost to the whole window's spend and dropped every later header as
// stale, so archive stopped minutes into each window with most quota unused.
func TestArchiveProviderAttemptsSurviveResetJitterWithinOneWindow(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	registry := NewQuotaRegistry()
	registry.now = func() time.Time { return now }
	identity := IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, Rate{
			Limit: 5000, Remaining: 4000, Reset: reset,
		})
	}

	remaining := 4000
	var calls atomic.Int32
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		call := calls.Add(1)
		remaining--
		responseReset := reset
		if call == 1 {
			responseReset = reset.Add(time.Second)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, remaining, responseReset),
			Request:    req,
		}, nil
	})
	transport := &quotaTransport{
		base: WrapSyncBudgetTransport(base, NewSyncBudget(100000)), registry: registry,
		identity: identity, resource: QuotaResourceREST,
	}
	for range 20 {
		ctx := WithArchiveProviderAttemptAllowance(
			WithArchiveSyncBudget(t.Context()), 2, identity, resources,
		)
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
		)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		require.NoError(err)
		resp.Body.Close()
	}

	pool, ok := registry.Get(identity, QuotaResourceREST)
	require.True(ok)
	assert.Equal(1, pool.AttemptCost)
	assert.Equal(3980, pool.Remaining)
	assert.Equal(0, pool.Reserved)
}

// Requests sent together each see the quota their siblings spent. Charging that
// to every one of them would refuse archive work that has quota left.
func TestReadsSentTogetherDoNotInflateArchiveCost(t *testing.T) {
	registry, identity, resources, transport := newFallingQuota(t)
	send := func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
		if err != nil {
			return err
		}
		resp, err := transport.RoundTrip(req)
		if err == nil {
			err = resp.Body.Close()
		}
		return err
	}
	sendTogether := func(ctx context.Context) error {
		errs := make([]error, 8)
		reads := make([]func(context.Context), len(errs))
		for i := range reads {
			reads[i] = func(ctx context.Context) { errs[i] = send(ctx) }
		}
		platformgithub.ReadTogether(ctx, reads...)
		return errors.Join(errs...)
	}

	require.NoError(t, sendTogether(t.Context()))
	pool, ok := registry.Get(identity, QuotaResourceREST)
	require.True(t, ok)
	assert.LessOrEqual(t, pool.AttemptCost, 1, "a live burst does not raise the cost of one attempt")

	archive := WithArchiveProviderAttemptAllowance(WithArchiveSyncBudget(t.Context()), 8, identity, resources)
	require.NoError(t, sendTogether(archive), "eight attempts fit an allowance of eight")
}

// newFallingQuota serves replies whose remaining quota falls by one per request
// and holds live requests until all eight are sent, answering the last first.
func newFallingQuota(t *testing.T) (*QuotaRegistry, IdentityKey, []QuotaResource, *quotaTransport) {
	t.Helper()
	registry := NewQuotaRegistry()
	now := time.Now().UTC()
	reset := now.Add(time.Hour).Truncate(time.Second)
	identity := IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []QuotaResource{QuotaResourceREST, QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, Rate{Limit: 5000, Remaining: 4000, Reset: reset})
	}
	var sent atomic.Int32
	allSent := make(chan struct{})
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		n := int(sent.Add(1))
		if n == 8 {
			close(allSent)
		}
		if n < 8 {
			<-allSent
		}
		return &http.Response{
			StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")),
			Header: quotaTestHeaders(5000, 4000-n, reset), Request: req,
		}, nil
	})
	return registry, identity, resources, &quotaTransport{
		base: WrapSyncBudgetTransport(base, NewSyncBudget(1000)), registry: registry,
		identity: identity, resource: QuotaResourceREST,
	}
}
