package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/activityrelay"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

// queuedPR7 is pull request 7 at position 1 of its base branch's queue.
const queuedPR7 = `{"data":{"repository":{"pullRequest":{
	"state":"OPEN","baseRefName":"main","isMergeQueueEnabled":true,
	"mergeQueueEntry":{"position":1,"state":"AWAITING_CHECKS","enqueuedAt":"2026-10-14T19:05:15Z","estimatedTimeToMerge":240},
	"latestQueueEvent":{"nodes":[{"__typename":"AddedToMergeQueueEvent"}]}
}}}}`

// removedPR7 is pull request 7 after its queue removed it for a failed check
// run and a failed commit status on the merge group commit. Its lint check
// failed once and passed on a rerun.
const removedPR7 = `{"data":{"repository":{"pullRequest":{
	"state":"OPEN","baseRefName":"main","isMergeQueueEnabled":true,"mergeQueueEntry":null,
	"latestQueueEvent":{"nodes":[{"__typename":"RemovedFromMergeQueueEvent","createdAt":"2026-10-14T19:06:07Z","reason":"branch_protection_failure",
		"beforeCommit":{"statusCheckRollup":{"contexts":{"nodes":[
			{"__typename":"CheckRun","databaseId":1,"name":"lint","status":"COMPLETED","conclusion":"FAILURE","startedAt":"2026-10-14T19:05:20Z","detailsUrl":"https://github.com/acme/widgets/actions/runs/1/job/1"},
			{"__typename":"CheckRun","databaseId":4,"name":"lint","status":"COMPLETED","conclusion":"SUCCESS","startedAt":"2026-10-14T19:05:40Z","detailsUrl":"https://github.com/acme/widgets/actions/runs/1/job/4"},
			{"__typename":"CheckRun","name":"changes","conclusion":"SKIPPED","detailsUrl":"https://github.com/acme/widgets/actions/runs/1/job/2"},
			{"__typename":"CheckRun","name":"unit tests","conclusion":"FAILURE","detailsUrl":"https://github.com/acme/widgets/actions/runs/1/job/3"},
			{"__typename":"StatusContext","context":"ci/deploy-preview","state":"SUCCESS","targetUrl":"https://ci.example.com/1"},
			{"__typename":"StatusContext","context":"ci/external","state":"ERROR","targetUrl":"javascript:alert(1)"}
		]}}}}]}
}}}}`

// mergedByQueuePR7 is pull request 7 after the queue merged it, while GitHub
// still reports it open.
const mergedByQueuePR7 = `{"data":{"repository":{"pullRequest":{
	"state":"OPEN","baseRefName":"main","isMergeQueueEnabled":true,"mergeQueueEntry":null,
	"latestQueueEvent":{"nodes":[{"__typename":"RemovedFromMergeQueueEvent","createdAt":"2026-10-14T19:09:58Z","reason":"merged"}]}
}}}}`

// manuallyRemovedPR7 is pull request 7 after someone removed it from the
// queue.
const manuallyRemovedPR7 = `{"data":{"repository":{"pullRequest":{
	"state":"OPEN","baseRefName":"main","isMergeQueueEnabled":true,"mergeQueueEntry":null,
	"latestQueueEvent":{"nodes":[{"__typename":"RemovedFromMergeQueueEvent","createdAt":"2026-10-14T19:09:58Z","reason":"manual"}]}
}}}}`

// enqueuedUnlistedPR7 is pull request 7 just after it was enqueued, before
// the queue lists it.
const enqueuedUnlistedPR7 = `{"data":{"repository":{"pullRequest":{
	"state":"OPEN","baseRefName":"main","isMergeQueueEnabled":true,"mergeQueueEntry":null,
	"latestQueueEvent":{"nodes":[{"__typename":"AddedToMergeQueueEvent"}]}
}}}}`

// noQueuePR7 is pull request 7 on a base branch without a merge queue.
const noQueuePR7 = `{"data":{"repository":{"pullRequest":{
	"state":"OPEN","baseRefName":"main","isMergeQueueEnabled":false,"mergeQueueEntry":null,
	"latestQueueEvent":{"nodes":[]}
}}}}`

const squashConfiguration = `{"data":{"repository":{"mergeQueue":{"configuration":{"mergeMethod":"SQUASH"}}}}}`

// refusedResponse answers like GitHub does for a GitHub App without the
// Merge queues permission.
const refusedResponse = `{"data":{"repository":{"pullRequest":null}},` +
	`"errors":[{"type":"FORBIDDEN","path":["repository","pullRequest","mergeQueueEntry"],"message":"Resource not accessible by integration"}]}`

// prQueueGraphQL serves pull request queue reads and queue configuration
// reads, and counts each kind.
type prQueueGraphQL struct {
	mu            sync.Mutex
	pullRequest   string
	configuration string
	prReads       atomic.Int32
	configReads   atomic.Int32
}

func newPRQueueGraphQL(pullRequest string) *prQueueGraphQL {
	return &prQueueGraphQL{pullRequest: pullRequest, configuration: squashConfiguration}
}

func (g *prQueueGraphQL) set(pullRequest string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pullRequest = pullRequest
}

