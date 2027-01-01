package syncertest

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/bitbucket"
	"go.kenn.io/forge/platform/bitbucketdc"
)

type staticBitbucketToken string

func (s staticBitbucketToken) Token(context.Context) (string, error) { return string(s), nil }

func (staticBitbucketToken) Invalidate(string) {}

func TestBitbucketDirectRefreshStoresCurrentReviewDecision(t *testing.T) {
	t.Parallel()

	const (
		approved         = "approved"
		changesRequested = "changes requested"
		withdrawn        = "withdrawn"
	)
	tests := []struct {
		name      string
		host      string
		newClient func(http.RoundTripper) (platform.Provider, error)
		repoJSON  string
		pullJSON  string
		// reviews maps each review state to the reviewer record a single
		// pull request response carries for it.
		reviews map[string]string
	}{
		{
			name: "data center", host: "bitbucket.example.com",
			newClient: func(transport http.RoundTripper) (platform.Provider, error) {
				return bitbucketdc.NewClient("bitbucket.example.com", staticBitbucketToken("token"), transport, nil)
			},
			repoJSON: `{"id":42,"slug":"widgets","project":{"key":"PROJECT"}}`,
			pullJSON: `{"id":7,"state":"OPEN","title":"Example","createdDate":1788220800000,"updatedDate":1788220800000,
				"fromRef":{"id":"refs/heads/feature","latestCommit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				"toRef":{"id":"refs/heads/main","latestCommit":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
				"reviewers":[%s]}`,
			reviews: map[string]string{
				approved:         `{"user":{"id":101,"name":"reviewer"},"role":"REVIEWER","approved":true,"status":"APPROVED"}`,
				changesRequested: `{"user":{"id":101,"name":"reviewer"},"role":"REVIEWER","approved":false,"status":"NEEDS_WORK"}`,
				withdrawn:        `{"user":{"id":101,"name":"reviewer"},"role":"REVIEWER","approved":false,"status":"UNAPPROVED"}`,
			},
		},
		{
			name: "cloud", host: platform.DefaultBitbucketHost,
			newClient: func(transport http.RoundTripper) (platform.Provider, error) {
				return bitbucket.NewClient(platform.DefaultBitbucketHost, staticBitbucketToken("token"), transport, nil)
			},
			repoJSON: `{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"PROJECT/widgets"}`,
			pullJSON: `{"id":7,"state":"OPEN","title":"Example","created_on":"2026-09-01T00:00:00Z","updated_on":"2026-09-01T00:00:00Z",
				"source":{"branch":{"name":"feature"},"commit":{"hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
				"destination":{"branch":{"name":"main"},"commit":{"hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}},
				"participants":[%s]}`,
			reviews: map[string]string{
				approved:         `{"user":{"uuid":"{22222222-2222-4222-8222-222222222222}"},"role":"REVIEWER","approved":true,"state":"approved"}`,
				changesRequested: `{"user":{"uuid":"{22222222-2222-4222-8222-222222222222}"},"role":"REVIEWER","approved":false,"state":"changes_requested"}`,
				withdrawn:        `{"user":{"uuid":"{22222222-2222-4222-8222-222222222222}"},"role":"REVIEWER","approved":false,"state":null}`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			ctx := t.Context()
			database := openTestDB(t)
			var review string
			client, err := tt.newClient(platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				body := `{"values":[],"isLastPage":true}`
				switch path.Base(r.URL.Path) {
				case "widgets", "{11111111-1111-4111-8111-111111111111}":
					body = tt.repoJSON
				case "7":
					body = fmt.Sprintf(tt.pullJSON, tt.reviews[review])
				}
				return &http.Response{
					StatusCode: http.StatusOK, Header: make(http.Header),
					Body: io.NopCloser(strings.NewReader(body)), Request: r,
				}, nil
			}))
			require.NoError(err)
			registry, err := platform.NewRegistry(client)
			require.NoError(err)
			syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, []ghclient.RepoRef{{
				Platform: platform.KindBitbucket, PlatformHost: tt.host, Owner: "PROJECT", Name: "widgets",
			}}, time.Minute, nil, nil)

			for _, step := range []struct{ review, want string }{
				{approved, "APPROVED"},
				{changesRequested, "CHANGES_REQUESTED"},
				{approved, "APPROVED"},
				{withdrawn, ""},
			} {
				review = step.review
				require.NoError(syncer.SyncMROnProvider(
					ctx, platform.KindBitbucket, tt.host, "PROJECT", "widgets", 7,
				))
				stored, err := database.GetMergeRequest(ctx, "bitbucket", tt.host, "PROJECT", "widgets", 7)
				require.NoError(err)
				require.NotNil(stored)
				assert.Equal(t, step.want, stored.ReviewDecision, "after the review is %s", step.review)
			}
		})
	}
}

