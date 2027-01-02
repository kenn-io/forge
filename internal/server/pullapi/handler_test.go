package pullapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestHandlerRegistersPullRoutes(t *testing.T) {
	t.Parallel()

	api := humago.New(http.NewServeMux(), huma.DefaultConfig("test", "0"))
	New(Deps{}).Register(api)
	assert := assert.New(t)

	type routeContract struct {
		method string
		path   string
		status int
	}
	pull := "/pulls/{provider}/{owner}/{name}/{number}"
	hostPull := "/host/{platform_host}" + pull
	want := map[string]routeContract{
		"query-gh":             {http.MethodPost, "/gh/query", http.StatusOK},
		"federation-get-pulls": {method: http.MethodPost, path: "/federation/provider/pulls/query", status: http.StatusOK},
		"list-pulls":           {http.MethodGet, "/pulls", http.StatusOK},
		"list-stacks":          {http.MethodGet, "/stacks", http.StatusOK},
	}
	addPair := func(id, method, suffix string, status int) {
		want[id] = routeContract{method, pull + suffix, status}
		want[id+"-on-host"] = routeContract{method, hostPull + suffix, status}
	}
	addPair("get-pull", http.MethodGet, "", http.StatusOK)
	addPair("get-pull-import-metadata", http.MethodGet, "/import-metadata", http.StatusOK)
	addPair("get-pull-commits", http.MethodGet, "/commits", http.StatusOK)
	addPair("get-pull-diff", http.MethodGet, "/diff", http.StatusOK)
	addPair("get-pull-files", http.MethodGet, "/files", http.StatusOK)
	addPair("get-pull-file-preview", http.MethodGet, "/file-preview", http.StatusOK)
	addPair("get-pull-stack", http.MethodGet, "/stack", http.StatusOK)
	addPair("edit-pr-content", http.MethodPatch, "", http.StatusOK)
	addPair("post-pr-comment", http.MethodPost, "/comments", http.StatusCreated)
	addPair("react-pr-comment", http.MethodPost, "/comments/{comment_id}/reactions", http.StatusNoContent)
	addPair("edit-pr-comment", http.MethodPatch, "/comments/{comment_id}", http.StatusOK)
	addPair("delete-pr-comment", http.MethodDelete, "/comments/{comment_id}", http.StatusNoContent)
	addPair("reply-to-discussion", http.MethodPost, "/discussions/{discussion_id}/reply", http.StatusCreated)
	addPair("resolve-discussion", http.MethodPost, "/discussions/{discussion_id}/resolve", http.StatusOK)
	addPair("set-pr-labels", http.MethodPut, "/labels", http.StatusOK)
	addPair("set-pr-assignees", http.MethodPut, "/assignees", http.StatusOK)
	addPair("update-pr-labels", http.MethodPatch, "/labels", http.StatusOK)
	addPair("update-pr-assignees", http.MethodPatch, "/assignees", http.StatusOK)
	addPair("update-pr-reviewers", http.MethodPatch, "/reviewers", http.StatusOK)
	addPair("get-pr-reviewer-accounts", http.MethodGet, "/reviewer-accounts", http.StatusOK)
	addPair("set-pr-reviewers", http.MethodPut, "/reviewers", http.StatusOK)
	addPair("approve-pull", http.MethodPost, "/approve", http.StatusOK)
	addPair("request-pull-changes", http.MethodPost, "/request-changes", http.StatusOK)
	addPair("approve-pull-workflows", http.MethodPost, "/approve-workflows", http.StatusOK)
	addPair("update-pull-branch", http.MethodPost, "/update-branch", http.StatusAccepted)
	addPair("mark-pull-ready-for-review", http.MethodPost, "/ready-for-review", http.StatusOK)
	addPair("merge-pull", http.MethodPost, "/merge", http.StatusOK)
	addPair("defer-merge-pull", http.MethodPost, "/merge/deferred", http.StatusAccepted)
	addPair("cancel-deferred-merge-pull", http.MethodDelete, "/merge/deferred", http.StatusOK)
	addPair("dequeue-pull", http.MethodDelete, "/merge/queue", http.StatusOK)
	addPair("set-pr-github-state", http.MethodPost, "/github-state", http.StatusOK)
	addPair("get-pr-review-draft", http.MethodGet, "/review-draft", http.StatusOK)
	addPair("create-pr-review-draft-comment", http.MethodPost, "/review-draft/comments", http.StatusCreated)
	addPair("edit-pr-review-draft-comment", http.MethodPatch, "/review-draft/comments/{draft_comment_id}", http.StatusOK)
	addPair("delete-pr-review-draft-comment", http.MethodDelete, "/review-draft/comments/{draft_comment_id}", http.StatusOK)
	addPair("publish-pr-review-draft", http.MethodPost, "/review-draft/publish", http.StatusOK)
	addPair("discard-pr-review-draft", http.MethodDelete, "/review-draft", http.StatusOK)
	addPair("apply-pr-review-suggestions", http.MethodPost, "/review-suggestions/apply", http.StatusOK)
	addPair("resolve-pr-review-thread", http.MethodPost, "/review-threads/{thread_id}/resolve", http.StatusOK)
	addPair("unresolve-pr-review-thread", http.MethodPost, "/review-threads/{thread_id}/unresolve", http.StatusOK)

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
	for _, operationID := range []string{
		"sync-pull", "sync-pull-on-host",
		"refresh-pull-ci", "refresh-pull-ci-on-host",
		"enqueue-pr-sync", "enqueue-pr-sync-on-host",
	} {
		assert.NotContains(gotByID, operationID)
	}
}