func (g *prQueueGraphQL) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case bytes.Contains(body, []byte("configuration")):
		g.configReads.Add(1)
		_, _ = io.WriteString(w, g.configuration)
	case bytes.Contains(body, []byte("isMergeQueueEnabled")):
		g.prReads.Add(1)
		_, _ = io.WriteString(w, g.pullRequest)
	case bytes.Contains(body, []byte("pullRequests")):
		_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequests":{"totalCount":0,"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":""}}}}}`)
	default:
		_, _ = io.WriteString(w, `{"data":{"repository":{"issues":{"totalCount":0,"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":""}}}}}`)
	}
}

func newMergeQueueTestSyncer(
	t *testing.T, gql http.Handler,
) (*Syncer, *db.DB, RepoRef, int64) {
	t.Helper()
	return newMergeQueueTestSyncerWithClient(t, gql, &mockClient{})
}

func newMergeQueueTestSyncerWithClient(
	t *testing.T, gql http.Handler, client *mockClient,
) (*Syncer, *db.DB, RepoRef, int64) {
	t.Helper()
	database := openTestDB(t)
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widgets"))
	require.NoError(t, err)
	require.NoError(t, database.UpdateRepoViewerCanMerge(t.Context(), repoID, true))
	now := time.Now().UTC().Truncate(time.Second)
	for _, number := range []int{7, 8} {
		_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
			RepoID: repoID, PlatformID: int64(7000 + number), Number: number,
			Title: "Queued change", Author: "author", State: db.MergeRequestStateOpen,
			HeadBranch: "feature", BaseBranch: "main",
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		})
		require.NoError(t, err)
	}

	srv := httptest.NewServer(gql)
	t.Cleanup(srv.Close)
	repo := RepoRef{
		Owner: "acme", Name: "widgets", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(testRepoID("acme", "widgets")),
	}
	syncer := NewSyncer(
		map[string]Client{"github.com": client}, database, nil,
		[]RepoRef{repo}, time.Minute, nil, nil,
	)
	syncer.SetFetchers(map[string]*GraphQLFetcher{
		"github.com": NewGraphQLFetcherWithClient(
			githubv4.NewEnterpriseClient(srv.URL, srv.Client()), nil,
		),
	})
	return syncer, database, repo, repoID
}

// newSplitCredentialMergeQueueSyncer routes reads through app and writes
// through user, like a GitHub App sync credential with a user merge token.
func newSplitCredentialMergeQueueSyncer(
	t *testing.T, app, user http.Handler,
) (*Syncer, *db.DB, RepoRef, int64) {
	t.Helper()
	return newSplitCredentialMergeQueueSyncerWithClient(t, app, user, &mockClient{})
}

func newSplitCredentialMergeQueueSyncerWithClient(
	t *testing.T, app, user http.Handler, client *mockClient,
) (*Syncer, *db.DB, RepoRef, int64) {
	t.Helper()
	syncer, database, repo, repoID := newMergeQueueTestSyncerWithClient(t, app, client)
	appSrv := httptest.NewServer(app)
	t.Cleanup(appSrv.Close)
	userSrv := httptest.NewServer(user)
	t.Cleanup(userSrv.Close)
	router, err := NewHostRouter("github.com", &Route{
		Key:    RouteKey{Host: "github.com", Owner: "acme"},
		Client: client,
		Fetcher: NewGraphQLFetcherWithClient(
			githubv4.NewEnterpriseClient(appSrv.URL, appSrv.Client()), nil,
		),
		WriteFetcher: NewGraphQLFetcherWithClient(
			githubv4.NewEnterpriseClient(userSrv.URL, userSrv.Client()), nil,
		),
		ReadIdentity:  IdentityKey{Host: "github.com", Principal: "app:1"},
		WriteIdentity: IdentityKey{Host: "github.com", Principal: "user:7"},
	})
	require.NoError(t, err)
	syncer.SetGitHubRouters(map[string]*HostRouter{"github.com": router})
	return syncer, database, repo, repoID
}

// servingPR returns a client whose pull request detail reads succeed for
// number, so a detail sync completes and runs its queue check.
func servingPR(number int) *mockClient {
	return &mockClient{
		singlePR: buildOpenPR(number, time.Now().UTC()),
		comments: []*gh.IssueComment{}, reviews: []*gh.PullRequestReview{}, commits: []*gh.RepositoryCommit{},
	}
}

func relayHintForPR(number int) activityrelay.Hint {
	return activityrelay.Hint{
		Provider: "github", Host: "github.com", RepositoryID: testRepoID("acme", "widgets"),
		Target: activityrelay.PullRequest, Number: number,
	}
}

func TestRefreshPullRequestMergeQueueStoresQueuedState(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(queuedPR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)
	var announced []int
	syncer.SetOnMergeQueueChanged(func(_ context.Context, _ int64, number int) {
		announced = append(announced, number)
	})

	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	assert.True(state.Enabled)
	assert.True(state.Queued)
	assert.Equal(1, state.Position)
	assert.Equal("AWAITING_CHECKS", state.State)
	assert.Equal("squash", state.MergeMethod)
	require.NotNil(state.EstimatedTimeToMerge)
	assert.Equal(4*time.Minute, *state.EstimatedTimeToMerge)
	assert.Equal([]int{7}, announced)

	assert.False(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7),
		"an unchanged queue state is not announced again")
}

