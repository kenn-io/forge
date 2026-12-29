package github_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/platform"
)

type staticTestTokenSource string

func (s staticTestTokenSource) Token(context.Context) (string, error) { return string(s), nil }
func (s staticTestTokenSource) Invalidate(string)                     {}

func quotaTestHeaders(limit, remaining int, reset time.Time) http.Header {
	return http.Header{
		"X-Ratelimit-Limit":     []string{strconv.Itoa(limit)},
		"X-Ratelimit-Remaining": []string{strconv.Itoa(remaining)},
		"X-Ratelimit-Reset":     []string{strconv.FormatInt(reset.Unix(), 10)},
	}
}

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
	budget := ghclient.NewSyncBudget(100)
	transport := ghclient.WrapSyncBudgetTransport(base, budget)
	ctx := ghclient.WithArchiveAttemptAllowance(ghclient.WithArchiveSyncBudget(t.Context()), 2, 0)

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
	budget := ghclient.NewSyncBudget(100)
	// budgetTransport sits beneath AuthTransport, exactly as the production
	// clients layer it, so an authentication retry is a second wire attempt
	// that must draw from the same admitted allowance.
	authRT := platform.AuthTransport{
		Source:              staticTestTokenSource("first-token"),
		Base:                ghclient.WrapSyncBudgetTransport(base, budget),
		SetHeader:           platform.BearerAuthHeader,
		RetryOnUnauthorized: true,
	}
	ctx := ghclient.WithArchiveAttemptAllowance(ghclient.WithArchiveSyncBudget(t.Context()), 1, 0)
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
	budget := ghclient.NewSyncBudget(100)
	transport := ghclient.WrapSyncBudgetTransport(base, budget)
	// A live sync context carries no attempt allowance, so its retries are
	// never refused by the archive ceiling.
	ctx := ghclient.WithSyncBudget(t.Context())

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
	registry := ghclient.NewQuotaRegistry()
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "user:7"}
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for _, resource := range []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL} {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 1003, Reset: reset,
		})
	}
	var calls atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, 1001, reset),
			Request:    req,
		}, nil
	})
	budget := ghclient.NewSyncBudget(100)
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, budget), registry, identity, ghclient.QuotaResourceREST,
	)
	ctx := ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()),
		3,
		identity,
		[]ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL},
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
	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(1001, pool.Remaining)
	assert.Equal(2, pool.AttemptCost)
	window, ok := registry.PacingWindow(
		identity, []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL},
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
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "user:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 5000, Reset: reset,
		})
	}
	window, ok := registry.PacingWindow(identity, resources)
	require.True(ok)
	budget := ghclient.NewSyncBudget(100000)
	assert.Equal(5000, window.Remaining)

	var calls atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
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
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, budget), registry, identity, ghclient.QuotaResourceREST,
	)
	ctx := ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()),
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
	ctx = ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()),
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
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "user:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: ghclient.ArchiveProviderReserve(5000) + 1, Reset: reset,
		})
	}
	window, ok := registry.PacingWindow(identity, resources)
	require.True(ok)
	budget := ghclient.NewSyncBudget(100000)
	assert.Equal(ghclient.ArchiveProviderReserve(5000)+1, window.Remaining)

	var calls atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     http.Header{},
			Request:    req,
		}, nil
	})
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, budget), registry, identity, ghclient.QuotaResourceREST,
	)
	request := func() error {
		ctx := ghclient.WithArchiveProviderAttemptAllowance(
			ghclient.WithArchiveSyncBudget(t.Context()),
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
	assert.Equal(ghclient.ArchiveProviderReserve(5000), window.Remaining)
	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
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
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "user:7"}
	firstReset := now.Add(30 * time.Minute)
	nextReset := firstReset.Add(time.Hour)
	for _, resource := range []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL} {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 1010, Reset: firstReset,
		})
	}
	currentReset := firstReset
	currentRemaining := 1008
	var calls atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, currentRemaining, currentReset),
			Request:    req,
		}, nil
	})
	budget := ghclient.NewSyncBudget(100)
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, budget), registry, identity, ghclient.QuotaResourceREST,
	)
	ctx := ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()),
		3,
		identity,
		[]ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL},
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
	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(2, pool.AttemptCost)

	now = firstReset.Add(time.Second)
	for _, resource := range []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL} {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 1010, Reset: nextReset,
		})
	}
	currentReset = nextReset
	currentRemaining = 1009
	require.NoError(request())

	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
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
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 4000, Reset: followedReset,
		})
	}

	var calls atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		// The other window has served 1,600 points of earlier requests.
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, 3400-int(calls.Add(1)), otherReset),
			Request:    req,
		}, nil
	})
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, ghclient.NewSyncBudget(100000)), registry, identity, ghclient.QuotaResourceREST,
	)
	ctx := ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()), 3, identity, resources,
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

	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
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
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 3000, Reset: followedReset,
		})
	}

	var calls atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		// The answering window resets sooner and has more room.
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, 4500-int(calls.Add(1)), otherReset),
			Request:    req,
		}, nil
	})
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, ghclient.NewSyncBudget(100000)), registry, identity, ghclient.QuotaResourceREST,
	)
	for range 20 {
		ctx := ghclient.WithArchiveProviderAttemptAllowance(
			ghclient.WithArchiveSyncBudget(t.Context()), 2, identity, resources,
		)
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
		)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		require.NoError(err)
		resp.Body.Close()
	}

	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3000, pool.Remaining)
	assert.Equal(0, pool.Reserved,
		"answered attempts must not stay reserved until the window ends")
}

