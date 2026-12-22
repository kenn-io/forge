package github

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	platformforgejo "go.kenn.io/forge/platform/forgejo"
)

// The server lists the newest report first, so a check that reports again
// between two page requests moves to a page that was already read. The CI
// refresh is the read a deferred merge acts on.
func TestCIRefreshRejectsStatusPagesThatMissACheck(t *testing.T) {
	const (
		tests  = `{"id":4,"context":"tests","status":"success"}`
		lint   = `{"id":3,"context":"lint","status":"success"}`
		failed = `{"id":5,"context":"build","status":"failure"}`
	)
	cases := []struct {
		name string
		// reads are the pages served to each successive read of the endpoint.
		reads  [][]string
		status string
		warns  bool
	}{
		{
			name:   "second read is complete",
			reads:  [][]string{{tests + "," + lint, lint}, {failed + "," + tests, lint}},
			status: "failure",
		},
		{
			name:   "check moves during both reads",
			reads:  [][]string{{tests + "," + lint, lint}, {tests + "," + lint, lint}},
			status: "pending",
			warns:  true,
		},
		{
			name:   "fewer reports than the total",
			reads:  [][]string{{tests + "," + lint}, {tests + "," + lint}},
			status: "pending",
			warns:  true,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			ctx := t.Context()
			reads := 0
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/repos/acme/widget/commits/head/status":
					page, err := strconv.Atoi(r.URL.Query().Get("page"))
					if page == 1 {
						reads++
					}
					if !assert.NoError(err) || !assert.LessOrEqual(reads, len(tt.reads)) {
						http.NotFound(w, r)
						return
					}
					statuses := ""
					if pages := tt.reads[reads-1]; page <= len(pages) {
						statuses = pages[page-1]
					}
					w.Header().Set("X-Total-Count", "3")
					_, _ = w.Write([]byte(`{"statuses":[` + statuses + `]}`))
				case "/api/v1/repos/acme/widget/actions/runs":
					_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(api.Close)

			client, err := platformforgejo.NewClient(
				"codeberg.org", newMutableRuntimeAuthTokenSource("token"),
				platformforgejo.WithTransport(http.DefaultTransport),
				platformforgejo.WithBaseURLForTesting(api.URL),
			)
			require.NoError(err)
			registry, err := platform.NewRegistry(client)
			require.NoError(err)
			repo := RepoRef{
				Platform: platform.KindForgejo, PlatformHost: "codeberg.org",
				Owner: "acme", Name: "widget", RepoPath: "acme/widget",
				Key: platform.RepositoryIDKey(42),
			}
			d := openTestDB(t)
			repoID, err := reposeed.Seed(ctx, d, verifiedDBRepoIdentity(platformRepoRef(repo)))
			require.NoError(err)
			now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
			_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{
				RepoID: repoID, PlatformID: 7001, Number: 7, State: "open",
				PlatformHeadSHA: "head", CIStatus: "pending", CIHadPending: true,
				CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
			})
			require.NoError(err)
			syncer := NewSyncerWithRegistry(registry, d, nil, []RepoRef{repo}, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)

			warnings, err := syncer.RefreshMRCIStatusOnProvider(ctx, repo, repoID, 7, "head")

			require.NoError(err)
			assert.Equal(tt.warns, len(warnings) > 0)
			mr, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
			require.NoError(err)
			require.NotNil(mr)
			assert.Equal(tt.status, mr.CIStatus)
		})
	}
}
