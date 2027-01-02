package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

func TestAPIGetPullIncludesDeletedCommentTimelineEvent(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, database := setupTestServer(t)
	mrID := seedPRWithHeadSHA(t, database, "acme", "widget", 1, "deadbeef")
	createdAt := time.Date(2024, 6, 1, 12, 18, 0, 0, time.UTC)
	require.NoError(database.UpsertMREvents(t.Context(), []db.MREvent{{
		MergeRequestID: mrID,
		EventType:      "comment_deleted",
		Author:         "maintainer",
		Summary:        "deleted a comment from reviewer",
		MetadataJSON:   `{"deleted_comment_author":"reviewer"}`,
		CreatedAt:      createdAt,
		DedupeKey:      "timeline-CDE_1",
	}}))
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.GetPullWithResponse(t.Context(), &generated.GetPullRequestOptions{PathParams: &generated.GetPullPath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(1)}})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NotNil(resp.JSON200)
	require.NotNil(resp.JSON200.Events)
	require.Len(resp.JSON200.Events, 1)
	event := resp.JSON200.Events[0]
	assert.Equal("comment_deleted", event.EventType)
	assert.Equal("maintainer", event.Author)
	assert.Equal("deleted a comment from reviewer", event.Summary)
	assert.JSONEq(`{"deleted_comment_author":"reviewer"}`, event.MetadataJSON)
	assert.Equal(createdAt, event.CreatedAt)
}

func TestAPIGetPullNotFound(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, _ := setupTestServer(t)
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.GetPullWithResponse(t.Context(), &generated.GetPullRequestOptions{PathParams: &generated.GetPullPath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(999)}})
	require.Error(t, err)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	require.NotNil(t, resp.Error)
}

func TestAPIListRepos(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	client := setupTestClient(t, srv)

	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	now := time.Now().UTC()
	for number, state := range map[int]db.MergeRequestState{1: db.MergeRequestStateOpen, 2: db.MergeRequestStateOpen, 3: db.MergeRequestStateClosed} {
		_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
			RepoID: repoID, PlatformID: int64(number), Number: number, Title: "Synthetic", State: state,
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		})
		require.NoError(err)
	}

	resp, err := client.HTTP.ListReposWithResponse(t.Context())
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NotNil(resp.JSON200)
	require.Len(*resp.JSON200, 1)
	require.Equal("acme", (*resp.JSON200)[0].Owner)
	require.Equal("widget", (*resp.JSON200)[0].Name)
	require.Equal(int64(2), (*resp.JSON200)[0].OpenPRCount)
}

func TestAPIListReposReportsPrivacyOnlyWhenKnown(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, database := setupTestServer(t)
	client := setupTestClient(t, srv)
	ctx := t.Context()

	secretID, err := reposeed.Seed(ctx, database, verifiedGitHubRepoIdentity("github.com", "acme", "secret"))
	require.NoError(err)
	_, err = reposeed.Seed(ctx, database, verifiedGitHubRepoIdentity("github.com", "acme", "unknown"))
	require.NoError(err)
	require.NoError(database.UpdateRepoProviderObservation(ctx, secretID, db.RepoProviderMetadata{Private: new(true)}, nil, nil))

	resp, err := client.HTTP.ListReposWithResponse(ctx)
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NotNil(resp.JSON200)
	require.Len(*resp.JSON200, 2)
	byName := map[string]*bool{}
	for _, repo := range *resp.JSON200 {
		byName[repo.Name] = repo.Private
	}
	assert.Equal(new(true), byName["secret"])
	assert.Nil(byName["unknown"])
}

