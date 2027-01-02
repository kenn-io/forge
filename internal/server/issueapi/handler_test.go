package issueapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/platform"
)

func TestHandlerRegistersOnlyIssueRoutes(t *testing.T) {
	t.Parallel()

	api := humago.New(http.NewServeMux(), huma.DefaultConfig("test", "0"))
	New(Deps{}).Register(api)
	assert := assert.New(t)

	type routeContract struct {
		method string
		path   string
		status int
	}
	issueRepo := "/issues/{provider}/{owner}/{name}"
	hostIssueRepo := "/host/{platform_host}" + issueRepo
	issue := issueRepo + "/{number}"
	hostIssue := hostIssueRepo + "/{number}"
	want := map[string]routeContract{
		"list-issues": {http.MethodGet, "/issues", http.StatusOK},
	}
	addPair := func(id, method, suffix string, status int) {
		want[id] = routeContract{method, issue + suffix, status}
		want[id+"-on-host"] = routeContract{method, hostIssue + suffix, status}
	}
	want["create-issue"] = routeContract{http.MethodPost, issueRepo, http.StatusCreated}
	want["create-issue-on-host"] = routeContract{http.MethodPost, hostIssueRepo, http.StatusCreated}
	addPair("get-issue", http.MethodGet, "", http.StatusOK)
	addPair("post-issue-comment", http.MethodPost, "/comments", http.StatusCreated)
	addPair("edit-issue-content", http.MethodPatch, "", http.StatusOK)
	addPair("react-issue-comment", http.MethodPost, "/comments/{comment_id}/reactions", http.StatusNoContent)
	addPair("edit-issue-comment", http.MethodPatch, "/comments/{comment_id}", http.StatusOK)
	addPair("delete-issue-comment", http.MethodDelete, "/comments/{comment_id}", http.StatusNoContent)
	addPair("set-issue-labels", http.MethodPut, "/labels", http.StatusOK)
	addPair("set-issue-assignees", http.MethodPut, "/assignees", http.StatusOK)
	addPair("update-issue-labels", http.MethodPatch, "/labels", http.StatusOK)
	addPair("update-issue-assignees", http.MethodPatch, "/assignees", http.StatusOK)
	addPair("set-issue-github-state", http.MethodPost, "/github-state", http.StatusOK)

	gotByID := make(map[string]*huma.Operation)
	gotPathByID := make(map[string]string)
	for path, item := range api.OpenAPI().Paths {
		for _, operation := range []*huma.Operation{
			item.Get, item.Put, item.Post, item.Delete, item.Patch,
		} {
			if operation != nil {
				gotByID[operation.OperationID] = operation
				gotPathByID[operation.OperationID] = path
			}
		}
	}
	assert.Len(gotByID, len(want))
	for operationID, expected := range want {
		gotOperation := gotByID[operationID]
		if assert.NotNil(gotOperation, operationID) {
			assert.Equal(expected.method, gotOperation.Method, operationID)
			assert.Equal(expected.status, gotOperation.DefaultStatus, operationID)
		}
		assert.Equal(expected.path, gotPathByID[operationID], operationID)
	}
}

func TestIssueDetailTreatsWorkspaceSnapshotFailureAsBestEffort(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(err)
	_, err = database.UpsertIssue(t.Context(), &db.Issue{
		RepoID: repoID, PlatformID: 43, Number: 43, Title: "Available issue",
		Author: "bob", State: "open",
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	repo, err := database.GetRepoByID(t.Context(), repoID)
	require.NoError(err)
	require.NotNil(repo)
	issue, err := database.GetIssueByRepoIDAndNumber(t.Context(), repoID, 43)
	require.NoError(err)
	require.NotNil(issue)
	handler := New(Deps{
		DB:       database,
		Resolver: httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database}),
		WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
			return workspaceapi.WorkspaceSubjectSnapshot{}, errors.New("snapshot unavailable")
		},
	})

	response, err := handler.BuildDetail(t.Context(), repo, issue)
	require.NoError(err)
	require.NotNil(response.Issue)
	assert.Equal(t, 43, response.Issue.Number)
	assert.Nil(t, response.Workspace)
}