func TestArchiveProviderAttemptAllowanceRechecksEveryRequiredPool(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	registry := ghclient.NewQuotaRegistry()
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "user:7"}
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for _, resource := range []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL} {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 210, Reset: reset,
		})
	}
	var calls atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, 209, reset),
			Request:    req,
		}, nil
	})
	budget := ghclient.NewSyncBudget(100)
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, budget), registry, identity, ghclient.QuotaResourceREST,
	)
	ctx := ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()),
		10,
		identity,
		[]ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL},
	)

	// Concurrent GraphQL work reaches the reserve after admission but before
	// this REST attempt.
	registry.UpdateSnapshot(identity, ghclient.QuotaResourceGraphQL, ghclient.Rate{
		Limit: 5000, Remaining: ghclient.RateReserveBuffer, Reset: reset,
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
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 4000, Reset: reset,
		})
	}

	remaining := 4000
	var calls atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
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
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, ghclient.NewSyncBudget(100000)), registry, identity, ghclient.QuotaResourceREST,
	)
	for range 20 {
		ctx := ghclient.WithArchiveProviderAttemptAllowance(
			ghclient.WithArchiveSyncBudget(t.Context()), 2, identity, resources,
		)
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
		)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		require.NoError(err)
		resp.Body.Close()
	}

	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(1, pool.AttemptCost)
	assert.Equal(3980, pool.Remaining)
	assert.Equal(0, pool.Reserved)
}

// Under concurrent traffic GitHub can answer a same-window request with an
// X-RateLimit-Remaining higher than the pool's already-lowered count. The
// pool must stay at the tighter count, and the attempt's reservation must
// still be released rather than leaking until the window resets.
func TestArchiveProviderReservationReleasedWhenSameWindowRemainingExceedsBefore(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 4000, Reset: reset,
		})
	}

	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, 4002, reset),
			Request:    req,
		}, nil
	})
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, ghclient.NewSyncBudget(100000)), registry, identity, ghclient.QuotaResourceREST,
	)
	for range 20 {
		ctx := ghclient.WithArchiveProviderAttemptAllowance(
			ghclient.WithArchiveSyncBudget(t.Context()), 2, identity, resources,
		)
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
		)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		require.NoError(err)
		resp.Body.Close()
	}

	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(4000, pool.Remaining)
	assert.Equal(0, pool.Reserved,
		"same-window responses with higher Remaining must release their reservation")
	window, ok := registry.PacingWindow(identity, resources)
	require.True(ok)
	assert.Equal(4000, window.Remaining)
}

