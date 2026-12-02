package archive

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/tokenauthtest"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitlab"
)

type renameTestSource struct {
	archiveTestSource
	refs []platform.RepoRef
}

func (s *renameTestSource) ConfiguredRepositories(context.Context) ([]platform.RepoRef, error) {
	return s.refs, nil
}

func TestArchiveGitLabRenameContinuesInventory(t *testing.T) {
	require := require.New(t)
	var cursors []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursors = append(cursors, r.URL.Query().Get("cursor"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "" {
			w.Header().Set("Link", `<https://gitlab.example.com/api/v4/projects/42/issues?pagination=keyset&cursor=next>; rel="next"`)
			_, _ = w.Write([]byte(`[{"id":101,"iid":1,"title":"issue","state":"closed","created_at":"2025-01-01T00:00:00Z","updated_at":"2025-01-02T00:00:00Z"}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"id":102,"iid":2,"title":"issue 2","state":"closed","created_at":"2025-01-02T00:00:00Z","updated_at":"2025-01-03T00:00:00Z"}]`))
	}))
	defer server.Close()
	client, err := gitlab.NewClient("gitlab.example.com", tokenauthtest.Source("token"), gitlab.WithBaseURLForTesting(server.URL+"/api/v4"), gitlab.WithoutRetriesForTesting(), gitlab.WithTransport(http.DefaultTransport))
	require.NoError(err)
	registry, err := platform.NewRegistry(client)
	require.NoError(err)
	database := dbtest.Open(t)
	ref := platform.RepoRef{Platform: platform.KindGitLab, Host: "gitlab.example.com", Owner: "group", Name: "project", RepoPath: "group/project", Key: platform.RepositoryIDKey(42)}
	repoID := archiveServiceSeedRepo(t, database, ref)
	source := &renameTestSource{refs: []platform.RepoRef{ref}}
	service, err := NewService(database, registry, nil, source, nil, fixedClock{value: archiveTestTime()})
	require.NoError(err)
	requireEnsureConfigured(t, service, source.refs)
	_, err = service.Start(t.Context(), source.refs)
	require.NoError(err)
	require.NoError(service.RunEligible(t.Context()))
	states, err := database.ListArchiveRepoStates(t.Context(), []int64{repoID})
	require.NoError(err)
	require.NotNil(states[0].IssueInventory.NextCursor)

	ref.Owner, ref.RepoPath = "new-group", "new-group/project"
	_, err = database.ObserveRepository(t.Context(), platformdb.DBRepoIdentity(ref))
	require.NoError(err)
	source.refs = []platform.RepoRef{ref}
	requireEnsureConfigured(t, service, source.refs)
	for range 10 {
		status, err := service.Status(t.Context(), source.refs)
		require.NoError(err)
		require.NotEqual(db.ArchiveStatusBlocked, status[0].Progress.Status)
		if status[0].Progress.Status == db.ArchiveStatusPartial {
			break
		}
		require.NoError(service.RunEligible(t.Context()))
	}
	status, err := service.Status(t.Context(), source.refs)
	require.NoError(err)
	require.Equal(db.ArchiveStatusPartial, status[0].Progress.Status)
	require.Equal([]string{"", "next"}, cursors)
	var count int
	require.NoError(database.ReadDB().QueryRowContext(t.Context(), `SELECT count(*) FROM forge_archive_items WHERE repo_id = ? AND item_number = 1`, repoID).Scan(&count))
	require.Equal(1, count)
	require.NoError(database.ReadDB().QueryRowContext(t.Context(), `SELECT count(*) FROM forge_archive_items WHERE repo_id = ? AND item_number = 2`, repoID).Scan(&count))
	require.Equal(1, count)
}