func TestBitbucketCloudConversationCommentsReachReaders(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := openTestDB(t)

	const host = platform.DefaultBitbucketHost
	pullComments := `{"id":10,"created_on":"2026-09-01T01:00:00Z","content":{"raw":"question"},"user":{"uuid":"{22222222-2222-4222-8222-222222222222}"}},
		{"id":11,"created_on":"2026-09-01T02:00:00Z","content":{"raw":"answer"},"parent":{"id":10},"user":{"uuid":"{33333333-3333-4333-8333-333333333333}"}},
		{"id":12,"created_on":"2026-09-01T03:00:00Z","content":{"raw":"inline"},"inline":{"path":"main.go","to":2},"user":{"uuid":"{22222222-2222-4222-8222-222222222222}"}}`
	issueComments := `{"id":20,"created_on":"2026-09-01T04:00:00Z","content":{"raw":"same here"},"user":{"uuid":"{22222222-2222-4222-8222-222222222222}"}}`
	pullState, issueState := "OPEN", "new"
	client, err := bitbucket.NewClient(host, staticBitbucketToken("token"), platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"values":[]}`
		route := strings.TrimSuffix(r.URL.Path, "/")
		switch {
		case strings.HasSuffix(route, "/pullrequests/7/comments"):
			body = `{"values":[` + pullComments + `]}`
		case strings.HasSuffix(route, "/issues/4/comments"):
			body = `{"values":[` + issueComments + `]}`
		case strings.HasSuffix(route, "/pullrequests/7"):
			body = `{"id":7,"state":"` + pullState + `","title":"Example","comment_count":3,"created_on":"2026-09-01T00:00:00Z","updated_on":"2026-09-01T00:00:00Z",
				"source":{"branch":{"name":"feature"},"commit":{"hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
				"destination":{"branch":{"name":"main"},"commit":{"hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}}`
		case strings.HasSuffix(route, "/issues/4"):
			body = `{"id":4,"state":"` + issueState + `","title":"Example","created_on":"2026-09-01T00:00:00Z","updated_on":"2026-09-01T00:00:00Z"}`
		case path.Base(route) == "widgets", path.Base(route) == "{11111111-1111-4111-8111-111111111111}":
			body = `{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets","has_issues":true}`
		}
		return &http.Response{
			StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(body)), Request: r,
		}, nil
	}), nil)
	require.NoError(err)
	registry, err := platform.NewRegistry(client)
	require.NoError(err)
	syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, []ghclient.RepoRef{{
		Platform: platform.KindBitbucket, PlatformHost: host, Owner: "team", Name: "widgets",
	}}, time.Minute, nil, nil)

	syncItems := func() (*db.MergeRequest, *db.Issue) {
		require.NoError(syncer.SyncMROnProvider(ctx, platform.KindBitbucket, host, "team", "widgets", 7))
		require.NoError(syncer.SyncIssueOnProvider(ctx, platform.KindBitbucket, host, "team", "widgets", 4))
		pull, err := database.GetMergeRequest(ctx, "bitbucket", host, "team", "widgets", 7)
		require.NoError(err)
		require.NotNil(pull)
		issue, err := database.GetIssue(ctx, "bitbucket", host, "team", "widgets", 4)
		require.NoError(err)
		require.NotNil(issue)
		return pull, issue
	}
	activityComments := func() []string {
		items, err := database.ListActivity(ctx, db.ListActivityOpts{Types: []string{"comment"}, Limit: 50})
		require.NoError(err)
		bodies := make([]string, 0, len(items))
		for _, item := range items {
			bodies = append(bodies, item.BodyPreview)
		}
		return bodies
	}

	pull, issue := syncItems()
	assert.ElementsMatch([]string{"question", "answer", "same here", "inline"}, activityComments())
	assert.Equal(2, pull.CommentCount, "inline review comments are not conversation comments")
	assert.Equal(1, issue.CommentCount)

	tx, err := database.ReadDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	require.NoError(err)
	t.Cleanup(func() { _ = tx.Rollback() })
	start := time.Date(2026, 9, 1, 0, 30, 0, 0, time.UTC)
	rows, err := db.LoadArchiveReportActivity(ctx, tx, []int64{pull.RepoID}, start, start.Add(24*time.Hour))
	require.NoError(err)
	require.NoError(tx.Commit())
	reported := map[string]db.ArchiveReportActivityKind{}
	for _, row := range rows {
		reported[row.Body] = row.Kind
	}
	assert.Len(rows, 4)
	assert.Equal(map[string]db.ArchiveReportActivityKind{
		"question": db.ArchiveReportActivityOrdinaryComment, "answer": db.ArchiveReportActivityOrdinaryComment,
		"same here": db.ArchiveReportActivityOrdinaryComment, "inline": db.ArchiveReportActivityInlineReviewComment,
	}, reported)

	// Edits and deletes are accepted only for stored conversation comments.
	for id, want := range map[int64]bool{10: true, 12: false} {
		exists, err := database.MRCommentEventExists(ctx, pull.ID, id)
		require.NoError(err)
		assert.Equal(want, exists, "pull request comment %d", id)
	}
	exists, err := database.IssueCommentEventExists(ctx, issue.ID, 20)
	require.NoError(err)
	assert.True(exists)

	pullComments = strings.Replace(pullComments, `"id":11,`, `"id":11,"deleted":true,`, 1)
	issueComments = ""
	pullState, issueState = "MERGED", "resolved"
	pull, issue = syncItems()
	assert.ElementsMatch([]string{"question", "inline"}, activityComments(), "refreshing a closed item removes comments deleted upstream")
	assert.Equal(1, pull.CommentCount)
	assert.Zero(issue.CommentCount)
}

