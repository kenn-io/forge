package github

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestNotificationRepositoryIdentity(t *testing.T) {
	for _, scenario := range []string{"unchanged", "reused", "renamed", "recreated", "pulls 404", "settings failure", "settings repaired before pulls 404"} {
		t.Run(scenario, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			ctx := t.Context()
			database := openTestDB(t)
			repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "acme", Name: "widget", Key: platform.RepositoryIDKey(42)}
			identity := db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget", Key: repo.Key}
			repoID, err := reposeed.Seed(ctx, database, identity)
			require.NoError(err)
			var byName, byID, inbox, conditional atomic.Int32
			var publish atomic.Bool
			name := "widget"
			if scenario == "renamed" {
				name = "gadget"
			}
			id := 42
			if scenario == "reused" || scenario == "recreated" {
				id = 43
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v3/notifications":
					inbox.Add(1)
					if r.URL.Query().Has("since") || r.Header.Get("If-Modified-Since") != "" {
						conditional.Add(1)
					}
					w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
					if !publish.Load() || r.URL.Query().Get("participating") == "true" {
						_, _ = io.WriteString(w, "[]")
						return
					}
					_, _ = fmt.Fprintf(w, `[{"id":"7","repository":{"id":%d,"owner":{"login":"acme"},"name":%q},"subject":{"title":"Review","type":"PullRequest","url":"https://api.github.com/repos/acme/%s/pulls/7"},"reason":"mention","unread":true,"updated_at":%q}]`, id, name, name, time.Now().UTC().Format(time.RFC3339))
				case "/api/v3/repositories/42", "/api/v3/repos/acme/widget", "/api/v3/repos/acme/gadget":
					if r.URL.Path == "/api/v3/repositories/42" {
						byID.Add(1)
						if scenario == "recreated" {
							http.NotFound(w, r)
							return
						}
					} else {
						byName.Add(1)
					}
					_, _ = fmt.Fprintf(w, `{"id":%d,"name":%q,"owner":{"login":"acme"},"archived":false,"allow_squash_merge":true,"allow_merge_commit":false,"allow_rebase_merge":false}`, id, name)
				case "/api/v3/repos/acme/widget/pulls":
					if scenario == "pulls 404" || scenario == "settings repaired before pulls 404" {
						http.NotFound(w, r)
						return
					}
					_, _ = io.WriteString(w, "[]")
				default:
					_, _ = io.WriteString(w, "[]")
				}
			}))
			t.Cleanup(server.Close)
			newSyncer := func() (*Syncer, *SyncBudget) {
				budget := NewSyncBudget(100)
				client, err := NewClient(testTokenSource("token"), "github.com", nil, budget, WithBaseURLForTesting(server.URL))
				require.NoError(err)
				s := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Hour, nil, map[string]*SyncBudget{"github.com": budget})
				t.Cleanup(s.Stop)
				return s, budget
			}
			fullPass := func(s *Syncer) {
				old := time.Now().UTC().Add(-2 * time.Hour)
				require.NoError(database.UpdateNotificationSyncWatermark(ctx, "github", "github.com", "acme", "widget", old, &old))
				require.NoError(s.SyncNotifications(ctx))
			}
			items := func() []db.Notification {
				rows, err := database.ListNotifications(ctx, db.ListNotificationsOpts{State: "all"})
				require.NoError(err)
				return rows
			}
			checkStored := func(want int64) {
				rows := items()
				require.Len(rows, 1)
				require.NotNil(rows[0].RepoID)
				assert.Equal(want, *rows[0].RepoID)
			}
			s, budget := newSyncer()
			if scenario == "renamed" || scenario == "recreated" || scenario == "pulls 404" {
				require.NoError(s.SyncNotifications(ctx))
			}
			publish.Store(true)
			switch scenario {
			case "unchanged":
				for pass := range 2 {
					if pass == 1 {
						s, budget = newSyncer()
					}
					inbox.Store(0)
					fullPass(s)
					assert.Zero(byName.Load())
					assert.Zero(byID.Load())
					assert.Equal(int32(2), inbox.Load())
					assert.Equal(int(inbox.Load()), budget.Spent())
					checkStored(repoID)
				}
			case "reused":
				require.NoError(s.SyncNotifications(ctx))
				assert.Empty(items())
			case "renamed":
				require.NoError(s.SyncNotifications(ctx))
				require.Empty(items())
				require.NoError(s.syncRepo(ctx, repo))
				require.Equal(int32(1), byID.Load())
				watermark, err := database.GetNotificationSyncWatermark(ctx, "github", "github.com", "acme", "gadget")
				require.NoError(err)
				require.Nil(watermark)
				conditional.Store(0)
				require.NoError(s.SyncNotifications(ctx))
				assert.Zero(conditional.Load())
				checkStored(repoID)
			case "recreated":
				require.ErrorContains(s.syncRepo(ctx, repo), "404")
				require.Equal(int32(1), byID.Load())
				fullPass(s)
				assert.Equal(int32(1), byName.Load())
				tracked := s.TrackedRepos()
				require.Len(tracked, 1)
				assert.Equal(platform.RepositoryIDKey(43), tracked[0].Key)
				assert.NotEqual(repoID, tracked[0].RepoID)
				checkStored(tracked[0].RepoID)
			case "pulls 404":
				require.ErrorContains(s.syncRepo(ctx, repo), "404")
				require.Equal(int32(1), byID.Load())
				// The provider checks the route when classifying the pull request 404.
				byName.Store(0)
				fullPass(s)
				assert.Zero(byName.Load())
				assert.Equal(int32(1), byID.Load())
				checkStored(repoID)
			case "settings failure", "settings repaired before pulls 404":
				_, err := database.WriteDB().ExecContext(ctx, `CREATE TRIGGER reject_settings BEFORE UPDATE OF allow_squash_merge ON forge_repos
     BEGIN SELECT RAISE(ABORT, 'reject settings'); END`)
				require.NoError(err)
				require.ErrorContains(s.syncRepo(ctx, repo), "reject settings")
				_, err = database.WriteDB().ExecContext(ctx, "DROP TRIGGER reject_settings")
				require.NoError(err)
				if scenario == "settings repaired before pulls 404" {
					require.ErrorContains(s.syncRepo(ctx, repo), "404")
					require.Equal(int32(2), byID.Load())
					byName.Store(0)
					fullPass(s)
					assert.Zero(byName.Load())
					checkStored(repoID)
					return
				}
				s.recordRepoSync(repo, errors.New("connection reset"))
				fullPass(s)
				assert.Equal(int32(1), byName.Load())
				stored, err := database.GetRepoByIdentity(ctx, identity)
				require.NoError(err)
				require.NotNil(stored)
				assert.False(stored.AllowMergeCommit)
				fullPass(s)
				assert.Equal(int32(1), byName.Load())
				problems := s.Status().RepoErrors
				require.Len(problems, 1)
				assert.Equal("connection reset", problems[0].Error)
			}
		})
	}
}
