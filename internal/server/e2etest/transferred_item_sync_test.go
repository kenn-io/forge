package e2etest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/platform"
)

// transferSyncMockGH overrides the issue read surface of the shared mockGH so
// a full sync cycle can first seed an open issue and then observe it vanish
// from the open inventory while the closed-item fetch returns the
// post-transfer shape.
type transferSyncMockGH struct {
	*mockGH
	openIssues    []*gh.Issue
	issue         *gh.Issue
	getIssueCalls atomic.Int32
}

func (m *transferSyncMockGH) ListIssuesPage(context.Context, string, string, string, int, time.Time) ([]*gh.Issue, bool, error) {
	return m.openIssues, false, nil
}

func (m *transferSyncMockGH) ListOpenIssues(
	context.Context, string, string,
) ([]*gh.Issue, error) {
	return m.openIssues, nil
}

func (m *transferSyncMockGH) GetIssue(
	context.Context, string, string, int,
) (*gh.Issue, error) {
	m.getIssueCalls.Add(1)
	return m.issue, nil
}

// TestRepositorySyncTombstonesPRShapedStaleIssueE2E guards the complete
// closure-detection path: a repository sync must close a SQLite issue whose
// vanished number now resolves to a pull request, then leave it ineligible for
// the same provider lookup on later syncs.
func TestRepositorySyncTombstonesPRShapedStaleIssueE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	now := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	issueNumber := 7
	issueID := int64(777)
	openState := "open"
	body := ""
	pullURL := "https://api.github.com/repos/acme/widget/pulls/7"
	mock := &transferSyncMockGH{
		mockGH: &mockGH{},
		issue: &gh.Issue{
			ID:               &issueID,
			Number:           &issueNumber,
			Title:            new("now a pull request"),
			State:            &openState,
			HTMLURL:          new("https://github.com/acme/widget/pull/7"),
			RepositoryURL:    new("https://api.github.com/repos/acme/widget"),
			Body:             &body,
			CreatedAt:        &gh.Timestamp{Time: now},
			UpdatedAt:        &gh.Timestamp{Time: now},
			PullRequestLinks: &gh.PullRequestLinks{URL: &pullURL},
		},
	}
	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key:   platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget")),
		Owner: "acme", Name: "widget", RepoPath: "acme/widget",
	})
	require.NoError(err)
	_, err = database.UpsertIssue(ctx, &db.Issue{
		RepoID: repoID, PlatformID: issueID, PlatformExternalID: "I_777",
		Number: issueNumber, URL: "https://github.com/acme/widget/issues/7",
		Title: "stale issue", Author: "author", State: "open",
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)

	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": mock}, database, nil,
		[]ghclient.RepoRef{{
			Owner: "acme", Name: "widget", PlatformHost: "github.com",
		}},
		time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)
	srv := server.New(database, syncer, nil, "/", nil, server.ServerOptions{
		HostCheckAllowLoopbackAnyPort: true,
	})
	forge := httptest.NewServer(srv)
	t.Cleanup(forge.Close)
	api, err := apiclient.NewWithHTTPClient(forge.URL, forge.Client())
	require.NoError(err)

	triggerSync := func(after *time.Time) time.Time {
		t.Helper()
		response, err := api.HTTP.TriggerSyncWithResponse(ctx, &generated.TriggerSyncRequestOptions{}, func(_ context.Context, req *http.Request) error {
			req.Header.Set("Content-Type", "application/json")
			return nil
		})
		require.NoError(err)
		require.Equal(http.StatusAccepted, response.StatusCode, string(response.Body))

		var completedAt time.Time
		require.Eventually(func() bool {
			status, err := api.HTTP.GetSyncStatusWithResponse(ctx, &generated.GetSyncStatusRequestOptions{})
			if err != nil || status.StatusCode != http.StatusOK || status.JSON200 == nil ||
				status.JSON200.Running || status.JSON200.LastRunAt == nil {
				return false
			}
			completedAt = *status.JSON200.LastRunAt
			return after == nil || completedAt.After(*after)
		}, 5*time.Second, 10*time.Millisecond)
		return completedAt
	}

	firstSync := triggerSync(nil)
	issue, err := api.HTTP.GetIssueWithResponse(ctx, &generated.GetIssueRequestOptions{PathParams: &generated.GetIssuePath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(issueNumber)}})
	require.NoError(err)
	require.Equal(http.StatusOK, issue.StatusCode, string(issue.Body))
	require.NotNil(issue.JSON200)
	assert.Equal("closed", issue.JSON200.Issue.State)
	assert.Equal(int32(1), mock.getIssueCalls.Load())

	triggerSync(&firstSync)
	assert.Equal(int32(1), mock.getIssueCalls.Load(),
		"a tombstoned issue must not be fetched by the next repository sync")
}