func TestRefreshPullRequestMergeQueueKeepsRemovalReason(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(queuedPR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)
	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))

	gql.set(removedPR7)
	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	assert.False(state.Queued)
	assert.Equal("branch_protection_failure", state.RemovalReason)
	require.NotNil(state.RemovedAt)
	assert.Equal(time.Date(2026, time.October, 14, 19, 6, 7, 0, time.UTC), *state.RemovedAt)
	assert.Equal([]db.MergeQueueFailedCheck{
		{Name: "ci/external"},
		{Name: "unit tests", URL: "https://github.com/acme/widgets/actions/runs/1/job/3"},
	}, state.RemovalFailedChecks, "only the latest attempts that did not pass are kept, without unsafe links")

	// Queuing it again replaces the failure.
	gql.set(queuedPR7)
	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	state, err = database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	assert.True(state.Queued)
	assert.Empty(state.RemovalReason)
	assert.Empty(state.RemovalFailedChecks)
}

// A merge group can have more checks than one response holds. A rerun or a
// failure on a later page decides which jobs stopped the merge, so nothing is
// named until every page was read.
func TestRemovalNamesFailedChecksOnlyAfterReadingEveryPage(t *testing.T) {
	t.Parallel()

	const (
		lintFailed = `{"__typename":"CheckRun","databaseId":1,"name":"lint","status":"COMPLETED","conclusion":"FAILURE","startedAt":"2026-10-14T19:05:20Z","checkSuite":{"databaseId":17}}`
		lintPassed = `{"__typename":"CheckRun","databaseId":4,"name":"lint","status":"COMPLETED","conclusion":"SUCCESS","startedAt":"2026-10-14T19:05:40Z","checkSuite":{"databaseId":17}}`
		unitFailed = `{"__typename":"CheckRun","databaseId":3,"name":"unit","status":"COMPLETED","conclusion":"FAILURE","startedAt":"2026-10-14T19:05:20Z","checkSuite":{"databaseId":17}}`
		// Another workflow's lint job, which runs in its own check suite.
		otherLintPassed = `{"__typename":"CheckRun","databaseId":5,"name":"lint","status":"COMPLETED","conclusion":"SUCCESS","startedAt":"2026-10-14T19:05:50Z","checkSuite":{"databaseId":19}}`
	)
	page := func(checks, next string) string {
		return fmt.Sprintf(`{"contexts":{"nodes":[%s],"pageInfo":{"hasNextPage":%t,"endCursor":%q}}}`, checks, next != "", next)
	}
	for _, tc := range []struct {
		name  string
		first string
		// later holds the rollup served for each cursor. A cursor without one
		// gets a GraphQL error.
		later       map[string]string
		wantFailed  []db.MergeQueueFailedCheck
		wantCursors []string
	}{
		{
			name:       "complete first page needs no other request",
			first:      page(lintFailed+","+unitFailed+","+lintPassed, ""),
			wantFailed: []db.MergeQueueFailedCheck{{Name: "unit"}},
		},
		{
			name:        "rerun and failure on the second page",
			first:       page(lintFailed, "c1"),
			later:       map[string]string{"c1": page(unitFailed+","+lintPassed, "")},
			wantFailed:  []db.MergeQueueFailedCheck{{Name: "unit"}},
			wantCursors: []string{"c1"},
		},
		{
			name:        "rerun on the third page",
			first:       page(lintFailed, "c1"),
			later:       map[string]string{"c1": page(unitFailed, "c2"), "c2": page(lintPassed, "")},
			wantFailed:  []db.MergeQueueFailedCheck{{Name: "unit"}},
			wantCursors: []string{"c1", "c2"},
		},
		{
			name:       "same job name in another workflow on one page",
			first:      page(lintFailed+","+otherLintPassed, ""),
			wantFailed: []db.MergeQueueFailedCheck{{Name: "lint"}},
		},
		{
			name:        "same job name in another workflow on the third page",
			first:       page(lintFailed, "c1"),
			later:       map[string]string{"c1": page(unitFailed, "c2"), "c2": page(otherLintPassed, "")},
			wantFailed:  []db.MergeQueueFailedCheck{{Name: "lint"}, {Name: "unit"}},
			wantCursors: []string{"c1", "c2"},
		},
		{
			name:        "rerun and another workflow with the same job name",
			first:       page(lintFailed+","+otherLintPassed, "c1"),
			later:       map[string]string{"c1": page(lintPassed+","+unitFailed, "")},
			wantFailed:  []db.MergeQueueFailedCheck{{Name: "unit"}},
			wantCursors: []string{"c1"},
		},
		{
			name:        "second page refused",
			first:       page(lintFailed, "c1"),
			wantCursors: []string{"c1"},
		},
		{
			name:        "third page refused",
			first:       page(lintFailed, "c1"),
			later:       map[string]string{"c1": page(unitFailed, "c2")},
			wantCursors: []string{"c1", "c2"},
		},
		{
			name:        "checks gone before the second page",
			first:       page(lintFailed, "c1"),
			later:       map[string]string{"c1": "null"},
			wantCursors: []string{"c1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert := assert.New(t)
			require := require.New(t)
			removal := newPRQueueGraphQL(`{"data":{"repository":{"pullRequest":{
				"state":"OPEN","baseRefName":"main","isMergeQueueEnabled":true,"mergeQueueEntry":null,
				"latestQueueEvent":{"nodes":[{"__typename":"RemovedFromMergeQueueEvent","createdAt":"2026-10-14T19:06:07Z","reason":"branch_protection_failure",
					"beforeCommit":{"id":"C_group","statusCheckRollup":` + tc.first + `}}]}
			}}}}`)
			var mu sync.Mutex
			var cursors []string
			gql := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				var request struct {
					Variables struct{ ID, Cursor string }
				}
				_ = json.Unmarshal(body, &request)
				if request.Variables.ID != "C_group" {
					r.Body = io.NopCloser(bytes.NewReader(body))
					removal.ServeHTTP(w, r)
					return
				}
				mu.Lock()
				cursors = append(cursors, request.Variables.Cursor)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				rollup, ok := tc.later[request.Variables.Cursor]
				if !ok {
					_, _ = io.WriteString(w, `{"data":{"node":null},"errors":[{"message":"Something went wrong while executing your query."}]}`)
					return
				}
				_, _ = io.WriteString(w, `{"data":{"node":{"statusCheckRollup":`+rollup+`}}}`)
			})
			syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)

			require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))

			state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
			require.NoError(err)
			require.NotNil(state)
			assert.False(state.Queued)
			assert.Equal("branch_protection_failure", state.RemovalReason, "the removal shows even when its checks cannot be read")
			assert.Equal(tc.wantFailed, state.RemovalFailedChecks)
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(tc.wantCursors, cursors)
			assert.EqualValues(1, removal.prReads.Load())
		})
	}
}

