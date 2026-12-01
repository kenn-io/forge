package github

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRunOnceReportsDetailTimeout(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	old := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: exercise a silent provider without a two-minute wait.
	t.Cleanup(func() { backgroundResponseTimeout = old })
	var silentDetail, healthyRequests atomic.Int32
	var stall atomic.Bool
	stall.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.Contains(p, "/healthy") {
			healthyRequests.Add(1)
		}
		if strings.HasSuffix(p, "/silent/pulls/1") && stall.Load() {
			silentDetail.Add(1)
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch p {
		case "/api/v3/repos/acme/silent", "/api/v3/repositories/1":
			_, _ = w.Write([]byte(`{"id":1,"name":"silent","full_name":"acme/silent","owner":{"login":"acme"}}`))
		case "/api/v3/repos/acme/healthy", "/api/v3/repositories/2":
			_, _ = w.Write([]byte(`{"id":2,"name":"healthy","full_name":"acme/healthy","owner":{"login":"acme"}}`))
		case "/api/v3/repos/acme/silent/pulls/1":
			_, _ = w.Write([]byte(`{"id":11,"number":1,"title":"PR","state":"open","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","head":{"sha":"head","ref":"head"},"base":{"sha":"base","ref":"main"}}`))
		case "/api/v3/repos/acme/silent/pulls":
			_, _ = w.Write([]byte(`[{"id":11,"number":1,"title":"PR","state":"open","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","head":{"sha":"head","ref":"head"},"base":{"sha":"base","ref":"main"}}]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	repos := []RepoRef{{Owner: "acme", Name: "silent", PlatformHost: "github.com"}, {Owner: "acme", Name: "healthy", PlatformHost: "github.com"}}
	s := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil, repos, time.Minute, nil, testBudget(1000))
	t.Cleanup(s.Stop)
	s.RunOnce(t.Context())
	require.Positive(t, silentDetail.Load(), "expected a stalled detail fetch")
	require.Positive(t, healthyRequests.Load())
	require.Len(t, s.Status().RepoErrors, 1, "a stalled detail request must report its repository")
	require.Equal(t, "acme/silent", s.Status().RepoErrors[0].Repository)
	require.Contains(t, s.Status().LastError, "no provider response headers")
	stall.Store(false)
	s.RunOnce(t.Context())
	require.Empty(t, s.Status().RepoErrors)
}
