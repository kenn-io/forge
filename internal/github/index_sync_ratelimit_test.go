package github

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	platformgithub "go.kenn.io/forge/platform/github"
)

func TestListRateLimitRefusalKeepsValidator(t *testing.T) {
	for _, endpoint := range []string{"pulls", "issues"} {
		for _, kind := range []string{"429", "permission", "budget"} {
			t.Run(endpoint+"/"+kind, func(t *testing.T) {
				require := require.New(t)
				var phase atomic.Int32
				var cleanMatch atomic.Value
				budget := NewSyncBudget(1000)
				client := newListTestClient(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v3/repos/acme/widget/" + endpoint:
						if phase.Load() == 1 && kind != "budget" {
							status := http.StatusForbidden
							if kind == "429" {
								status = http.StatusTooManyRequests
							}
							w.WriteHeader(status)
							_, _ = w.Write([]byte(`{"message":"refused"}`))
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
					case "/api/v3/repositories/42":
						if phase.Load() == 1 && kind == "budget" && endpoint == "pulls" {
							budget.SetLimit(0)
						}
						_, _ = w.Write([]byte(`{"id":42,"name":"widget","full_name":"acme/widget","owner":{"login":"acme"},"default_branch":"main"}`))
					default:
						if phase.Load() == 1 && kind == "budget" && endpoint == "issues" && r.URL.Path == "/api/v3/repos/acme/widget/pulls" {
							budget.SetLimit(0)
						}
						_, _ = w.Write([]byte(`[]`))
					}
				}, budget)
				repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
				d := openTestDB(t)
				syncer := NewSyncer(map[string]Client{"github.com": client}, d, nil, []RepoRef{repo}, time.Hour, nil, nil)
				require.NoError(syncer.syncRepo(t.Context(), repo))
				phase.Store(1)
				if kind == "budget" {
					syncer.RunOnce(t.Context())
					require.Contains(syncer.Status().LastError, "list")
					require.Equal(SyncErrorCodeLocalCeilingExhausted, syncer.Status().LastErrorCode)
					budget.SetLimit(1000)
					budget.Reset()
				} else {
					require.Error(syncer.syncRepo(t.Context(), repo))
				}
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
	client := newListTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/repos/acme/widget/pulls" {
			handler.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/api/v3/rate_limit" {
			_, _ = w.Write([]byte(`{"resources":{"core":{"limit":5000,"remaining":5000,"reset":1}}}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
	return client, NewSyncer(map[string]Client{"github.com": client}, d, nil, []RepoRef{repo}, time.Hour, nil, nil)
}

// A changed page 1 arrives with the last of the quota, so the client refuses
// page 2 before the transport sees it. The next pass must read in full.
func TestPaginatedListQuotaSpentAfterFirstPageEvictsValidator(t *testing.T) {
	require := require.New(t)
	srv := &largeListServer{}
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	client, syncer := newLargeListSyncer(t, srv, openTestDB(t), repo)
	require.NoError(syncer.syncRepo(t.Context(), repo))
	require.NoError(syncer.syncRepo(t.Context(), repo))

	reset := time.Now().Add(time.Hour)
	srv.generation.Add(1)
	srv.quotaReset.Store(reset.Unix())
	require.Error(syncer.syncRepo(t.Context(), repo))
	srv.quotaReset.Store(0)
	_, err := client.(interface {
		GetRateLimitSnapshot(context.Context) (*platformgithub.RateLimitSnapshot, error)
	}).GetRateLimitSnapshot(t.Context())
	require.NoError(err)

	pages := srv.listPages.Load()
	require.NoError(syncer.syncRepo(t.Context(), repo))
	require.Equal(pages+2, srv.listPages.Load())
}