func TestRefreshPullRequestMergeQueueIgnoresQueueMerge(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	gql := newPRQueueGraphQL(mergedByQueuePR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)

	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)
	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	require.Empty(state.RemovalReason, "leaving the queue because it merged is not a failure")
}

func TestRefreshPullRequestMergeQueueClearsManualRemoval(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(queuedPR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)
	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))

	gql.set(manuallyRemovedPR7)
	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	assert.False(state.Queued)
	assert.Empty(state.RemovalReason, "a manual removal is a choice, not a failure to show")
	assert.Nil(state.RemovedAt)
}

func TestRefreshPullRequestMergeQueueShowsEnqueueBeforeQueueListsIt(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(enqueuedUnlistedPR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)

	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	assert.True(state.Queued)
	assert.Equal(0, state.Position, "the queue has not reported a position yet")
}

func TestRepositoryPassReadsOnlyQueuedPullRequests(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(queuedPR7)
	client := &mockClient{listOpenPRsErr: notModifiedErr()}
	syncer, database, repo, repoID := newMergeQueueTestSyncerWithClient(t, gql, client)
	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	reads := gql.prReads.Load()

	// The queue removes pull request 7 without touching it; an unchanged
	// pull list still lets the pass notice.
	gql.set(removedPR7)
	syncer.RunOnce(t.Context())

	assert.Equal(reads+1, gql.prReads.Load(), "only the queued pull request is read, not pull request 8")
	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	assert.Equal("branch_protection_failure", state.RemovalReason)
}

func TestRelayHintRefreshesPullRequestMergeQueue(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(queuedPR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncerWithClient(t, gql, servingPR(7))
	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))

	// GitHub sends a pull_request dequeued webhook; the relay forwards it.
	gql.set(removedPR7)
	_ = syncer.refreshRelayHint(WithSyncBudget(t.Context()), relayHintForPR(7))

	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	assert.Equal("branch_protection_failure", state.RemovalReason,
		"the relay hint surfaces the removal without waiting for a pass")
}

func TestRelayHintSkipsPullRequestRecentlySeenWithoutQueue(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(noQueuePR7)
	syncer, _, repo, repoID := newMergeQueueTestSyncerWithClient(t, gql, servingPR(7))
	now := time.Now().UTC()
	syncer.now = func() time.Time { return now }
	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)
	require.EqualValues(1, gql.prReads.Load())

	_ = syncer.refreshRelayHint(WithSyncBudget(t.Context()), relayHintForPR(7))
	assert.EqualValues(1, gql.prReads.Load(), "a base branch without a queue is not re-read on every hint")

	now = now.Add(mergeQueueRecheck + time.Minute)
	_ = syncer.refreshRelayHint(WithSyncBudget(t.Context()), relayHintForPR(7))
	assert.EqualValues(2, gql.prReads.Load(), "it is checked again once the recheck interval passes")
}

func TestBlockedPullRequestRereadsQueueWithinRecheckInterval(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(noQueuePR7)
	client := servingPR(7)
	client.singlePR.MergeableState = new("blocked")
	syncer, database, repo, repoID := newMergeQueueTestSyncerWithClient(t, gql, client)
	// A snapshot older than the seeded row is correctly rejected by sync.
	client.singlePR.UpdatedAt = makeTimestamp(time.Now().UTC())
	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)
	require.EqualValues(1, gql.prReads.Load())

	require.NoError(syncer.refreshRelayHint(WithSyncBudget(t.Context()), relayHintForPR(7)))
	mr, err := database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(mr)
	require.Equal("blocked", mr.MergeableState)
	assert.EqualValues(2, gql.prReads.Load(),
		"a merge queue the branch just started requiring may be what blocks the pull request")
}

