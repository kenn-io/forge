package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestGitLabPauseRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		value string
		reset time.Duration
		wait  time.Duration
	}{
		{value: "invalid", wait: time.Minute},
		{value: "-1", wait: time.Minute},
		{value: "120", reset: time.Hour, wait: 2 * time.Minute},
		{value: "future-date", wait: 2 * time.Minute},
		{value: "", reset: 10 * time.Minute, wait: 10 * time.Minute},
	} {
		t.Run("Retry-After="+tc.value, func(t *testing.T) {
			tracker := &RateTracker{}
			value := tc.value
			switch value {
			case "future-date":
				value = time.Now().Add(2 * time.Minute).UTC().Format(http.TimeFormat)
			}
			var calls int
			transport := WrapGitLabSyncBudgetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				header := http.Header{"Retry-After": {value}}
				if tc.reset > 0 {
					header.Set("RateLimit-Reset", strconv.FormatInt(time.Now().Add(tc.reset).Unix(), 10))
				}
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: header, Body: http.NoBody}, nil
			}), nil, tracker)
			req, err := http.NewRequestWithContext(WithSyncBudget(t.Context()), http.MethodGet, "https://example.com", nil)
			require.NoError(t, err)
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				defer resp.Body.Close()
			}
			require.ErrorIs(t, err, platform.ErrBackgroundPaused)
			assert.WithinDuration(t, time.Now().Add(tc.wait), tracker.PausedUntil(), 5*time.Second)
			resp, err = transport.RoundTrip(req)
			if resp != nil {
				defer resp.Body.Close()
			}
			require.ErrorIs(t, err, platform.ErrRateLimited)
			require.ErrorIs(t, err, platform.ErrBackgroundPaused)
			assert.Equal(t, 1, calls)
			resp, err = transport.RoundTrip(req.WithContext(WithUserRefresh(req.Context())))
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, 2, calls)
		})
	}
}

func TestGitLabPauseZeroRetryAfter(t *testing.T) {
	tracker := &RateTracker{}
	var calls int
	transport := WrapGitLabSyncBudgetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"0"}}, Body: http.NoBody}, nil
	}), nil, tracker)
	req, err := http.NewRequestWithContext(WithSyncBudget(t.Context()), http.MethodGet, "https://example.com", nil)
	require.NoError(t, err)
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.ErrorIs(t, err, platform.ErrRateLimited)
	assert.True(t, tracker.PausedUntil().IsZero())
	resp, err = transport.RoundTrip(req.WithContext(WithUserRefresh(req.Context())))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, 2, calls)
}

func TestBudgetTransportBackgroundHeaderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var recordedTimeout atomic.Pointer[error]
		transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}), nil)
		ctx := context.WithValue(withBackgroundResponseTimeout(t.Context()), repoResponseTimeoutKey{}, &recordedTimeout)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.com", nil)
		require.NoError(t, err)
		start := time.Now()
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			defer resp.Body.Close()
		}
		require.Nil(t, resp)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NotErrorIs(t, err, context.Canceled)
		require.Equal(t, 2*time.Minute, time.Since(start))
		require.NotNil(t, recordedTimeout.Load())
		require.ErrorIs(t, *recordedTimeout.Load(), context.DeadlineExceeded)
		resp, err = transport.RoundTrip(req)
		if resp != nil {
			defer resp.Body.Close()
		}
		require.Nil(t, resp)
		require.ErrorContains(t, err, "skipped after earlier timeout")
	})
}

func TestBackgroundCredentialSourceSkipsAfterRepoTimeout(t *testing.T) {
	var first atomic.Pointer[error]
	ctx := context.WithValue(withBackgroundResponseTimeout(t.Context()), repoResponseTimeoutKey{}, &first)
	source := backgroundCredentialSource{failingGitTokenSource{err: context.DeadlineExceeded}}
	_, err := source.Token(WithUserRefresh(ctx))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotNil(t, first.Load())
	require.ErrorIs(t, *first.Load(), context.DeadlineExceeded)
	source = backgroundCredentialSource{testTokenSource("token")}
	_, err = source.Token(WithUserRefresh(ctx))
	require.ErrorContains(t, err, "skipped after earlier timeout")
	token, err := source.Token(WithUserRefresh(t.Context()))
	require.NoError(t, err)
	require.Equal(t, "token", token)
}

