package github

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
)

func newRateLimitTestClient(t *testing.T, handler http.HandlerFunc) func() Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v3/repos/acme/widget" {
			_, _ = w.Write([]byte(`{"id":42,"name":"widget","full_name":"acme/widget","owner":{"login":"acme"},"default_branch":"main"}`))
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return func() Client {
		t.Helper()
		client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
		require.NoError(t, err)
		return client
	}
}

func TestListRateLimitRefusalKeepsValidator(t *testing.T) {
	for _, endpoint := range []string{"pulls", "issues"} {
		for _, kind := range []string{"primary", "secondary", "429", "permission"} {
			t.Run(endpoint+"/"+kind, func(t *testing.T) {
				require := require.New(t)
				var phase atomic.Int32
				var cleanMatch atomic.Value
				newClient := newRateLimitTestClient(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v3/repos/acme/widget/" + endpoint:
						if phase.Load() == 1 {
							switch kind {
							case "primary":
								w.Header().Set("X-RateLimit-Remaining", "0")
								w.Header().Set("X-RateLimit-Reset", "1")
							case "secondary":
								w.Header().Set("Retry-After", "0")
							}
							status := http.StatusForbidden
							if kind == "429" {
								status = http.StatusTooManyRequests
							}
							w.WriteHeader(status)
							if kind == "secondary" {
								_, _ = w.Write([]byte(`{"message":"refused","documentation_url":"https://docs.github.com/secondary-rate-limits"}`))
							} else {
								_, _ = w.Write([]byte(`{"message":"refused"}`))
							}
							return
						}
						match := r.Header.Get("If-None-Match")
						if phase.Load() == 2 {
							cleanMatch.Store(match)
						}
						if match == `"list"` {
							w.WriteHeader(http.StatusNotModified)
							return
						}
						w.Header().Set("ETag", `"list"`)
						_, _ = w.Write([]byte(`[{"id":101,"number":1,"title":"Example","state":"open"}]`))
					default:
						_, _ = w.Write([]byte(`[]`))
					}
				})
				client := newClient()
				repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
				d := openTestDB(t)
				syncer := NewSyncer(map[string]Client{"github.com": client}, d, nil, []RepoRef{repo}, time.Hour, nil, nil)
				require.NoError(syncer.syncRepo(t.Context(), repo))
				phase.Store(1)
				require.Error(syncer.syncRepo(t.Context(), repo))
				phase.Store(2)
				require.NoError(syncer.syncRepo(t.Context(), repo))
				want := `"list"`
				if kind == "permission" {
					want = ""
				}
				require.Equal(want, cleanMatch.Load())
			})
		}
	}
}

func newLargeListSyncer(t *testing.T, srv *largeListServer, d *db.DB, repo RepoRef) (Client, *Syncer) {
	t.Helper()
	handler := srv.handler(t)
	newClient := newRateLimitTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/repos/acme/widget/pulls" {
			handler.ServeHTTP(w, r)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
	client := newClient()
	return client, NewSyncer(map[string]Client{"github.com": client}, d, nil, []RepoRef{repo}, time.Hour, nil, nil)
}

func TestPaginatedListRateLimitKeepsRestoredDetector(t *testing.T) {
	require := require.New(t)
	srv := &largeListServer{}
	d := openTestDB(t)
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	_, syncer := newLargeListSyncer(t, srv, d, repo)
	require.NoError(syncer.syncRepo(t.Context(), repo))
	require.NoError(syncer.syncRepo(t.Context(), repo))
	pages := srv.listPages.Load()

	// After a restart the first read is refused; the saved detector stays.
	_, syncer = newLargeListSyncer(t, srv, d, repo)
	syncer.seedListETags(t.Context())
	srv.rateLimit.Store(true)
	require.Error(syncer.syncRepo(t.Context(), repo))

	srv.rateLimit.Store(false)
	require.NoError(syncer.syncRepo(t.Context(), repo))
	require.Equal(int64(1), srv.detector304.Load())
	require.Equal(pages, srv.listPages.Load())
}

// A changed page 1 arrives with the last of the quota, so the client refuses
// page 2 before the transport sees it. The next pass must read in full.
func TestPaginatedListQuotaSpentAfterFirstPageEvictsValidator(t *testing.T) {
	require := require.New(t)
	srv := &largeListServer{}
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	_, syncer := newLargeListSyncer(t, srv, openTestDB(t), repo)
	require.NoError(syncer.syncRepo(t.Context(), repo))
	require.NoError(syncer.syncRepo(t.Context(), repo))

	reset := time.Now().Add(2 * time.Second).Truncate(time.Second)
	srv.generation.Add(1)
	srv.quotaReset.Store(reset.Unix())
	require.ErrorContains(syncer.syncRepo(t.Context(), repo), "not making remote request")
	srv.quotaReset.Store(0)
	timer := time.NewTimer(time.Until(reset.Add(time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}

	pages := srv.listPages.Load()
	require.NoError(syncer.syncRepo(t.Context(), repo))
	require.Equal(pages+2, srv.listPages.Load())
}
