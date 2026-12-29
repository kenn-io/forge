package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

type renameArchiveSource struct{ ref platform.RepoRef }

func (s *renameArchiveSource) ConfiguredRepositories(context.Context) ([]platform.RepoRef, error) {
	return []platform.RepoRef{s.ref}, nil
}

func (*renameArchiveSource) ArchiveItemSyncCost(platform.Kind, db.ArchiveItemType) int { return 1 }
func (*renameArchiveSource) SyncArchiveItem(context.Context, platform.RepoRef, db.ArchiveItemType, int) (archive.ItemSyncResult, error) {
	return archive.ItemSyncResult{ProviderAttempted: true}, nil
}

func TestArchiveGitHubRenameContinuesPullInventory(t *testing.T) {
	require := require.New(t)
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/graphql" {
			_, _ = w.Write([]byte(`{"data":{"repository":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`))
			return
		}
		requests = append(requests, r.URL.Path+"?page="+r.URL.Query().Get("page"))
		if r.URL.Path == "/api/v3/repos/example/project/pulls" && r.URL.Query().Get("page") == "1" {
			w.Header().Set("Link", `<https://api.github.com/repos/example/project/pulls?page=2>; rel="next"`)
			assert.NoError(t, json.NewEncoder(w).Encode([]*gh.PullRequest{buildOpenPR(1, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))}))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()
	provider := newArchiveTestGitHubProvider(t, server.URL)
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	database := dbtest.Open(t)
	ref := platform.RepoRef{Platform: platform.KindGitHub, Host: "github.com", Owner: "example", Name: "project", RepoPath: "example/project", Key: platform.RepositoryIDKey(42)}
	repoID, err := reposeed.Seed(t.Context(), database, platformdb.DBRepoIdentity(ref))
	require.NoError(err)
	source := &renameArchiveSource{ref: ref}
	service, err := archive.NewService(database, registry, nil, source, nil, archiveLifecycleClock{now: func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }})
	require.NoError(err)
	requireEnsureConfigured(t, service, []platform.RepoRef{ref})
	_, err = service.Start(t.Context(), []platform.RepoRef{ref})
	require.NoError(err)
	for range 4 {
		require.NoError(service.RunEligible(t.Context()))
		states, err := database.ListArchiveRepoStates(t.Context(), []int64{repoID})
		require.NoError(err)
		if states[0].MergeRequestInventory.NextCursor != nil {
			break
		}
	}
	states, err := database.ListArchiveRepoStates(t.Context(), []int64{repoID})
	require.NoError(err)
	require.NotNil(states[0].MergeRequestInventory.NextCursor)
	ref.Owner, ref.Name, ref.RepoPath = "new-owner", "renamed", "new-owner/renamed"
	_, err = database.ObserveRepository(t.Context(), platformdb.DBRepoIdentity(ref))
	require.NoError(err)
	source.ref = ref
	requireEnsureConfigured(t, service, []platform.RepoRef{ref})
	for range 10 {
		require.NoError(service.RunEligible(t.Context()))
		states, err = database.ListArchiveRepoStates(t.Context(), []int64{repoID})
		require.NoError(err)
		require.False(states[0].MergeRequestInventory.Blocked())
		status, err := service.Status(t.Context(), []platform.RepoRef{ref})
		require.NoError(err)
		require.NotEqual(db.ArchiveStatusBlocked, status[0].Progress.Status)
		if status[0].Progress.Status == db.ArchiveStatusCurrent {
			break
		}
	}
	require.True(states[0].MergeRequestInventory.Complete())
	status, err := service.Status(t.Context(), []platform.RepoRef{ref})
	require.NoError(err)
	require.Equal(db.ArchiveStatusCurrent, status[0].Progress.Status)
	require.Equal([]string{"/api/v3/repos/example/project/pulls?page=1", "/api/v3/repos/new-owner/renamed/pulls?page=2"}, requests)
	var count int
	require.NoError(database.ReadDB().QueryRowContext(t.Context(), `SELECT count(*) FROM forge_archive_items WHERE repo_id = ? AND item_number = 1`, repoID).Scan(&count))
	require.Equal(1, count)
}
