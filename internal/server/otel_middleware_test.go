package server

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/server/routepolicy"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
)

func TestOTelTraceableReusesInventory(t *testing.T) { //nolint:paralleltest // swaps package-level tracingTransportInventory
	require := require.New(t)
	assert := assert.New(t)
	first, err := tracingTransportInventory()
	require.NoError(err)
	second, err := tracingTransportInventory()
	require.NoError(err)
	require.NotEmpty(first.Routes)
	require.Len(second.Routes, len(first.Routes))
	assert.Same(&first.Routes[0], &second.Routes[0])

	var builds int
	previous := tracingTransportInventory
	tracingTransportInventory = sync.OnceValues(func() (routepolicy.TransportInventory, error) {
		builds++
		return first, nil
	})
	t.Cleanup(func() { tracingTransportInventory = previous })

	rootFilter := otelTraceable("/")
	prefixedFilter := otelTraceable("/kenn-forge/")

	assert.Equal(1, builds)
	assert.False(rootFilter(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/events", nil)))
	assert.True(prefixedFilter(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/kenn-forge/api/v1/telemetry/events", nil)))
}

func BenchmarkOTelTraceable(b *testing.B) {
	otelTraceable("/")
	b.ReportAllocs()
	for b.Loop() {
		_ = otelTraceable("/")
	}
}

func TestOTelTraceableFiltersOnlyLongLivedStreams(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	tests := []struct {
		name     string
		basePath string
		method   string
		target   string
		upgrade  bool
		want     bool
	}{
		{name: "websocket", basePath: "/", method: http.MethodGet, target: "/ws/v1/terminal", upgrade: true, want: false},
		{name: "server events", basePath: "/", method: http.MethodGet, target: "/api/v1/events", want: false},
		{name: "prefixed server events", basePath: "/kenn-forge/", method: http.MethodGet, target: "/kenn-forge/api/v1/events", want: false},
		{name: "telemetry event", basePath: "/", method: http.MethodPost, target: "/api/v1/telemetry/events", want: true},
		{name: "browser trace export", basePath: "/", method: http.MethodPost, target: "/api/v1/telemetry/traces", want: false},
		{name: "prefixed browser trace export", basePath: "/kenn-forge/", method: http.MethodPost, target: "/kenn-forge/api/v1/telemetry/traces", want: false},
		{name: "roborev event stream", method: http.MethodGet, target: "/api/roborev/api/stream/events", want: false},
		{name: "roborev job output stream", method: http.MethodGet, target: "/api/roborev/api/job/output?job_id=7&stream=1", want: false},
		{name: "roborev job output snapshot", method: http.MethodGet, target: "/api/roborev/api/job/output?job_id=7", want: true},
		{name: "roborev raw job log", method: http.MethodGet, target: "/api/roborev/api/job/log?job_id=7", want: true},
		{name: "roborev sync stream", method: http.MethodPost, target: "/api/roborev/api/sync/now?stream=1", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.target, nil)
			if tt.upgrade {
				req.Header.Set("Upgrade", "websocket")
			}
			assert.Equal(t, tt.want, otelTraceable(tt.basePath)(req))
		})
	}
}