func TestListPullsTreatsAssociatedWorkspaceSubjectAsHasWorkspace(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 42, Number: 42, Title: "Associated work",
		Author: "alice", State: db.MergeRequestStateOpen,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	key := db.WorkspaceSubjectKey{RepoID: repoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42}
	handler := New(Deps{
		DB:       database,
		Resolver: httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database}),
		WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
			return workspaceapi.WorkspaceSubjectSnapshot{
				OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
				Subjects: map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{
					key: {
						Subject: db.WorkspaceSubjectMetadata{
							Key: key, Platform: "github", PlatformHost: "github.com",
							RepoKey: identity.Key,
						},
						Workspace: workspaceapi.WorkspaceRef{ID: "ws-adhoc", Status: "ready"},
					},
				},
			}, nil
		},
	})

	result, err := handler.listPulls(t.Context(), &listPullsInput{State: "open"})
	require.NoError(err)
	require.Len(result.Body, 1)
	require.NotNil(result.Body[0].Workspace)
	assert.Equal(t, "ws-adhoc", result.Body[0].Workspace.ID)
}

func TestListPullsReportsStackPlacementForMultiMemberStacks(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	ctx := t.Context()
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	repoID, err := reposeed.Seed(ctx, database, identity)
	require.NoError(err)
	insert := func(number int, head, base string) int64 {
		id, err := database.UpsertMergeRequest(ctx, &db.MergeRequest{
			RepoID: repoID, PlatformID: int64(number), Number: number, Title: "PR",
			Author: "alice", State: db.MergeRequestStateOpen, HeadBranch: head, BaseBranch: base,
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		})
		require.NoError(err)
		return id
	}
	firstID := insert(1, "feature/a", "main")
	secondID := insert(2, "feature/b", "feature/a")
	thirdID := insert(3, "feature/c", "feature/b")
	insert(4, "solo", "main")
	loneID := insert(5, "lone", "main")

	stackID, err := database.UpsertStack(ctx, repoID, 1, "feature", false)
	require.NoError(err)
	require.NoError(database.ReplaceStackMembers(ctx, stackID, []db.StackMember{
		{StackID: stackID, MergeRequestID: firstID, Position: 1},
		{StackID: stackID, MergeRequestID: secondID, Position: 2},
		{StackID: stackID, MergeRequestID: thirdID, Position: 3},
	}))
	loneStackID, err := database.UpsertStack(ctx, repoID, 5, "lone", false)
	require.NoError(err)
	require.NoError(database.ReplaceStackMembers(ctx, loneStackID, []db.StackMember{
		{StackID: loneStackID, MergeRequestID: loneID, Position: 1},
	}))

	handler := New(Deps{
		DB:       database,
		Resolver: httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database}),
	})
	result, err := handler.listPulls(ctx, &listPullsInput{State: "open"})
	require.NoError(err)

	byNumber := map[int]MergeRequestResponse{}
	for _, row := range result.Body {
		byNumber[row.Number] = row
	}
	require.Len(byNumber, 5)
	require.NotNil(byNumber[2].Stack)
	assert.Equal(StackPlacementResponse{StackID: stackID, Position: 2, Size: 3}, *byNumber[2].Stack)
	require.NotNil(byNumber[3].Stack)
	assert.Equal(StackPlacementResponse{StackID: stackID, Position: 3, Size: 3}, *byNumber[3].Stack)
	assert.Nil(byNumber[4].Stack, "pull requests outside a stack carry no placement")
	assert.Nil(byNumber[5].Stack, "single-member stacks are not shown as stacked")
}

