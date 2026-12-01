package archive_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/tokenauthtest"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitlab"
)

func TestArchiveStartRetriesRepositoryBlockedByOldGitLabServer(t *testing.T) {
	for _, upgraded := range []bool{true, false} {
		t.Run(fmt.Sprintf("upgraded=%t", upgraded), func(t *testing.T) {
			require := require.New(t)
			database := dbtest.Open(t)
			ref := platform.RepoRef{Platform: platform.KindGitLab, Host: "gitlab.example.com", Owner: "owner", Name: "repo", RepoPath: "owner/repo", Key: platform.RepositoryIDKey(42)}
			repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "gitlab", PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key})
			require.NoError(err)
			var supportsKeyset atomic.Bool
			var issueRequests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/issues"):
					issueRequests.Add(1)
					if !supportsKeyset.Load() {
						w.Header().Set("X-Next-Page", "2")
						w.Header().Set("Link", `<https://gitlab.example.com/api/v4/projects/42/issues?page=2>; rel="next"`)
					}
					page := 0
					switch r.URL.Query().Get("cursor") {
					case "page-2":
						page = 1
					case "page-3":
						page = 2
					}
					if supportsKeyset.Load() && page < 2 {
						w.Header().Set("Link", fmt.Sprintf(`<https://gitlab.example.com/api/v4/projects/42/issues?cursor=page-%d>; rel="next"`, page+2))
					}
					issues := make([]map[string]any, 100)
					for i := range issues {
						number := page*100 + i + 1
						issues[i] = map[string]any{"id": number, "iid": number, "title": "issue", "state": "closed", "created_at": "2025-01-01T00:00:00Z", "updated_at": "2025-01-02T00:00:00Z"}
					}
					_ = json.NewEncoder(w).Encode(issues)
				case strings.HasSuffix(r.URL.Path, "/merge_requests"):
					_, _ = w.Write([]byte(`[]`))
				case strings.Contains(r.URL.Path, "/issues/"):
					var number int
					_, _ = fmt.Sscanf(strings.Split(r.URL.Path, "/issues/")[1], "%d", &number)
					switch {
					case strings.HasSuffix(r.URL.Path, "/discussions"):
						_, _ = fmt.Fprintf(w, `[{"id":"discussion-%d","notes":[{"id":%d,"body":"comment","author":{"username":"user-a"},"created_at":"2025-01-02T00:00:00Z"}]}]`, number, number)
					case strings.HasSuffix(r.URL.Path, "/related_merge_requests"):
						_, _ = w.Write([]byte(`[]`))
					default:
						_, _ = fmt.Fprintf(w, `{"id":%d,"iid":%d,"title":"issue","state":"closed","created_at":"2025-01-01T00:00:00Z","updated_at":"2025-01-02T00:00:00Z"}`, number, number)
					}
				default:
					_, _ = w.Write([]byte(`{"id":42,"name":"repo","path":"repo","path_with_namespace":"owner/repo"}`))
				}
			}))
			t.Cleanup(server.Close)
			client, err := gitlab.NewClient(ref.Host, tokenauthtest.Source("token"), gitlab.WithBaseURLForTesting(server.URL+"/api/v4"), gitlab.WithTransport(http.DefaultTransport), gitlab.WithoutRetriesForTesting())
			require.NoError(err)
			registry, err := platform.NewRegistry(client)
			require.NoError(err)
			syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, []ghclient.RepoRef{{Platform: ref.Platform, PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key, RepoID: repoID}}, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)
			service, err := archive.NewService(database, registry, nil, syncer, nil, nil)
			require.NoError(err)
			_, err = service.EnsureConfigured(t.Context(), []platform.RepoRef{ref})
			require.NoError(err)
			_, err = service.Start(t.Context(), []platform.RepoRef{ref})
			require.NoError(err)
			require.Error(service.RunEligible(t.Context()))
			states, err := database.ListArchiveRepoStates(t.Context(), []int64{repoID})
			require.NoError(err)
			require.Equal(string(db.ArchiveErrorCodeRepoBlocked), *states[0].LastErrorCode)
			detail := *states[0].LastErrorDetail
			require.Contains(detail, "GitLab 18.3 or later")
			requests := issueRequests.Load()
			supportsKeyset.Store(upgraded)
			require.NoError(service.RunEligible(t.Context()))
			require.Equal(requests, issueRequests.Load())
			_, err = service.Pause(t.Context(), []platform.RepoRef{ref})
			require.NoError(err)
			_, err = service.Start(t.Context(), []platform.RepoRef{ref})
			require.NoError(err)
			if upgraded {
				for range 250 {
					require.NoError(service.RunEligible(t.Context()))
					states, err = database.ListArchiveRepoStates(t.Context(), []int64{repoID})
					require.NoError(err)
					var count int
					require.NoError(database.ReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM forge_issues WHERE repo_id = ?`, repoID).Scan(&count))
					if states[0].IssueInventory.Complete() && count == 300 {
						break
					}
				}
			} else {
				require.Error(service.RunEligible(t.Context()))
			}
			states, err = database.ListArchiveRepoStates(t.Context(), []int64{repoID})
			require.NoError(err)
			if upgraded {
				require.Nil(states[0].LastErrorCode)
				require.True(states[0].IssueInventory.Complete())
				var count int
				require.NoError(database.ReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM forge_archive_items WHERE repo_id = ? AND item_type = 'issue'`, repoID).Scan(&count))
				require.Equal(300, count)
				require.NoError(database.ReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM forge_issues WHERE repo_id = ?`, repoID).Scan(&count))
				require.Equal(300, count)
				require.NoError(database.ReadDB().QueryRowContext(t.Context(), `SELECT COUNT(DISTINCT i.id) FROM forge_issue_events e JOIN forge_issues i ON i.id = e.issue_id WHERE i.repo_id = ? AND e.event_type = 'issue_comment' AND e.body = 'comment'`, repoID).Scan(&count))
				require.Equal(300, count)
			} else {
				require.Equal(string(db.ArchiveErrorCodeRepoBlocked), *states[0].LastErrorCode)
				require.Equal(detail, *states[0].LastErrorDetail)
			}
		})
	}
}