func TestManualRefreshSkipsArchivedRepository(t *testing.T) {
	t.Parallel()

	gql := newPRQueueGraphQL(queuedPR7)
	syncer, _, repo, repoID := newMergeQueueTestSyncer(t, gql)
	archived := repo
	archived.Archived = true
	syncer.SetRepos([]RepoRef{archived})

	assert.False(t, syncer.RefreshPullRequestMergeQueueForRepository(t.Context(), repoID, 7))
	assert.Zero(t, gql.prReads.Load(), "an archived repository gets no live queue read")
}

func TestRecordPullRequestEnqueuedShowsQueuedWhenReadFails(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(`{"errors":[{"message":"Something went wrong while executing your query."}]}`)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)

	syncer.RecordPullRequestEnqueued(t.Context(), repo, repoID, 7, "main")
	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	assert.True(state.Queued, "Forge shows its own enqueue until a read replaces it")
	assert.Equal(0, state.Position)

	// The next pass re-reads queued pull requests and takes GitHub's state.
	gql.set(queuedPR7)
	syncer.refreshQueuedPullRequests(t.Context(), repo, repoID)
	state, err = database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	assert.Equal(1, state.Position)
}

func TestMergeQueueReadsStopForHostWithoutMergeQueueSchema(t *testing.T) {
	t.Parallel()

	gql := newPRQueueGraphQL(`{"errors":[{"message":"Field 'mergeQueueEntry' doesn't exist on type 'PullRequest'"}]}`)
	syncer, _, repo, repoID := newMergeQueueTestSyncer(t, gql)

	assert.False(t, syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	assert.False(t, syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	assert.EqualValues(t, 1, gql.prReads.Load())
}

// refusingApp answers queue reads like a GitHub App without the Merge queues
// permission, and counts them.
type refusingApp struct {
	reads atomic.Int32
}

func (a *refusingApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	if bytes.Contains(body, []byte("isMergeQueueEnabled")) {
		a.reads.Add(1)
	}
	_, _ = io.WriteString(w, refusedResponse)
}

func TestMergeQueueReadsFallBackToMergeCredentialWhenAppIsRefused(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	user := newPRQueueGraphQL(queuedPR7)
	syncer, database, repo, repoID := newSplitCredentialMergeQueueSyncer(t, &refusingApp{}, user)

	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state, "the merge credential reads the queue the App cannot")
	require.True(state.Queued)
}

func TestMergeQueueReadsStayOnAppWhenItHasPermission(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	app := newPRQueueGraphQL(queuedPR7)
	user := newPRQueueGraphQL(queuedPR7)
	syncer, _, repo, repoID := newSplitCredentialMergeQueueSyncer(t, app, user)

	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	require.Zero(user.prReads.Load(), "a permitted App must not spend the merge credential's quota")
}

func TestRefusedAppIsRetriedAfterRecheckWindow(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	app := &refusingApp{}
	user := newPRQueueGraphQL(queuedPR7)
	syncer, _, repo, repoID := newSplitCredentialMergeQueueSyncer(t, app, user)
	now := time.Date(2026, time.October, 15, 3, 0, 0, 0, time.UTC)
	syncer.now = func() time.Time { return now }

	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)
	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)
	assert.EqualValues(1, app.reads.Load(), "a refused App is not asked again inside the recheck window")

	now = now.Add(mergeQueueReadRecheck + time.Minute)
	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)
	assert.EqualValues(2, app.reads.Load(), "the App is tried again once the window passes")
}

func TestAppWithMergeQueuesPermissionReadsQueueWithoutConfiguration(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	// The App can read the pull request's queue state but not the queue's
	// configuration, as GitHub allows with only the Merge queues permission.
	app := newPRQueueGraphQL(queuedPR7)
	app.configuration = `{"data":{"repository":{"mergeQueue":{"configuration":null}}},` +
		`"errors":[{"type":"FORBIDDEN","path":["repository","mergeQueue","configuration"],"message":"Resource not accessible by integration"}]}`
	user := newPRQueueGraphQL(queuedPR7)
	syncer, database, repo, repoID := newSplitCredentialMergeQueueSyncer(t, app, user)

	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	assert.Equal("squash", state.MergeMethod, "the merge method comes from the merge credential")
	assert.Zero(user.prReads.Load(), "queue reads stay on the App")
	assert.EqualValues(1, user.configReads.Load())

	// Later reads reuse the stored merge method until it is due again.
	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)
	assert.EqualValues(1, user.configReads.Load())
	state, err = database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	assert.Equal("squash", state.MergeMethod)
}

// A credential that GitHub refuses the queue configuration to cannot learn
// the merge method. That follows from the credential's permissions, not from a
// failed sync, so it is not reported as a warning on every recheck.
func TestRefusedMergeMethodReadIsNotAWarning(t *testing.T) { //nolint:paralleltest // replaces the default logger
	assert := assert.New(t)
	require := require.New(t)
	logs := captureDefaultLogs(t)
	gql := newPRQueueGraphQL(queuedPR7)
	gql.configuration = `{"data":{"repository":{"mergeQueue":{"configuration":null}}},` +
		`"errors":[{"type":"FORBIDDEN","path":["repository","mergeQueue","configuration"],"message":"Resource not accessible by integration"}]}`
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)

	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state, "the queue entry is stored without its merge method")
	assert.Empty(state.MergeMethod)
	assert.EqualValues(1, gql.configReads.Load())
	assert.NotContains(logs.String(), "level=WARN")
}