func TestTransferredIssueObservableViaAPIE2E(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	issueNumber := 7
	sourceTitle := "issue before transfer"
	sourceURL := "https://github.com/acme/widget/issues/7"
	openState := "open"
	body := ""
	issueID := int64(777)
	sourceIssue := &gh.Issue{
		ID:        &issueID,
		Number:    &issueNumber,
		Title:     &sourceTitle,
		State:     &openState,
		HTMLURL:   &sourceURL,
		Body:      &body,
		CreatedAt: &gh.Timestamp{Time: now},
		UpdatedAt: &gh.Timestamp{Time: now},
	}

	database := dbtest.Open(t)
	mock := &transferSyncMockGH{
		mockGH:     &mockGH{},
		openIssues: []*gh.Issue{sourceIssue},
		issue:      sourceIssue,
	}
	repos := []ghclient.RepoRef{{
		Owner: "acme", Name: "widget", PlatformHost: "github.com",
	}}
	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": mock},
		database, nil, repos, time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)
	srv := server.New(database, syncer, nil, "/", nil, server.ServerOptions{
		HostCheckAllowLoopbackAnyPort: true,
	})
	ts := httptest.NewServer(srv)
	defer ts.Close()
	client, err := apiclient.NewWithHTTPClient(ts.URL, ts.Client())
	require.NoError(err)

	clock := now
	syncer.SetClock(func() time.Time { return clock })
	// Seed cycle: the issue is open in the source repo.
	syncer.RunOnce(ctx)

	seeded, err := client.HTTP.GetIssueWithResponse(ctx, &generated.GetIssueRequestOptions{PathParams: &generated.GetIssuePath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(issueNumber)}})
	require.NoError(err)
	require.Equal(http.StatusOK, seeded.StatusCode, string(seeded.Body))
	require.NotNil(seeded.JSON200)
	require.Equal(sourceTitle, seeded.JSON200.Issue.Title)

	// Transfer cycle: the issue is gone from the open inventory and the
	// closed-item fetch returns it as it now exists in the destination
	// repository (GitHub follows the 301 and serves the moved item).
	movedTitle := "issue after transfer"
	movedURL := "https://github.com/NewOwner/NewName/issues/3"
	movedRepositoryURL := "https://api.github.com/repos/NewOwner/NewName"
	mock.openIssues = nil
	mock.issue = &gh.Issue{
		ID:            &issueID,
		Number:        new(3),
		Title:         &movedTitle,
		State:         &openState,
		HTMLURL:       &movedURL,
		RepositoryURL: &movedRepositoryURL,
		Body:          &body,
		CreatedAt:     &gh.Timestamp{Time: now},
		UpdatedAt:     &gh.Timestamp{Time: now.Add(time.Hour)},
	}
	clock = clock.Add(6 * time.Hour)
	syncer.RunOnce(ctx)

	// Keep the original issue and link to its new location.
	source, err := client.HTTP.GetIssueWithResponse(ctx, &generated.GetIssueRequestOptions{PathParams: &generated.GetIssuePath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(issueNumber)}})
	require.NoError(err)
	require.Equal(http.StatusOK, source.StatusCode, string(source.Body))
	require.NotNil(source.JSON200)
	assert.Equal(sourceTitle, source.JSON200.Issue.Title,
		"source issue must not be rewritten with destination data")
	assert.Equal(sourceURL, source.JSON200.Issue.URL,
		"source issue must keep its repo URL")
	assert.Equal("closed", source.JSON200.Issue.State)
	require.Len(source.JSON200.Events, 1)
	event := source.JSON200.Events[0]
	assert.Equal("transferred", event.EventType)
	assert.Equal("newowner/newname#3", event.Summary)
	var destination struct {
		Type   string `json:"source_type"`
		Owner  string `json:"source_owner"`
		Repo   string `json:"source_repo"`
		Number int    `json:"source_number"`
		URL    string `json:"source_url"`
	}
	require.NoError(json.Unmarshal([]byte(event.MetadataJSON), &destination))
	assert.Equal("Issue", destination.Type)
	assert.Equal("newowner", destination.Owner)
	assert.Equal("newname", destination.Repo)
	assert.Equal(3, destination.Number)
	assert.Equal(movedURL, destination.URL)

	// The transfer doesn’t fail the repository sync.
	reposResp, err := client.HTTP.ListReposWithResponse(ctx)
	require.NoError(err)
	require.Equal(http.StatusOK, reposResp.StatusCode, string(reposResp.Body))
	require.NotNil(reposResp.JSON200)
	require.Len(*reposResp.JSON200, 1)
	repo := (*reposResp.JSON200)[0]
	assert.Equal("acme", repo.Owner)
	assert.Equal("widget", repo.Name)
	assert.Empty(repo.LastSyncError)

	calls := mock.getIssueCalls.Load()
	syncer.RunOnce(ctx)
	assert.Equal(calls, mock.getIssueCalls.Load(), "later syncs must not fetch the transferred issue again")
}