func TestAPIListReposDoesNotWaitForWriteCredentials(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := dbtest.Open(t)
	identities := []db.RepoIdentity{
		{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(101), Owner: "acme", Name: "widget", RepoPath: "acme/widget"},
		{Platform: "gitlab", PlatformHost: "gitlab.example.com", Key: platform.RepositoryIDKey(202), Owner: "group/subgroup", Name: "widget", RepoPath: "group/subgroup/widget"},
		{Platform: "forgejo", PlatformHost: "forge.example.com", Key: platform.RepositoryIDKey(303), Owner: "acme", Name: "widget", RepoPath: "acme/widget"},
		{Platform: "gitea", PlatformHost: "forge.example.com", Key: platform.RepositoryIDKey(404), Owner: "acme", Name: "widget", RepoPath: "acme/widget"},
		{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(505), Owner: "acme", Name: "hidden", RepoPath: "acme/hidden"},
	}
	tracked := make([]ghclient.RepoRef, 0, len(identities))
	cfg := &config.Config{}
	for _, identity := range identities {
		id, err := reposeed.Seed(t.Context(), database, identity)
		require.NoError(err)
		if identity.Name == "hidden" {
			require.NoError(database.SetRepoHiddenFromUI(t.Context(), id, true))
		}
		tracked = append(tracked, ghclient.RepoRef{
			Platform: platform.Kind(identity.Platform), PlatformHost: identity.PlatformHost,
			Owner: identity.Owner, Name: identity.Name, RepoPath: identity.RepoPath,
		})
		configured := config.Repo{
			Platform: identity.Platform, PlatformHost: identity.PlatformHost,
			Owner: identity.Owner, Name: identity.Name,
		}
		configured.SetRepositoryKey(identity.Key)
		cfg.Repos = append(cfg.Repos, configured)
	}
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "untracked"))
	require.NoError(err)
	syncer := ghclient.NewSyncer(nil, database, nil, tracked, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	credentialStarted := make(chan struct{}, 1)
	credentialRelease := make(chan struct{})
	releaseCredential := sync.OnceFunc(func() { close(credentialRelease) })
	defer releaseCredential()
	sources := tokenauth.NewSourceSet(tokenauth.Options{
		GitHubCLI: func(ctx context.Context, _ string) (string, error) {
			credentialStarted <- struct{}{}
			select {
			case <-credentialRelease:
				return "", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		},
	})
	sources.Upsert(tokenauth.Descriptor{
		Key: tokenauth.Key{Platform: "github", Host: "github.com"},
		Candidates: []tokenauth.Candidate{
			{Kind: tokenauth.SourceKindGitHubApp, Host: "github.com", FilePath: "/unused/app.pem", AppID: 7, InstallationID: 11},
			{Kind: tokenauth.SourceKindGitHubCLI, Host: "github.com"},
		},
	})
	srv := servertest.New(t, database, syncer, nil, "/", cfg, server.ServerOptions{
		TokenSources: sources,
		HostCheck: authapi.HostCheckOptions{
			Bind:    config.HostKey{Host: "127.0.0.1", Port: "8091"},
			Allowed: []config.HostKey{{Host: "forge.test"}},
		},
	})
	client := setupTestClient(t, srv)
	completed := make(chan struct{})
	var response *generated.ListReposResp
	var responseErr error
	go func() {
		response, responseErr = client.HTTP.ListReposWithResponse(t.Context())
		close(completed)
	}()
	select {
	case <-credentialStarted:
		releaseCredential()
		<-completed
		require.FailNow("repository catalog waited for a write credential")
	case <-completed:
	case <-t.Context().Done():
		require.FailNow("repository catalog did not complete")
	}
	require.NoError(responseErr)
	require.Equal(http.StatusOK, response.StatusCode)
	require.NotNil(response.JSON200)
	var got []string
	for _, repo := range *response.JSON200 {
		got = append(got, repo.Platform+"|"+repo.PlatformHost+"|"+strconv.FormatInt(repo.PlatformRepoID, 10)+"|"+repo.Owner+"/"+repo.Name)
	}
	require.ElementsMatch([]string{
		"github|github.com|101|acme/widget",
		"gitlab|gitlab.example.com|202|group/subgroup/widget",
		"forgejo|forge.example.com|303|acme/widget",
		"gitea|forge.example.com|404|acme/widget",
	}, got)
}

func TestAPISetStarred(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	seedPR(t, database, "acme", "widget", 1)
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.SetStarredWithResponse(t.Context(), &generated.SetStarredRequestOptions{Body: &generated.SetStarredBody{
		ItemType:     "pr",
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		Number:       1,
	}})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)

	starred, err := database.IsStarred(t.Context(), "pr", 1, 1)
	require.NoError(err)
	require.True(starred)
}

func TestAPIUnsetStarred(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	seedPR(t, database, "acme", "widget", 1)
	require.NoError(database.SetStarred(t.Context(), "pr", 1, 1))
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.UnsetStarredWithResponse(t.Context(), &generated.UnsetStarredRequestOptions{Query: &generated.UnsetStarredQuery{
		ItemType:     "pr",
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		Number:       1,
	}})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)

	starred, err := database.IsStarred(t.Context(), "pr", 1, 1)
	require.NoError(err)
	require.False(starred)
}

func TestAPISetStarredRejectsInvalidItemType(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, _ := setupTestServer(t)
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.SetStarredWithResponse(t.Context(), &generated.SetStarredRequestOptions{Body: &generated.SetStarredBody{
		ItemType:     "repo",
		Provider:     "github",
		PlatformHost: "github.com",
		Owner:        "acme",
		Name:         "widget",
		Number:       1,
	}})
	require.Error(err)
	require.NotNil(resp)
	require.Equal(http.StatusBadRequest, resp.StatusCode)
	require.NotNil(resp.Error)
	require.NotNil(resp.Error.Detail)
	require.Contains(*resp.Error.Detail, "item_type must be 'pr' or 'issue'")
}

func TestOpenAPIEndpointReflectsHumaContract(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, _ := setupTestServer(t)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/openapi.json", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	require.Equal(http.StatusOK, rr.Code, rr.Body.String())

	body := rr.Body.String()
	require.Contains(body, `"/activity"`)
	require.Contains(body, `"name":"since"`)
	require.Contains(body, `"capped"`)
	require.Contains(body, `"item_activity_capped"`)
	require.Contains(body, `"name":"projection"`)
	require.Contains(body, `"name":"before"`)
	require.Contains(body, `"name":"at_or_before"`)
	require.Contains(body, `"event_cursor"`)
	require.Contains(body, `"/activity/thread-events"`)
}

func TestAPIClosePRRejectsMerged(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	seedPR(t, database, "acme", "widget", 1)
	ctx := t.Context()

	repo, err := database.GetRepoByIdentity(ctx, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	now := time.Now()
	require.NoError(database.UpdateMRState(ctx, repo.ID, 1, "merged", &now, &now))

	client := setupTestClient(t, srv)
	resp, err := client.HTTP.SetPrGithubStateWithResponse(ctx, &generated.SetPrGithubStateRequestOptions{PathParams: &generated.SetPrGithubStatePath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(1)}, Body: &generated.SetPrGithubStateBody{State: "open"}})
	require.Error(err)
	require.NotNil(resp)
	require.Equal(http.StatusConflict, resp.StatusCode)
}

