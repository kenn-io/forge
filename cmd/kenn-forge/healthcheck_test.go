package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthcheckReportsServerReadiness(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		ready  bool
	}{
		{name: "ready", status: http.StatusOK, ready: true},
		{name: "database unavailable", status: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var path, forwardedHost string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path, forwardedHost = r.URL.Path, r.Header.Get("X-Forwarded-Host")
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(srv.Close)
			address, err := url.Parse(srv.URL)
			require.NoError(t, err)
			t.Setenv("KENN_FORGE_PORT", address.Port())

			err = runCLI([]string{"healthcheck"}, io.Discard)

			if tc.ready {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "healthcheck: server returned 503 Service Unavailable")
			}
			assert.Equal(t, "/healthz", path)
			assert.Equal(t, address.Host, forwardedHost)
		})
	}
}