func TestListPullsMergeQueuedMatchesQueueAutoMergeAndWorker(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	ctx := t.Context()
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	repoID, err := reposeed.Seed(ctx, database, identity)
	require.NoError(err)
	// 1 is in the merge queue, 2 has provider auto-merge, 3 waits on this
	// server's worker, and 4 has none of them.
	for number := 1; number <= 4; number++ {
		_, err := database.UpsertMergeRequest(ctx, &db.MergeRequest{
			RepoID: repoID, PlatformID: int64(number), Number: number, Title: "PR",
			Author: "alice", State: db.MergeRequestStateOpen, AutoMergeEnabled: number == 2,
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now.Add(time.Duration(number) * time.Minute),
		})
		require.NoError(err)
	}
	_, err = database.UpsertMergeQueueState(ctx, repoID, db.MergeQueueState{Number: 1, Queued: true, ObservedAt: now})
	require.NoError(err)
	repo, err := database.GetRepoByID(ctx, repoID)
	require.NoError(err)
	handler := New(Deps{
		DB:       database,
		Resolver: httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database}),
	})
	handle, marked := handler.markDeferredMergeInFlight(deferredMergeKey(*repo, 3), db.RepoItemNumber{RepoID: repoID, Number: 3})
	require.True(marked)

	list := func(attributes string) []int {
		result, err := handler.listPulls(ctx, &listPullsInput{State: "open", Attributes: attributes})
		require.NoError(err)
		numbers := []int{}
		for _, row := range result.Body {
			numbers = append(numbers, row.Number)
			assert.Equal(row.Number == 2 || row.Number == 3, row.DeferredMergePending, "PR %d", row.Number)
		}
		return numbers
	}
	assert.Equal([]int{3, 2, 1}, list("merge_queued"))
	assert.Equal([]int{4}, list("not_merge_queued"))

	handler.clearDeferredMergeInFlight(deferredMergeKey(*repo, 3), handle)
	assert.Equal([]int{2, 1}, list("merge_queued"), "a finished worker no longer holds the pull request")
}

func TestListPullsReportsWorkflowApprovalForCurrentHead(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	ctx := t.Context()
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	repoID, err := reposeed.Seed(ctx, database, identity)
	require.NoError(err)
	insert := func(number int, head, approvalHead string) {
		_, err := database.UpsertMergeRequest(ctx, &db.MergeRequest{
			RepoID: repoID, PlatformID: int64(number), Number: number, Title: "PR",
			Author: "outside", State: db.MergeRequestStateOpen, PlatformHeadSHA: head,
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		})
		require.NoError(err)
		if approvalHead != "" {
			require.NoError(database.UpdateMRWorkflowApproval(ctx, repoID, number, now, approvalHead, true, 3))
		}
	}
	insert(1, "head-1", "head-1")
	insert(2, "head-2b", "head-2a")
	insert(3, "head-3", "")

	handler := New(Deps{
		DB:       database,
		Resolver: httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database}),
	})
	result, err := handler.listPulls(ctx, &listPullsInput{State: "open"})
	require.NoError(err)

	byNumber := map[int]MergeRequestResponse{}
	for _, row := range result.Body {
		byNumber[row.Number] = row
	}
	require.Len(byNumber, 3)
	assert.Equal(workflowApprovalResponse{Checked: true, Required: true, Count: 3}, byNumber[1].WorkflowApproval)
	assert.Equal(workflowApprovalResponse{}, byNumber[2].WorkflowApproval, "a snapshot of an older head is unchecked")
	assert.Equal(workflowApprovalResponse{}, byNumber[3].WorkflowApproval, "a never-checked pull request is unchecked")
}