func TestAPIClosePRInvalidState(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, database := setupTestServer(t)
	seedPR(t, database, "acme", "widget", 1)
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.SetPrGithubStateWithResponse(t.Context(), &generated.SetPrGithubStateRequestOptions{PathParams: &generated.SetPrGithubStatePath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(1)}, Body: &generated.SetPrGithubStateBody{State: "nonsense"}})
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestAPIListItemsHonorsLimitAndNumbers(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, database := setupTestServer(t)
	ctx := t.Context()

	seedPR(t, database, "acme", "widget", 12)
	seedPR(t, database, "acme", "widget", 278)
	seedIssue(t, database, "acme", "widget", 12, "open")
	seedIssue(t, database, "acme", "widget", 278, "open")

	client := setupTestClient(t, srv)
	limit := int64(1)

	pullsResp, err := client.HTTP.ListPullsWithResponse(ctx, &generated.ListPullsRequestOptions{Query: &generated.ListPullsQuery{Limit: &limit}})
	require.NoError(err)
	require.Equal(http.StatusOK, pullsResp.StatusCode)
	require.NotNil(pullsResp.JSON200)
	require.Len(*pullsResp.JSON200, 1)
	assert.EqualValues(278, (*pullsResp.JSON200)[0].Number)

	offset := int64(1)
	secondPullResp, err := client.HTTP.ListPullsWithResponse(ctx, &generated.ListPullsRequestOptions{Query: &generated.ListPullsQuery{Limit: &limit, Offset: &offset}})
	require.NoError(err)
	require.Equal(http.StatusOK, secondPullResp.StatusCode)
	require.NotNil(secondPullResp.JSON200)
	require.Len(*secondPullResp.JSON200, 1)
	assert.EqualValues(12, (*secondPullResp.JSON200)[0].Number)

	issuesResp, err := client.HTTP.ListIssuesWithResponse(ctx, &generated.ListIssuesRequestOptions{Query: &generated.ListIssuesQuery{Limit: &limit}})
	require.NoError(err)
	require.Equal(http.StatusOK, issuesResp.StatusCode)
	require.NotNil(issuesResp.JSON200)
	require.Len(*issuesResp.JSON200, 1)
	assert.EqualValues(278, (*issuesResp.JSON200)[0].Number)

	secondIssueResp, err := client.HTTP.ListIssuesWithResponse(ctx, &generated.ListIssuesRequestOptions{Query: &generated.ListIssuesQuery{Limit: &limit, Offset: &offset}})
	require.NoError(err)
	require.Equal(http.StatusOK, secondIssueResp.StatusCode)
	require.NotNil(secondIssueResp.JSON200)
	require.Len(*secondIssueResp.JSON200, 1)
	assert.EqualValues(12, (*secondIssueResp.JSON200)[0].Number)

	for _, path := range []string{"/api/v1/pulls", "/api/v1/issues"} {
		t.Run(path, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path+"?numbers=12,999&state=all", nil)
			srv.ServeHTTP(rr, req)
			require.Equal(http.StatusOK, rr.Code, rr.Body.String())
			var rows []struct {
				Number int `json:"number"`
			}
			require.NoError(json.Unmarshal(rr.Body.Bytes(), &rows))
			require.Len(rows, 1)
			assert.Equal(12, rows[0].Number)
		})
	}
}

func TestAPIListIssuesIncludesLabels(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	seedIssueWithLabels(t, database, "acme", "widget", 5, "open", []db.Label{{
		Name:      "triage",
		Color:     "fbca04",
		IsDefault: false,
	}})
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.ListIssuesWithResponse(t.Context(), &generated.ListIssuesRequestOptions{})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NotNil(resp.JSON200)
	require.Len(*resp.JSON200, 1)
	require.NotNil((*resp.JSON200)[0].Labels)
	require.Equal([]generated.Label{{
		Name:      "triage",
		Color:     "fbca04",
		IsDefault: false,
	}}, (*resp.JSON200)[0].Labels)
}

func TestAPIGetIssueAcceptsMixedCaseRepoPath(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	seedIssue(t, database, "acme", "widget", 5, "open")
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.GetIssueWithResponse(t.Context(), &generated.GetIssueRequestOptions{PathParams: &generated.GetIssuePath{Provider: "gh", Owner: "Acme", Name: "Widget", Number: int64(5)}})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NotNil(resp.JSON200)
	require.Equal("acme", resp.JSON200.RepoOwner)
	require.Equal("widget", resp.JSON200.RepoName)
}

func TestAPIListIssuesAcceptsMixedCaseProviderQualifiedRepoFilter(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	seedIssue(t, database, "acme", "widget", 5, "open")
	client := setupTestClient(t, srv)

	repo := "github|github.com/Acme/Widget"
	resp, err := client.HTTP.ListIssuesWithResponse(t.Context(), &generated.ListIssuesRequestOptions{Query: &generated.ListIssuesQuery{Repo: &repo}})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NotNil(resp.JSON200)
	require.Len(*resp.JSON200, 1)
	require.Equal("acme", (*resp.JSON200)[0].RepoOwner)
	require.Equal("widget", (*resp.JSON200)[0].RepoName)
}

