package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/issueapi"
	"go.kenn.io/forge/internal/server/itemapi"
	"go.kenn.io/forge/internal/server/mcpapi"
	"go.kenn.io/forge/internal/server/pullapi"
	"go.kenn.io/forge/internal/server/routepolicy"
	"go.kenn.io/forge/internal/server/spokeapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/federationtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/platform"
	"go.kenn.io/kit/stacktest"
)

const (
	proxyTestNodeID = "33333333333333333333333333333333"
	proxyTestHubID  = "44444444444444444444444444444444"
)

type providerPlaneClientFunc func(
	context.Context, federationauth.Scope, *http.Request,
) (*http.Response, error)

func TestHubListPullsPagesLargeResponses(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	var offsets []int
	source := &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(_ context.Context, _ federationauth.Scope, request *http.Request) (*http.Response, error) {
		query := request.URL.Query()
		assert.Equal(t, "closed", query.Get("state"))
		assert.Equal(t, "acme/api", query.Get("repo"))
		limit, err := strconv.Atoi(query.Get("limit"))
		require.NoError(t, err)
		offset, err := strconv.Atoi(query.Get("offset"))
		require.NoError(t, err)
		offsets = append(offsets, offset)
		if limit > 200 {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(io.LimitReader(strings.NewReader(strings.Repeat(" ", 32<<20+1)), 32<<20+1))}, nil
		}
		var rows []map[string]int
		for i := offset; i < min(offset+limit, 450); i++ {
			rows = append(rows, map[string]int{"Number": i + 1})
		}
		body, err := json.Marshal(rows)
		require.NoError(t, err)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
	rows, err := source.ListPulls(t.Context(), pullapi.ListQuery{Repo: "acme/api", State: "closed", Limit: 400, Offset: 10})
	require.NoError(t, err)
	require.Len(t, rows, 400)
	assert.Equal(t, 11, rows[0].Number)
	assert.Equal(t, 410, rows[399].Number)
	assert.Equal(t, []int{10, 210}, offsets)

	offsets = nil
	rows, err = source.ListPulls(t.Context(), pullapi.ListQuery{Repo: "acme/api", State: "closed", Offset: 10})
	require.NoError(t, err)
	require.Len(t, rows, 440)
	assert.Equal(t, 450, rows[439].Number)
	assert.Equal(t, []int{10, 210, 410}, offsets)
}

func (f providerPlaneClientFunc) Do(
	ctx context.Context, scope federationauth.Scope, request *http.Request,
) (*http.Response, error) {
	return f(ctx, scope, request)
}

func TestHubPullTitleFilterForwarding(t *testing.T) {
	source := &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(_ context.Context, scope federationauth.Scope, request *http.Request) (*http.Response, error) {
		require.Equal(t, federationauth.ScopeProviderRead, scope)
		require.Equal(t, "repair & test", request.URL.Query().Get("title_contains"))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
	})}
	_, err := source.ListPulls(t.Context(), pullapi.ListQuery{TitleContains: "repair & test"})
	require.NoError(t, err)
}

