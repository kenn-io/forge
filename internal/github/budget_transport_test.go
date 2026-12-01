package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestBudgetTransportBackgroundTimeout(t *testing.T) {
	for _, mode := range []string{"headers", "body", "completed body"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					switch mode {
					case "headers":
						<-req.Context().Done()
						return nil, req.Context().Err()
					case "completed body":
						return &http.Response{StatusCode: http.StatusOK, Body: eofAfterCancelReader{req.Context().Done()}}, nil
					default:
						reader, writer := io.Pipe()
						go func() {
							_, _ = writer.Write([]byte("partial"))
							<-req.Context().Done()
							_ = writer.CloseWithError(req.Context().Err())
						}()
						return &http.Response{StatusCode: http.StatusOK, Body: reader}, nil
					}
				}), nil)
				start := time.Now()
				req, err := http.NewRequestWithContext(withBackgroundResponseTimeout(t.Context()), http.MethodGet, "https://example.com", nil)
				require.NoError(t, err)
				resp, err := transport.RoundTrip(req)
				if resp != nil {
					defer resp.Body.Close()
					var body []byte
					body, err = io.ReadAll(resp.Body)
					if mode == "body" {
						require.Equal(t, "partial", string(body))
					}
				}
				if mode == "completed body" {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, context.DeadlineExceeded)
					require.NotErrorIs(t, err, context.Canceled)
				}
				require.Equal(t, 2*time.Minute, time.Since(start))
			})
		})
	}
}

func TestBudgetTransportForegroundHasNoHeaderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, ctx := range []context.Context{t.Context(), WithSyncBudget(t.Context())} {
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

func TestBudgetTransportBackgroundBodyStreamsUntilClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var requestErr func() error
		var closedAfterCancel bool
		reader, writer := io.Pipe()
		transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			requestErr = req.Context().Err
			return &http.Response{StatusCode: http.StatusOK, Body: &observedCloseBody{
				ReadCloser: reader,
				onClose:    func() { closedAfterCancel = req.Context().Err() == context.Canceled },
			}}, nil
		}), nil)
		req, err := http.NewRequestWithContext(withBackgroundResponseTimeout(t.Context()), http.MethodGet, "https://example.com", nil)
		require.NoError(t, err)
		resp, err := transport.RoundTrip(req)
		require.NoError(t, err)
		go func() {
			for range 10 {
				time.Sleep(time.Minute)
				_, _ = writer.Write([]byte("a"))
			}
			_ = writer.Close()
		}()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, "aaaaaaaaaa", string(body))
		require.NoError(t, requestErr())
		require.NoError(t, resp.Body.Close())
		require.True(t, closedAfterCancel, "the request must be canceled before closing its body")
		require.ErrorIs(t, requestErr(), context.Canceled)
		require.NoError(t, req.Context().Err())
	})
}

type observedCloseBody struct {
	io.ReadCloser
	onClose func()
}

func (b *observedCloseBody) Close() error {
	b.onClose()
	return b.ReadCloser.Close()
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

type eofAfterCancelReader struct{ done <-chan struct{} }

func (r eofAfterCancelReader) Read([]byte) (int, error) {
	<-r.done
	return 0, io.EOF
}
func (r eofAfterCancelReader) Close() error { return nil }