func TestResolveItem_UntrackedRepo(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, _ := setupTestServer(t)
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.ResolveRepoItemWithResponse(t.Context(), &generated.ResolveRepoItemRequestOptions{PathParams: &generated.ResolveRepoItemPath{Provider: "gh", Owner: "unknown", Name: "repo", Number: int64(1)}})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NotNil(resp.JSON200)
	require.False(resp.JSON200.RepoTracked)
	require.EqualValues(1, resp.JSON200.Number)
	require.Empty(resp.JSON200.ItemType)
}

func TestAPIGetMRImportMetadata(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	ctx := t.Context()

	repoID, err := reposeed.Seed(ctx, database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	now := time.Now().UTC().Truncate(time.Second)
	pr := &db.MergeRequest{
		RepoID:           repoID,
		PlatformID:       42000,
		Number:           42,
		URL:              "https://github.com/acme/widget/pull/42",
		Title:            "Add feature X",
		Author:           "octocat",
		State:            "open",
		IsDraft:          true,
		Body:             "body",
		HeadBranch:       "feature-x",
		BaseBranch:       "main",
		PlatformHeadSHA:  "abc123def456",
		HeadRepoCloneURL: "https://github.com/fork/widget.git",
		CreatedAt:        now,
		UpdatedAt:        now,
		LastActivityAt:   now,
	}
	_, err = database.UpsertMergeRequest(ctx, pr)
	require.NoError(err)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/api/v1/pulls/gh/acme/widget/42/import-metadata", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	require.Equal(http.StatusOK, rr.Code)
	body := rr.Body.String()
	require.Contains(body, `"number":42`)
	require.Contains(body, `"head_branch":"feature-x"`)
	require.Contains(body, `"platform_head_sha":"abc123def456"`)
	require.Contains(body, `"head_repo_clone_url":"https://github.com/fork/widget.git"`)
	require.Contains(body, `"state":"open"`)
	require.Contains(body, `"is_draft":true`)
	require.Contains(body, `"title":"Add feature X"`)
}

func TestAPIGetMRImportMetadataNotFound(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, _ := setupTestServer(t)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/api/v1/pulls/gh/acme/widget/999/import-metadata", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	require.Equal(t, http.StatusNotFound, rr.Code)
}

func TestOpenAPIDocumentsCustomStatusCodes(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, _ := setupTestServer(t)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/openapi.json", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	require.Equal(http.StatusOK, rr.Code, rr.Body.String())

	var document struct {
		Paths map[string]struct {
			Post struct {
				Responses map[string]struct {
					Content map[string]struct {
						Schema struct {
							Ref string `json:"$ref"`
						} `json:"schema"`
					} `json:"content"`
				} `json:"responses"`
			} `json:"post"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]struct{} `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &document))
	ref := document.Paths["/sync"].Post.Responses["202"].Content["application/json"].Schema.Ref
	require.NotEmpty(ref)
	_, ok := document.Components.Schemas[strings.TrimPrefix(ref, "#/components/schemas/")]
	require.True(ok)
	spec := rr.Body.String()
	require.Contains(spec, `"/sync":{"post":{"operationId":"trigger-sync"`)
	require.Contains(spec, `"/starred":{"delete":{"operationId":"unset-starred"`)
	require.Contains(spec, `"/pulls/{provider}/{owner}/{name}/{number}/comments":{"post":{"operationId":"post-pr-comment"`)
	require.Contains(spec, `"trigger-sync","parameters"`)
	require.Contains(spec, `"name":"priority_repo"`)
	require.Contains(spec, `"responses":{"202":{"description":"Accepted"}`)
	require.Contains(spec, `"set-starred","requestBody"`)
	require.Contains(spec, `"responses":{"200":{"description":"OK"}`)
	require.True(
		strings.Contains(spec, `"operationId":"post-pr-comment","parameters"`) ||
			strings.Contains(spec, `"operationId":"post-pr-comment","requestBody"`),
		"expected post-pr-comment operation to be present",
	)
	require.Contains(spec, `"responses":{"201":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/MergeRequestEventResponse"}}},"description":"Created"}`)
	require.Contains(spec, `"operationId":"post-issue-comment"`)
	require.Contains(spec, `"responses":{"201":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/IssueEvent"}}},"description":"Created"}`)
	for _, operationID := range []string{
		"get-version",
		"get-settings",
		"update-settings",
		"add-repo",
		"refresh-repo",
		"delete-repo",
		"stream-events",
		"get-roborev-status",
	} {
		require.Contains(spec, `"operationId":"`+operationID+`"`)
	}
}

func TestProviderIssueRouteGeneratedClientEscapesGitLabRepoPath(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, database := setupTestServer(t)
	client := setupTestClient(t, srv)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	provider := "gitlab"
	host := "gitlab.example.test:8443"
	repoPath := "Team One/Sub Team/project+#1"
	number := int64(7)
	repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform:     provider,
		PlatformHost: host,
		Key:          platform.RepositoryIDKey(7000),
		Owner:        "Team One/Sub Team",
		Name:         "project+#1",
		RepoPath:     repoPath,
	})
	require.NoError(err)
	_, err = database.UpsertIssue(ctx, &db.Issue{
		RepoID:         repoID,
		PlatformID:     7000,
		Number:         int(number),
		URL:            "https://gitlab.example.test/Team%20One/Sub%20Team/project%2B%231/-/issues/7",
		Title:          "Special chars issue",
		Author:         "testuser",
		State:          "open",
		CreatedAt:      now,
		UpdatedAt:      now,
		LastActivityAt: now,
	})
	require.NoError(err)

	resp, err := client.HTTP.GetIssueOnHostWithResponse(ctx, &generated.GetIssueOnHostRequestOptions{PathParams: &generated.GetIssueOnHostPath{PlatformHost: host, Provider: provider, Owner: "Team One/Sub Team", Name: "project+#1", Number: number}})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON200)

	assert.Equal(provider, resp.JSON200.Repo.Provider)
	assert.Equal(host, resp.JSON200.Repo.PlatformHost)
	assert.Equal(repoPath, resp.JSON200.Repo.RepoPath)
	assert.Equal("Team One/Sub Team", resp.JSON200.Repo.Owner)
	assert.Equal("project+#1", resp.JSON200.Repo.Name)
	assert.Equal(number, resp.JSON200.Issue.Number)
}