// Headerless responses and transport errors hold their reservation until a
// later provider count arrives, so repeated headerless failures cannot drain
// past the reserve, while a subsequent header drop or /rate_limit snapshot
// reconciles completed unconfirmed spend without releasing in-flight requests.
func TestArchiveProviderUnconfirmedReservationClearsOnLaterObservationAndSnapshot(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 4000, Reset: reset,
		})
	}

	inFlightStarted := make(chan struct{})
	releaseInFlight := make(chan struct{})
	var step atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch step.Add(1) {
		case 1:
			// Headerless response leaves unconfirmed spend of 1.
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     http.Header{},
				Request:    req,
			}, nil
		case 2:
			// Later response reports a 2-point drop covering both requests.
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     quotaTestHeaders(5000, 3998, reset),
				Request:    req,
			}, nil
		case 3:
			// Transport error (resp == nil) leaves unconfirmed spend of 1.
			return nil, errors.New("connection reset")
		default:
			// In-flight request held open while UpdateSnapshot runs.
			close(inFlightStarted)
			<-releaseInFlight
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     quotaTestHeaders(5000, 3995, reset),
				Request:    req,
			}, nil
		}
	})
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, ghclient.NewSyncBudget(100000)), registry, identity, ghclient.QuotaResourceREST,
	)
	doArchive := func() error {
		ctx := ghclient.WithArchiveProviderAttemptAllowance(
			ghclient.WithArchiveSyncBudget(t.Context()), 2, identity, resources,
		)
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil,
		)
		if err != nil {
			return err
		}
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		return err
	}

	// Step 1: headerless response holds unconfirmed reservation of 1.
	require.NoError(doArchive())
	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(1, pool.Reserved)

	// Step 2: subsequent observed header drop clears unconfirmed spend and
	// does not attribute the combined 2-point drop to AttemptCost.
	require.NoError(doArchive())
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3998, pool.Remaining)
	assert.Equal(0, pool.Reserved)
	assert.Equal(1, pool.AttemptCost)

	// Step 3: transport error holds unconfirmed reservation of 1.
	require.Error(doArchive())
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(1, pool.Reserved)

	// Step 4: start an in-flight archive request so Reserved == 2 (1 unconfirmed + 1 in-flight).
	errCh := make(chan error, 1)
	go func() {
		errCh <- doArchive()
	}()
	<-inFlightStarted
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(2, pool.Reserved)

	// Same-window snapshot clears completed unconfirmed spend while keeping the
	// in-flight attempt's reservation intact.
	registry.UpdateSnapshot(identity, ghclient.QuotaResourceREST, ghclient.Rate{
		Limit: 5000, Remaining: 3996, Reset: reset,
	})
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3996, pool.Remaining)
	assert.Equal(1, pool.Reserved)

	close(releaseInFlight)
	require.NoError(<-errCh)
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3995, pool.Remaining)
	assert.Equal(0, pool.Reserved)
	assert.Equal(1, pool.AttemptCost)
}

