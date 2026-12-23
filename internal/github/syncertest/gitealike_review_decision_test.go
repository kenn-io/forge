package syncertest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
)

func TestGiteaLikeReviewDecisionSync(t *testing.T) {
	t.Parallel()
	for _, tt := range giteaLikeClients {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			ctx := t.Context()
			d := openTestDB(t)
			var cycle, reviews atomic.Int32
			start := time.Now().UTC().Add(-time.Minute)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				step := cycle.Load()
				state := "open"
				if step == 6 {
					state = "closed"
				}
				pull := func(number int, state string, day int32) string {
					return fmt.Sprintf(`{"id":%d,"number":%d,"title":"Change","state":%q,"user":{"login":"author"},"head":{"ref":"topic","sha":"head"},"base":{"ref":"main","sha":"base"},"created_at":"2026-06-01T00:00:00Z","updated_at":%q}`, number, number, state, start.Add(time.Duration(day-1)*time.Hour).Format(time.RFC3339))
				}
				first, second := pull(1, state, step), pull(2, "open", 1)
				switch strings.TrimPrefix(r.URL.Path, "/api/v1/repos/group/project") {
				case "", "/api/v1/repositories/42":
					_, _ = fmt.Fprint(w, `{"id":42,"name":"project","owner":{"login":"group"},"full_name":"group/project","default_branch":"main"}`)
				case "/commits/head/status", "/actions/runs":
					_, _ = fmt.Fprint(w, "{}")
				case "/pulls":
					if state == "open" {
						_, _ = fmt.Fprintf(w, "[%s,%s]", first, second)
					} else {
						_, _ = fmt.Fprintf(w, "[%s]", second)
					}
				case "/pulls/1":
					_, _ = fmt.Fprint(w, first)
				case "/pulls/2":
					_, _ = fmt.Fprint(w, second)
				case "/pulls/1/reviews":
					reviews.Add(1)
					if step == 4 || step == 6 {
						_, _ = fmt.Fprint(w, `[`)
						return
					}
					_, _ = fmt.Fprintf(w, `[{"id":31,"state":"APPROVED","user":{"login":"cat"},"dismissed":%t}]`, step%2 == 0)
				case "/pulls/2/reviews":
					_, _ = fmt.Fprint(w, `[{"id":32,"state":"REQUEST_CHANGES","user":{"login":"cat"}}]`)
				default:
					_, _ = fmt.Fprint(w, "[]")
				}
			}))
			t.Cleanup(server.Close)
			client, err := tt.newClient(tt.host, staticGiteaLikeToken{kind: tt.kind, host: tt.host}, server.URL)
			require.NoError(err)
			registry, err := ghclient.NewProviderRegistry(nil, client)
			require.NoError(err)
			repo := ghclient.RepoRef{Platform: tt.kind, PlatformHost: tt.host, Owner: "group", Name: "project", RepoPath: "group/project"}
			budgets := map[string]*ghclient.SyncBudget{ghclient.RateBucketKey(string(tt.kind), tt.host, "host"): ghclient.NewSyncBudget(1000)}
			syncer := ghclient.NewSyncerWithRegistry(registry, d, nil, []ghclient.RepoRef{repo}, time.Minute, nil, budgets)
			var results []ghclient.RepoSyncResult
			syncer.SetOnSyncCompleted(func(r []ghclient.RepoSyncResult) { results = r })
			syncOnce := func() {
				t.Helper()
				cycle.Add(1)
				reviews.Store(0)
				syncer.RunOnce(ctx)
				require.Len(results, 1)
				require.Empty(results[0].Error)
			}
			syncOnce()
			// One read for the decision and timeline, one for inline review threads.
			require.Equal(int32(2), reviews.Load())
			for attr, number := range map[string]int{"approved": 1, "not_approved": 2} {
				rows, err := d.ListMergeRequests(ctx, db.ListMergeRequestsOpts{Attributes: []string{attr}})
				require.NoError(err)
				require.Len(rows, 1, attr)
				require.Equal(number, rows[0].Number)
				if number == 2 {
					require.Equal("changes_requested", rows[0].ReviewDecision)
				}
			}
			for _, want := range []string{"", "approved", "", "approved", "approved"} {
				syncOnce()
				mr, err := d.GetMergeRequest(ctx, string(tt.kind), tt.host, "group", "project", 1)
				require.NoError(err)
				require.NotNil(mr)
				require.Equal(want, mr.ReviewDecision)
				if cycle.Load() == 4 {
					require.Equal(int32(1), reviews.Load(), "do not retry missing reviews for the timeline")
				}
				if cycle.Load() == 6 {
					require.Equal(db.MergeRequestStateClosed, mr.State)
				}
			}
		})
	}
}