type stubPullProviderSource struct {
	rows   []MergeRequestResponse
	detail MergeRequestDetailResponse
}

func (s stubPullProviderSource) ListPulls(
	context.Context, ListQuery,
) ([]MergeRequestResponse, error) {
	return s.rows, nil
}

func (s stubPullProviderSource) GetPull(
	context.Context, ItemIdentity,
) (MergeRequestDetailResponse, error) {
	return s.detail, nil
}

func (s stubPullProviderSource) GetPulls(context.Context, []ItemIdentity) ([]MergeRequestDetailResponse, error) {
	return []MergeRequestDetailResponse{s.detail}, nil
}

func (stubPullProviderSource) GetDiffDescriptor(
	context.Context, ItemIdentity,
) (providerplane.DiffDescriptor, error) {
	return providerplane.DiffDescriptor{}, errors.New("unexpected diff descriptor request")
}

func TestProviderFetchPreservesEmptyPullList(t *testing.T) {
	t.Parallel()
	handler := New(Deps{
		ProviderSource: stubPullProviderSource{rows: []MergeRequestResponse{}},
	})

	rows, err := handler.ListService(t.Context(), ListQuery{})
	require.NoError(t, err)
	require.NotNil(t, rows)
	require.Empty(t, rows)
}

func TestProviderFetchOverlaysLocalPullWorkspaceWithoutReordering(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	t.Parallel()

	key := db.WorkspaceSubjectKey{
		RepoID: 7, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 1,
	}
	handler := New(Deps{
		ProviderSource: stubPullProviderSource{rows: []MergeRequestResponse{
			{RepoID: 91, Number: 2, Repo: httpapi.RepoRefResponse{
				Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001),
			}},
			{RepoID: 91, Number: 1, Repo: httpapi.RepoRefResponse{
				Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001),
			}},
		}},
		WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
			return workspaceapi.WorkspaceSubjectSnapshot{Subjects: map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{
				key: {
					Subject: db.WorkspaceSubjectMetadata{
						Key: key, Platform: "github", PlatformHost: "github.com",
						RepoKey: platform.RepositoryIDKey(1001),
					},
					Workspace: workspaceapi.WorkspaceRef{ID: "ws-local", Status: "ready"},
				},
			}}, nil
		},
	})

	rows, err := handler.ListService(t.Context(), ListQuery{})
	require.NoError(err)
	require.Len(rows, 2)
	assert.Equal([]int{2, 1}, []int{rows[0].Number, rows[1].Number})
	assert.Nil(rows[0].Workspace)
	require.NotNil(rows[1].Workspace)
	assert.Equal("ws-local", rows[1].Workspace.ID)
}

func TestProviderFetchReplacesHubPullDetailWorkspaceWithLocalWorkspace(t *testing.T) {
	t.Parallel()

	key := db.WorkspaceSubjectKey{
		RepoID: 7, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42,
	}
	handler := New(Deps{
		ProviderSource: stubPullProviderSource{detail: MergeRequestDetailResponse{
			MergeRequest: &db.MergeRequest{RepoID: 91, Number: 42},
			Repo: httpapi.RepoRefResponse{
				Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001),
			},
			Workspace: &workspaceapi.WorkspaceRef{ID: "ws-hub", Status: "ready"},
		}},
		WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
			return workspaceapi.WorkspaceSubjectSnapshot{Subjects: map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{
				key: {
					Subject: db.WorkspaceSubjectMetadata{
						Key: key, Platform: "github", PlatformHost: "github.com",
						RepoKey: platform.RepositoryIDKey(1001),
					},
					Workspace: workspaceapi.WorkspaceRef{ID: "ws-local", Status: "ready"},
				},
			}}, nil
		},
	})

	detail, err := handler.GetService(t.Context(), ItemIdentity{
		Provider: "github", PlatformHost: "github.com",
		Owner: "acme", Name: "widget", Number: 42,
	})

	require.NoError(t, err)
	require.NotNil(t, detail.Workspace)
	assert.Equal(t, "ws-local", detail.Workspace.ID)

	details, err := handler.GetServices(t.Context(), []ItemIdentity{{
		Provider: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget", Number: 42,
	}})
	require.NoError(t, err)
	require.Len(t, details, 1)
	require.NotNil(t, details[0].Workspace)
	assert.Equal(t, "ws-local", details[0].Workspace.ID)
}