func TestBudgetTransportBackgroundBody(t *testing.T) {
	for _, tc := range []struct {
		name               string
		body               func(context.Context) io.ReadCloser
		want               string
		wantTimeout        bool
		elapsed            time.Duration
		wantLiveRequestCtx bool
	}{
		{"partial then stall", func(ctx context.Context) io.ReadCloser {
			reader, writer := io.Pipe()
			go func() {
				_, _ = writer.Write([]byte("partial"))
				<-ctx.Done()
				_ = writer.CloseWithError(ctx.Err())
			}()
			return reader
		}, "partial", true, 2 * time.Minute, false},
		{"data after cancellation", func(ctx context.Context) io.ReadCloser { return &dataAfterCancellation{ctx: ctx} }, "a", true, 2 * time.Minute, false},
		{"completed at deadline", func(context.Context) io.ReadCloser { return delayedEOFReader{} }, "", false, 2 * time.Minute, false},
		{"slow stream", func(context.Context) io.ReadCloser {
			reader, writer := io.Pipe()
			go func() {
				for range 10 {
					time.Sleep(time.Minute) //nolint:kennlint // sleeptest: advances the synctest clock between body reads.
					_, _ = writer.Write([]byte("a"))
				}
				_ = writer.Close()
			}()
			return reader
		}, "aaaaaaaaaa", false, 10 * time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var recordedTimeout atomic.Pointer[error]
				transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusOK, Body: tc.body(req.Context()), Request: req}, nil
				}), nil)
				ctx := context.WithValue(withBackgroundResponseTimeout(t.Context()), repoResponseTimeoutKey{}, &recordedTimeout)
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.com", nil)
				require.NoError(t, err)
				start := time.Now()
				resp, err := transport.RoundTrip(req)
				require.NoError(t, err)
				requestCtx := resp.Request.Context()
				body, err := io.ReadAll(resp.Body)
				require.Equal(t, tc.want, string(body))
				require.Equal(t, tc.elapsed, time.Since(start))
				if tc.wantTimeout {
					require.ErrorIs(t, err, context.DeadlineExceeded)
					require.NotErrorIs(t, err, context.Canceled)
					require.NotNil(t, recordedTimeout.Load())
				} else {
					require.NoError(t, err)
					require.Nil(t, recordedTimeout.Load())
					if tc.wantLiveRequestCtx {
						require.NoError(t, requestCtx.Err())
					}
				}
				require.NoError(t, resp.Body.Close())
				require.ErrorIs(t, requestCtx.Err(), context.Canceled)
				require.NoError(t, req.Context().Err())
			})
		})
	}
}

type dataAfterCancellation struct {
	ctx  context.Context
	sent bool
}

func (r *dataAfterCancellation) Read(p []byte) (int, error) {
	<-r.ctx.Done()
	if !r.sent {
		r.sent = true
		p[0] = 'a'
		return 1, nil
	}
	return 0, r.ctx.Err()
}

func (*dataAfterCancellation) Close() error { return nil }

func TestBudgetTransportForegroundHasNoHeaderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, ctx := range []context.Context{t.Context(), WithSyncBudget(t.Context()), WithUserRefresh(t.Context())} {
			ctx, cancel := context.WithCancel(ctx)
			finished := make(chan error, 1)
			transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}), nil)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.com", nil)
			require.NoError(t, err)
			go func() {
				resp, err := transport.RoundTrip(req)
				if resp != nil {
					_ = resp.Body.Close()
				}
				finished <- err
			}()
			time.Sleep(10 * time.Minute)
			select {
			case err := <-finished:
				require.FailNowf(t, "request finished early", "error: %v", err)
			default:
			}
			cancel()
			require.ErrorIs(t, <-finished, context.Canceled)
		}
	})
}

