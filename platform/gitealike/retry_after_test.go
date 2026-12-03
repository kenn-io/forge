package gitealike

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRetryAfterTransportReturns429WithoutUsableRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name       string
		method     string
		retryAfter string
	}{
		{name: "missing header", method: http.MethodGet},
		{name: "invalid header", method: http.MethodGet, retryAfter: "soon"},
		{name: "longer than cap", method: http.MethodGet, retryAfter: "120"},
		{name: "mutation", method: http.MethodPost, retryAfter: "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer server.Close()
			client := &http.Client{Transport: &RetryAfterTransport{}}
			req, err := http.NewRequestWithContext(t.Context(), tc.method, server.URL, strings.NewReader("body"))
			require.NoError(t, err)

			resp, err := client.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()

			assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
			assert.Equal(t, int32(1), requests.Load())
		})
	}
}

func TestRetryAfterTransportStopsAfterMaxRetries(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	client := &http.Client{Transport: &RetryAfterTransport{}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()

	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	assert.Equal(t, int32(retryAfterMaxRetries+1), requests.Load())
}

type retryAfterRoundTripFunc func(*http.Request) (*http.Response, error)

func (f retryAfterRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRetryAfterTransportReturns429WhenWaitOutlastsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		base := retryAfterRoundTripFunc(func(*http.Request) (*http.Response, error) {
			requests.Add(1)
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": []string{"30"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		})
		client := &http.Client{Transport: &RetryAfterTransport{Base: base}, Timeout: 5 * time.Second}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://forge.example/api/v1/repos", nil)
		require.NoError(t, err)

		start := time.Now()
		resp, err := client.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()

		assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
		assert.Equal(t, int32(1), requests.Load())
		assert.Zero(t, time.Since(start))
	})
}

// cancelOnClose cancels once the transport closes the 429 body, which it does
// right before it starts waiting.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func TestRetryAfterTransportStopsWaitingWhenCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		base := retryAfterRoundTripFunc(func(*http.Request) (*http.Response, error) {
			requests.Add(1)
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": []string{"30"}},
				Body:       cancelOnClose{ReadCloser: io.NopCloser(strings.NewReader("")), cancel: cancel},
			}, nil
		})
		client := &http.Client{Transport: &RetryAfterTransport{Base: base}}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://forge.example/api/v1/repos", nil)
		require.NoError(t, err)

		start := time.Now()
		_, err = client.Do(req) //nolint:bodyclose // Do returns no response on cancellation.

		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, int32(1), requests.Load())
		assert.Zero(t, time.Since(start))
	})
}

func TestRetryAfterTransportRetriesWithoutReadingStalled429Body(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("partial"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client := &http.Client{Transport: &RetryAfterTransport{}, Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, int32(2), requests.Load())
}