// Concurrent live-sync requests lower Remaining while an archive request is in
// flight. That combined drop must not inflate AttemptCost or debit the archive
// item's allowance for traffic it did not send.
func TestConcurrentTrafficDoesNotInflateAttemptCostOrArchiveAllowance(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 4000, Reset: reset,
		})
	}

	archiveStarted := make(chan struct{})
	releaseArchive := make(chan struct{})
	var remaining atomic.Int32
	remaining.Store(4000)
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/archive-first" {
			close(archiveStarted)
			<-releaseArchive
		}
		rem := int(remaining.Add(-1))
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, rem, reset),
			Request:    req,
		}, nil
	})
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, ghclient.NewSyncBudget(100000)), registry, identity, ghclient.QuotaResourceREST,
	)

	archiveCtx := ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()), 3, identity, resources,
	)
	archiveErr := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(
			archiveCtx, http.MethodGet, "https://api.github.test/archive-first", nil,
		)
		if err != nil {
			archiveErr <- err
			return
		}
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		archiveErr <- err
	}()
	<-archiveStarted

	// Five concurrent live-sync requests complete while the archive call is on the wire.
	var liveWG sync.WaitGroup
	liveErrs := make(chan error, 5)
	for range 5 {
		liveWG.Go(func() {
			req, err := http.NewRequestWithContext(
				ghclient.WithSyncBudget(t.Context()), http.MethodGet, "https://api.github.test/live", nil,
			)
			if err != nil {
				liveErrs <- err
				return
			}
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				resp.Body.Close()
			}
			liveErrs <- err
		})
	}
	liveWG.Wait()
	close(liveErrs)
	for err := range liveErrs {
		require.NoError(err)
	}

	close(releaseArchive)
	require.NoError(<-archiveErr)

	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3994, pool.Remaining)
	assert.Equal(1, pool.AttemptCost,
		"concurrent live-sync spend must not inflate AttemptCost")
	assert.Equal(0, pool.Reserved)

	// The archive admission still has 2 of its 3 attempts left.
	for range 2 {
		req, err := http.NewRequestWithContext(
			archiveCtx, http.MethodGet, "https://api.github.test/archive-next", nil,
		)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		require.NoError(err)
		resp.Body.Close()
	}
	req, err := http.NewRequestWithContext(
		archiveCtx, http.MethodGet, "https://api.github.test/archive-fourth", nil,
	)
	require.NoError(err)
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		resp.Body.Close()
	}
	require.ErrorIs(err, platform.ErrArchiveAttemptBudget)
}

// An ignored reading from a roomier rate-limit window must release its own
// reservation, while keeping unobservedSinceObs intact so the next isolated
// request on the followed window does not attribute the earlier headerless
// spend to AttemptCost or the request's allowance.
func TestIgnoredRoomierHeaderDoesNotClearUnobservedSpendHistory(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	followedReset := now.Add(20 * time.Minute)
	roomierReset := now.Add(45 * time.Minute)
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 4000, Reset: followedReset,
		})
	}

	var step atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch step.Add(1) {
		case 1:
			// Headerless response spends 1 unseen unit on followedReset.
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     http.Header{},
				Request:    req,
			}, nil
		case 2:
			// Ignored roomier window response: must release its own reservation
			// without clearing pending unobserved spend on followedReset.
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     quotaTestHeaders(5000, 4500, roomierReset),
				Request:    req,
			}, nil
		case 3:
			// Followed window drops by 2 (step 1 + step 3).
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     quotaTestHeaders(5000, 3998, followedReset),
				Request:    req,
			}, nil
		default:
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     quotaTestHeaders(5000, 3997, followedReset),
				Request:    req,
			}, nil
		}
	})
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, ghclient.NewSyncBudget(100000)), registry, identity, ghclient.QuotaResourceREST,
	)
	doReq := func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
		if err != nil {
			return err
		}
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		return err
	}

	// Step 1: headerless failure records 1 unconfirmed reservation.
	ctx1 := ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()), 2, identity, resources,
	)
	require.NoError(doReq(ctx1))
	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(1, pool.Reserved)

	// Step 2: ignored roomier-window header releases its own reservation while
	// keeping step 1's unconfirmed reservation and unobserved spend history.
	ctx2 := ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()), 2, identity, resources,
	)
	require.NoError(doReq(ctx2))
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(4000, pool.Remaining)
	assert.Equal(1, pool.Reserved)

	// Step 3: isolated request with allowance=2 sees a 2-point drop (step 1 +
	// step 3), must not inflate AttemptCost, and must leave 1 unit of allowance
	// for step 4.
	ctx3 := ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()), 2, identity, resources,
	)
	require.NoError(doReq(ctx3))
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3998, pool.Remaining)
	assert.Equal(0, pool.Reserved)
	assert.Equal(1, pool.AttemptCost)

	// Step 4 succeeds on the remaining 1 unit of ctx3's allowance.
	require.NoError(doReq(ctx3))
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3997, pool.Remaining)
	assert.Equal(1, pool.AttemptCost)
}

