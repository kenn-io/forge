package e2etest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
	"go.kenn.io/forge/platform"
	platformgitlab "go.kenn.io/forge/platform/gitlab"
)

func TestGitLabIssueStateChangeKeepsTheProviderCloser(t *testing.T) {
	t.Parallel()

	type closure struct {
		author string
		at     time.Time
	}
	firstClose := time.Date(2026, 6, 1, 11, 0, 0, 123_000_000, time.UTC)
	secondClose := firstClose.Add(time.Hour)
	// GitLab's answer to each state change, in order.
	const (
		closedByRobin = `"state":"closed","updated_at":"2026-06-01T11:00:00.200Z","closed_at":"2026-06-01T11:00:00.123Z","closed_by":{"username":"robin"}`
		reopened      = `"state":"opened","updated_at":"2026-06-01T11:30:00.000Z","closed_at":null,"closed_by":null`
		closedByLee   = `"state":"closed","updated_at":"2026-06-01T12:00:00.200Z","closed_at":"2026-06-01T12:00:00.123Z","closed_by":{"username":"lee"}`
		noCloser      = `"state":"closed","updated_at":"2026-06-01T11:00:00.200Z","closed_at":"2026-06-01T11:00:00.123Z","closed_by":null`
		noCloseTime   = `"state":"closed","updated_at":"2026-06-01T11:00:00.200Z","closed_at":null,"closed_by":{"username":"robin"}`
	)
	for _, tt := range []struct {
		name    string
		answers []string
		// wantClosedAt is the stored close time; localClock expects Forge's own.
		wantClosedAt *time.Time
		localClock   bool
		want         []closure
	}{
		{
			name: "closed", answers: []string{closedByRobin},
			wantClosedAt: &firstClose, want: []closure{{"robin", firstClose}},
		},
		{
			name: "reopened", answers: []string{closedByRobin, reopened},
			want: []closure{{"robin", firstClose}},
		},
		{
			name: "closed again", answers: []string{closedByRobin, reopened, closedByLee},
			wantClosedAt: &secondClose, want: []closure{{"lee", secondClose}, {"robin", firstClose}},
		},
		{name: "answer without a closer", answers: []string{noCloser}, localClock: true},
		{name: "answer without a close time", answers: []string{noCloseTime}, localClock: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			serverfake.RunParallelServerTest(t)
			assert := assert.New(t)
			require := require.New(t)
			ctx := t.Context()
			opened := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)

			var answer atomic.Pointer[string]
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.EscapedPath() {
				case "/api/v4/projects/acme%2Fwidget", "/api/v4/projects/4242":
					writeGitLabJSON(w, `{"id":4242,"path":"widget","path_with_namespace":"acme/widget",
						"web_url":"https://gitlab.com/acme/widget","default_branch":"main"}`)
				case "/api/v4/projects/4242/issues/11":
					writeGitLabJSON(w, `{"id":8001,"iid":11,"title":"Issue","author":{"username":"author"},
						"created_at":"2026-06-01T09:00:00Z",`+*answer.Load()+`}`)
				case "/api/v4/projects/4242/issues/11/discussions",
					"/api/v4/projects/4242/issues/11/related_merge_requests":
					writeGitLabJSON(w, `[]`)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(api.Close)
			client, err := platformgitlab.NewClient(
				"gitlab.com", staticGitLabTokenSource("token"),
				platformgitlab.WithBaseURLForTesting(api.URL+"/api/v4"),
				platformgitlab.WithTransport(http.DefaultTransport),
			)
			require.NoError(err)
			registry, err := platform.NewRegistry(client)
			require.NoError(err)
			database := dbtest.Open(t)
			repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
				Platform: "gitlab", PlatformHost: "gitlab.com", Key: platform.RepositoryIDKey(4242),
				Owner: "acme", Name: "widget", RepoPath: "acme/widget",
			})
			require.NoError(err)
			issueID, err := database.UpsertIssue(ctx, &db.Issue{
				RepoID: repoID, PlatformID: 8001, Number: 11, Title: "Issue", Author: "author", State: "open",
				CreatedAt: opened, UpdatedAt: opened, LastActivityAt: opened,
			})
			require.NoError(err)
			syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, []ghclient.RepoRef{{
				Platform: platform.KindGitLab, PlatformHost: "gitlab.com", Owner: "acme", Name: "widget",
				RepoPath: "acme/widget", Key: platform.RepositoryIDKey(4242),
			}}, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)
			srv := servertest.New(t, database, syncer, nil, "/", nil, server.ServerOptions{})
			t.Cleanup(func() { gracefulShutdown(t, srv) })
			closures := func() []closure {
				t.Helper()
				events, err := database.ListIssueEvents(ctx, issueID)
				require.NoError(err)
				var got []closure
				for _, event := range events {
					if event.EventType == "closed" {
						got = append(got, closure{event.Author, event.CreatedAt.UTC()})
					}
				}
				return got
			}

			for i, body := range tt.answers {
				answer.Store(&body)
				state := "closed"
				if i%2 == 1 {
					state = "open"
				}
				rr := doGitLabJSON(t, srv, http.MethodPost,
					"/api/v1/issues/gitlab/acme/widget/11/github-state", fmt.Sprintf(`{"state":%q}`, state))
				require.Equal(http.StatusOK, rr.Code, rr.Body.String())
			}

			stored, err := database.GetIssueByRepoIDAndNumber(ctx, repoID, 11)
			require.NoError(err)
			require.NotNil(stored)
			if tt.localClock {
				require.NotNil(stored.ClosedAt)
				assert.NotEqual(firstClose, stored.ClosedAt.UTC())
				assert.Empty(closures())
				return
			}
			if tt.wantClosedAt == nil {
				assert.Nil(stored.ClosedAt)
			} else {
				require.NotNil(stored.ClosedAt)
				assert.Equal(*tt.wantClosedAt, stored.ClosedAt.UTC())
			}
			assert.Equal(tt.want, closures())

			require.NoError(syncer.SyncIssueOnProvider(ctx, platform.KindGitLab, "gitlab.com", "acme", "widget", 11))
			assert.Equal(tt.want, closures(), "a later sync adds no second closure")
		})
	}
}