func TestRetargetedPullRequestIsReadAgainForNewBaseQueue(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(noQueuePR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)
	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)
	require.EqualValues(1, gql.prReads.Load())

	// The pull request is retargeted to a branch that has a queue.
	retargetPR7(t, database, repoID, "release", time.Now().UTC().Add(time.Minute))

	syncer.refreshPullRequestMergeQueueIfDue(t.Context(), repo, repoID, 7)
	assert.EqualValues(2, gql.prReads.Load(), "a new base branch is not covered by the old branch's cached absence")
}

func TestQueueReadOfClosedPullRequestClearsItsState(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	gql := newPRQueueGraphQL(queuedPR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)
	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))
	var announced []int
	syncer.SetOnMergeQueueChanged(func(_ context.Context, _ int64, number int) {
		announced = append(announced, number)
	})

	// GitHub reports the pull request merged before ordinary sync records it.
	gql.set(`{"data":{"repository":{"pullRequest":{"state":"MERGED","baseRefName":"main",` +
		`"isMergeQueueEnabled":true,"mergeQueueEntry":null,"latestQueueEvent":{"nodes":[]}}}}}`)
	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))

	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.Nil(state, "a merged pull request must not keep showing as queued")
	require.Equal([]int{7}, announced)
}

func TestMergeMethodReadOnceIsSharedByPullRequestsOnSameBranch(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	gql := newPRQueueGraphQL(queuedPR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)

	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)
	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 8)

	assert.EqualValues(1, gql.configReads.Load())
	state, err := database.GetMergeQueueState(t.Context(), repoID, 8)
	require.NoError(err)
	require.NotNil(state)
	assert.Equal("squash", state.MergeMethod, "the second pull request reuses the branch's merge method")
}

func TestReopenedPullRequestDoesNotShowPreCloseRemoval(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	gql := newPRQueueGraphQL(removedPR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)
	require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))

	// Closed and reopened after the removal. GitHub reports the reopening as
	// the latest event only to a query that asks for reopenings; otherwise
	// the pre-close removal is still the latest one it returns.
	reopened := `{"data":{"repository":{"pullRequest":{"state":"OPEN","baseRefName":"main",` +
		`"isMergeQueueEnabled":true,"mergeQueueEntry":null,` +
		`"latestQueueEvent":{"nodes":[{"__typename":"ReopenedEvent"}]}}}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case bytes.Contains(body, []byte("configuration")):
			_, _ = io.WriteString(w, squashConfiguration)
		case bytes.Contains(body, []byte("REOPENED_EVENT")):
			_, _ = io.WriteString(w, reopened)
		default:
			_, _ = io.WriteString(w, removedPR7)
		}
	}))
	t.Cleanup(srv.Close)
	syncer.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcherWithClient(
		githubv4.NewEnterpriseClient(srv.URL, srv.Client()), nil,
	)})
	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)

	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state)
	require.Empty(state.RemovalReason, "a removal from before the close no longer applies")
}

func TestNewHeadAfterRemovalClearsRemoval(t *testing.T) {
	t.Parallel()

	// GitHub returns the head change as the latest event only to a query
	// that asks for that kind of event; otherwise the removal is still the
	// latest one it returns.
	for _, tc := range []struct {
		name, itemType, event string
	}{
		{"force push", "HEAD_REF_FORCE_PUSHED_EVENT", `{"__typename":"HeadRefForcePushedEvent"}`},
		{"new commit", "PULL_REQUEST_COMMIT", `{"__typename":"PullRequestCommit"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require := require.New(t)
			gql := newPRQueueGraphQL(removedPR7)
			syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)
			require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))

			headChanged := `{"data":{"repository":{"pullRequest":{"state":"OPEN","baseRefName":"main",` +
				`"isMergeQueueEnabled":true,"mergeQueueEntry":null,` +
				`"latestQueueEvent":{"nodes":[` + tc.event + `]}}}}}`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				switch {
				case bytes.Contains(body, []byte("configuration")):
					_, _ = io.WriteString(w, squashConfiguration)
				case bytes.Contains(body, []byte(tc.itemType)):
					_, _ = io.WriteString(w, headChanged)
				default:
					_, _ = io.WriteString(w, removedPR7)
				}
			}))
			t.Cleanup(srv.Close)
			syncer.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcherWithClient(
				githubv4.NewEnterpriseClient(srv.URL, srv.Client()), nil,
			)})
			require.True(syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7))

			state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
			require.NoError(err)
			require.NotNil(state)
			require.False(state.Queued)
			require.Empty(state.RemovalReason, "a removal of a replaced head no longer applies")
			require.Nil(state.RemovedAt)
		})
	}
}

func TestDetailSyncDiscoversEnqueueForgeDidNotSee(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	// Pull request 9 was enqueued on GitHub while no relay hint arrived and
	// nobody had it open; its scheduled detail refresh still notices.
	gql := newPRQueueGraphQL(queuedPR7)
	client := &mockClient{
		singlePR: buildOpenPR(9, time.Now().UTC()),
		comments: []*gh.IssueComment{}, reviews: []*gh.PullRequestReview{}, commits: []*gh.RepositoryCommit{},
	}
	syncer, database, _, repoID := newMergeQueueTestSyncerWithClient(t, gql, client)

	require.NoError(syncer.SyncMR(t.Context(), "acme", "widgets", 9))

	state, err := database.GetMergeQueueState(t.Context(), repoID, 9)
	require.NoError(err)
	require.NotNil(state, "a detail refresh reads the queue state of a pull request Forge never saw queued")
	require.True(state.Queued)
}