func TestProviderIssueRouteHandlesNestedGitLabRepoPathOverHTTP(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, database := setupTestServer(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform:     "gitlab",
		PlatformHost: "git.example.com",
		Key:          platform.RepositoryIDKey(7007),
		Owner:        "group/subgroup",
		Name:         "project",
		RepoPath:     "group/subgroup/project",
	})
	require.NoError(err)
	_, err = database.UpsertIssue(ctx, &db.Issue{
		RepoID:         repoID,
		PlatformID:     7007,
		Number:         7,
		URL:            "https://git.example.com/group/subgroup/project/-/issues/7",
		Title:          "Nested GitLab issue",
		Author:         "testuser",
		State:          "open",
		CreatedAt:      now,
		UpdatedAt:      now,
		LastActivityAt: now,
	})
	require.NoError(err)

	req := httptest.NewRequestWithContext(t.Context(),
		http.MethodGet,
		"/api/v1/host/git.example.com/issues/gitlab/group%2Fsubgroup/project/7",
		nil,
	)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())

	var body struct {
		Issue struct {
			Number int64  `json:"number"`
			Title  string `json:"title"`
		} `json:"issue"`
		Repo struct {
			Provider     string `json:"provider"`
			PlatformHost string `json:"platform_host"`
			Owner        string `json:"owner"`
			Name         string `json:"name"`
			RepoPath     string `json:"repo_path"`
		} `json:"repo"`
	}
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal(int64(7), body.Issue.Number)
	assert.Equal("Nested GitLab issue", body.Issue.Title)
	assert.Equal("gitlab", body.Repo.Provider)
	assert.Equal("git.example.com", body.Repo.PlatformHost)
	assert.Equal("group/subgroup", body.Repo.Owner)
	assert.Equal("project", body.Repo.Name)
	assert.Equal("group/subgroup/project", body.Repo.RepoPath)
}

func TestMRListEmptyLinksWhenNone(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	seedPR(t, database, "acme", "widget", 1)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/pulls", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	require.Equal(http.StatusOK, rr.Code)
	body := rr.Body.String()

	require.Contains(body, `"worktree_links":[]`)
}

func TestAPIGetFiles503WhenCloneManagerNil(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)

	srv, database := setupTestServer(t)
	seedPR(t, database, "acme", "widget", 1)
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.GetPullFilesWithResponse(t.Context(), &generated.GetPullFilesRequestOptions{PathParams: &generated.GetPullFilesPath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(1)}})
	require.Error(err)
	require.NotNil(resp)
	require.Equal(http.StatusServiceUnavailable, resp.StatusCode)
}