func TestSpokeActivityAuthorsCancelsSnapshotOnHubFailure(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	database := dbtest.Open(t)
	srv := New(database, nil, nil, "/", nil, ServerOptions{DisableWorkspaceBackgroundMonitors: true})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })

	// Keep the workspace snapshot waiting for a reader until it is cancelled.
	for range database.ReadDB().Stats().MaxOpenConnections {
		conn, err := database.ReadDB().Conn(t.Context())
		require.NoError(err)
		t.Cleanup(func() { require.NoError(conn.Close()) })
	}
	baseline := database.ReadDB().Stats().WaitCount
	failHub := make(chan struct{})
	srv.providerSource = &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(
		ctx context.Context, _ federationauth.Scope, _ *http.Request,
	) (*http.Response, error) {
		select {
		case <-failHub:
			return nil, providerplane.ErrHubUnavailable
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var callErr error
	go func() {
		_, callErr = srv.activityapi.ListActivityAuthors(ctx, &itemapi.ListActivityAuthorsInput{})
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	if !assert.Eventually(t, func() bool {
		return database.ReadDB().Stats().WaitCount > baseline
	}, 5*time.Second, time.Millisecond) {
		stacktest.Dump(t)
		return
	}
	close(failHub)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		stacktest.Dump(t)
		require.FailNow("activity authors kept waiting for the local snapshot after the hub failed")
	}
	var problem *httpapi.ProblemError
	require.ErrorAs(callErr, &problem)
	assert.Equal(t, httpapi.CodeHubUnavailable, problem.Code)
	require.NoError(ctx.Err())
}

func TestProviderProxyPreservesHubResponse(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	serverfake.RunParallelServerTest(t)

	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, _ *http.Request,
	) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.Header().Set("ETag", `"provider-revision-3"`)
		w.Header().Set("Retry-After", "3")
		w.Header().Set("X-Provider-Safe", "yes")
		w.Header().Set("Connection", "X-Provider-Hop")
		w.Header().Set("X-Provider-Hop", "drop-me")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"code":"staleMutation","detail":"refresh first"}`)
	}))
	t.Cleanup(hub.Close)

	spoke := newProviderProxyTestServer(t, hub, hub.Client(), nil)
	responseReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, spoke.URL+"/api/v1/pulls", nil)
	require.NoError(err)
	httpClient := spoke.Client()
	httpClient.Timeout = 5 * time.Second
	response, err := httpClient.Do(responseReq)
	require.NoError(err)
	t.Cleanup(func() { require.NoError(response.Body.Close()) })
	body, err := io.ReadAll(response.Body)
	require.NoError(err)

	assert.Equal(http.StatusConflict, response.StatusCode)
	assert.Equal("application/problem+json", response.Header.Get("Content-Type"))
	assert.Equal(`"provider-revision-3"`, response.Header.Get("ETag"))
	assert.Equal("3", response.Header.Get("Retry-After"))
	assert.Equal("yes", response.Header.Get("X-Provider-Safe"))
	assert.Empty(response.Header.Get("X-Provider-Hop"))
	assert.JSONEq(`{"code":"staleMutation","detail":"refresh first"}`, string(body))
}

func TestHubUnavailableDoesNotFallBackToLocalProviderHandler(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	serverfake.RunParallelServerTest(t)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(err)
	unreachable := "https://" + listener.Addr().String()
	require.NoError(listener.Close())

	var localReads atomic.Int64
	spoke := newProviderProxyTestServer(
		t, nil, &http.Client{Timeout: time.Second},
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			localReads.Add(1)
			_, _ = io.WriteString(w, `{"source":"local-provider-table"}`)
		}),
	)
	spoke.Config.Handler.(*providerDispatchTestHandler).hubURL = unreachable

	responseReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, spoke.URL+"/api/v1/pulls", nil)
	require.NoError(err)
	httpClient := spoke.Client()
	httpClient.Timeout = 5 * time.Second
	response, err := httpClient.Do(responseReq)
	require.NoError(err)
	defer response.Body.Close()
	var problem httpapi.ProblemError
	require.NoError(json.NewDecoder(response.Body).Decode(&problem))

	assert.Equal(http.StatusServiceUnavailable, response.StatusCode)
	assert.Equal(httpapi.CodeHubUnavailable, problem.Code)
	assert.Zero(localReads.Load())
}

func TestNodeHEADProviderReadUsesHubGETOwnership(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	serverfake.RunParallelServerTest(t)

	var hubReads atomic.Int64
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		hubReads.Add(1)
		assert.Equal(http.MethodHead, r.Method)
		w.Header().Set("X-Provider-Source", "hub")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(hub.Close)

	var localReads atomic.Int64
	spoke := newProviderProxyTestServer(
		t, hub, hub.Client(),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			localReads.Add(1)
			w.Header().Set("X-Provider-Source", "spoke")
		}),
	)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodHead, spoke.URL+"/api/v1/pulls", nil)
	require.NoError(err)
	response, err := spoke.Client().Do(request)
	require.NoError(err)
	defer response.Body.Close()

	assert.Equal(http.StatusOK, response.StatusCode)
	assert.Equal("hub", response.Header.Get("X-Provider-Source"))
	assert.Equal(int64(1), hubReads.Load())
	assert.Zero(localReads.Load())
}

func TestNodeMarkdownImageUsesHubProviderReader(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	var hubReads atomic.Int64
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, request *http.Request,
	) {
		hubReads.Add(1)
		assert.Equal("/api/v1/repo/github/acme/widget/markdown-image", request.URL.Path)
		w.Header().Set("Content-Type", "image/png")
		_, _ = io.WriteString(w, "hub image")
	}))
	t.Cleanup(hub.Close)

	var localReads atomic.Int64
	spoke := newProviderProxyTestServer(
		t, hub, hub.Client(),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			localReads.Add(1)
			http.Error(w, "spoke provider reader unavailable", http.StatusServiceUnavailable)
		}),
	)
	responseReq, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet,
		spoke.URL+"/api/v1/repo/github/acme/widget/markdown-image?source="+
			url.QueryEscape("https://github.com/acme/widget/raw/main/image.png"),
		nil,
	)
	require.NoError(err)
	httpClient := spoke.Client()
	httpClient.Timeout = 5 * time.Second
	response, err := httpClient.Do(responseReq)
	require.NoError(err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(err)

	assert.Equal(http.StatusOK, response.StatusCode)
	assert.Equal("image/png", response.Header.Get("Content-Type"))
	assert.Equal("hub image", string(body))
	assert.Equal(int64(1), hubReads.Load())
	assert.Zero(localReads.Load())
}

func TestHubWorkspaceAutoAssignmentPreservesRepositoryIdentity(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	source := &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(
		_ context.Context, scope federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		assert.Equal(federationauth.ScopeProviderWrite, scope)
		assert.Equal(http.MethodPost, request.Method)
		assert.Equal("/api/v1/federation/provider/workspace-auto-assign", request.URL.Path)
		body, err := io.ReadAll(request.Body)
		require.NoError(err)
		assert.JSONEq(`{"repository":{"provider":"github","platform_host":"github.com","owner":"acme","name":"widget"},"platform_repo_id":1001,"item_type":"pull_request","item_number":7}`, string(body))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewBufferString(`{}`))}, nil
	})}

	err := source.AutoAssignWorkspaceItem(t.Context(), workspaceapi.ProviderWorkspaceItemRequest{
		Repository: providerplane.RepositoryRoute{
			Provider: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget",
		},
		RepoKey: platform.RepositoryIDKey(1001), ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 7,
	})

	require.NoError(err)
}

func TestSpokeUnassignedActivityKeepsMatchingLocalWorkspaceSubject(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, database, _ := setupTestServer(t)
	now := time.Now().UTC().Truncate(time.Second)
	unassignedID := serverfake.SeedPR(t, database, "acme", "widget", 1)
	assignedID := serverfake.SeedPR(t, database, "acme", "widget", 2)
	repo, err := database.GetRepoByIdentity(
		t.Context(), serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"),
	)
	require.NoError(err)
	require.NotNil(repo)
	require.NoError(database.UpdateMergeRequestAssignees(t.Context(), repo.ID, unassignedID, nil))
	require.NoError(database.UpdateMergeRequestAssignees(t.Context(), repo.ID, assignedID, []string{"reviewer"}))

	// Filtering removes subjects from the snapshot it is given, so each read gets its own.
	newSnapshot := func() workspaceapi.WorkspaceSubjectSnapshot {
		snapshot := workspaceapi.WorkspaceSubjectSnapshot{
			Repositories: map[int64]platform.RepositoryIdentity{
				repo.ID: serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget").ProviderIdentity(),
			},
			OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
			Subjects:      map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{},
		}
		for number, workspaceID := range map[int]string{1: "ws-unassigned", 2: "ws-assigned"} {
			key := db.WorkspaceSubjectKey{
				RepoID: repo.ID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: number,
			}
			snapshot.Subjects[key] = workspaceapi.SubjectActivity{
				Subject: db.WorkspaceSubjectMetadata{
					Key: key, Platform: repo.Platform, PlatformHost: repo.PlatformHost,
					RepoKey: repo.Key, RepoOwner: repo.Owner, RepoName: repo.Name,
					RepoPath: repo.RepoPath, Title: "Local workspace", State: "open",
					URL: "https://github.com/acme/widget/pull/1", Author: "author",
				},
				Workspace:  workspaceapi.WorkspaceRef{ID: workspaceID, Status: "ready"},
				ActivityAt: &now,
			}
		}
		return snapshot
	}
	snapshot := newSnapshot()

	assigned, err := srv.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{Assigned: true},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		newSnapshot(),
	)
	require.NoError(err)
	require.Len(assigned.WorkspaceActivity, 1)
	assert.Equal("ws-assigned", assigned.WorkspaceActivity[0].Workspace.ID)

	uninvolved, err := srv.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{NotInvolvesMe: true},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		newSnapshot(),
	)
	require.NoError(err)
	// Only the hub can tell whether a standalone local subject involves the viewer.
	assert.Empty(uninvolved.WorkspaceActivity)

	combined, err := srv.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{Unassigned: true, InvolvesMe: true},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		snapshot,
	)
	require.NoError(err)
	// Only the hub can tell whether a standalone local subject involves the viewer.
	assert.Empty(combined.WorkspaceActivity)

	response, err := srv.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{Unassigned: true},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		snapshot,
	)
	require.NoError(err)
	require.Len(response.WorkspaceActivity, 1)
	assert.Equal(1, response.WorkspaceActivity[0].ItemNumber)
	assert.Equal("ws-unassigned", response.WorkspaceActivity[0].Workspace.ID)
}

func TestSpokeUnassignedActivityUsesHubAssignmentWithoutLocalProviderRows(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hub, hubDatabase, _ := setupTestServer(t)
	unassignedIssueID := serverfake.SeedIssue(t, hubDatabase, "acme", "widget", 7, "open")
	assignedIssueID := serverfake.SeedIssue(t, hubDatabase, "acme", "widget", 8, "open")
	hubRepo, err := hubDatabase.GetRepoByIdentity(
		t.Context(), serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"),
	)
	require.NoError(err)
	require.NotNil(hubRepo)
	require.NoError(hubDatabase.UpdateIssueAssignees(
		t.Context(), hubRepo.ID, unassignedIssueID, nil,
	))
	require.NoError(hubDatabase.UpdateIssueAssignees(
		t.Context(), hubRepo.ID, assignedIssueID, []string{"reviewer"},
	))

	spoke, spokeDatabase, _ := setupTestServer(t)
	spokeRepoID, err := reposeed.Seed(t.Context(), spokeDatabase, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	spoke.providerSource = &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(
		_ context.Context, scope federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		assert.Equal(federationauth.ScopeProviderRead, scope)
		request.Host = "127.0.0.1"
		request.RemoteAddr = "127.0.0.1:1234"
		recorder := httptest.NewRecorder()
		hub.ServeHTTP(recorder, request)
		assert.Equal(http.StatusOK, recorder.Code, recorder.Body.String())
		return recorder.Result(), nil
	})}

	snapshot := workspaceapi.WorkspaceSubjectSnapshot{
		Repositories: map[int64]platform.RepositoryIdentity{
			spokeRepoID: serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget").ProviderIdentity(),
		},
		OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{
			{
				RepoID: spokeRepoID, ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 7,
			}: {ID: "ws-issue", Status: "ready"},
			{
				RepoID: spokeRepoID, ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 8,
			}: {ID: "ws-assigned-issue", Status: "ready"},
		},
		Subjects: map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{},
	}

	response, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{Unassigned: true},
		itemapi.ActivityResponse{
			Items: []itemapi.ActivityItemResponse{
				{
					Repo: itemapi.ActivityRepoRefResponse{
						Provider: "github", PlatformHost: "github.com",
						Key: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
					},
					ItemType: "issue", ItemNumber: 7,
				},
				{
					Repo: itemapi.ActivityRepoRefResponse{
						Provider: "github", PlatformHost: "github.com",
						Key: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
					},
					ItemType: "issue", ItemNumber: 8,
				},
			},
			UseWorkspaceActivityForRecency: true,
		},
		snapshot,
	)
	require.NoError(err)
	require.Len(response.Items, 2)
	require.NotNil(response.Items[0].Workspace)
	assert.Equal("ws-issue", response.Items[0].Workspace.ID)
	assert.Nil(response.Items[1].Workspace)
	require.Empty(response.WorkspaceActivity)
}

func TestSpokeHideDraftsUsesHubDraftStateForLocalWorkspaceSubjects(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hub, hubDatabase, _ := setupTestServer(t)
	serverfake.SeedPR(t, hubDatabase, "acme", "widget", 9, func(pr *db.MergeRequest) { pr.IsDraft = true })
	serverfake.SeedPR(t, hubDatabase, "acme", "widget", 10)

	spoke, spokeDatabase, _ := setupTestServer(t)
	spokeRepoID, err := reposeed.Seed(t.Context(), spokeDatabase, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	spoke.providerSource = &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(
		_ context.Context, scope federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		assert.Equal(federationauth.ScopeProviderRead, scope)
		request.Host = "127.0.0.1"
		request.RemoteAddr = "127.0.0.1:1234"
		recorder := httptest.NewRecorder()
		hub.ServeHTTP(recorder, request)
		assert.Equal(http.StatusOK, recorder.Code, recorder.Body.String())
		return recorder.Result(), nil
	})}

	now := time.Now().UTC().Truncate(time.Second)
	snapshot := workspaceapi.WorkspaceSubjectSnapshot{
		Repositories: map[int64]platform.RepositoryIdentity{
			spokeRepoID: serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget").ProviderIdentity(),
		},
		OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
		Subjects:      map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{},
	}
	for _, number := range []int{9, 10} {
		key := db.WorkspaceSubjectKey{
			RepoID: spokeRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: number,
		}
		snapshot.Subjects[key] = workspaceapi.SubjectActivity{
			Subject: db.WorkspaceSubjectMetadata{
				Key: key, Platform: "github", PlatformHost: "github.com",
				RepoKey:   platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
				RepoOwner: "acme", RepoName: "widget", RepoPath: "acme/widget",
			},
			Workspace:  workspaceapi.WorkspaceRef{ID: "ws-" + strconv.Itoa(number), Status: "ready"},
			ActivityAt: &now,
		}
	}

	unfiltered, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		snapshot,
	)
	require.NoError(err)
	assert.Len(unfiltered.WorkspaceActivity, 2)

	response, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{HideDrafts: true},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		snapshot,
	)
	require.NoError(err)
	require.Len(response.WorkspaceActivity, 1)
	assert.Equal(10, response.WorkspaceActivity[0].ItemNumber)
}

// Only the hub classifies forks and matches pull request filters, so a spoke takes both
// from the hub's rows for the same items, and pull request filters leave issues alone.
func TestSpokeTakesForkKindAndPullFilterMatchesFromHubRows(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hub, _, _ := setupTestServer(t)
	spoke, spokeDatabase, _ := setupTestServer(t)
	spokeRepoID, err := reposeed.Seed(t.Context(), spokeDatabase, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	spoke.providerSource = &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(
		_ context.Context, _ federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		request.Host = "127.0.0.1"
		request.RemoteAddr = "127.0.0.1:1234"
		recorder := httptest.NewRecorder()
		hub.ServeHTTP(recorder, request)
		return recorder.Result(), nil
	})}

	now := time.Now().UTC().Truncate(time.Second)
	repoKey := platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget"))
	snapshot := workspaceapi.WorkspaceSubjectSnapshot{
		Repositories: map[int64]platform.RepositoryIdentity{
			spokeRepoID: serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget").ProviderIdentity(),
		},
		OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
		Subjects:      map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{},
	}
	for number, itemType := range map[int]string{9: db.WorkspaceItemTypePullRequest, 10: db.WorkspaceItemTypePullRequest, 11: db.WorkspaceItemTypeIssue} {
		key := db.WorkspaceSubjectKey{RepoID: spokeRepoID, ItemType: itemType, ItemNumber: number}
		snapshot.Subjects[key] = workspaceapi.SubjectActivity{
			Subject: db.WorkspaceSubjectMetadata{
				Key: key, Platform: "github", PlatformHost: "github.com", RepoKey: repoKey,
				RepoOwner: "acme", RepoName: "widget", RepoPath: "acme/widget", State: "open",
			},
			Workspace:  workspaceapi.WorkspaceRef{ID: "ws-" + strconv.Itoa(number), Status: "ready"},
			ActivityAt: &now,
		}
	}
	// Pull request 12 is a fork with only recent workspace output, so the hub has no row for it.
	forkKey := db.WorkspaceSubjectKey{RepoID: spokeRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 12}
	snapshot.Subjects[forkKey] = workspaceapi.SubjectActivity{
		Subject: db.WorkspaceSubjectMetadata{
			Key: forkKey, Platform: "github", PlatformHost: "github.com", RepoKey: repoKey,
			RepoOwner: "acme", RepoName: "widget", RepoPath: "acme/widget", State: "open",
		},
		Workspace:    workspaceapi.WorkspaceRef{ID: "ws-12", Status: "ready"},
		ActivityAt:   &now,
		HeadRepoKind: "fork",
	}
	// The hub's filtered response names only pull request 9, a fork.
	hubResponse := itemapi.ActivityResponse{
		ItemActivity: []itemapi.ActivitySubjectResponse{{
			Repo:     itemapi.ActivityRepoRefResponse{Provider: "github", PlatformHost: "github.com", Key: repoKey},
			ItemType: "pr", ItemNumber: 9, HeadRepoKind: pullapi.HeadRepoKindFork,
		}},
		UseWorkspaceActivityForRecency: true,
	}
	listed := func(input *itemapi.ListActivityInput) map[int]pullapi.HeadRepoKind {
		response, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(t.Context(), input, hubResponse, snapshot)
		require.NoError(err)
		kinds := map[int]pullapi.HeadRepoKind{}
		for _, subject := range response.WorkspaceActivity {
			kinds[subject.ItemNumber] = subject.HeadRepoKind
		}
		return kinds
	}

	assert.Equal(map[int]pullapi.HeadRepoKind{9: pullapi.HeadRepoKindFork, 10: "", 11: "", 12: pullapi.HeadRepoKindFork},
		listed(&itemapi.ListActivityInput{}), "a pull request the hub has no row for keeps its workspace's classification")
	assert.Equal(map[int]pullapi.HeadRepoKind{9: pullapi.HeadRepoKindFork, 11: ""}, listed(&itemapi.ListActivityInput{Attributes: "approved"}),
		"a pull request the hub's filtered rows leave out cannot be shown to match, and issues stay")
	assert.Equal(map[int]pullapi.HeadRepoKind{9: pullapi.HeadRepoKindFork, 10: "", 12: pullapi.HeadRepoKindFork},
		listed(&itemapi.ListActivityInput{HideBotAuthoredIssues: true}),
		"an issue filter needs the hub's row for an issue and leaves pull requests alone")
	assert.Equal(map[int]pullapi.HeadRepoKind{9: pullapi.HeadRepoKindFork},
		listed(&itemapi.ListActivityInput{Labels: []string{"bug"}}),
		"a label filter needs the hub's row for both item types")
}

// A spoke without local provider copies takes each workspace subject's state and author from
// the hub, so State Closed and Bots required keep the subjects they match.
func TestSpokeUsesHubStateAndAuthorForLocalWorkspaceSubjects(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hub, hubDatabase, _ := setupTestServer(t)
	serverfake.SeedPR(t, hubDatabase, "acme", "widget", 9, func(pr *db.MergeRequest) { pr.State = db.MergeRequestStateMerged })
	serverfake.SeedPR(t, hubDatabase, "acme", "widget", 10, func(pr *db.MergeRequest) { pr.Author = "renovate[bot]" })

	spoke, spokeDatabase, _ := setupTestServer(t)
	spokeRepoID, err := reposeed.Seed(t.Context(), spokeDatabase, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	spoke.providerSource = &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(
		_ context.Context, _ federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		request.Host = "127.0.0.1"
		request.RemoteAddr = "127.0.0.1:1234"
		recorder := httptest.NewRecorder()
		hub.ServeHTTP(recorder, request)
		return recorder.Result(), nil
	})}

	now := time.Now().UTC().Truncate(time.Second)
	snapshot := workspaceapi.WorkspaceSubjectSnapshot{
		Repositories: map[int64]platform.RepositoryIdentity{
			spokeRepoID: serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget").ProviderIdentity(),
		},
		OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
		Subjects:      map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{},
	}
	// The spoke has no provider copies, so its own metadata carries no state or author.
	for _, number := range []int{9, 10} {
		key := db.WorkspaceSubjectKey{RepoID: spokeRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: number}
		snapshot.Subjects[key] = workspaceapi.SubjectActivity{
			Subject: db.WorkspaceSubjectMetadata{
				Key: key, Platform: "github", PlatformHost: "github.com",
				RepoKey:   platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
				RepoOwner: "acme", RepoName: "widget", RepoPath: "acme/widget",
			},
			Workspace:  workspaceapi.WorkspaceRef{ID: "ws-" + strconv.Itoa(number), Status: "ready"},
			ActivityAt: &now,
		}
	}
	listed := func(input *itemapi.ListActivityInput) map[int][2]string {
		response, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(
			t.Context(), input, itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true}, snapshot,
		)
		require.NoError(err)
		subjects := map[int][2]string{}
		for _, subject := range response.WorkspaceActivity {
			subjects[subject.ItemNumber] = [2]string{subject.ItemState, subject.ItemAuthor}
		}
		return subjects
	}

	assert.Equal(map[int][2]string{9: {"merged", "testuser"}}, listed(&itemapi.ListActivityInput{ClosedMerged: true}))
	assert.Equal(map[int][2]string{10: {"open", "renovate[bot]"}}, listed(&itemapi.ListActivityInput{Bots: true}))
	assert.Equal(map[int][2]string{9: {"merged", "testuser"}}, listed(&itemapi.ListActivityInput{HideBots: true}))
}

// The hub decides what a search matches and what an item is called now, so a
// spoke's workspace rows follow the hub's rows and titles, not its own copies.
func TestSpokeWorkspaceActivityFollowsHubSearchAndTitles(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	hub, hubDatabase, _ := setupTestServerWithMock(t, &serverfake.MockGH{
		AuthenticatedViewerLoginFn: func(context.Context) (string, error) { return "viewer", nil },
	})
	now := time.Now().UTC().Truncate(time.Second)
	old := now.AddDate(0, 0, -30)
	// Pull requests 7 and 8 have a recent matching comment. Pull request 9 and
	// issue 10 have only recent workspace output, so the hub has no row for them.
	for _, number := range []int{7, 8, 9} {
		prID := serverfake.SeedPR(t, hubDatabase, "acme", "widget", number, func(pr *db.MergeRequest) {
			pr.Title, pr.Author = "Indexing", "lee"
			pr.CreatedAt, pr.UpdatedAt, pr.LastActivityAt = old, old, old
		})
		if number == 9 {
			continue
		}
		require.NoError(t, hubDatabase.UpsertMREvents(t.Context(), []db.MREvent{{
			MergeRequestID: prID, EventType: "issue_comment", Author: "kim", Body: "fix quartz",
			CreatedAt: now.Add(-time.Duration(number) * time.Minute), DedupeKey: "comment-" + strconv.Itoa(number),
		}}))
	}
	hubRepo, err := hubDatabase.GetRepoByIdentity(t.Context(), serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(t, err)
	require.NotNil(t, hubRepo)
	assigned, err := hubDatabase.GetMergeRequestByRepoIDAndNumber(t.Context(), hubRepo.ID, 8)
	require.NoError(t, err)
	require.NoError(t, hubDatabase.UpdateMergeRequestAssignees(t.Context(), hubRepo.ID, assigned.ID, []string{"viewer"}))
	_, err = hubDatabase.UpsertIssue(t.Context(), &db.Issue{
		RepoID: hubRepo.ID, PlatformID: 10000, Number: 10, URL: "https://github.com/acme/widget/issues/10",
		Title: "Indexing", Author: "lee", State: "open", CreatedAt: old, UpdatedAt: old, LastActivityAt: old,
	})
	require.NoError(t, err)

	spoke, spokeDatabase, _ := setupTestServer(t)
	spokeRepoID, err := reposeed.Seed(t.Context(), spokeDatabase, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(t, err)
	spoke.providerSource = &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(
		_ context.Context, _ federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		request.Host = "127.0.0.1"
		request.RemoteAddr = "127.0.0.1:1234"
		recorder := httptest.NewRecorder()
		hub.ServeHTTP(recorder, request)
		return recorder.Result(), nil
	})}
	// Every local copy is outdated. The hub does not know pull request 11.
	newSnapshot := func() workspaceapi.WorkspaceSubjectSnapshot {
		snapshot := workspaceapi.WorkspaceSubjectSnapshot{
			Repositories: map[int64]platform.RepositoryIdentity{
				spokeRepoID: serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget").ProviderIdentity(),
			},
			OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
			Subjects:      map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{},
		}
		for number, itemType := range map[int]string{
			7: db.WorkspaceItemTypePullRequest, 8: db.WorkspaceItemTypePullRequest, 9: db.WorkspaceItemTypePullRequest,
			10: db.WorkspaceItemTypeIssue, 11: db.WorkspaceItemTypePullRequest,
		} {
			key := db.WorkspaceSubjectKey{RepoID: spokeRepoID, ItemType: itemType, ItemNumber: number}
			snapshot.Subjects[key] = workspaceapi.SubjectActivity{
				Subject: db.WorkspaceSubjectMetadata{
					Key: key, Platform: "github", PlatformHost: "github.com",
					RepoKey:   platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
					RepoOwner: "acme", RepoName: "widget", RepoPath: "acme/widget",
					Title: "Planning", Author: "sam", State: "closed",
				},
				Workspace:  workspaceapi.WorkspaceRef{ID: "ws-" + strconv.Itoa(number), Status: "ready"},
				ActivityAt: &now,
			}
		}
		return snapshot
	}
	read := func(t *testing.T, input itemapi.ListActivityInput) (map[int]string, string) {
		t.Helper()
		response, err := spoke.providerSource.ListActivity(t.Context(), &input)
		require.NoError(t, err)
		response.UseWorkspaceActivityForRecency = true
		response, err = spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(t.Context(), &input, response, newSnapshot())
		require.NoError(t, err)
		rows := map[int]string{}
		for _, subject := range response.WorkspaceActivity {
			rows[subject.ItemNumber] = strings.Join([]string{subject.ItemType, subject.ItemTitle, subject.ItemAuthor, subject.ItemState}, " ")
		}
		return rows, response.NextSubjectCursor
	}

	const pull, issue, unknown = "pr Indexing lee open", "issue Indexing lee open", "pr Planning sam closed"
	for _, test := range []struct {
		name     string
		input    itemapi.ListActivityInput
		expected map[int]string
	}{
		{"no search shows the hub's fields", itemapi.ListActivityInput{}, map[int]string{7: pull, 8: pull, 9: pull, 10: issue, 11: unknown}},
		{"a comment the hub returned", itemapi.ListActivityInput{Search: "quartz"}, map[int]string{7: pull, 8: pull}},
		{"the current title", itemapi.ListActivityInput{Search: "indexing"}, map[int]string{7: pull, 8: pull, 9: pull, 10: issue}},
		{"an outdated title matches only what the hub cannot name", itemapi.ListActivityInput{Search: "planning"}, map[int]string{11: unknown}},
		{"no match", itemapi.ListActivityInput{Search: "missing"}, map[int]string{}},
		{"a comment match with an excluded title", itemapi.ListActivityInput{Search: "quartz !indexing"}, map[int]string{}},
		{"a comment match by the item's author", itemapi.ListActivityInput{Search: "quartz", Author: "lee"}, map[int]string{7: pull, 8: pull}},
		{"a comment match by the outdated author", itemapi.ListActivityInput{Search: "quartz", Author: "sam"}, map[int]string{}},
		{"a comment match by the commenter", itemapi.ListActivityInput{Search: "quartz", Author: "kim"}, map[int]string{}},
		{"a comment match in the wrong state", itemapi.ListActivityInput{Search: "quartz", ClosedMerged: true}, map[int]string{}},
		{"a comment match without the label", itemapi.ListActivityInput{Search: "quartz", Labels: []string{"bug"}}, map[int]string{}},
		{"items the hub says do not involve the viewer", itemapi.ListActivityInput{NotInvolvesMe: true}, map[int]string{7: pull}},
		{"items the hub says involve the viewer", itemapi.ListActivityInput{InvolvesMe: true}, map[int]string{8: pull}},
	} {
		t.Run(test.name, func(t *testing.T) {
			rows, _ := read(t, test.input)
			assert.Equal(t, test.expected, rows)
		})
	}

	t.Run("each page carries the workspaces of its own items", func(t *testing.T) {
		first, cursor := read(t, itemapi.ListActivityInput{Search: "quartz", Limit: 1})
		assert.Equal(t, map[int]string{7: pull}, first)
		require.NotEmpty(t, cursor)
		second, _ := read(t, itemapi.ListActivityInput{Search: "quartz", Limit: 1, SubjectBefore: cursor})
		assert.Equal(t, map[int]string{8: pull}, second)
	})
}

func TestSpokeFiltersLocalWorkspaceSubjectsByGitHubTeamAndOrg(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	now := time.Now().UTC().Truncate(time.Second)

	hub, hubDB, _ := setupTestServer(t)
	hub.cfg = &config.Config{Repos: []config.Repo{
		{Owner: "acme", Name: "widget"},
		{Owner: "acme", Name: "enterprise", PlatformHost: "ghe.example.com"},
	}}
	serverfake.SeedPR(t, hubDB, "acme", "widget", 1, func(pr *db.MergeRequest) { pr.Author = "alice" })
	serverfake.SeedPR(t, hubDB, "acme", "widget", 2, func(pr *db.MergeRequest) { pr.Author = "outsider" })

	gheHubRepoID, err := reposeed.Seed(t.Context(), hubDB, serverfake.VerifiedGitHubRepoIdentity("ghe.example.com", "acme", "enterprise"))
	require.NoError(err)
	_, err = hubDB.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: gheHubRepoID, Number: 3, Title: "GHE change", Author: "alice",
		State: db.MergeRequestStateOpen, HeadBranch: "ghe-pr", BaseBranch: "main",
		URL: "https://ghe.example.com/acme/enterprise/pull/3", CreatedAt: now, UpdatedAt: now,
	})
	require.NoError(err)
	glHubRepoID, err := reposeed.Seed(t.Context(), hubDB, db.RepoIdentity{
		Platform: "gitlab", PlatformHost: "gitlab.com", Key: platform.RepositoryIDKey(9001),
		Owner: "acme", Name: "gl-widget", RepoPath: "acme/gl-widget",
	})
	require.NoError(err)
	_, err = hubDB.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: glHubRepoID, Number: 4, Title: "GL change", Author: "alice",
		State: db.MergeRequestStateOpen, HeadBranch: "gl-mr", BaseBranch: "main",
		URL: "https://gitlab.com/acme/gl-widget/-/merge_requests/4", CreatedAt: now, UpdatedAt: now,
	})
	require.NoError(err)

	// Seed cached team and org membership on the hub for github.com only.
	require.NoError(hubDB.ReplaceGitHubOrgTeams(t.Context(), "github.com", "acme", []db.GitHubOrgTeam{{Slug: "payments", Name: "Payments"}}, now))
	require.NoError(hubDB.ReplaceGitHubTeamMembers(t.Context(), "github.com", "acme", "payments", []string{"alice"}, now))
	require.NoError(hubDB.ReplaceGitHubOrgTeams(t.Context(), "ghe.example.com", "acme", nil, now))
	require.NoError(hubDB.ReplaceGitHubOrgMembers(t.Context(), "github.com", "acme", []string{"alice"}, now))
	require.NoError(hubDB.ReplaceGitHubOrgMembers(t.Context(), "ghe.example.com", "acme", nil, now))

	spoke, spokeDB, _ := setupTestServer(t)
	ghRepoID, err := reposeed.Seed(t.Context(), spokeDB, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	gheRepoID, err := reposeed.Seed(t.Context(), spokeDB, serverfake.VerifiedGitHubRepoIdentity("ghe.example.com", "acme", "enterprise"))
	require.NoError(err)
	glRepoID, err := reposeed.Seed(t.Context(), spokeDB, db.RepoIdentity{
		Platform: "gitlab", PlatformHost: "gitlab.com", Key: platform.RepositoryIDKey(9001),
		Owner: "acme", Name: "gl-widget", RepoPath: "acme/gl-widget",
	})
	require.NoError(err)
	spoke.providerSource = &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(
		_ context.Context, _ federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		request.Host = "127.0.0.1"
		request.RemoteAddr = "127.0.0.1:1234"
		recorder := httptest.NewRecorder()
		hub.ServeHTTP(recorder, request)
		return recorder.Result(), nil
	})}

	ghKey := platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget"))
	gheKey := platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "enterprise"))
	glKey := platform.RepositoryIDKey(9001)
	snapshot := workspaceapi.WorkspaceSubjectSnapshot{
		Repositories: map[int64]platform.RepositoryIdentity{
			ghRepoID:  {Provider: "github", PlatformHost: "github.com", Key: ghKey},
			gheRepoID: {Provider: "github", PlatformHost: "ghe.example.com", Key: gheKey},
			glRepoID:  {Provider: "gitlab", PlatformHost: "gitlab.com", Key: glKey},
		},
		OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
		Subjects: map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{
			{RepoID: ghRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 1}: {
				Subject: db.WorkspaceSubjectMetadata{
					Key:      db.WorkspaceSubjectKey{RepoID: ghRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 1},
					Platform: "github", PlatformHost: "github.com", RepoKey: ghKey,
					RepoOwner: "acme", RepoName: "widget", RepoPath: "acme/widget", State: "open",
				},
				Workspace: workspaceapi.WorkspaceRef{ID: "ws-1", Status: "ready"}, ActivityAt: &now,
			},
			{RepoID: ghRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 2}: {
				Subject: db.WorkspaceSubjectMetadata{
					Key:      db.WorkspaceSubjectKey{RepoID: ghRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 2},
					Platform: "github", PlatformHost: "github.com", RepoKey: ghKey,
					RepoOwner: "acme", RepoName: "widget", RepoPath: "acme/widget", State: "open",
				},
				Workspace: workspaceapi.WorkspaceRef{ID: "ws-2", Status: "ready"}, ActivityAt: &now,
			},
			{RepoID: gheRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 3}: {
				Subject: db.WorkspaceSubjectMetadata{
					Key:      db.WorkspaceSubjectKey{RepoID: gheRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 3},
					Platform: "github", PlatformHost: "ghe.example.com", RepoKey: gheKey,
					RepoOwner: "acme", RepoName: "enterprise", RepoPath: "acme/enterprise", State: "open",
				},
				Workspace: workspaceapi.WorkspaceRef{ID: "ws-3", Status: "ready"}, ActivityAt: &now,
			},
			{RepoID: glRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 4}: {
				Subject: db.WorkspaceSubjectMetadata{
					Key:      db.WorkspaceSubjectKey{RepoID: glRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 4},
					Platform: "gitlab", PlatformHost: "gitlab.com", RepoKey: glKey,
					RepoOwner: "acme", RepoName: "gl-widget", RepoPath: "acme/gl-widget", State: "open",
				},
				Workspace: workspaceapi.WorkspaceRef{ID: "ws-4", Status: "ready"}, ActivityAt: &now,
			},
		},
	}

	// Empty hub ActivityResponse simulates provider activity predating the search window.
	listed := func(input *itemapi.ListActivityInput, hubResp itemapi.ActivityResponse) []int {
		hubResp.UseWorkspaceActivityForRecency = true
		response, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(t.Context(), input, hubResp, snapshot)
		require.NoError(err)
		nums := make([]int, 0, len(response.WorkspaceActivity))
		for _, subject := range response.WorkspaceActivity {
			nums = append(nums, subject.ItemNumber)
		}
		return nums
	}

	assert.ElementsMatch([]int{1}, listed(&itemapi.ListActivityInput{Search: "@acme/payments"}, itemapi.ActivityResponse{}),
		"team filter keeps github.com teammate without requiring a hub activity row and isolates GHE/GitLab")
	assert.ElementsMatch([]int{1, 2, 3, 4}, listed(&itemapi.ListActivityInput{Search: "!@acme/unknown"}, itemapi.ActivityResponse{}),
		"negated unknown team preserves workspace-only subjects outside the hub activity window")
	assert.ElementsMatch([]int{2, 3, 4}, listed(&itemapi.ListActivityInput{Search: "!@acme/payments"}, itemapi.ActivityResponse{}),
		"negated team excludes only matching github.com members")
	assert.ElementsMatch([]int{1}, listed(&itemapi.ListActivityInput{Search: "@acme"}, itemapi.ActivityResponse{}),
		"bare @org matches github.com org members")
	assert.ElementsMatch([]int{2}, listed(&itemapi.ListActivityInput{Search: "@outsider"}, itemapi.ActivityResponse{}),
		"bare @user falls back to matching author login directly")

	// Independent parent filters (such as labels) still require a matching hub row.
	assert.Empty(listed(&itemapi.ListActivityInput{
		Search: "@acme/payments",
		Labels: []string{"bug"},
	}, itemapi.ActivityResponse{}))
	assert.ElementsMatch([]int{1}, listed(&itemapi.ListActivityInput{
		Search: "@acme/payments",
		Labels: []string{"bug"},
	}, itemapi.ActivityResponse{
		ItemActivity: []itemapi.ActivitySubjectResponse{{
			Repo:     itemapi.ActivityRepoRefResponse{Provider: "github", PlatformHost: "github.com", Key: ghKey},
			ItemType: "pr", ItemNumber: 1,
		}},
	}))

	// When the hub team membership endpoint returns an actionable ProblemError,
	// the spoke forwards that problem instead of replacing it with a generic 500.
	hub.cfg.Repos = append(hub.cfg.Repos, config.Repo{Owner: "deniedorg", Name: "secret"})
	_, err = spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{Search: "@deniedorg/team"},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		snapshot,
	)
	var problem *httpapi.ProblemError
	require.ErrorAs(err, &problem)
	assert.NotEqual(http.StatusInternalServerError, problem.Status)
}

func TestSpokeHideMergeQueuedUsesHubStateForLocalWorkspaceSubjects(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hub, hubDatabase, _ := setupTestServer(t)
	var hubRepoID int64
	serverfake.SeedPR(t, hubDatabase, "acme", "widget", 9, func(pr *db.MergeRequest) { hubRepoID = pr.RepoID })
	_, err := hubDatabase.UpsertMergeQueueState(t.Context(), hubRepoID, db.MergeQueueState{
		Number: 9, Queued: true, ObservedAt: time.Now().UTC(),
	})
	require.NoError(err)
	serverfake.SeedPR(t, hubDatabase, "acme", "widget", 10)
	// The hub has provider auto-merge on for 11, so it waits to merge after CI.
	serverfake.SeedPR(t, hubDatabase, "acme", "widget", 11, func(pr *db.MergeRequest) { pr.AutoMergeEnabled = true })

	spoke, spokeDatabase, _ := setupTestServer(t)
	spokeRepoID, err := reposeed.Seed(t.Context(), spokeDatabase, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	spoke.providerSource = &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(
		_ context.Context, scope federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		assert.Equal(federationauth.ScopeProviderRead, scope)
		request.Host = "127.0.0.1"
		request.RemoteAddr = "127.0.0.1:1234"
		recorder := httptest.NewRecorder()
		hub.ServeHTTP(recorder, request)
		assert.Equal(http.StatusOK, recorder.Code, recorder.Body.String())
		return recorder.Result(), nil
	})}

	now := time.Now().UTC().Truncate(time.Second)
	snapshot := workspaceapi.WorkspaceSubjectSnapshot{
		Repositories: map[int64]platform.RepositoryIdentity{
			spokeRepoID: serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget").ProviderIdentity(),
		},
		OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
		Subjects:      map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{},
	}
	for _, number := range []int{9, 10, 11} {
		key := db.WorkspaceSubjectKey{
			RepoID: spokeRepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: number,
		}
		snapshot.Subjects[key] = workspaceapi.SubjectActivity{
			Subject: db.WorkspaceSubjectMetadata{
				Key: key, Platform: "github", PlatformHost: "github.com",
				RepoKey:   platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
				RepoOwner: "acme", RepoName: "widget", RepoPath: "acme/widget",
			},
			Workspace:  workspaceapi.WorkspaceRef{ID: "ws-" + strconv.Itoa(number), Status: "ready"},
			ActivityAt: &now,
		}
	}

	unfiltered, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		snapshot,
	)
	require.NoError(err)
	assert.Len(unfiltered.WorkspaceActivity, 3)

	response, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{HideMergeQueued: true},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		snapshot,
	)
	require.NoError(err)
	require.Len(response.WorkspaceActivity, 1)
	assert.Equal(10, response.WorkspaceActivity[0].ItemNumber)

	only, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{MergeQueued: true},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		snapshot,
	)
	require.NoError(err)
	numbers := []int{}
	for _, subject := range only.WorkspaceActivity {
		numbers = append(numbers, subject.ItemNumber)
	}
	assert.ElementsMatch([]int{9, 11}, numbers)
}

func TestSpokeActivityUsesHubPrivacyForLocalWorkspaceSubjects(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hub, hubDatabase, _ := setupTestServer(t)
	serverfake.SeedPR(t, hubDatabase, "acme", "widget", 9)
	repoKey := platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget"))
	hubRepo, err := hubDatabase.GetRepositoryByProviderID(t.Context(), platform.RepositoryIdentity{
		Provider: "github", PlatformHost: "github.com", Key: repoKey,
	})
	require.NoError(err)
	require.NotNil(hubRepo)
	require.NoError(hubDatabase.UpdateRepoProviderObservation(
		t.Context(), hubRepo.Repository.ID, db.RepoProviderMetadata{Private: new(true)}, nil, nil,
	))

	spoke, spokeDatabase, _ := setupTestServer(t)
	spokeRepoID, err := reposeed.Seed(t.Context(), spokeDatabase, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	spoke.providerSource = &spokeapi.HubProviderSource{Client: providerPlaneClientFunc(func(
		_ context.Context, _ federationauth.Scope, request *http.Request,
	) (*http.Response, error) {
		request.Host = "127.0.0.1"
		request.RemoteAddr = "127.0.0.1:1234"
		recorder := httptest.NewRecorder()
		hub.ServeHTTP(recorder, request)
		assert.Equal(http.StatusOK, recorder.Code, recorder.Body.String())
		return recorder.Result(), nil
	})}

	now := time.Now().UTC().Truncate(time.Second)
	snapshot := workspaceapi.WorkspaceSubjectSnapshot{
		Repositories: map[int64]platform.RepositoryIdentity{
			spokeRepoID: serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget").ProviderIdentity(),
		},
		OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
		Subjects:      map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{},
	}
	for _, subject := range []struct {
		itemType string
		number   int
		private  *bool
	}{
		{db.WorkspaceItemTypePullRequest, 9, new(false)},
		{db.WorkspaceItemTypeIssue, 11, nil},
	} {
		key := db.WorkspaceSubjectKey{RepoID: spokeRepoID, ItemType: subject.itemType, ItemNumber: subject.number}
		snapshot.Subjects[key] = workspaceapi.SubjectActivity{
			Subject: db.WorkspaceSubjectMetadata{
				Key: key, Platform: "github", PlatformHost: "github.com", RepoKey: repoKey,
				RepoOwner: "acme", RepoName: "widget", RepoPath: "acme/widget", RepoPrivate: subject.private,
			},
			Workspace:  workspaceapi.WorkspaceRef{ID: "ws-" + strconv.Itoa(subject.number), Status: "ready"},
			ActivityAt: &now,
		}
	}

	response, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		t.Context(),
		&itemapi.ListActivityInput{},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		snapshot,
	)
	require.NoError(err)

	require.Len(response.WorkspaceActivity, 2)
	for _, subject := range response.WorkspaceActivity {
		assert.Equal(new(true), subject.Repo.Private, "%s #%d takes the hub's privacy", subject.ItemType, subject.ItemNumber)
	}
}

// A spoke's own label rows can predate the hub owning its provider data, so
// they must not reach Activity, where they would outrank the hub's labels.
func TestSpokeActivityWorkspaceSubjectsIgnoreLocalLabels(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	spoke, spokeDatabase, _ := setupTestServer(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	repo, err := spokeDatabase.GetRepoByIdentity(ctx, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	require.NotNil(repo)
	prID, err := spokeDatabase.UpsertMergeRequest(ctx, &db.MergeRequest{
		RepoID: repo.ID, PlatformID: 901, Number: 9,
		URL: "https://github.com/acme/widget/pull/9", Title: "Change",
		Author: "alice", State: db.MergeRequestStateOpen,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	require.NoError(spokeDatabase.ReplaceMergeRequestLabels(ctx, repo.ID, prID, []db.Label{
		{PlatformID: 11, Name: "stale", Color: "d73a4a", UpdatedAt: now},
	}))

	key := db.WorkspaceSubjectKey{RepoID: repo.ID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 9}
	snapshot := workspaceapi.WorkspaceSubjectSnapshot{
		OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
		Subjects: map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{key: {
			Subject: db.WorkspaceSubjectMetadata{
				Key: key, Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget", RepoPath: "acme/widget",
			},
			Workspace:  workspaceapi.WorkspaceRef{ID: "ws-9", Status: "ready"},
			ActivityAt: &now,
		}},
	}

	response, err := spoke.activityapi.OverlayLocalActivityWorkspaceSnapshot(
		ctx,
		&itemapi.ListActivityInput{},
		itemapi.ActivityResponse{UseWorkspaceActivityForRecency: true},
		snapshot,
	)
	require.NoError(err)
	require.Len(response.WorkspaceActivity, 1)
	assert.Empty(t, response.WorkspaceActivity[0].Labels)
}

func TestNodeServerRoutesProviderReadsWithoutUsingLocalTables(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	serverfake.RunParallelServerTest(t)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(err)
	unreachable := "https://" + listener.Addr().String()
	require.NoError(listener.Close())
	credentials, err := federationauth.Open(t.TempDir() + "/credentials.json")
	require.NoError(err)
	require.NoError(credentials.StoreOutbound(
		proxyTestHubID,
		"provider-proxy-secret",
		federationauth.SpokeToHubScopes(),
	))
	cfg := &config.Config{Fleet: config.Fleet{
		Enabled: true,
		Role:    config.FleetRoleSpoke,
		Hub: &config.FleetHub{
			NodeID: proxyTestHubID, BaseURL: unreachable,
		},
	}}
	httpClient := &http.Client{Timeout: time.Second}
	srv := New(dbtest.Open(t), nil, nil, "/", cfg, ServerOptions{
		FederationSpokeID:                  proxyTestNodeID,
		FederationSpokeActive:              true,
		FederationCredentials:              credentials,
		FederationHTTPClient:               httpClient,
		DisableWorkspaceBackgroundMonitors: true,
	})
	spoke := httptest.NewServer(srv)
	t.Cleanup(spoke.Close)

	responseReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, spoke.URL+"/api/v1/pulls", nil)
	require.NoError(err)
	spokeClient := spoke.Client()
	spokeClient.Timeout = 5 * time.Second
	response, err := spokeClient.Do(responseReq)
	require.NoError(err)
	defer response.Body.Close()
	var problem httpapi.ProblemError
	require.NoError(json.NewDecoder(response.Body).Decode(&problem))
	assert.Equal(http.StatusServiceUnavailable, response.StatusCode)
	assert.Equal(httpapi.CodeHubUnavailable, problem.Code)

	_, err = srv.MCPBackend().ListPulls(t.Context(), mcpserver.ItemListQuery{})
	var backendErr *mcpserver.Error
	require.ErrorAs(err, &backendErr)
	assert.Equal("unavailable", backendErr.Kind)
	assert.Equal(string(httpapi.CodeHubUnavailable), backendErr.Code)
}

func TestNodeProviderRoutesStopWhenFleetIsDisabled(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	var hubReads atomic.Int64
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, request *http.Request,
	) {
		if request.URL.Path == "/api/v1/pulls" {
			hubReads.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(hub.Close)

	credentials, err := federationauth.Open(t.TempDir() + "/credentials.json")
	require.NoError(err)
	require.NoError(credentials.StoreOutbound(
		proxyTestHubID, "provider-proxy-secret",
		federationauth.SpokeToHubScopes(),
	))
	cfg := &config.Config{Fleet: config.Fleet{
		Enabled: true, Role: config.FleetRoleSpoke,
		Hub: &config.FleetHub{
			NodeID: proxyTestHubID, BaseURL: hub.URL,
		},
	}}
	srv := New(dbtest.Open(t), nil, nil, "/", cfg, ServerOptions{
		FederationSpokeID: proxyTestNodeID, FederationSpokeActive: true,
		FederationCredentials: credentials, FederationHTTPClient: hub.Client(),
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	spoke := httptest.NewServer(srv)
	t.Cleanup(spoke.Close)

	responseReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, spoke.URL+"/api/v1/pulls", nil)
	require.NoError(err)
	httpClient := spoke.Client()
	httpClient.Timeout = 5 * time.Second
	response, err := httpClient.Do(responseReq)
	require.NoError(err)
	require.NoError(response.Body.Close())
	require.Equal(http.StatusOK, response.StatusCode)
	require.Equal(int64(1), hubReads.Load())

	srv.cfgMu.Lock()
	srv.cfg.Fleet.Enabled = false
	srv.cfgMu.Unlock()
	responseReq, err = http.NewRequestWithContext(t.Context(), http.MethodGet, spoke.URL+"/api/v1/pulls", nil)
	require.NoError(err)
	response, err = httpClient.Do(responseReq)
	require.NoError(err)
	defer response.Body.Close()
	var problem httpapi.ProblemError
	require.NoError(json.NewDecoder(response.Body).Decode(&problem))
	assert.Equal(http.StatusServiceUnavailable, response.StatusCode)
	assert.Equal(httpapi.CodeHubUnavailable, problem.Code)
	assert.Equal(int64(1), hubReads.Load())

	_, err = srv.MCPBackend().ListPulls(t.Context(), mcpserver.ItemListQuery{})
	var backendErr *mcpserver.Error
	require.ErrorAs(err, &backendErr)
	assert.Equal(string(httpapi.CodeHubUnavailable), backendErr.Code)
	assert.Equal(int64(1), hubReads.Load())

	srv.cfgMu.Lock()
	srv.cfg.Fleet.Enabled = true
	srv.cfgMu.Unlock()
	responseReq, err = http.NewRequestWithContext(t.Context(), http.MethodGet, spoke.URL+"/api/v1/pulls", nil)
	require.NoError(err)
	response, err = httpClient.Do(responseReq)
	require.NoError(err)
	defer response.Body.Close()
	assert.Equal(http.StatusOK, response.StatusCode)
	assert.Equal(int64(2), hubReads.Load())
}

func TestFederatedReviewDraftHasOneHubOwner(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	caps := platform.Capabilities{
		ReadRepositories:       true,
		ReadMergeRequests:      true,
		ReadIssues:             true,
		ReadComments:           true,
		ReviewDraftMutation:    true,
		SupportedReviewActions: []platform.ReviewAction{platform.ReviewActionComment},
	}
	hubServer, hubDB, provider, _ := setupGitLabCapabilityServerWithProvider(t, &caps)
	hub := httptest.NewTLSServer(hubServer)
	t.Cleanup(hub.Close)

	nodeA, nodeADB := newFederatedProviderNodeForTest(
		t, "55555555555555555555555555555555", hub.URL, hub.Client(),
	)
	nodeB, nodeBDB := newFederatedProviderNodeForTest(
		t, "66666666666666666666666666666666", hub.URL, hub.Client(),
	)
	path := "/api/v1/host/gitlab.example.com/pulls/gl/group/project/7/review-draft"
	created := testutil.DoJSON(t, nodeA, http.MethodPost, path+"/comments", map[string]any{
		"body": "comment from spoke A",
		"range": map[string]any{
			"path": "internal/server/provider_proxy_test.go", "side": "right",
			"line": 42, "new_line": 42, "line_type": "add",
			"diff_head_sha": "abc123", "commit_sha": "abc123",
		},
	})

	require.Equal(http.StatusCreated, created.Code, created.Body.String())
	var createdComment struct {
		ID string `json:"id"`
	}
	require.NoError(json.NewDecoder(created.Body).Decode(&createdComment))
	require.NotEmpty(createdComment.ID)

	edited := testutil.DoJSON(t, nodeA, http.MethodPatch, path+"/comments/"+createdComment.ID, map[string]any{
		"body": "edited comment from spoke A",
		"range": map[string]any{
			"path": "internal/server/provider_proxy_test.go", "side": "right",
			"line": 43, "new_line": 43, "line_type": "add",
			"diff_head_sha": "abc123", "commit_sha": "abc123",
		},
	})

	require.Equal(http.StatusOK, edited.Code, edited.Body.String())

	read := testutil.DoJSON(t, nodeB, http.MethodGet, path, nil)
	require.Equal(http.StatusOK, read.Code, read.Body.String())
	var draft map[string]any
	require.NoError(json.NewDecoder(read.Body).Decode(&draft))
	require.Len(draft["comments"], 1)
	comments, ok := draft["comments"].([]any)
	require.True(ok)
	comment, ok := comments[0].(map[string]any)
	require.True(ok)
	assert.Equal("edited comment from spoke A", comment["body"])

	published := testutil.DoJSON(t, nodeB, http.MethodPost, path+"/publish", map[string]any{
		"action": "comment",
	})

	require.Equal(http.StatusOK, published.Code, published.Body.String())
	assert.Len(provider.PublishedReviews, 1)

	repo, err := hubDB.GetRepoByIdentity(t.Context(), db.RepoIdentity{
		Platform: "gitlab", PlatformHost: "gitlab.example.com", RepoPath: "group/project",
	})
	require.NoError(err)
	require.NotNil(repo)
	mr, err := hubDB.GetMergeRequestByRepoIDAndNumber(t.Context(), repo.ID, 7)
	require.NoError(err)
	require.NotNil(mr)
	hubDraft, err := hubDB.GetMRReviewDraft(t.Context(), mr.ID)
	require.NoError(err)
	assert.Nil(hubDraft)
	for _, nodeDB := range []*db.DB{nodeADB, nodeBDB} {
		nodeDraft, draftErr := nodeDB.GetMRReviewDraft(t.Context(), mr.ID)
		require.NoError(draftErr)
		assert.Nil(nodeDraft)
	}
}

func newFederatedProviderNodeForTest(
	t *testing.T,
	nodeID, hubURL string,
	httpClient *http.Client,
) (*Server, *db.DB) {
	t.Helper()
	cfg, credentials := federationtest.ProviderSpoke(t, proxyTestHubID, hubURL, "provider-spoke-secret")
	database := dbtest.Open(t)
	server := New(database, nil, nil, "/", cfg, ServerOptions{
		FederationSpokeID:                  nodeID,
		FederationSpokeActive:              true,
		FederationCredentials:              credentials,
		FederationHTTPClient:               httpClient,
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, server) })
	return server, database
}

func TestProviderProxyMapsHubTimeoutToUnavailable(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	serverfake.RunParallelServerTest(t)

	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		<-r.Context().Done()
		// Returning would race the client's timeout with an implicit 200 response.
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(hub.Close)

	httpClient := hub.Client()
	httpClient.Timeout = 25 * time.Millisecond //nolint:kennlint // deadlinetest: the blocked hub must expire so the proxy returns unavailable
	spoke := newProviderProxyTestServer(t, hub, httpClient, nil)
	responseReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, spoke.URL+"/api/v1/pulls", nil)
	require.NoError(err)
	spokeClient := spoke.Client()
	spokeClient.Timeout = 5 * time.Second
	response, err := spokeClient.Do(responseReq)
	require.NoError(err)
	defer response.Body.Close()
	var problem httpapi.ProblemError
	require.NoError(json.NewDecoder(response.Body).Decode(&problem))
	assert.Equal(http.StatusServiceUnavailable, response.StatusCode)
	assert.Equal(httpapi.CodeHubUnavailable, problem.Code)
}

type providerDispatchTestHandler struct {
	hubURL          string
	httpClient      *http.Client
	local           http.Handler
	credentialStore *federationauth.Store
}

func (h *providerDispatchTestHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	client, err := providerplane.NewClient(providerplane.Options{
		LocalNodeID: proxyTestNodeID,
		Hub: providerplane.Hub{
			NodeID:  proxyTestHubID,
			BaseURL: h.hubURL,
		},
		Credentials: h.credentialStore,
		HTTPClient:  h.httpClient,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	proxy := routepolicy.NewProviderProxy(client, r.Context())
	rule, ok := providerRouteRuleForRequest(r.Method, r.URL.Path)
	if ok && rule.Owner != routepolicy.NodeLocal {
		proxy.ServeHTTP(w, r, rule)
		return
	}
	h.local.ServeHTTP(w, r)
}

func newProviderProxyTestServer(
	t *testing.T,
	hub *httptest.Server,
	httpClient *http.Client,
	local http.Handler,
) *httptest.Server {
	t.Helper()
	if local == nil {
		local = http.NotFoundHandler()
	}
	credentials, err := federationauth.Open(t.TempDir() + "/credentials.json")
	require.NoError(t, err)
	require.NoError(t, credentials.StoreOutbound(
		proxyTestHubID,
		"provider-proxy-secret",
		federationauth.SpokeToHubScopes(),
	))
	hubURL := "https://127.0.0.1:1"
	if hub != nil {
		hubURL = hub.URL
	}
	handler := &providerDispatchTestHandler{
		hubURL: hubURL, httpClient: httpClient,
		local: local, credentialStore: credentials,
	}
	spoke := httptest.NewTLSServer(handler)
	t.Cleanup(spoke.Close)
	return spoke
}

func TestProviderProxyHonorsCallerCancellation(t *testing.T) {
	serverfake.RunParallelServerTest(t)

	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		<-r.Context().Done()
	}))
	t.Cleanup(hub.Close)
	spoke := newProviderProxyTestServer(t, hub, hub.Client(), nil)

	ctx, cancel := context.WithCancel(t.Context())
	request, err := http.NewRequestWithContext(
		ctx, http.MethodGet, spoke.URL+"/api/v1/pulls", nil,
	)
	require.NoError(t, err)
	cancel()
	canceledResp, err := spoke.Client().Do(request)
	if canceledResp != nil {
		_ = canceledResp.Body.Close()
	}
	assert.ErrorIs(t, err, context.Canceled)
}

func TestProviderProxyRejectsOversizedHubResponse(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	serverfake.RunParallelServerTest(t)

	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		w http.ResponseWriter, _ *http.Request,
	) {
		_, _ = io.WriteString(w, "four")
	}))
	t.Cleanup(hub.Close)
	credentials, err := federationauth.Open(t.TempDir() + "/credentials.json")
	require.NoError(err)
	require.NoError(credentials.StoreOutbound(
		proxyTestHubID,
		"response-limit-secret",
		federationauth.SpokeToHubScopes(),
	))
	client, err := providerplane.NewClient(providerplane.Options{
		LocalNodeID: proxyTestNodeID,
		Hub: providerplane.Hub{
			NodeID:  proxyTestHubID,
			BaseURL: hub.URL,
		},
		Credentials: credentials,
		HTTPClient:  hub.Client(),
	})
	require.NoError(err)
	proxy := routepolicy.NewProviderProxy(client, t.Context())
	proxy.ResponseBodyLimit = 3
	rule, ok := providerRouteRuleForRequest(http.MethodGet, "/api/v1/pulls")
	require.True(ok)
	spoke := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r, rule)
	}))
	t.Cleanup(spoke.Close)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, spoke.URL+"/api/v1/pulls", nil)
	require.NoError(err)
	response, err := spoke.Client().Do(request)
	require.NoError(err)
	defer response.Body.Close()
	var problem httpapi.ProblemError
	require.NoError(json.NewDecoder(response.Body).Decode(&problem))

	assert.Equal(http.StatusBadGateway, response.StatusCode)
	assert.Equal(httpapi.CodeUpstreamError, problem.Code)
}

func TestProviderProxyStreamsMarkdownMediaPastBodyLimit(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	serverfake.RunParallelServerTest(t)

	media := strings.Repeat("v", 4096)
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal("/api/v1/repo/github/acme/widget/markdown-media", r.URL.Path)
		assert.Equal("bytes=0-", r.Header.Get("Range"))
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-4095/40000")
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, media)
	}))
	t.Cleanup(hub.Close)
	credentials, err := federationauth.Open(t.TempDir() + "/credentials.json")
	require.NoError(err)
	require.NoError(credentials.StoreOutbound(proxyTestHubID, "media-secret", federationauth.SpokeToHubScopes()))
	client, err := providerplane.NewClient(providerplane.Options{
		LocalNodeID: proxyTestNodeID,
		Hub:         providerplane.Hub{NodeID: proxyTestHubID, BaseURL: hub.URL},
		Credentials: credentials,
		HTTPClient:  hub.Client(),
	})
	require.NoError(err)
	proxy := routepolicy.NewProviderProxy(client, t.Context())
	// A limit far below the body proves the streaming rule bypasses it.
	proxy.ResponseBodyLimit = 3
	rule, ok := providerRouteRuleForRequest(http.MethodGet, "/api/v1/repo/github/acme/widget/markdown-media")
	require.True(ok)
	require.True(rule.Streaming)
	spoke := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r, rule)
	}))
	t.Cleanup(spoke.Close)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		spoke.URL+"/api/v1/repo/github/acme/widget/markdown-media?source=x", nil)
	require.NoError(err)
	request.Header.Set("Range", "bytes=0-")
	response, err := spoke.Client().Do(request)
	require.NoError(err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(err)

	assert.Equal(http.StatusPartialContent, response.StatusCode)
	assert.Equal("bytes 0-4095/40000", response.Header.Get("Content-Range"))
	assert.Equal("bytes", response.Header.Get("Accept-Ranges"))
	assert.Equal(media, string(body))
}

// newStreamingProxyTestServer proxies markdown media to hub through a spoke
// whose streams end when stop does.
func newStreamingProxyTestServer(
	t *testing.T, stop context.Context, hub *httptest.Server,
) *httptest.Server {
	t.Helper()
	credentials, err := federationauth.Open(t.TempDir() + "/credentials.json")
	require.NoError(t, err)
	require.NoError(t, credentials.StoreOutbound(proxyTestHubID, "media-secret", federationauth.SpokeToHubScopes()))
	client, err := providerplane.NewClient(providerplane.Options{
		LocalNodeID: proxyTestNodeID,
		Hub:         providerplane.Hub{NodeID: proxyTestHubID, BaseURL: hub.URL},
		Credentials: credentials,
		HTTPClient:  hub.Client(),
	})
	require.NoError(t, err)
	proxy := routepolicy.NewProviderProxy(client, stop)
	rule, ok := providerRouteRuleForRequest(http.MethodGet, "/api/v1/repo/github/acme/widget/markdown-media")
	require.True(t, ok)
	spoke := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r, rule)
	}))
	t.Cleanup(spoke.Close)
	return spoke
}

// startedMediaHub sends the media headers and first bytes, then hands the
// rest of the response to finish.
func startedMediaHub(t *testing.T, finish func(*http.Request)) *httptest.Server {
	t.Helper()
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = io.WriteString(w, "partial")
		_ = http.NewResponseController(w).Flush()
		finish(r)
	}))
	t.Cleanup(hub.Close)
	return hub
}

func getProxiedMedia(t *testing.T, spoke *httptest.Server) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		spoke.URL+"/api/v1/repo/github/acme/widget/markdown-media?source=x", nil)
	require.NoError(t, err)
	got := make(chan *http.Response, 1)
	go func() {
		response, err := spoke.Client().Do(request) //nolint:bodyclose // ownership passes through got to the receiving test cleanup.
		assert.NoError(t, err)
		got <- response
	}()
	select {
	case response := <-got:
		require.NotNil(t, response)
		t.Cleanup(func() { _ = response.Body.Close() })
		return response
	case <-time.After(5 * time.Second):
		require.FailNow(t, "proxied media headers waited for the hub body")
		return nil
	}
}

func TestProviderProxySendsMediaHeadersBeforeHubBodyEnds(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	hub := startedMediaHub(t, func(r *http.Request) { <-r.Context().Done() })
	spoke := newStreamingProxyTestServer(t, t.Context(), hub)

	response := getProxiedMedia(t, spoke) //nolint:bodyclose // getProxiedMedia owns response cleanup through t.Cleanup.

	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "video/mp4", response.Header.Get("Content-Type"))
}

func TestProviderProxyAbortsMediaWhenHubFailsMidStream(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	hub := startedMediaHub(t, func(*http.Request) { panic(http.ErrAbortHandler) })
	spoke := newStreamingProxyTestServer(t, t.Context(), hub)
	response := getProxiedMedia(t, spoke) //nolint:bodyclose // getProxiedMedia owns response cleanup through t.Cleanup.

	_, err := io.ReadAll(response.Body)

	// A clean end would let the browser cache a truncated video as whole.
	require.Error(t, err)
}

func TestProviderProxyEndsMediaStreamWhenStopped(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	hub := startedMediaHub(t, func(r *http.Request) { <-r.Context().Done() })
	stop, cancel := context.WithCancel(t.Context())
	spoke := newStreamingProxyTestServer(t, stop, hub)
	response := getProxiedMedia(t, spoke) //nolint:bodyclose // getProxiedMedia owns response cleanup through t.Cleanup.

	cancel()
	_, err := io.ReadAll(response.Body)

	require.Error(t, err)
}

func TestProviderProxyStopsWaitingOnHubMediaWhenStopped(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	waiting := make(chan struct{})
	hub := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(waiting)
		<-r.Context().Done()
		// Returning would race the client's cancellation with an implicit 200 response.
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(hub.Close)
	stop, cancel := context.WithCancel(t.Context())
	spoke := newStreamingProxyTestServer(t, stop, hub)
	go func() {
		<-waiting
		cancel()
	}()

	response := getProxiedMedia(t, spoke) //nolint:bodyclose // getProxiedMedia owns response cleanup through t.Cleanup.

	assert.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
}

func TestSpokeMCPGetPullsBatchesHubReads(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hubDB := dbtest.Open(t)
	serverfake.SeedPR(t, hubDB, "acme", "widget", 42)
	serverfake.SeedPR(t, hubDB, "acme", "widget", 43)
	repo, err := hubDB.GetRepoByIdentity(
		t.Context(), serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"),
	)
	require.NoError(err)
	require.NotNil(repo)
	mr, err := hubDB.GetMergeRequestByRepoIDAndNumber(t.Context(), repo.ID, 42)
	require.NoError(err)
	require.NotNil(mr)
	require.NoError(hubDB.UpsertMREvents(t.Context(), []db.MREvent{{
		MergeRequestID: mr.ID, EventType: "review", Author: "reviewer",
		Body: "Please update the test", Summary: "Changes requested", DedupeKey: "review-42",
		CreatedAt: time.Unix(100, 0).UTC(),
	}}))
	var providerCalls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		providerCalls.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(provider.Close)
	client, err := ghclient.NewClient(serverfake.TestTokenSource("token"), "github.com", nil, nil, ghclient.WithBaseURLForTesting(provider.URL))
	require.NoError(err)
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": client}, hubDB, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	hubServer := New(hubDB, syncer, nil, "/", nil, ServerOptions{
		DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, hubServer) })
	var mu sync.Mutex
	var paths []string
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if strings.Contains(r.URL.Path, "/repo/") || strings.Contains(r.URL.Path, "/pulls/") {
			paths = append(paths, r.URL.Path)
		}
		mu.Unlock()
		hubServer.ServeHTTP(w, r.WithContext(federationauth.WithPrincipal(r.Context(), federationauth.Principal{
			NodeID: "77777777777777777777777777777777",
			Scopes: map[federationauth.Scope]struct{}{federationauth.ScopeProviderRead: {}},
		})))
	}))
	t.Cleanup(hub.Close)
	node, _ := newFederatedProviderNodeForTest(
		t, "77777777777777777777777777777777", hub.URL, hub.Client(),
	)
	items := make([]mcpserver.ItemIdentity, 0, 2)
	for _, number := range []int{43, 42, 43} {
		items = append(items, mcpserver.ItemIdentity{
			Type: "pr", Provider: "github", PlatformHost: "github.com",
			RepoKey: repo.Key, Owner: "acme", Name: "widget", Number: number,
		})
	}

	// Read before the interactive or batch paths can warm the hub's viewer cache.
	single, err := node.MCPBackend().GetPull(t.Context(), items[1])
	require.NoError(err)
	assert.True(single.ReadReviewThreads)
	item := mcpapi.PullServiceIdentity(items[1])
	cached, err := node.pullAPI.GetCachedService(t.Context(), item)
	require.NoError(err)
	assert.Nil(cached.Repo.Operations)
	hot, err := hubDB.ListHotMergeRequestIDs(t.Context(), 10)
	require.NoError(err)
	assert.Empty(hot)
	assert.Zero(providerCalls.Load())

	mu.Lock()
	paths = nil
	mu.Unlock()
	details, err := node.MCPBackend().GetPulls(t.Context(), items)
	require.NoError(err)
	require.Len(details, 3)
	for i, item := range items {
		expected, readErr := hubServer.MCPBackend().GetPull(t.Context(), item)
		require.NoError(readErr)
		assert.Equal(expected, details[i])
	}
	assert.Contains(details[1].Events, mcpserver.DetailEvent{
		EventType: "review", Author: "reviewer", Body: "Please update the test",
		Summary: "Changes requested", CreatedAt: time.Unix(100, 0).UTC(),
	})
	empty, err := node.MCPBackend().GetPulls(t.Context(), nil)
	require.NoError(err)
	assert.Empty(empty)
	mu.Lock()
	observedPaths := append([]string{}, paths...)
	mu.Unlock()
	var repoReads, batchReads int
	for _, path := range observedPaths {
		switch {
		case strings.HasSuffix(path, "/repo/github/acme/widget"):
			repoReads++
		case path == "/api/v1/federation/provider/pulls/query":
			batchReads++
		}
	}
	assert.Equal(1, repoReads, observedPaths)
	assert.Equal(1, batchReads, observedPaths)
	assert.Len(observedPaths, 2)

	assert.Equal(details[1], single)
	interactive, err := node.pullAPI.GetService(t.Context(), item)
	require.NoError(err)
	assert.NotNil(interactive.Repo.Operations)

	missing := items[0]
	missing.Number = 999
	failed, err := node.MCPBackend().GetPulls(t.Context(), append(items, missing))
	require.Error(err)
	assert.Nil(failed)
	var backendErr *mcpserver.Error
	require.ErrorAs(err, &backendErr)
	assert.Equal("not_found", backendErr.Kind)
}

func TestRepositoryWebURLRoutesToHub(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/host/git.example.test/repo/gitea/team/service/web-url", r.URL.Path)
		assert.Equal(t, "42", r.URL.Query().Get("platform_repo_id"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"web_url":"http://git.example.test/team/service"}`)
	}))
	t.Cleanup(hub.Close)
	spoke := newProviderProxyTestServer(t, hub, hub.Client(), nil)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, spoke.URL+"/api/v1/host/git.example.test/repo/gitea/team/service/web-url?platform_repo_id=42", nil)
	require.NoError(err)
	response, err := spoke.Client().Do(request)
	require.NoError(err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(err)
	require.Equal(http.StatusOK, response.StatusCode)
	require.JSONEq(`{"web_url":"http://git.example.test/team/service"}`, string(body))
}