func TestCancelledEnqueueReadStillRecordsQueuedState(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	gql := newPRQueueGraphQL(queuedPR7)
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	syncer.RecordPullRequestEnqueued(ctx, repo, repoID, 7, "main")

	state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
	require.NoError(err)
	require.NotNil(state, "GitHub accepted the enqueue, so it is recorded even if the request was cancelled")
	require.True(state.Queued)
	numbers, err := database.ListQueuedMergeRequestNumbers(t.Context(), repoID)
	require.NoError(err)
	require.Equal([]int{7}, numbers, "repository passes will re-read it")
}

func TestRefusedMergeMethodReadIsNotRepeatedEveryRefresh(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	// One credential that may read the queue but not its configuration, and
	// no merge credential to fall back to.
	gql := newPRQueueGraphQL(queuedPR7)
	gql.configuration = `{"data":{"repository":{"mergeQueue":{"configuration":null}}},` +
		`"errors":[{"type":"FORBIDDEN","path":["repository","mergeQueue","configuration"],"message":"Resource not accessible by integration"}]}`
	syncer, _, repo, repoID := newMergeQueueTestSyncer(t, gql)

	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 7)
	syncer.RefreshPullRequestMergeQueue(t.Context(), repo, repoID, 8)
	assert.EqualValues(1, gql.configReads.Load(), "a refused configuration read waits out the recheck interval")
}

func TestBranchWithoutQueueIsReadOnceForAllItsPullRequests(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	gql := newPRQueueGraphQL(noQueuePR7)
	syncer, _, repo, repoID := newMergeQueueTestSyncer(t, gql)

	syncer.refreshPullRequestMergeQueueIfDue(t.Context(), repo, repoID, 7)
	syncer.refreshPullRequestMergeQueueIfDue(t.Context(), repo, repoID, 8)
	assert.EqualValues(1, gql.prReads.Load(), "pull request 8 shares main's recent no-queue answer")
}

func TestScheduledDetailRefreshDiscoversEnqueueForgeDidNotSee(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	gql := newPRQueueGraphQL(queuedPR7)
	client := &mockClient{
		singlePR: buildOpenPR(9, time.Now().UTC()),
		comments: []*gh.IssueComment{}, reviews: []*gh.PullRequestReview{}, commits: []*gh.RepositoryCommit{},
	}
	syncer, database, repo, repoID := newMergeQueueTestSyncerWithClient(t, gql, client)

	// The detail drain refreshes dormant pull requests through fetchMRDetail.
	_, err := syncer.fetchMRDetail(WithSyncBudget(t.Context()), repo, repoID, 9)
	require.NoError(err)

	state, err := database.GetMergeQueueState(t.Context(), repoID, 9)
	require.NoError(err)
	require.NotNil(state, "the scheduled detail refresh reads queue state for a pull request nobody has open")
	require.True(state.Queued)
}

func TestPostSyncQueueCheckSkipsArchivedRepositoriesAndFailedSyncs(t *testing.T) {
	t.Parallel()

	gql := newPRQueueGraphQL(queuedPR7)
	syncer, _, repo, repoID := newMergeQueueTestSyncer(t, gql)
	archived := repo
	archived.Archived = true

	var synced error
	syncer.refreshMergeQueueAfterDetailSync(t.Context(), archived, repoID, 7, &synced)
	failed := errors.New("GitHub returned 502")
	syncer.refreshMergeQueueAfterDetailSync(t.Context(), repo, repoID, 7, &failed)
	assert.Zero(t, gql.prReads.Load(), "archived repositories and failed syncs get no live queue read")

	syncer.refreshMergeQueueAfterDetailSync(t.Context(), repo, repoID, 7, &synced)
	assert.EqualValues(t, 1, gql.prReads.Load())
}

func TestMergeQueueCachesFollowRepositoryIdentityNotRoute(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	gql := newPRQueueGraphQL(noQueuePR7)
	syncer, _, repo, repoID := newMergeQueueTestSyncer(t, gql)
	syncer.refreshPullRequestMergeQueueIfDue(t.Context(), repo, repoID, 7)
	assert.EqualValues(1, gql.prReads.Load())

	// A different repository now holds the acme/widgets route.
	other := repo
	other.Key = platform.RepositoryIDKey(testRepoID("acme", "widgets") + 1)
	syncer.refreshPullRequestMergeQueueIfDue(t.Context(), other, repoID, 8)
	assert.EqualValues(2, gql.prReads.Load(), "another repository on the same route does not inherit the no-queue answer")
}

func TestBulkHydrationChecksQueueStateAtMostHourly(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	gql := newPRQueueGraphQL(queuedPR7)
	syncer, _, repo, repoID := newMergeQueueTestSyncer(t, gql)
	now := time.Now().UTC()
	syncer.now = func() time.Time { return now }

	// A pull request bulk hydration marks fresh is checked, so an enqueue
	// without a relay hint is still noticed.
	syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "main")
	assert.EqualValues(1, gql.prReads.Load())

	// Bulk hydration repeats whenever the repository changes; it does not
	// re-read the queue each time.
	syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "main")
	assert.EqualValues(1, gql.prReads.Load())

	now = now.Add(mergeQueueBulkRecheck + time.Minute)
	syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "main")
	assert.EqualValues(2, gql.prReads.Load())
}