type stubIssueProviderSource struct {
	rows   []IssueResponse
	detail IssueDetailResponse
}

func (s stubIssueProviderSource) ListIssues(
	context.Context, ListQuery,
) ([]IssueResponse, error) {
	return s.rows, nil
}

func (s stubIssueProviderSource) GetIssue(
	context.Context, ItemIdentity,
) (IssueDetailResponse, error) {
	return s.detail, nil
}

func TestProviderFetchPreservesEmptyIssueList(t *testing.T) {
	t.Parallel()
	handler := New(Deps{
		ProviderSource: stubIssueProviderSource{rows: []IssueResponse{}},
	})

	rows, err := handler.ListService(t.Context(), ListQuery{})
	require.NoError(t, err)
	require.NotNil(t, rows)
	require.Empty(t, rows)
}

func TestProviderFetchOverlaysLocalIssueWorkspaceWithoutReordering(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	t.Parallel()

	database := dbtest.Open(t)
	identity := serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget")
	serverfake.SeedIssue(t, database, "acme", "widget", 1, "open")
	serverfake.SeedWorkspace(t, database, "ws-local", "acme", "widget", db.WorkspaceItemTypeIssue, 1)
	// The linked pull request hasn't reached the spoke's cache yet.
	linked, err := database.SetWorkspaceAssociatedPRNumberIfNull(t.Context(), "ws-local", 42)
	require.NoError(err)
	require.True(linked)
	workspaces := workspaceapi.New(workspaceapi.Deps{DB: database, EnrichmentDisabled: true})
	handler := New(Deps{
		ProviderSource: stubIssueProviderSource{rows: []IssueResponse{
			{RepoID: 91, Number: 2, Repo: httpapi.RepoRefResponse{
				Provider: "github", PlatformHost: "github.com", Key: identity.Key,
			}},
			{RepoID: 91, Number: 1, Repo: httpapi.RepoRefResponse{
				Provider: "github", PlatformHost: "github.com", Key: identity.Key,
			}},
		}},
		WorkspaceSubjects: workspaces.WorkspaceSubjectSnapshot,
	})

	rows, err := handler.ListService(t.Context(), ListQuery{})
	require.NoError(err)
	require.Len(rows, 2)
	assert.Equal([]int{2, 1}, []int{rows[0].Number, rows[1].Number})
	assert.Nil(rows[0].Workspace)
	require.NotNil(rows[1].Workspace)
	assert.Equal("ws-local", rows[1].Workspace.ID)
}

func TestProviderFetchReplacesHubIssueDetailWorkspaceWithLocalWorkspace(t *testing.T) {
	t.Parallel()

	key := db.WorkspaceSubjectKey{
		RepoID: 7, ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 42,
	}
	local := workspaceapi.WorkspaceRef{ID: "ws-local", Status: "ready"}
	handler := New(Deps{
		ProviderSource: stubIssueProviderSource{detail: IssueDetailResponse{
			Issue: &db.Issue{RepoID: 91, Number: 42},
			Repo: httpapi.RepoRefResponse{
				Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001),
			},
			Workspace: &workspaceapi.WorkspaceRef{ID: "ws-hub", Status: "ready"},
		}},
		WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
			return workspaceapi.WorkspaceSubjectSnapshot{
				OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{key: local},
				Repositories: map[int64]platform.RepositoryIdentity{
					key.RepoID: {Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001)},
				},
			}, nil
		},
	})

	detail, err := handler.GetService(t.Context(), ItemIdentity{
		Provider: "github", PlatformHost: "github.com",
		Owner: "acme", Name: "widget", Number: 42,
	})

	require.NoError(t, err)
	require.NotNil(t, detail.Workspace)
	assert.Equal(t, "ws-local", detail.Workspace.ID)
}

