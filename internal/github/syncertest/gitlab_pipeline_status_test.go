package syncertest

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	platformgitlab "go.kenn.io/forge/platform/gitlab"
)

// The merge request's own pipeline failed, and a newer tag pipeline passed on
// the same commit. The CI refresh is the read a deferred merge acts on.
func TestGitLabTagPipelineDoesNotReplaceFailedMergeRequestPipeline(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	responses := map[string]string{
		"/api/v4/projects/42": `{
			"id": 42, "path": "project-a", "path_with_namespace": "example/project-a",
			"web_url": "https://gitlab.example.com/example/project-a", "default_branch": "main"
		}`,
		"/api/v4/projects/42/merge_requests/7": `{
			"id": 7001, "iid": 7, "project_id": 42, "source_project_id": 42,
			"title": "Change", "state": "opened", "sha": "head",
			"source_branch": "feature", "target_branch": "main",
			"created_at": "2026-05-01T09:00:00Z", "updated_at": "2026-05-01T10:00:00Z",
			"head_pipeline": {
				"id": 101, "project_id": 42, "sha": "head", "status": "failed",
				"ref": "refs/merge-requests/7/head", "source": "merge_request_event"
			}
		}`,
		"/api/v4/projects/42/merge_requests/7/approvals":   `{}`,
		"/api/v4/projects/42/merge_requests/7/discussions": `[]`,
		"/api/v4/projects/42/merge_requests/7/commits":     `[]`,
		"/api/v4/projects/42/pipelines": `[
			{"id": 102, "project_id": 42, "sha": "head", "status": "success", "ref": "v1.0", "source": "push"}
		]`,
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := responses[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, err := w.Write([]byte(body))
		assert.NoError(err)
	}))
	t.Cleanup(api.Close)

	client, err := platformgitlab.NewClient(
		"gitlab.example.com", staticGiteaLikeToken{kind: platform.KindGitLab, host: "gitlab.example.com"},
		platformgitlab.WithTransport(http.DefaultTransport),
		platformgitlab.WithBaseURLForTesting(api.URL+"/api/v4"),
		platformgitlab.WithoutRetriesForTesting(),
	)
	require.NoError(err)
	registry, err := platform.NewRegistry(client)
	require.NoError(err)
	repo := ghclient.RepoRef{
		Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com",
		Owner: "example", Name: "project-a", RepoPath: "example/project-a",
		Key: platform.RepositoryIDKey(42),
	}
	d := openTestDB(t)
	repoID, err := reposeed.Seed(ctx, d, platformdb.DBRepoIdentity(platform.RepoRef{
		Platform: repo.Platform, Host: repo.PlatformHost, Owner: repo.Owner, Name: repo.Name, RepoPath: repo.RepoPath, Key: repo.Key,
	}))
	require.NoError(err)
	syncer := ghclient.NewSyncerWithRegistry(registry, d, nil, []ghclient.RepoRef{repo}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)

	require.NoError(syncer.SyncMROnProvider(ctx, platform.KindGitLab, "gitlab.example.com", "example", "project-a", 7))
	mr, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.NotNil(mr)
	assert.Equal("failure", mr.CIStatus, "detail sync")

	warnings, err := syncer.RefreshMRCIStatusOnProvider(ctx, repo, repoID, 7, "head")
	require.NoError(err)
	require.Empty(warnings)
	mr, err = d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.NotNil(mr)
	assert.Equal("failure", mr.CIStatus, "CI refresh")
}