func TestBulkHydrationRetriesFailedQueueReadsAtMostHourly(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	// No credential may read the queue, so no read ever stores state.
	app := &refusingApp{}
	syncer, _, repo, repoID := newMergeQueueTestSyncer(t, app)
	now := time.Now().UTC()
	syncer.now = func() time.Time { return now }

	syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "main")
	assert.EqualValues(1, app.reads.Load())

	syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "main")
	assert.EqualValues(1, app.reads.Load(), "a failed read is not repeated on the next bulk pass")

	now = now.Add(mergeQueueBulkRecheck + time.Minute)
	syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "main")
	assert.EqualValues(2, app.reads.Load())
}

// The hourly limit covers repeated reads for one base branch. A pull request
// that moves to another base has a queue Forge has not checked yet.
func TestBulkHydrationChecksQueueOfNewBaseWithoutWaiting(t *testing.T) {
	t.Parallel()

	onRelease := func(response string) string {
		return strings.Replace(response, `"baseRefName":"main"`, `"baseRefName":"release"`, 1)
	}
	for _, tc := range []struct {
		name       string
		main       string
		release    string
		wantQueued bool
	}{
		{"queued on the old base only", queuedPR7, onRelease(noQueuePR7), false},
		{"queued on the new base only", noQueuePR7, onRelease(queuedPR7), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert := assert.New(t)
			require := require.New(t)
			gql := newPRQueueGraphQL(tc.main)
			syncer, database, repo, repoID := newMergeQueueTestSyncer(t, gql)
			now := time.Now().UTC()
			syncer.now = func() time.Time { return now }
			syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "main")
			require.EqualValues(1, gql.prReads.Load())

			now = now.Add(time.Minute)
			retargetPR7(t, database, repoID, "release", now)
			gql.set(tc.release)
			syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "release")
			assert.EqualValues(2, gql.prReads.Load())
			state, err := database.GetMergeQueueState(t.Context(), repoID, 7)
			require.NoError(err)
			require.NotNil(state)
			assert.Equal("release", state.BaseBranch)
			assert.Equal(tc.wantQueued, state.Queued)

			now = now.Add(time.Minute)
			syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "release")
			assert.EqualValues(2, gql.prReads.Load(), "the new base gets its own hourly limit")

			retargetPR7(t, database, repoID, "main", now)
			gql.set(tc.main)
			syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "main")
			assert.EqualValues(3, gql.prReads.Load(), "moving back is a base change too")

			// A detail refresh reads release between two bulk refreshes of main.
			now = now.Add(time.Minute)
			retargetPR7(t, database, repoID, "release", now)
			gql.set(tc.release)
			syncer.refreshPullRequestMergeQueueIfDue(t.Context(), repo, repoID, 7)
			require.EqualValues(4, gql.prReads.Load())
			now = now.Add(time.Minute)
			retargetPR7(t, database, repoID, "main", now)
			gql.set(tc.main)
			syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "main")
			assert.EqualValues(5, gql.prReads.Load(), "the earlier read of main was replaced by the detail refresh")
			state, err = database.GetMergeQueueState(t.Context(), repoID, 7)
			require.NoError(err)
			require.NotNil(state)
			assert.Equal("main", state.BaseBranch)
			assert.Equal(!tc.wantQueued, state.Queued)

			// A read that fails after the stored state still waits out the hour.
			now = now.Add(time.Minute)
			retargetPR7(t, database, repoID, "release", now)
			gql.set(refusedResponse)
			syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "release")
			assert.EqualValues(6, gql.prReads.Load())
			now = now.Add(time.Minute)
			syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "release")
			assert.EqualValues(6, gql.prReads.Load())
		})
	}
}

func TestBulkHydrationLimitsFailedQueueReadsPerBase(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	app := &refusingApp{}
	syncer, database, repo, repoID := newMergeQueueTestSyncer(t, app)
	now := time.Now().UTC()
	syncer.now = func() time.Time { return now }
	syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "main")
	assert.EqualValues(1, app.reads.Load())

	now = now.Add(time.Minute)
	retargetPR7(t, database, repoID, "release", now)
	syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "release")
	assert.EqualValues(2, app.reads.Load(), "a failed read for the old base does not delay the new one")

	syncer.refreshMergeQueueAfterBulkDetail(t.Context(), repo, repoID, 7, "release")
	assert.EqualValues(2, app.reads.Load(), "a failed read for the new base waits out the hour")
}

// retargetPR7 stores pull request 7 on another base branch, as a sync does
// after it was retargeted.
func retargetPR7(t *testing.T, database *db.DB, repoID int64, base string, at time.Time) {
	t.Helper()
	mr, err := database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 7)
	require.NoError(t, err)
	require.NotNil(t, mr)
	mr.BaseBranch = base
	mr.UpdatedAt = at
	_, err = database.UpsertMergeRequest(t.Context(), mr)
	require.NoError(t, err)
}
