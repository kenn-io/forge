package github

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
	platformgitlab "go.kenn.io/forge/platform/gitlab"
)

func TestArchiveFastClockGitHubPullRefresh(t *testing.T) {
	testArchiveFastClockPullRefresh(t, platform.KindGitHub)
}

func TestArchiveFastClockGitLabPullRefresh(t *testing.T) {
	testArchiveFastClockPullRefresh(t, platform.KindGitLab)
}

func testArchiveFastClockPullRefresh(t *testing.T, kind platform.Kind) {
	t.Helper()
	require := require.New(t)
	database := dbtest.Open(t)
	providerNow := time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)
	localNow := providerNow.Add(10 * time.Minute)
	updated := providerNow.Add(30 * time.Second)
	changed := false
	host := "github.com"
	if kind == platform.KindGitLab {
		host = "gitlab.example.com"
	}
	ref := platform.RepoRef{Platform: kind, Host: host, Owner: "example", Name: "project", RepoPath: "example/project", Key: platform.RepositoryIDKey(1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if kind == platform.KindGitHub {
			switch r.URL.Path {
			case "/api/graphql":
				var request struct {
					Query string `json:"query"`
				}
				if json.NewDecoder(r.Body).Decode(&request) != nil {
					http.Error(w, "bad query", 400)
					return
				}
				switch {
				case strings.Contains(request.Query, "reviewThreads"):
					fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"edges":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}}`)
				case strings.Contains(request.Query, "timelineItems"):
					fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}}`)
				default:
					fmt.Fprint(w, `{"data":{"repository":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`)
				}
			case "/api/v3/repos/example/project", "/api/v3/repositories/1":
				fmt.Fprint(w, `{"id":1,"name":"project","full_name":"example/project","owner":{"login":"example"}}`)
			case "/api/v3/repos/example/project/pulls":
				if changed {
					fmt.Fprintf(w, `[{"id":7,"node_id":"PR_7","number":7,"title":"pull","state":"closed","created_at":"2026-07-13T10:00:00Z","updated_at":%q}]`, updated.Format(time.RFC3339))
				} else {
					fmt.Fprint(w, `[]`)
				}
			case "/api/v3/repos/example/project/pulls/7":
				fmt.Fprintf(w, `{"id":7,"node_id":"PR_7","number":7,"title":"pull","state":"closed","created_at":"2026-07-13T10:00:00Z","updated_at":%q,"head":{"ref":"feature","sha":"head"},"base":{"ref":"main","sha":"base","repo":{"id":1,"full_name":"example/project"}}}`, updated.Format(time.RFC3339))
			case "/api/v3/repos/example/project/issues/7/comments":
				fmt.Fprintf(w, `[{"id":3,"node_id":"C_3","body":"pull comment","user":{"login":"author"},"created_at":%q,"updated_at":%q}]`, updated.Format(time.RFC3339), updated.Format(time.RFC3339))
			case "/api/v3/repos/example/project/commits/head/check-runs", "/api/v3/repos/example/project/pulls/7/reviews", "/api/v3/repos/example/project/pulls/7/commits", "/api/v3/repos/example/project/pulls/7/comments":
				fmt.Fprint(w, `[]`)
			default:
				http.NotFound(w, r)
			}
			return
		}
		switch r.URL.Path {
		case "/api/v4/projects/1":
			fmt.Fprint(w, `{"id":1,"name":"project","path":"project","path_with_namespace":"example/project","web_url":"https://gitlab.example.com/example/project","namespace":{"path":"example","full_path":"example"}}`)
		case "/api/v4/projects/1/issues":
			fmt.Fprint(w, `[]`)
		case "/api/v4/projects/1/merge_requests":
			since := r.URL.Query().Get("updated_after")
			parsed, _ := time.Parse(time.RFC3339Nano, since)
			if changed && (since == "" || updated.After(parsed)) {
				fmt.Fprintf(w, `[{"id":7,"iid":7,"project_id":1,"title":"pull","state":"closed","created_at":"2026-07-13T10:00:00Z","updated_at":%q}]`, updated.Format(time.RFC3339))
			} else {
				fmt.Fprint(w, `[]`)
			}
		case "/api/v4/projects/1/merge_requests/7":
			fmt.Fprintf(w, `{"id":7,"iid":7,"project_id":1,"title":"pull","state":"closed","source_branch":"feature","target_branch":"main","sha":"head","created_at":"2026-07-13T10:00:00Z","updated_at":%q}`, updated.Format(time.RFC3339))
		case "/api/v4/projects/1/merge_requests/7/discussions":
			fmt.Fprintf(w, `[{"id":"discussion-2","notes":[{"id":3,"body":"pull comment","system":false,"author":{"username":"author"},"created_at":%q,"updated_at":%q}]}]`, updated.Format(time.RFC3339), updated.Format(time.RFC3339))
		case "/api/v4/projects/1/pipelines", "/api/v4/projects/1/merge_requests/7/commits":
			fmt.Fprint(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	var provider platform.Provider
	if kind == platform.KindGitHub {
		provider = newArchiveTestGitHubProvider(t, server.URL)
	} else {
		var err error
		provider, err = platformgitlab.NewClient(host, testTokenSource("archive-token"), platformgitlab.WithBaseURLForTesting(server.URL+"/api/v4"), platformgitlab.WithTransport(http.DefaultTransport), platformgitlab.WithoutRetriesForTesting())
		require.NoError(err)
	}
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	syncer := NewSyncerWithRegistry(registry, database, nil, []RepoRef{{Platform: kind, PlatformHost: host, Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key}}, time.Hour, nil, nil)
	syncer.now = func() time.Time { return localNow }
	service, err := archive.NewService(database, registry, nil, syncer, nil, archiveLifecycleClock{now: func() time.Time { return localNow }})
	require.NoError(err)
	service.SetMaintenanceInterval(time.Minute)
	requireEnsureConfigured(t, service, []platform.RepoRef{ref})
	_, err = service.Start(t.Context(), []platform.RepoRef{ref})
	require.NoError(err)
	for range 2 {
		require.NoError(service.RunEligible(t.Context()))
	}
	states, err := database.ListArchiveRepoStates(t.Context(), nil)
	require.NoError(err)
	require.Len(states, 1)
	repoID := states[0].RepoID
	old := providerNow.Add(-time.Hour)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 7, PlatformExternalID: "PR_7", Number: 7, Title: "pull", State: db.MergeRequestStateOpen, CreatedAt: old, UpdatedAt: old, LastActivityAt: old})
	require.NoError(err)
	_, err = database.WriteDB().ExecContext(t.Context(), `INSERT INTO forge_archive_items (repo_id,item_type,item_number,provider_item_id,provider_created_at,provider_updated_at,lifecycle_state) VALUES (?, 'merge_request', 7, 'PR_7', ?, ?, 'active'); INSERT INTO forge_archive_dataset_progress (repo_id,item_type,item_number,dataset,status,updated_at) VALUES (?, 'merge_request', 7, 'lookup', 'complete', ?)`, repoID, old, old, repoID, old)
	require.NoError(err)
	require.NoError(service.RunEligible(t.Context()))
	changed = true
	localNow = localNow.Add(time.Minute)
	require.NoError(service.RunEligible(t.Context()))
	require.NoError(service.RunEligible(t.Context()))
	pull, err := database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(pull)
	assert.Equal(t, db.MergeRequestStateClosed, pull.State)
	events, err := database.ListMREvents(t.Context(), pull.ID)
	require.NoError(err)
	require.NotEmpty(events)
	assert.Equal(t, "pull comment", events[0].Body)
}
