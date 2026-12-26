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
			var reviews atomic.Int32
			var cycle atomic.Int32
			var dismissed atomic.Bool
			start := time.Now().UTC().Add(-time.Minute)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				step := cycle.Load()
				state := "open"
				updated := start.Add(time.Duration(step-1) * time.Hour)
				if step >= 4 {
					state = "closed"
				}
				pull := fmt.Sprintf(`{"id":1,"number":1,"title":"Change","state":%q,"user":{"login":"author"},"head":{"ref":"topic","sha":"head"},"base":{"ref":"main","sha":"base"},"created_at":"2026-06-01T00:00:00Z","updated_at":%q}`, state, updated.Format(time.RFC3339))
				switch strings.TrimPrefix(r.URL.Path, "/api/v1/repos/group/project") {
				case "", "/api/v1/repositories/42":
					_, _ = fmt.Fprint(w, `{"id":42,"name":"project","owner":{"login":"group"},"full_name":"group/project","default_branch":"main"}`)
				case "/commits/head/status", "/actions/runs":
					_, _ = fmt.Fprint(w, "{}")
				case "/pulls":
					if state == "closed" {
						_, _ = fmt.Fprint(w, "[]")
					} else {
						_, _ = fmt.Fprintf(w, "[%s]", pull)
					}
				case "/pulls/1":
					_, _ = fmt.Fprint(w, pull)
				case "/pulls/1/reviews":
					reviews.Add(1)
					if dismissed.Load() {
						_, _ = fmt.Fprint(w, `[{"id":31,"state":"APPROVED","dismissed":true,"user":{"login":"cat"}}]`)
						return
					}
					if step == 2 || step == 4 {
						_, _ = fmt.Fprint(w, `[`)
						return
					}
					_, _ = fmt.Fprint(w, `[{"id":31,"state":"APPROVED","user":{"login":"cat"}}]`)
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
			syncOnce := func(want string) {
				t.Helper()

				cycle.Add(1)
				reviews.Store(0)
				syncer.RunOnce(ctx)
				require.Len(results, 1)
				require.Empty(results[0].Error)
				mr, err := d.GetMergeRequest(ctx, string(tt.kind), tt.host, "group", "project", 1)
				require.NoError(err)
				require.NotNil(mr)
				require.Equal(want, mr.ReviewDecision)
				if cycle.Load() == 4 {
					require.Equal(db.MergeRequestStateClosed, mr.State)
				}
			}
			syncOnce("approved")
			// One read for the decision and timeline, one for inline review threads.
			require.Equal(int32(2), reviews.Load())
			syncOnce("")
			require.Equal(int32(1), reviews.Load(), "do not retry missing reviews for the timeline")
			syncOnce("approved")
			syncOnce("approved")

			decision := func() string {
				mr, err := d.GetMergeRequest(ctx, string(tt.kind), tt.host, "group", "project", 1)
				require.NoError(err)
				return mr.ReviewDecision
			}
			require.Error(syncer.SyncMROnProvider(ctx, tt.kind, tt.host, "group", "project", 1))
			require.Equal("approved", decision(), "keep a closed pull request's approval while its reviews can't be read")

			// Reopen the stored row so the next sync sees the pull request close.
			_, err = d.WriteDB().ExecContext(ctx, `UPDATE forge_merge_requests SET state = 'open'`)
			require.NoError(err)
			dismissed.Store(true)
			syncOnce("")
		})
	}
}