func TestLocalPullOverlayNeverJoinsByNumericRepoID(t *testing.T) {
	t.Parallel()

	key := db.WorkspaceSubjectKey{
		RepoID: 1, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42,
	}
	handler := New(Deps{
		ProviderSource: stubPullProviderSource{rows: []MergeRequestResponse{{
			RepoID: 1,
			Number: 42,
			Repo: httpapi.RepoRefResponse{
				Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(2001),
			},
		}}},
		WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
			return workspaceapi.WorkspaceSubjectSnapshot{Subjects: map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{
				key: {
					Subject: db.WorkspaceSubjectMetadata{
						Key: key, Platform: "github", PlatformHost: "github.com",
						RepoKey: platform.RepositoryIDKey(2002),
					},
					Workspace: workspaceapi.WorkspaceRef{ID: "ws-wrong-repo", Status: "ready"},
				},
			}}, nil
		},
	})

	rows, err := handler.ListService(t.Context(), ListQuery{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Nil(t, rows[0].Workspace)
}

func TestListPullsWorkspaceActivityRecencyIsOptIn(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(err)
	for number, activityAt := range map[int]time.Time{1: base, 2: base.Add(time.Hour)} {
		_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
			RepoID: repoID, PlatformID: int64(number), Number: number, Title: "Work",
			Author: "alice", State: db.MergeRequestStateOpen,
			CreatedAt: activityAt, UpdatedAt: activityAt, LastActivityAt: activityAt,
		})
		require.NoError(err)
	}
	key := db.WorkspaceSubjectKey{RepoID: repoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 1}
	workspaceAt := base.Add(2 * time.Hour)
	handler := New(Deps{
		DB: database, Resolver: httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database}),
		WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
			return workspaceapi.WorkspaceSubjectSnapshot{
				Subjects: map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{
					key: {
						Subject: db.WorkspaceSubjectMetadata{
							Key: key, Platform: "github", PlatformHost: "github.com",
							RepoKey: identity.Key,
						},
						Workspace:  workspaceapi.WorkspaceRef{ID: "ws-1", Status: "ready"},
						ActivityAt: &workspaceAt,
					},
				},
			}, nil
		},
	})

	disabled, err := handler.listPulls(t.Context(), &listPullsInput{State: "open"})
	require.NoError(err)
	require.Len(disabled.Body, 2)
	assert.Equal(t, 2, disabled.Body[0].Number)
	assert.Equal(t, workspaceAt.Format(time.RFC3339), disabled.Body[1].LastWorkspaceActivityAt)
	require.NotNil(disabled.Body[1].Workspace)

	handler.ApplyConfig(ConfigSnapshot{UseWorkspaceActivityForRecency: true})
	enabled, err := handler.listPulls(t.Context(), &listPullsInput{State: "open"})
	require.NoError(err)
	require.Len(enabled.Body, 2)
	assert.Equal(t, 1, enabled.Body[0].Number)
}