func TestBudgetTransport_CountsSyncContext(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)

	budget := NewSyncBudget(100)
	bt := &budgetTransport{
		base: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return httptest.NewRecorder().Result(), nil
		}),
		budget: budget,
	}

	ctx := WithSyncBudget(t.Context())
	req, _ := http.NewRequestWithContext(
		ctx, http.MethodGet, "https://api.github.com/repos/o/n/pulls", nil,
	)
	resp, err := bt.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(t, err)

	assert.Equal(1, budget.Spent())
	assert.Zero(budget.ArchiveSpent())
	assert.Equal(SyncSpendByKind{Detail: 1}, budget.Snapshot().SpentByKind)
}

func TestBudgetTransportReservesBeforeConcurrentProviderIO(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	budget := NewSyncBudget(1)
	var providerCalls atomic.Int32
	transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		providerCalls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       http.NoBody,
			Header:     make(http.Header),
			Request:    req,
		}, nil
	}), budget)

	const attempts = 20
	start := make(chan struct{})
	errors := make(chan error, attempts)
	var workers sync.WaitGroup
	for range attempts {
		workers.Go(func() {
			<-start
			req, err := http.NewRequestWithContext(
				WithSyncBudget(t.Context()), http.MethodGet,
				"https://api.github.com/repos/acme/widget", nil,
			)
			if err != nil {
				errors <- err
				return
			}
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				defer resp.Body.Close()
			}
			errors <- err
		})
	}
	close(start)
	workers.Wait()
	close(errors)

	exhausted := 0
	for err := range errors {
		if err != nil {
			require.ErrorIs(err, platform.ErrSyncBudgetExhausted)
			exhausted++
		}
	}
	assert.Equal(attempts-1, exhausted)
	assert.Equal(int32(1), providerCalls.Load())
	assert.Equal(1, budget.Spent())
	assert.Zero(budget.Remaining())
}

func TestBudgetTransportArchiveReservationUpdatesBothCountersAtomically(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	budget := NewSyncBudget(1)
	transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       http.NoBody,
			Header:     make(http.Header),
			Request:    req,
		}, nil
	}), budget)
	req, err := http.NewRequestWithContext(
		WithSyncSpendKind(WithArchiveSyncBudget(t.Context()), SyncSpendDetail), http.MethodGet,
		"https://api.github.com/repos/acme/widget/issues/1", nil,
	)
	require.NoError(err)
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(err)

	assert.Equal(1, budget.Spent())
	assert.Equal(1, budget.ArchiveSpent())
	assert.Zero(budget.Remaining())
	assert.Equal(SyncSpendByKind{Archive: 1}, budget.Snapshot().SpentByKind)
}

func TestBudgetTransportArchiveLeavesTheLiveFloorToConcurrentLiveSpend(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	var upstream atomic.Int32
	budget := NewSyncBudget(10)
	transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		upstream.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       http.NoBody,
			Header:     make(http.Header),
			Request:    req,
		}, nil
	}), budget)
	send := func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet, "https://gitlab.example.com/api/v4/projects/1", nil,
		)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			defer resp.Body.Close()
		}
		return err
	}

	// Admitted with nothing spent: the whole budget above a live floor of 3.
	archiveCtx := WithArchiveAttemptAllowance(WithArchiveSyncBudget(t.Context()), 7, 3)
	liveCtx := WithSyncSpendKind(WithSyncBudget(t.Context()), SyncSpendDetail)

	for range 2 {
		require.NoError(send(archiveCtx))
	}
	// Live sync spends beside the archive request, which admission did not see.
	for range 4 {
		require.NoError(send(liveCtx))
	}
	require.NoError(send(archiveCtx))

	// Seven of ten are spent. The archive request still holds four attempts of
	// its allowance, but the three left belong to live work.
	require.ErrorIs(send(archiveCtx), platform.ErrSyncBudgetExhausted)
	assert.EqualValues(7, upstream.Load())
	for range 3 {
		require.NoError(send(liveCtx))
	}
	assert.Zero(budget.Remaining())
}

