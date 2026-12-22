package github

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	platformforgejo "go.kenn.io/forge/platform/forgejo"
)

func TestForgejoSyncStoresRequestedReviewersFromReviewRows(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	const (
		approved = `{"id":1,"state":"APPROVED","user":{"id":11,"login":"robin"},"submitted_at":"2026-05-01T09:10:00Z"}`
		request  = `{"id":2,"state":"REQUEST_REVIEW","user":{"id":12,"login":"jules"},"submitted_at":"2026-05-01T09:20:00Z"}`
		// The server sends no user for a team request.
		team  = `{"id":3,"state":"REQUEST_REVIEW","user":null,"team":{"id":5,"name":"core"},"submitted_at":"2026-05-01T09:20:00Z"}`
		draft = `{"id":4,"state":"PENDING","user":{"id":13,"login":"sam"},"submitted_at":"2026-05-01T09:20:00Z"}`
	)
	// The server hides other people's drafts after paging, so the first page is
	// short. It sends the total of all rows and no Link header.
	reviews := []string{approved, request + "," + team, draft}
	responses := map[string]string{
		"/api/v1/repos/acme/widget": `{"id":42,"name":"widget","full_name":"acme/widget","owner":{"id":1,"login":"acme"},
			"has_pull_requests":true,"html_url":"https://codeberg.org/acme/widget","default_branch":"main"}`,
		"/api/v1/repos/acme/widget/pulls/7": `{"id":7001,"number":7,"title":"Change","state":"open","user":{"id":10,"login":"ada"},
			"html_url":"https://codeberg.org/acme/widget/pulls/7","head":{"ref":"feature","sha":"head"},"base":{"ref":"main","sha":"base"},
			"created_at":"2026-05-01T09:00:00Z","updated_at":"2026-05-01T10:00:00Z"}`,
		"/api/v1/repos/acme/widget/issues/7/comments":   `[]`,
		"/api/v1/repos/acme/widget/issues/7/timeline":   `[]`,
		"/api/v1/repos/acme/widget/pulls/7/commits":     `[]`,
		"/api/v1/repos/acme/widget/commits/head/status": `{"statuses":[]}`,
		"/api/v1/repos/acme/widget/actions/runs":        `{"total_count":0,"workflow_runs":[]}`,
	}
	responses["/api/v1/repositories/42"] = responses["/api/v1/repos/acme/widget"]
	for _, id := range []string{"1", "2", "3"} {
		responses["/api/v1/repos/acme/widget/pulls/7/reviews/"+id+"/comments"] = `[]`
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := responses[r.URL.Path]
		if r.URL.Path == "/api/v1/repos/acme/widget/pulls/7/reviews" {
			page, err := strconv.Atoi(r.URL.Query().Get("page"))
			assert.NoError(err)
			body, ok = "[]", true
			if page <= len(reviews) {
				body = "[" + reviews[page-1] + "]"
			}
			w.Header().Set("X-Total-Count", "6")
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(api.Close)

	client, err := platformforgejo.NewClient(
		"codeberg.org", newMutableRuntimeAuthTokenSource("token"),
		platformforgejo.WithTransport(http.DefaultTransport),
		platformforgejo.WithBaseURLForTesting(api.URL),
	)
	require.NoError(err)
	registry, err := platform.NewRegistry(client)
	require.NoError(err)
	repo := RepoRef{
		Platform: platform.KindForgejo, PlatformHost: "codeberg.org",
		Owner: "acme", Name: "widget", RepoPath: "acme/widget",
		Key: platform.RepositoryIDKey(42),
	}
	d := openTestDB(t)
	repoID, err := reposeed.Seed(ctx, d, verifiedDBRepoIdentity(platformRepoRef(repo)))
	require.NoError(err)
	syncer := NewSyncerWithRegistry(registry, d, nil, []RepoRef{repo}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	sync := func() {
		require.NoError(syncer.SyncMROnProvider(ctx, platform.KindForgejo, "codeberg.org", "acme", "widget", 7))
	}
	involves := func(login string) bool {
		found, err := d.ListMergeRequests(ctx, db.ListMergeRequestsOpts{
			State: "all", ViewerLogins: []db.RepoViewerLogin{{RepoID: repoID, Login: login}},
		})
		require.NoError(err)
		return len(found) == 1
	}

	sync()
	mr, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.NotNil(mr)
	assert.Equal([]string{"jules"}, mr.RequestedReviewers)
	assert.True(involves("jules"))
	assert.True(involves("robin"))
	assert.False(involves("sam"))
	events, err := d.ListMREvents(ctx, mr.ID)
	require.NoError(err)
	require.Len(events, 1)
	assert.Equal("robin", events[0].Author)

	// Withdrawing the request leaves a known, empty list.
	reviews = []string{approved, team}
	sync()
	mr, err = d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.NotNil(mr)
	assert.Equal([]string{}, mr.RequestedReviewers)
	assert.False(involves("jules"))
}