// When a pool switches to a tighter window after headerless attempts on the
// original window, a subsequent /rate_limit snapshot for the original roomier
// window is ignored for pool.Remaining, but must still reconcile completed
// unconfirmed reservations for that window while preserving in-flight ones.
func TestIgnoredSnapshotReconcilesUnconfirmedReservationsForItsWindow(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	windowA := now.Add(20 * time.Minute)
	windowB := now.Add(45 * time.Minute)
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 4000, Reset: windowA,
		})
	}

	inFlightStarted := make(chan struct{})
	releaseInFlight := make(chan struct{})
	var step atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch step.Add(1) {
		case 1:
			// Completed headerless request on windowA -> unconfirmed = 1.
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     http.Header{},
				Request:    req,
			}, nil
		default:
			// In-flight request reserved against windowA.
			close(inFlightStarted)
			<-releaseInFlight
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     quotaTestHeaders(5000, 3998, windowA),
				Request:    req,
			}, nil
		}
	})
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, ghclient.NewSyncBudget(100000)), registry, identity, ghclient.QuotaResourceREST,
	)
	doArchive := func() error {
		ctx := ghclient.WithArchiveProviderAttemptAllowance(
			ghclient.WithArchiveSyncBudget(t.Context()), 2, identity, resources,
		)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
		if err != nil {
			return err
		}
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		return err
	}

	// Step 1: unconfirmed reservation on windowA.
	require.NoError(doArchive())
	// Step 2: hold a second archive attempt in flight on windowA.
	errCh := make(chan error, 1)
	go func() { errCh <- doArchive() }()
	<-inFlightStarted

	// Step 3: pool switches to tighter windowB (3500 < 4000). Both windowA
	// reservations (1 unconfirmed + 1 in-flight) still count.
	registry.ObserveHeaders(identity, ghclient.QuotaResourceREST, quotaTestHeaders(5000, 3500, windowB))
	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3500, pool.Remaining)
	assert.True(pool.ResetAt.Equal(windowB))
	assert.Equal(2, pool.Reserved)

	// Step 4: roomier snapshot for windowA is ignored for pool.Remaining,
	// yet clears completed unconfirmed spend for windowA while keeping the
	// in-flight reservation intact.
	registry.UpdateSnapshot(identity, ghclient.QuotaResourceREST, ghclient.Rate{
		Limit: 5000, Remaining: 3999, Reset: windowA,
	})
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3500, pool.Remaining, "roomier snapshot must not raise tracked Remaining")
	assert.True(pool.ResetAt.Equal(windowB))
	assert.Equal(1, pool.Reserved, "completed unconfirmed spend for windowA must clear while in-flight stays")

	close(releaseInFlight)
	require.NoError(<-errCh)
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3500, pool.Remaining)
	assert.Equal(0, pool.Reserved)
}