func TestAPIGetPullDetailRecordsHotView(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	ctx := t.Context()

	srv, database := setupTestServer(t)
	viewedID := seedPR(t, database, "acme", "widget", 1)
	laterID := seedPR(t, database, "acme", "widget", 2)
	seedPR(t, database, "acme", "widget", 3)
	client := setupTestClient(t, srv)
	getPull := func(number int64, editors ...runtime.RequestEditorFn) {
		t.Helper()
		resp, err := client.HTTP.GetPullWithResponse(ctx, &generated.GetPullRequestOptions{PathParams: &generated.GetPullPath{Provider: "gh", Owner: "acme", Name: "widget", Number: number}}, editors...)
		require.NoError(err)
		require.Equal(http.StatusOK, resp.StatusCode)
	}
	hotIDsEventually := func(want []int64, msg string) {
		t.Helper()
		require.EventuallyWithT(func(c *assert.CollectT) {
			hotIDs, err := database.ListHotMergeRequestIDs(ctx, 10)
			require.NoError(err)
			assert.Equal(c, want, hotIDs)
		}, 5*time.Second, 10*time.Millisecond, msg)
	}

	// A detail read must not wait for the SQLite writer, which can queue
	// behind slow sync commits; the view is recorded once the writer frees.
	writer, err := database.WriteDB().BeginTx(ctx, nil)
	require.NoError(err)
	getCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := client.HTTP.GetPullWithResponse(getCtx, &generated.GetPullRequestOptions{PathParams: &generated.GetPullPath{Provider: "gh", Owner: "acme", Name: "widget", Number: 1}})
	require.NoError(err, "detail read blocked on the held writer")
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NoError(writer.Rollback())
	hotIDsEventually([]int64{viewedID}, "the view is recorded after the writer frees")

	repo, err := database.GetRepoByIdentity(ctx, db.GitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	require.NotNil(repo)
	closedAt := time.Now().UTC()
	require.NoError(database.UpdateMRState(ctx, repo.ID, 1, string(db.MergeRequestStateClosed), nil, &closedAt))
	getPull(1)
	getPull(3, func(_ context.Context, req *http.Request) error {
		req.Header.Set("Cache-Control", "only-if-cached")
		return nil
	})
	getPull(2)
	hotIDsEventually([]int64{laterID}, "a terminal PR or a search preview must not join the hot set")
}

func TestAPIGetPullDetailIncludesDiffSummaryRevisionFields(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)

	srv, database := setupTestServer(t)
	ctx := t.Context()
	repoID, err := reposeed.Seed(ctx, database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	now := time.Now().UTC().Truncate(time.Second)
	_, err = database.UpsertMergeRequest(ctx, &db.MergeRequest{
		RepoID:          repoID,
		PlatformID:      1000,
		Number:          1,
		URL:             "https://github.com/acme/widget/pull/1",
		Title:           "Test PR #1",
		Author:          "testuser",
		State:           "open",
		HeadBranch:      "feature",
		BaseBranch:      "main",
		PlatformHeadSHA: "platform-head",
		PlatformBaseSHA: "platform-base",
		CreatedAt:       now,
		UpdatedAt:       now,
		LastActivityAt:  now,
	})
	require.NoError(err)
	require.NoError(database.UpdateDiffSHAs(ctx, repoID, 1, "diff-head", "diff-base", "merge-base"))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/api/v1/pulls/gh/acme/widget/1", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	require.Equal(http.StatusOK, rr.Code)
	body := rr.Body.String()
	require.Contains(body, `"platform_head_sha":"platform-head"`)
	require.Contains(body, `"platform_base_sha":"platform-base"`)
	require.Contains(body, `"diff_head_sha":"diff-head"`)
	require.Contains(body, `"merge_base_sha":"merge-base"`)
}

func TestAPIActivityCommentCarriesPRAuthor(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)

	srv, database := setupTestServer(t)
	client := setupTestClient(t, srv)
	prID := seedPR(t, database, "acme", "widget", 1)
	ctx := t.Context()

	commentedAt := time.Now().UTC().Add(-30 * time.Minute).Round(time.Second)
	require.NoError(database.UpsertMREvents(ctx, []db.MREvent{{
		MergeRequestID: prID,
		EventType:      "issue_comment",
		Author:         "pr-reviewer",
		Body:           "looks good",
		CreatedAt:      commentedAt,
		DedupeKey:      "comment-item-author",
	}}))

	since := commentedAt.Add(-time.Hour).Format(time.RFC3339)
	resp, err := client.HTTP.ListActivityWithResponse(ctx, &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Since: &since}})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NotNil(resp.JSON200)
	require.NotNil(resp.JSON200.Items)

	var commentItem *generated.ActivityItemResponse
	for i := range resp.JSON200.Items {
		item := &resp.JSON200.Items[i]
		if item.ActivityType == "comment" && item.Author == "pr-reviewer" {
			commentItem = item
			break
		}
	}
	require.NotNil(commentItem)

	require.NotNil(commentItem.ItemAuthor)
	assert.Equal("testuser", *commentItem.ItemAuthor)
	assert.Equal("pr-reviewer", commentItem.Author)
}

func TestAPIListActivitySearchEventDeltaDoesNotReadBeforeCursor(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	client := setupTestClient(t, srv)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	prID := seedPR(t, database, "acme", "widget", 1)
	malformedCreatedAt := now.Add(-time.Hour).Format("2006-01-02 15:04:05") + " invalid"
	_, err := database.WriteDB().ExecContext(ctx, `
		INSERT INTO forge_mr_events (
			merge_request_id, event_type, author, body, created_at, dedupe_key
		) VALUES (?, 'issue_comment', 'search-reviewer', 'needle', ?, 'malformed-before-cursor')`,
		prID, malformedCreatedAt)
	require.NoError(err)

	search := "needle"
	sinceTime := now.Add(-2 * time.Hour)
	deltaRows, err := database.ListActivity(ctx, db.ListActivityOpts{
		Search: search, Since: &sinceTime, AfterTime: &now, Limit: 11,
	})
	require.NoError(err, "the cursor-bounded event query must exclude the malformed older row")
	require.Empty(deltaRows)

	projection := generated.ListActivityQueryProjectionEvents
	since := sinceTime.Format(time.RFC3339)
	after := db.EncodeCursor(now, "pre", 0)
	limit := int64(10)
	resp, err := client.HTTP.ListActivityWithResponse(ctx, &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{
		Search: &search, Since: &since, After: &after, Projection: &projection, Limit: &limit,
	}})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NotNil(resp.JSON200)
	require.NotNil(resp.JSON200.Items)
	require.Empty(resp.JSON200.Items)
	require.NotNil(resp.JSON200.ItemActivity)
	require.Empty(resp.JSON200.ItemActivity)
	require.NotNil(resp.JSON200.WorkspaceActivity)
	require.Empty(resp.JSON200.WorkspaceActivity)
}

func TestAPIListActivityAcceptsProviderAndHostQualifiedRepoFilter(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, database := setupTestServer(t)
	client := setupTestClient(t, srv)

	seedPROnHost(t, database, "github.com", "acme", "widget", 1)
	seedPROnHost(t, database, "ghe.example.com", "acme", "widget", 2)

	since := time.Now().UTC().AddDate(0, 0, -7).Format(time.RFC3339)
	repo := "github|ghe.example.com/acme/widget"
	resp, err := client.HTTP.ListActivityWithResponse(t.Context(), &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Since: &since, Repo: &repo}})
	require.NoError(err)
	require.Equal(http.StatusOK, resp.StatusCode)
	require.NotNil(resp.JSON200)
	require.NotNil(resp.JSON200.Items)
	require.NotEmpty(resp.JSON200.Items)
	for _, item := range resp.JSON200.Items {
		assert.Equal("ghe.example.com", item.PlatformHost)
		assert.Equal("acme", item.RepoOwner)
		assert.Equal("widget", item.RepoName)
	}
}