func TestBudgetTransportEssentialContextSpendsReserve(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)

	budget := NewSyncBudgetWithEssentialReserve(10) // reserve 1
	bt := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       http.NoBody,
			Header:     make(http.Header),
			Request:    req,
		}, nil
	}), budget)

	send := func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet,
			"https://api.github.com/repos/acme/widget/pulls", nil,
		)
		require.NoError(err)
		resp, err := bt.RoundTrip(req)
		if resp != nil {
			defer resp.Body.Close()
		}
		return err
	}

	// Optional counted requests exhaust the optional ceiling (limit-reserve).
	optionalCtx := WithSyncSpendKind(WithSyncBudget(t.Context()), SyncSpendDiscovery)
	for range 9 {
		require.NoError(send(optionalCtx))
	}
	require.ErrorIs(send(optionalCtx), platform.ErrSyncBudgetExhausted)

	// An essential request uses the reserve.
	essentialCtx := WithEssentialSyncBudget(optionalCtx)
	require.NoError(send(essentialCtx))

	// The full limit still bounds essential spend.
	assert.ErrorIs(send(essentialCtx), platform.ErrSyncBudgetExhausted)
}

func TestBudgetTransport_SkipsNotModifiedResponses(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)

	budget := NewSyncBudget(100)
	bt := &budgetTransport{
		base: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusNotModified)
			return rec.Result(), nil
		}),
		budget: budget,
	}

	ctx := WithSyncSpendKind(WithSyncBudget(t.Context()), SyncSpendWatchedPRRefresh)
	req, _ := http.NewRequestWithContext(
		ctx, http.MethodGet, "https://api.github.com/repos/o/n/pulls", nil,
	)
	resp, err := bt.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(t, err)

	assert.Equal(SyncSpendByKind{}, budget.Snapshot().SpentByKind)
	assert.Equal(0, budget.Spent(),
		"304 responses should not spend sync budget")
}

func TestBudgetTransport_SkipsNonSyncContext(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)

	budget := NewSyncBudget(100)
	bt := &budgetTransport{
		base: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return httptest.NewRecorder().Result(), nil
		}),
		budget: budget,
	}

	req, _ := http.NewRequestWithContext(
		t.Context(), http.MethodGet,
		"https://api.github.com/repos/o/n/pulls", nil,
	)
	resp, err := bt.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(t, err)

	assert.Equal(0, budget.Spent(),
		"non-sync context should not increment budget")
}

func TestBudgetTransport_CountsMultipleRequests(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)

	budget := NewSyncBudget(100)
	bt := &budgetTransport{
		base: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return httptest.NewRecorder().Result(), nil
		}),
		budget: budget,
	}

	ctx := WithSyncBudget(t.Context())
	for range 5 {
		req, _ := http.NewRequestWithContext(
			ctx, http.MethodGet,
			"https://api.github.com/repos/o/n/pulls", nil,
		)
		resp, err := bt.RoundTrip(req)
		if resp != nil {
			defer resp.Body.Close()
		}
		require.NoError(t, err)
	}

	assert.Equal(5, budget.Spent())
}

func TestBudgetTransport_CountsEvenOnError(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)

	budget := NewSyncBudget(100)
	bt := &budgetTransport{
		base: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, http.ErrHandlerTimeout
		}),
		budget: budget,
	}

	ctx := WithSyncBudget(t.Context())
	req, _ := http.NewRequestWithContext(
		ctx, http.MethodGet,
		"https://api.github.com/repos/o/n/pulls", nil,
	)
	resp, _ := bt.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}

	assert.Equal(1, budget.Spent(),
		"budget should count even when base transport errors")
}