func TestListIssuesWorkspaceActivityRecencyIsOptIn(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(err)
	for number, activityAt := range map[int]time.Time{1: base, 2: base.Add(time.Hour)} {
		_, err = database.UpsertIssue(t.Context(), &db.Issue{
			RepoID: repoID, PlatformID: int64(number), Number: number, Title: "Work",
			Author: "alice", State: "open",
			CreatedAt: activityAt, UpdatedAt: activityAt, LastActivityAt: activityAt,
		})
		require.NoError(err)
	}
	key := db.WorkspaceSubjectKey{RepoID: repoID, ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 1}
	workspaceAt := base.Add(2 * time.Hour)
	ref := workspaceapi.WorkspaceRef{ID: "ws-1", Status: "ready"}
	handler := New(Deps{
		DB: database, Resolver: httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database}),
		WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
			return workspaceapi.WorkspaceSubjectSnapshot{
				OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{key: ref},
				Repositories:  map[int64]platform.RepositoryIdentity{repoID: identity.ProviderIdentity()},
				Subjects: map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{
					key: {
						Subject: db.WorkspaceSubjectMetadata{
							Key: key, Platform: "github", PlatformHost: "github.com",
							RepoKey: identity.Key,
						},
						Workspace: ref, ActivityAt: &workspaceAt,
					},
				},
			}, nil
		},
	})

	disabled, err := handler.listIssues(t.Context(), &listIssuesInput{State: "open"})
	require.NoError(err)
	require.Len(disabled.Body, 2)
	assert.Equal(t, 2, disabled.Body[0].Number)
	assert.Equal(t, workspaceAt.Format(time.RFC3339), disabled.Body[1].LastWorkspaceActivityAt)
	require.NotNil(disabled.Body[1].Workspace)

	handler.ApplyConfig(ConfigSnapshot{UseWorkspaceActivityForRecency: true})
	enabled, err := handler.listIssues(t.Context(), &listIssuesInput{State: "open"})
	require.NoError(err)
	require.Len(enabled.Body, 2)
	assert.Equal(t, 1, enabled.Body[0].Number)
}

type limitedIssueSource struct {
	stubIssueProviderSource
	queries []ListQuery
}

func (s *limitedIssueSource) ListIssues(_ context.Context, q ListQuery) ([]IssueResponse, error) {
	s.queries = append(s.queries, q)
	var rows []IssueResponse
	for _, row := range s.rows {
		if len(q.Numbers) == 0 || slices.Contains(q.Numbers, int64(row.Number)) {
			rows = append(rows, row)
		}
	}
	rows = rows[min(q.Offset, len(rows)):]
	if q.Limit > 0 && q.Limit < len(rows) {
		rows = rows[:q.Limit]
	}
	return rows, nil
}