// When an earlier-resetting window expires and a fresh-window snapshot returns
// to the still-active original window, completed unconfirmed reservations for
// that window must clear while in-flight requests remain reserved.
func TestFreshWindowSnapshotReconcilesUnconfirmedForReturnedWindow(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	windowA := now.Add(45 * time.Minute)
	windowB := now.Add(10 * time.Minute)
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 4000, Reset: windowA,
		})
	}

	inFlightStarted := make(chan struct{})
	releaseInFlight := make(chan struct{})
	var step atomic.Int32
	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if step.Add(1) == 1 {
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     http.Header{},
				Request:    req,
			}, nil
		}
		close(inFlightStarted)
		<-releaseInFlight
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("{}")),
			Header:     quotaTestHeaders(5000, 3997, windowA),
			Request:    req,
		}, nil
	})
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, ghclient.NewSyncBudget(100000)), registry, identity, ghclient.QuotaResourceREST,
	)
	doArchive := func() error {
		ctx := ghclient.WithArchiveProviderAttemptAllowance(
			ghclient.WithArchiveSyncBudget(t.Context()), 2, identity, resources,
		)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
		if err != nil {
			return err
		}
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		return err
	}

	require.NoError(doArchive())
	errCh := make(chan error, 1)
	go func() { errCh <- doArchive() }()
	<-inFlightStarted

	// Switch to tighter windowB, then let windowB expire while windowA is still active.
	registry.ObserveHeaders(identity, ghclient.QuotaResourceREST, quotaTestHeaders(5000, 3500, windowB))
	now = windowB.Add(time.Second)

	// Fresh-window snapshot returns to windowA: unconfirmed clears, in-flight stays.
	registry.UpdateSnapshot(identity, ghclient.QuotaResourceREST, ghclient.Rate{
		Limit: 5000, Remaining: 3998, Reset: windowA,
	})
	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3998, pool.Remaining)
	assert.Equal(1, pool.Reserved)

	close(releaseInFlight)
	require.NoError(<-errCh)
	pool, ok = registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(0, pool.Reserved)
}

// After switching away from a window and returning with a 1-second reset
// difference, subsequent Remaining drops must still consume unconfirmed
// reservations recorded under the equivalent reset time.
func TestConsumeUnconfirmedMatchesEquivalentResetAcrossWindowSwitch(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 7, 28, 18, 30, 0, 0, time.UTC)
	windowA := now.Add(45 * time.Minute)
	windowB := now.Add(15 * time.Minute)
	registry := ghclient.NewQuotaRegistry()
	registry.SetClock(func() time.Time { return now })
	identity := ghclient.IdentityKey{Host: "github.com", Principal: "installation:7"}
	resources := []ghclient.QuotaResource{ghclient.QuotaResourceREST, ghclient.QuotaResourceGraphQL}
	for _, resource := range resources {
		registry.UpdateSnapshot(identity, resource, ghclient.Rate{
			Limit: 5000, Remaining: 4000, Reset: windowA,
		})
	}

	base := platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadGateway,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     http.Header{},
			Request:    req,
		}, nil
	})
	transport := ghclient.WrapQuotaTransportForTest(
		ghclient.WrapSyncBudgetTransport(base, ghclient.NewSyncBudget(100000)), registry, identity, ghclient.QuotaResourceREST,
	)
	ctx := ghclient.WithArchiveProviderAttemptAllowance(
		ghclient.WithArchiveSyncBudget(t.Context()), 2, identity, resources,
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r", nil)
	require.NoError(err)
	resp, err := transport.RoundTrip(req)
	require.NoError(err)
	resp.Body.Close()

	// Switch to tighter windowB, then back to tighter windowA shifted by 1s.
	registry.ObserveHeaders(identity, ghclient.QuotaResourceREST, quotaTestHeaders(5000, 3900, windowB))
	registry.ObserveHeaders(identity, ghclient.QuotaResourceREST, quotaTestHeaders(5000, 3800, windowA.Add(time.Second)))
	// Next drop on the shifted windowA must consume the earlier unconfirmed entry.
	registry.ObserveHeaders(identity, ghclient.QuotaResourceREST, quotaTestHeaders(5000, 3799, windowA.Add(time.Second)))

	pool, ok := registry.Get(identity, ghclient.QuotaResourceREST)
	require.True(ok)
	assert.Equal(3799, pool.Remaining)
	assert.Equal(0, pool.Reserved)
}