// The local ceiling refuses counted requests before any wire attempt, so a
// provider response can never arrive to release an exhausted budget. Recovery
// must therefore come from the budget's own window rollover.
func TestBudgetTransportRecoversAfterWindowWithoutProviderResponse(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	budget := NewSyncBudget(1)
	clock := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	budget.now = func() time.Time { return clock }
	budget.windowStart = clock

	var providerCalls atomic.Int32
	transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		providerCalls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       http.NoBody,
			Header:     make(http.Header),
			Request:    req,
		}, nil
	}), budget)

	send := func() error {
		req, err := http.NewRequestWithContext(
			WithSyncBudget(t.Context()), http.MethodGet,
			"https://api.github.com/repos/acme/widget", nil,
		)
		require.NoError(err)
		resp, err := transport.RoundTrip(req)
		if resp != nil {
			defer resp.Body.Close()
		}
		return err
	}

	require.NoError(send())
	require.ErrorIs(send(), platform.ErrSyncBudgetExhausted)
	assert.Equal(int32(1), providerCalls.Load())

	clock = clock.Add(time.Hour)

	require.NoError(send())
	assert.Equal(int32(2), providerCalls.Load())
}

// An archive attempt covered by a provider quota reservation is metered by
// the quota registry alone: the local sync budget keeps metering live sync
// and must not debit for it.
func TestBudgetTransportSkipsLocalDebitForProviderReservedAttempts(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	budget := NewSyncBudget(100)
	transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       http.NoBody,
			Header:     make(http.Header),
			Request:    req,
		}, nil
	}), budget)
	ctx := WithArchiveProviderAttemptAllowance(
		WithArchiveSyncBudget(t.Context()), 10,
		IdentityKey{Host: "github.test", Principal: "user:7"},
		[]QuotaResource{QuotaResourceREST},
	)
	allowance, ok := ctx.Value(archiveAttemptAllowanceKey{}).(*archiveAttemptAllowance)
	require.True(ok)
	reserved := context.WithValue(ctx, archiveProviderAttemptReservationKey{}, allowance)

	req, err := http.NewRequestWithContext(
		reserved, http.MethodGet,
		"https://api.github.com/repos/acme/widget/issues/1", nil,
	)
	require.NoError(err)
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(err)
	assert.Zero(budget.Spent())
	assert.Zero(budget.ArchiveSpent())

	// Without the reservation marker — a chain that has no quota transport —
	// the same provider-configured context stays on the local-debit fallback.
	unreserved, err := http.NewRequestWithContext(
		ctx, http.MethodGet,
		"https://api.github.com/repos/acme/widget/issues/2", nil,
	)
	require.NoError(err)
	resp, err = transport.RoundTrip(unreserved)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.NoError(err)
	assert.Equal(1, budget.Spent())
	assert.Equal(1, budget.ArchiveSpent())
}

type delayedEOFReader struct{}

func (delayedEOFReader) Read([]byte) (int, error) {
	time.Sleep(backgroundResponseTimeout) //nolint:kennlint // sleeptest: called inside a synctest bubble to race EOF with the timeout.
	synctest.Wait()
	return 0, io.EOF
}
func (delayedEOFReader) Close() error { return nil }

func TestBackgroundAuthRetryGetsFullWireTimeout(t *testing.T) { //nolint:paralleltest // swaps http.DefaultTransport
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		previous := http.DefaultTransport
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			attempts++
			if attempts == 2 {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			time.Sleep(3 * time.Minute / 2)
			return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(`{"login":"user"}`)), Header: make(http.Header), Request: req}, nil
		})
		defer func() { http.DefaultTransport = previous }()
		client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting("https://example.com"))
		require.NoError(t, err)
		start := time.Now()
		_, err = client.GetUser(withBackgroundResponseTimeout(t.Context()), "user")
		require.ErrorContains(t, err, "no provider response headers")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 7*time.Minute/2, time.Since(start))
		require.Equal(t, 2, attempts)
	})
}