func TestSpokeWorkspaceFilterBeforeLimit(t *testing.T) {
	t.Parallel()
	repo := httpapi.RepoRefResponse{Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001)}
	otherRepo := httpapi.RepoRefResponse{Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002)}

	makeSnapshot := func(issueNumbers ...int) workspaceapi.WorkspaceSubjectSnapshot {
		ownRefs := make(map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef, len(issueNumbers))
		for _, num := range issueNumbers {
			key := db.WorkspaceSubjectKey{RepoID: 7, ItemType: db.WorkspaceItemTypeIssue, ItemNumber: num}
			ownRefs[key] = workspaceapi.WorkspaceRef{ID: "ws-local", Status: "ready"}
		}
		return workspaceapi.WorkspaceSubjectSnapshot{
			OwnReferences: ownRefs,
			Repositories: map[int64]platform.RepositoryIdentity{
				7: {Provider: "github", PlatformHost: "github.com", Key: repo.Key},
			},
		}
	}

	t.Run("has_workspace finds item past page limit and filters cross-repo collision", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		assert := assert.New(t)
		source := &limitedIssueSource{}
		for i := 1; i <= 45; i++ {
			source.rows = append(source.rows, IssueResponse{Number: i, Repo: repo, Title: "issue"})
		}
		source.rows = append(source.rows, IssueResponse{Number: 40, Repo: otherRepo, Title: "other repo issue"})
		h := New(Deps{
			ProviderSource: source,
			WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
				return makeSnapshot(40), nil
			},
		})

		rows, err := h.ListService(t.Context(), ListQuery{State: "open", HasWorkspace: true, Limit: 30})
		require.NoError(err)
		require.Len(rows, 1)
		assert.Equal(40, rows[0].Number)
		assert.Equal(repo, rows[0].Repo)
		require.NotNil(rows[0].Workspace)
		require.Len(source.queries, 1)
		assert.Equal([]int64{40}, source.queries[0].Numbers)
		assert.False(source.queries[0].HasWorkspace)
	})

	t.Run("no_workspace pages past workspace-backed issues", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		assert := assert.New(t)
		source := &limitedIssueSource{}
		workspaceNums := make([]int, 0, 210)
		for i := 1; i <= 230; i++ {
			source.rows = append(source.rows, IssueResponse{Number: i, Repo: repo, Title: "issue"})
			if i <= 210 {
				workspaceNums = append(workspaceNums, i)
			}
		}
		h := New(Deps{
			ProviderSource: source,
			WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
				return makeSnapshot(workspaceNums...), nil
			},
		})

		rows, err := h.ListService(t.Context(), ListQuery{State: "open", NoWorkspace: true, Limit: 30})
		require.NoError(err)
		require.Len(rows, 20)
		assert.Equal(211, rows[0].Number)
		assert.Equal(230, rows[19].Number)
		assert.Len(source.queries, 2)
		assert.Equal(200, source.queries[0].Limit)
		assert.Equal(0, source.queries[0].Offset)
		assert.Equal(200, source.queries[1].Limit)
		assert.Equal(200, source.queries[1].Offset)
	})

	t.Run("has_workspace paginates across offset when more than limit match", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		assert := assert.New(t)
		source := &limitedIssueSource{}
		workspaceNums := make([]int, 0, 35)
		for i := 1; i <= 45; i++ {
			source.rows = append(source.rows, IssueResponse{Number: i, Repo: repo, Title: "issue"})
			if i <= 35 {
				workspaceNums = append(workspaceNums, i)
			}
		}
		h := New(Deps{
			ProviderSource: source,
			WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
				return makeSnapshot(workspaceNums...), nil
			},
		})

		page1, err := h.ListService(t.Context(), ListQuery{HasWorkspace: true, Limit: 30})
		require.NoError(err)
		require.Len(page1, 30)
		assert.Equal(1, page1[0].Number)
		assert.Equal(30, page1[29].Number)

		page2, err := h.ListService(t.Context(), ListQuery{HasWorkspace: true, Limit: 30, Offset: 30})
		require.NoError(err)
		require.Len(page2, 5)
		assert.Equal(31, page2[0].Number)
		assert.Equal(35, page2[4].Number)
	})

	t.Run("has_workspace with no local workspaces returns empty slice without hub call", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		source := &limitedIssueSource{}
		h := New(Deps{
			ProviderSource: source,
			WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
				return makeSnapshot(), nil
			},
		})

		rows, err := h.ListService(t.Context(), ListQuery{HasWorkspace: true, Limit: 30})
		require.NoError(err)
		encoded, err := json.Marshal(rows)
		require.NoError(err)
		require.JSONEq(`[]`, string(encoded))
		require.Empty(source.queries)
	})

	t.Run("has_workspace and no_workspace together cancel out", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		source := &limitedIssueSource{}
		for i := 1; i <= 5; i++ {
			source.rows = append(source.rows, IssueResponse{Number: i, Repo: repo, Title: "issue"})
		}
		h := New(Deps{
			ProviderSource: source,
			WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
				return makeSnapshot(2), nil
			},
		})

		rows, err := h.ListService(t.Context(), ListQuery{HasWorkspace: true, NoWorkspace: true, Limit: 3})
		require.NoError(err)
		require.Len(rows, 3)
		require.Equal([]ListQuery{{Limit: 3}}, source.queries)
	})
}