func TestAPIListStacksFiltersRepository(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, database := setupTestServer(t)
	client := setupTestClient(t, srv)
	stackIDs := map[string]int64{}
	for name, identity := range map[string]db.RepoIdentity{
		"one":      {Platform: "gitlab", PlatformHost: "one.example.test", Owner: "demo", Name: "widget"},
		"two":      {Platform: "gitlab", PlatformHost: "two.example.test", Owner: "demo", Name: "widget"},
		"subgroup": {Platform: "gitlab", PlatformHost: "one.example.test", Owner: "demo/tools", Name: "widget", RepoPath: "demo/tools/widget"},
	} {
		repoID, err := reposeed.Seed(t.Context(), database, identity)
		require.NoError(t, err)
		prID := serverfake.SeedPRForRepo(t, database, repoID, identity.PlatformHost, identity.Owner, identity.Name, 7)
		stackID, err := database.UpsertStack(t.Context(), repoID, 7, "topic", false)
		require.NoError(t, err)
		require.NoError(t, database.ReplaceStackMembers(t.Context(), stackID, []db.StackMember{{MergeRequestID: prID, Position: 1}}))
		stackIDs[name] = stackID
	}

	for _, tc := range []struct {
		name, filter string
		want         []string
		status       int
	}{
		{name: "one host", filter: "gitlab|one.example.test/demo/widget", want: []string{"one"}},
		{name: "same path on another host", filter: "gitlab|two.example.test/demo/widget", want: []string{"two"}},
		{name: "subgroup on a host", filter: "gitlab|one.example.test/demo/tools/widget", want: []string{"subgroup"}},
		{name: "several repositories", filter: "gitlab|two.example.test/demo/widget,gitlab|one.example.test/demo/tools/widget", want: []string{"two", "subgroup"}},
		{name: "path not on that host", filter: "gitlab|two.example.test/demo/tools/widget"},
		{name: "another provider", filter: "github|one.example.test/demo/widget"},
		{name: "owner and name", filter: "demo/widget", want: []string{"one", "two"}},
		{name: "owner and name in other casing", filter: "Demo/Widget", want: []string{"one", "two"}},
		{name: "unknown owner and name", filter: "demo/gadget"},
		{name: "registered subgroup path", filter: "demo/tools/widget", want: []string{"subgroup"}},
		{name: "unregistered subgroup path", filter: "demo/other/widget", status: http.StatusBadRequest},
		{name: "host without a provider", filter: "one.example.test/demo/widget", status: http.StatusBadRequest},
		{name: "unknown provider", filter: "example|one.example.test/demo/widget", status: http.StatusBadRequest},
		{name: "provider without a path", filter: "gitlab|one.example.test", status: http.StatusBadRequest},
		{name: "one invalid entry", filter: "gitlab|one.example.test/demo/widget,demo/widget", status: http.StatusBadRequest},
		{name: "no owner", filter: "/widget", status: http.StatusBadRequest},
		{name: "blank owner", filter: " /widget", status: http.StatusBadRequest},
		{name: "no name", filter: "demo/", status: http.StatusBadRequest},
		{name: "empty path segment", filter: "demo//widget", status: http.StatusBadRequest},
		{name: "name only", filter: "widget", status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := client.HTTP.ListStacksWithResponse(t.Context(), &generated.ListStacksRequestOptions{Query: &generated.ListStacksQuery{Repo: &tc.filter}})
			if tc.status != 0 {
				require.Error(t, err)
				assert.Equal(t, tc.status, resp.StatusCode)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, resp.JSON200)
			var want, got []int64
			for _, name := range tc.want {
				want = append(want, stackIDs[name])
			}
			for _, stack := range *resp.JSON200 {
				got = append(got, stack.ID)
			}
			assert.ElementsMatch(t, want, got)
		})
	}
}