func TestBitbucketCloudSyncToleratesPageLenLimitUnavailableForkAndGoneIssues(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := openTestDB(t)

	const host = platform.DefaultBitbucketHost
	var prRequests, issueRequests atomic.Int32
	client, err := bitbucket.NewClient(host, staticBitbucketToken("token"), platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		status := http.StatusOK
		body := `{"values":[]}`
		route := strings.TrimSuffix(r.URL.Path, "/")
		switch {
		case strings.HasSuffix(route, "/pullrequests"):
			prRequests.Add(1)
			if r.URL.Query().Get("pagelen") != "50" {
				status = http.StatusBadRequest
				body = `{"type":"error","error":{"message":"Invalid pagelen"}}`
			} else {
				body = `{"values":[
					{"id":78,"state":"OPEN","title":"Fork PR","created_on":"2026-09-01T00:00:00Z","updated_on":"2026-09-01T00:00:00Z",
						"source":{"branch":{"name":"patch"},"commit":{"hash":"aaaaaaaaaaaa"},"repository":{"uuid":"{33333333-3333-4333-8333-333333333333}","full_name":"contributor/widgets"}},
						"destination":{"branch":{"name":"main"},"commit":{"hash":"bbbbbbbbbbbb"},"repository":{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets"}}},
					{"id":79,"state":"OPEN","title":"Local PR","created_on":"2026-09-01T01:00:00Z","updated_on":"2026-09-01T01:00:00Z",
						"source":{"branch":{"name":"feature"},"commit":{"hash":"cccccccccccc"},"repository":{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets"}},
						"destination":{"branch":{"name":"main"},"commit":{"hash":"bbbbbbbbbbbb"},"repository":{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets"}}}
				]}`
			}
		case strings.Contains(route, "/repositories/contributor/") && strings.Contains(route, "/commit/"):
			status = http.StatusGone
			body = `{"type":"error","error":{"message":"That content is unavailable"}}`
		case strings.HasSuffix(route, "/commit/bbbbbbbbbbbb"):
			body = `{"hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`
		case strings.HasSuffix(route, "/commit/cccccccccccc"):
			body = `{"hash":"cccccccccccccccccccccccccccccccccccccccc"}`
		case strings.HasSuffix(route, "/issues"):
			issueRequests.Add(1)
			status = http.StatusGone
			body = `{"type":"error","error":{"message":"CHANGE-3071 - Functionality has been deprecated"}}`
		case path.Base(route) == "widgets", path.Base(route) == "{11111111-1111-4111-8111-111111111111}":
			body = `{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets","has_issues":true}`
		}
		return &http.Response{
			StatusCode: status, Status: http.StatusText(status), Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(body)), Request: r,
		}, nil
	}), nil)
	require.NoError(err)
	registry, err := platform.NewRegistry(client)
	require.NoError(err)
	syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, []ghclient.RepoRef{{
		Platform: platform.KindBitbucket, PlatformHost: host, Owner: "team", Name: "widgets",
	}}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)

	var results []ghclient.RepoSyncResult
	syncer.SetOnSyncCompleted(func(got []ghclient.RepoSyncResult) {
		results = got
	})
	syncer.RunOnce(ctx)

	require.Len(results, 1)
	assert.Empty(results[0].Error, "deprecated issue tracker and unavailable fork must not fail repository sync")
	assert.Equal(int32(1), issueRequests.Load())
	assert.Equal(int32(1), prRequests.Load())

	forkPR, err := database.GetMergeRequest(ctx, "bitbucket", host, "team", "widgets", 78)
	require.NoError(err)
	require.NotNil(forkPR)
	assert.Empty(forkPR.PlatformHeadSHA)
	assert.Equal("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", forkPR.PlatformBaseSHA)

	localPR, err := database.GetMergeRequest(ctx, "bitbucket", host, "team", "widgets", 79)
	require.NoError(err)
	require.NotNil(localPR)
	assert.Equal("cccccccccccccccccccccccccccccccccccccccc", localPR.PlatformHeadSHA)
	assert.Equal("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", localPR.PlatformBaseSHA)

	// A second background pass skips issues due to the disabled-feature cooldown
	// while continuing to sync pull requests cleanly.
	results = nil
	syncer.RunOnce(ctx)
	require.Len(results, 1)
	assert.Empty(results[0].Error)
	assert.Equal(int32(1), issueRequests.Load(), "issues should stay on cooldown after 410 Gone")
	assert.Equal(int32(2), prRequests.Load(), "pull requests should still sync on the next pass")
}