func TestPullDetailTreatsWorkspaceSnapshotFailureAsBestEffort(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 42, Number: 42, Title: "Available pull request",
		Author: "alice", State: db.MergeRequestStateOpen,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	mr, err := database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 42)
	require.NoError(err)
	require.NotNil(mr)
	handler := New(Deps{
		DB:       database,
		Resolver: httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database}),
		Syncer:   &ghclient.Syncer{},
		WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
			return workspaceapi.WorkspaceSubjectSnapshot{}, errors.New("snapshot unavailable")
		},
	})

	response, err := handler.BuildDetail(t.Context(), mr)
	require.NoError(err)
	require.NotNil(response.MergeRequest)
	assert.Equal(t, 42, response.MergeRequest.Number)
	assert.Nil(t, response.Workspace)
}

func TestHandlerStopClosesAdmissionAndShutdownWaitsForWorkers(t *testing.T) {
	require := require.New(t)
	handler := New(Deps{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	require.True(handler.runBackground(func(ctx context.Context) {
		<-ctx.Done()
		close(canceled)
		<-release
	}))

	handler.Stop()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		require.FailNow("Stop did not cancel active Pull worker")
	}
	require.False(handler.runBackground(func(context.Context) {}), "Stop must close admission")

	shortCtx, shortCancel := context.WithTimeout(t.Context(), 20*time.Millisecond) //nolint:kennlint // deadlinetest: the deadline is the expected result; the worker blocked on release keeps Shutdown waiting until it fires
	defer shortCancel()
	require.ErrorIs(handler.Shutdown(shortCtx), context.DeadlineExceeded)

	close(release)
	longCtx, longCancel := context.WithTimeout(t.Context(), time.Second)
	defer longCancel()
	require.NoError(handler.Shutdown(longCtx))
}

func TestApplyConfigCanRaceWithMidStackReads(t *testing.T) {
	handler := New(Deps{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := range 100 {
				handler.ApplyConfig(ConfigSnapshot{AllowMidStackMerges: i%2 == 0})
			}
		}()
		go func() {
			defer wg.Done()
			for range 100 {
				_ = handler.allowMidStackMerges()
			}
		}()
	}
	wg.Wait()
	handler.ApplyConfig(ConfigSnapshot{AllowMidStackMerges: true})
	assert.True(t, handler.allowMidStackMerges())
}

type limitedPullSource struct {
	stubPullProviderSource
	queries []ListQuery
}

func (s *limitedPullSource) ListPulls(_ context.Context, q ListQuery) ([]MergeRequestResponse, error) {
	s.queries = append(s.queries, q)
	var rows []MergeRequestResponse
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

func TestSpokeTitleAndWorkspaceFilterBeforeLimit(t *testing.T) {
	repo := httpapi.RepoRefResponse{Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001)}
	otherRepo := httpapi.RepoRefResponse{Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002)}
	source := &limitedPullSource{}
	subjects := map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{}
	for i := 1; i <= 405; i++ {
		source.rows = append(source.rows, MergeRequestResponse{Number: i, Repo: repo, Title: "matching title"})
		if i <= 200 || i == 203 || i == 204 {
			key := db.WorkspaceSubjectKey{RepoID: 7, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: i}
			subjects[key] = workspaceapi.SubjectActivity{Subject: db.WorkspaceSubjectMetadata{Key: key, Platform: "github", PlatformHost: "github.com", RepoKey: repo.Key}, Workspace: workspaceapi.WorkspaceRef{ID: "workspace", Status: "ready"}}
		}
	}
	source.rows = append(source.rows, MergeRequestResponse{Number: 405, Repo: otherRepo, Title: "matching title"})
	h := New(Deps{ProviderSource: source, WorkspaceSubjects: func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
		return workspaceapi.WorkspaceSubjectSnapshot{Subjects: subjects}, nil
	}})
	t.Run("title without workspace filter", func(t *testing.T) {
		source.queries = nil
		q := ListQuery{TitleContains: "repair", Limit: 10, Offset: 3}
		_, err := h.ListService(t.Context(), q)
		require.NoError(t, err)
		require.Equal(t, []ListQuery{q}, source.queries)
	})
	t.Run("workspace without title filter", func(t *testing.T) {
		source.queries = nil
		rows, err := h.ListService(t.Context(), ListQuery{Attributes: "no_workspace", Limit: 1, Offset: 1})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, 202, rows[0].Number)
		require.Len(t, source.queries, 2)
		for i, q := range source.queries {
			require.Empty(t, q.Attributes)
			require.Equal(t, 200, q.Limit)
			require.Equal(t, i*200, q.Offset)
		}
	})
	t.Run("has_workspace and no_workspace together cancel out", func(t *testing.T) {
		source.queries = nil
		rows, err := h.ListService(t.Context(), ListQuery{Attributes: "has_workspace,no_workspace", Limit: 2})
		require.NoError(t, err)
		require.Len(t, rows, 2)
		require.Equal(t, []ListQuery{{Limit: 2}}, source.queries)
	})
	for _, tc := range []struct {
		attribute string
		offset    int
		want      int
	}{
		{"no_workspace", 1, 202}, {"has_workspace", 201, 204},
	} {
		t.Run(tc.attribute, func(t *testing.T) {
			source.queries = nil
			rows, err := h.ListService(t.Context(), ListQuery{State: "closed", Attributes: tc.attribute, TitleContains: "matching", Limit: 1, Offset: tc.offset})
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, tc.want, rows[0].Number)
			require.Len(t, source.queries, 2)
			for i, q := range source.queries {
				require.Equal(t, "matching", q.TitleContains)
				require.Equal(t, 200, q.Limit)
				require.Equal(t, i*200, q.Offset)
			}
		})
	}
	key := db.WorkspaceSubjectKey{RepoID: 7, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 405}
	subjects = map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{
		key: {Subject: db.WorkspaceSubjectMetadata{Key: key, Platform: "github", PlatformHost: "github.com", RepoKey: repo.Key}, Workspace: workspaceapi.WorkspaceRef{ID: "workspace", Status: "ready"}},
	}
	for _, tc := range []struct {
		name    string
		numbers []int64
		want    int
		calls   int
	}{
		{"all", nil, 1, 1},
		{"intersection", []int64{1, 405}, 1, 1},
		{"no intersection", []int64{1}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source.queries = nil
			rows, err := h.ListService(t.Context(), ListQuery{Attributes: "has_workspace", TitleContains: "matching", Limit: 10, Numbers: tc.numbers})
			require.NoError(t, err)
			require.Len(t, rows, tc.want)
			if tc.want == 0 {
				encoded, err := json.Marshal(rows)
				require.NoError(t, err)
				require.JSONEq(t, `[]`, string(encoded))
			}
			require.Len(t, source.queries, tc.calls)
			if tc.want > 0 {
				require.Equal(t, repo, rows[0].Repo)
				require.Equal(t, []int64{405}, source.queries[0].Numbers)
			}
		})
	}
	t.Run("offset past the end exhausts the pages", func(t *testing.T) {
		subjects = nil
		rows, err := h.ListService(t.Context(), ListQuery{Attributes: "no_workspace", TitleContains: "matching", Limit: 10, Offset: 1000})
		require.NoError(t, err)
		encoded, err := json.Marshal(rows)
		require.NoError(t, err)
		require.JSONEq(t, `[]`, string(encoded))
	})
}

func TestListPullsTitleContainsBeforeLimit(t *testing.T) {
	t.Parallel()
	database := dbtest.Open(t)
	identity := db.GitHubRepoIdentity("github.com", "project-a", "widgets")
	identity.Key = platform.RepositoryIDKey(1)
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(t, err)
	now := time.Now().UTC()
	for i := 1; i <= 12; i++ {
		title := "ordinary change"
		if i == 12 {
			title = "Rare fix"
		}
		_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: int64(i), Number: i, Title: title, Author: "rare", State: db.MergeRequestStateOpen, CreatedAt: now, UpdatedAt: now, LastActivityAt: now.Add(-time.Duration(i) * time.Second)})
		require.NoError(t, err)
	}
	handler := New(Deps{DB: database, Resolver: httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database})})
	result, err := handler.listPulls(t.Context(), &listPullsInput{State: "open", TitleContains: "Rare", Limit: 10})
	require.NoError(t, err)
	require.Len(t, result.Body, 1)
	require.Equal(t, 12, result.Body[0].Number)
}