// A spoke sends every list filter to the hub, which applies them before its limit. Only
// has_workspace and no_workspace stay behind: they name the spoke's own workspaces, which
// the spoke applies to the hub's rows.
func TestSpokeForwardsListFiltersToHub(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hub, hubDB, _ := setupTestServer(t)
	serverfake.SeedPR(t, hubDB, "acme", "widget", 8, func(pr *db.MergeRequest) {
		pr.HeadRepoCloneURL = "https://github.com/contributor/widget.git"
	})
	serverfake.SeedPR(t, hubDB, "acme", "widget", 9)
	serverfake.SeedIssue(t, hubDB, "acme", "widget", 10, "open")
	var mu sync.Mutex
	var forwarded url.Values
	hubHTTP := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains([]string{"/api/v1/pulls", "/api/v1/issues", "/api/v1/activity", "/api/v1/activity/thread-events"}, r.URL.Path) {
			http.Error(w, "unused by this test", http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		forwarded = r.URL.Query()
		mu.Unlock()
		r.Header.Del("Authorization")
		hub.ServeHTTP(w, r)
	}))
	t.Cleanup(hubHTTP.Close)
	spoke, _ := newFederatedProviderNodeForTest(t, proxyTestNodeID, hubHTTP.URL, hubHTTP.Client())
	get := func(path string, body any) url.Values {
		response := testutil.DoJSON(t, spoke, http.MethodGet, path, nil)
		require.Equal(http.StatusOK, response.Code, response.Body.String())
		if body != nil {
			require.NoError(json.Unmarshal(response.Body.Bytes(), body))
		}
		mu.Lock()
		defer mu.Unlock()
		return forwarded
	}
	numbers := func(rows []pullapi.MergeRequestResponse) []int {
		out := []int{}
		for _, row := range rows {
			out = append(out, row.Number)
		}
		return out
	}

	var pulls []pullapi.MergeRequestResponse
	query := get("/api/v1/pulls?attributes=fork,no_workspace&labels=Bug&labels=needs%2Cops&exclude_labels=wontfix", &pulls)
	assert.Equal("fork", query.Get("attributes"))
	assert.Equal([]string{"Bug", "needs,ops"}, query["labels"], "a comma stays inside its label name")
	assert.Equal("wontfix", query.Get("exclude_labels"))
	assert.Empty(numbers(pulls), "the hub applied the labels")
	get("/api/v1/pulls?attributes=fork,no_workspace", &pulls)
	assert.Equal([]int{8}, numbers(pulls), "the spoke has no workspace for the hub's fork")
	get("/api/v1/pulls?attributes=fork,has_workspace", &pulls)
	assert.Empty(numbers(pulls))

	query = get("/api/v1/issues?labels=Bug&exclude_labels=wontfix&hide_bots=true", nil)
	assert.Equal("Bug", query.Get("labels"))
	assert.Equal("wontfix", query.Get("exclude_labels"))
	assert.Equal("true", query.Get("hide_bots"))
	var issues []issueapi.IssueResponse
	query = get("/api/v1/issues?has_workspace=true", &issues)
	assert.False(query.Has("has_workspace"), "the hub cannot see the spoke's workspaces")
	assert.Empty(issues, "the spoke has no workspace for the hub's issue")
	query = get("/api/v1/issues?no_workspace=true", &issues)
	assert.False(query.Has("no_workspace"))
	require.Len(issues, 1)
	assert.Equal(10, issues[0].Number)

	var activity itemapi.ActivityResponse
	parents := func() []string {
		out := []string{}
		for _, subject := range activity.ItemActivity {
			out = append(out, subject.ItemType+":"+strconv.Itoa(subject.ItemNumber))
		}
		return out
	}
	get("/api/v1/activity?attributes=has_workspace", &activity)
	assert.Empty(parents(), "the spoke has no workspace for any pull request or issue")
	get("/api/v1/activity?attributes=no_workspace", &activity)
	assert.Contains(parents(), "issue:10", "an issue without a workspace passes no_workspace")

	query = get("/api/v1/activity?attributes=not_fork,has_workspace&labels=Bug&exclude_labels=wontfix"+
		"&hide_bot_authored_issues=true&starred=true&referenced_by_pr=true", nil)
	assert.Equal("not_fork", query.Get("attributes"))
	assert.Equal("Bug", query.Get("labels"))
	assert.Equal("wontfix", query.Get("exclude_labels"))
	assert.Equal("true", query.Get("hide_bot_authored_issues"))
	assert.Equal("true", query.Get("starred"))
	assert.Equal("true", query.Get("referenced_by_pr"))

	query = get("/api/v1/activity/thread-events?provider=github&platform_host=github.com&platform_repo_id="+
		strconv.FormatInt(testutil.FixtureRepoID("acme", "widget"), 10)+"&item_type=pr&item_number=8"+
		"&attributes=fork&labels=Bug&exclude_labels=wontfix&hide_bot_authored_issues=true&starred=true&not_referenced_by_pr=true", nil)
	assert.Equal("fork", query.Get("attributes"))
	assert.Equal("Bug", query.Get("labels"))
	assert.Equal("wontfix", query.Get("exclude_labels"))
	assert.Equal("true", query.Get("hide_bot_authored_issues"))
	assert.Equal("true", query.Get("starred"))
	assert.Equal("true", query.Get("not_referenced_by_pr"))
}

func TestSpokeForwardsUntrackedOpenToHub(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	type receivedRequest struct {
		method, path string
		body         []byte
		err          error
	}
	received := make(chan receivedRequest, 1)
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		received <- receivedRequest{r.Method, r.URL.Path, body, err}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(hub.Close)
	spoke := newProviderProxyTestServer(t, hub, hub.Client(), nil)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, spoke.URL+"/api/v1/repos/untracked-opens", strings.NewReader(`{"provider":"github","host":"github.com","owner":"other","name":"repo"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := spoke.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	got := <-received
	require.NoError(t, got.err)
	require.Equal(t, http.MethodPost, got.method)
	require.Equal(t, "/api/v1/repos/untracked-opens", got.path)
	require.JSONEq(t, `{"provider":"github","host":"github.com","owner":"other","name":"repo"}`, string(got.body))
}
