package gitealike

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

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