func TestAPIListRepositoryFilterAcceptsProviderShortForms(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	database := dbtest.Open(t)
	var tracked []ghclient.RepoRef
	for _, identity := range []db.RepoIdentity{
		{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(201), Owner: "acme", Name: "widget"},
		{Platform: "gitlab", PlatformHost: "one.example.test", Key: platform.RepositoryIDKey(202), Owner: "demo", Name: "widget"},
	} {
		repoID, err := reposeed.Seed(t.Context(), database, identity)
		require.NoError(t, err)
		prID := serverfake.SeedPRForRepo(t, database, repoID, identity.PlatformHost, identity.Owner, identity.Name, 7)
		serverfake.SeedIssueForRepo(t, database, repoID, identity.PlatformHost, identity.Owner, identity.Name, 8, "open", "Example issue")
		stackID, err := database.UpsertStack(t.Context(), repoID, 7, "topic", false)
		require.NoError(t, err)
		require.NoError(t, database.ReplaceStackMembers(t.Context(), stackID, []db.StackMember{{MergeRequestID: prID, Position: 1}}))
		tracked = append(tracked, ghclient.RepoRef{
			Platform: platform.Kind(identity.Platform), PlatformHost: identity.PlatformHost, Key: identity.Key, Owner: identity.Owner, Name: identity.Name,
		})
	}
	syncer := ghclient.NewSyncer(nil, database, nil, tracked, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := servertest.New(t, database, syncer, nil, "/", nil, server.ServerOptions{})
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	client := setupTestClient(t, srv)

	for _, tc := range []struct {
		name, filter string
		want         []string
	}{
		{name: "GitLab", filter: "gl|one.example.test/demo/widget", want: []string{"gitlab"}},
		{name: "GitHub", filter: "gh|github.com/acme/widget", want: []string{"github"}},
		{name: "uppercase", filter: "GL|one.example.test/demo/widget", want: []string{"gitlab"}},
		{name: "with a full name", filter: "gl|one.example.test/demo/widget,github|github.com/acme/widget", want: []string{"github", "gitlab"}},
		{name: "another provider", filter: "gh|one.example.test/demo/widget"},
		{name: "no provider", filter: "|one.example.test/demo/widget", want: []string{"gitlab"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stacks, err := client.HTTP.ListStacksWithResponse(t.Context(), &generated.ListStacksRequestOptions{Query: &generated.ListStacksQuery{Repo: &tc.filter}})
			require.NoError(t, err)
			require.NotNil(t, stacks.JSON200)
			pulls, err := client.HTTP.ListPullsWithResponse(t.Context(), &generated.ListPullsRequestOptions{Query: &generated.ListPullsQuery{Repo: &tc.filter}})
			require.NoError(t, err)
			require.NotNil(t, pulls.JSON200)
			issues, err := client.HTTP.ListIssuesWithResponse(t.Context(), &generated.ListIssuesRequestOptions{Query: &generated.ListIssuesQuery{Repo: &tc.filter}})
			require.NoError(t, err)
			require.NotNil(t, issues.JSON200)
			got := map[string][]string{}
			for _, stack := range *stacks.JSON200 {
				got["stacks"] = append(got["stacks"], stack.Repo.Provider)
			}
			for _, pull := range *pulls.JSON200 {
				got["pulls"] = append(got["pulls"], pull.Repo.Provider)
			}
			for _, issue := range *issues.JSON200 {
				got["issues"] = append(got["issues"], issue.Repo.Provider)
			}
			for _, list := range []string{"stacks", "pulls", "issues"} {
				assert.ElementsMatch(t, tc.want, got[list], list)
			}
		})
	}
}

func TestAPIListStacksIdentifiesRepository(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, database := setupTestServer(t)
	client := setupTestClient(t, srv)
	want := map[string]int64{}
	for filter, identity := range map[string]db.RepoIdentity{
		"gitlab|one.example.test/demo/widget":       {Platform: "gitlab", PlatformHost: "one.example.test", Owner: "demo", Name: "widget"},
		"gitlab|two.example.test:8443/demo/widget":  {Platform: "gitlab", PlatformHost: "two.example.test:8443", Owner: "demo", Name: "widget"},
		"gitlab|one.example.test/Demo/Tools/Widget": {Platform: "gitlab", PlatformHost: "one.example.test", Owner: "Demo/Tools", Name: "Widget", RepoPath: "Demo/Tools/Widget"},
	} {
		repoID, err := reposeed.Seed(t.Context(), database, identity)
		require.NoError(t, err)
		require.NoError(t, database.UpdateRepoProviderObservation(t.Context(), repoID,
			db.RepoProviderMetadata{DefaultBranch: "trunk", Private: new(true)}, nil, nil))
		prID := serverfake.SeedPRForRepo(t, database, repoID, identity.PlatformHost, identity.Owner, identity.Name, 7)
		stackID, err := database.UpsertStack(t.Context(), repoID, 7, "topic", false)
		require.NoError(t, err)
		require.NoError(t, database.ReplaceStackMembers(t.Context(), stackID, []db.StackMember{{MergeRequestID: prID, Position: 1}}))
		want[filter] = stackID
	}

	list := func(filter *string) []generated.StackResponse {
		resp, err := client.HTTP.ListStacksWithResponse(t.Context(), &generated.ListStacksRequestOptions{Query: &generated.ListStacksQuery{Repo: filter}})
		require.NoError(t, err)
		require.NotNil(t, resp.JSON200)
		return *resp.JSON200
	}
	got := map[string]int64{}
	for _, stack := range list(nil) {
		filter := stack.Repo.Provider + "|" + stack.Repo.PlatformHost + "/" + stack.Repo.RepoPath
		got[filter] = stack.ID
		assert.Equal(t, stack.RepoOwner, stack.Repo.Owner)
		assert.Equal(t, stack.RepoName, stack.Repo.Name)
		assert.Equal(t, new("trunk"), stack.Repo.DefaultBranch)
		assert.Equal(t, new(true), stack.Repo.Private)

		found := list(&filter)
		require.Len(t, found, 1, filter)
		assert.Equal(t, stack, found[0])
	}
	assert.Equal(t, want, got)
}

func TestAPIListStacks_Empty(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	srv, _ := setupTestServer(t)
	client := setupTestClient(t, srv)

	resp, err := client.HTTP.ListStacksWithResponse(t.Context(), &generated.ListStacksRequestOptions{Query: &generated.ListStacksQuery{}})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var stks []generated.StackResponse
	require.NoError(t, json.Unmarshal(resp.Body, &stks))
	assert.Empty(stks)
}
