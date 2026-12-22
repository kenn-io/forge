package github

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

// identityReplay writes the same pull request through the REST detail refresh
// and the bulk GraphQL sync.
type identityReplay struct {
	t      *testing.T
	db     *db.DB
	syncer *Syncer
	repo   RepoRef
	repoID int64
	pr     *gh.PullRequest
	bulk   *BulkPR
	now    time.Time
}

func newIdentityReplay(t *testing.T, rest *mockClient, pullJSON string) *identityReplay {
	t.Helper()
	database := openTestDB(t)
	repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com"}
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "owner", "repo"))
	require.NoError(t, err)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequests":{"totalCount":1,"nodes":[` +
			pullJSON + `],"pageInfo":{"hasNextPage":false}}}}}`))
	}))
	t.Cleanup(srv.Close)
	result, err := NewGraphQLFetcherWithClient(
		githubv4.NewEnterpriseClient(srv.URL, srv.Client()), nil,
	).FetchRepoPRs(t.Context(), "owner", "repo", false)
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 1)

	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	pr := buildOpenPR(1, now)
	pr.User = &gh.User{Login: new("automation[bot]"), Type: new("Bot")}
	return &identityReplay{
		t: t, db: database, repo: repo, repoID: repoID, pr: pr, bulk: &result.PullRequests[0], now: now,
		syncer: NewSyncer(map[string]Client{"github.com": rest}, database, nil, []RepoRef{repo}, time.Minute, nil, nil),
	}
}

func (r *identityReplay) syncREST() {
	r.t.Helper()
	normalized, err := NormalizePR(r.repoID, r.pr)
	require.NoError(r.t, err)
	id, revision, accepted, err := r.syncer.CommitMergeRequestParentSnapshot(r.t.Context(), r.repo, normalized)
	require.NoError(r.t, err)
	require.True(r.t, accepted)
	require.NoError(r.t, r.syncer.refreshTimeline(r.t.Context(), r.repo, id, revision, 1, ""))
}

func (r *identityReplay) syncGraphQL() {
	r.t.Helper()
	revisions := snapshotRevisions(r.t, r.db, r.repoID, db.ArchiveItemTypeMergeRequest)
	require.NoError(r.t, r.syncer.syncOpenMRFromBulk(
		r.t.Context(), r.repo, r.repoID, revisions, r.now, r.bulk, false,
	))
}

func (r *identityReplay) events(eventType string) []db.MREvent {
	r.t.Helper()
	mr, err := r.db.GetMergeRequestByRepoIDAndNumber(r.t.Context(), r.repoID, 1)
	require.NoError(r.t, err)
	require.NotNil(r.t, mr)
	events, err := r.db.ListMREventsOfType(r.t.Context(), mr.ID, eventType)
	require.NoError(r.t, err)
	return events
}

// commentAuthors lists the comment authors Activity shows under a bot filter.
func (r *identityReplay) commentAuthors(opts db.ListActivityOpts) []string {
	r.t.Helper()
	opts.Types = []string{"comment"}
	opts.Limit = 50
	items, err := r.db.ListActivity(r.t.Context(), opts)
	require.NoError(r.t, err)
	authors := make([]string, 0, len(items))
	for _, item := range items {
		authors = append(authors, item.Author)
	}
	return authors
}

func (r *identityReplay) reportIDs() map[string][]string {
	r.t.Helper()
	tx, err := r.db.ReadDB().BeginTx(r.t.Context(), nil)
	require.NoError(r.t, err)
	defer func() { _ = tx.Rollback() }()
	rows, err := db.LoadArchiveReportActivity(
		r.t.Context(), tx, []int64{r.repoID}, r.now.Add(-time.Hour), r.now.Add(time.Hour),
	)
	require.NoError(r.t, err)
	ids := make(map[string][]string)
	for _, row := range rows {
		ids[string(row.Kind)] = append(ids[string(row.Kind)], row.ProviderExternalID)
	}
	return ids
}

func identityPullJSON(connections string) string {
	return `{"id":"PR_1","databaseId":1000,"fullDatabaseId":"1000","number":1,"title":"test PR","state":"OPEN",
		"url":"https://github.com/owner/repo/pull/1","author":{"__typename":"Bot","login":"automation"},
		"createdAt":"2026-05-20T12:00:00Z","updatedAt":"2026-05-20T12:00:00Z",
		"headRefName":"feature-branch","baseRefName":"main","headRefOid":"abc123def456",` + connections + `}`
}

func TestGitHubRefreshesKeepAuthorsAndIDs(t *testing.T) {
	t.Parallel()
	at := &gh.Timestamp{Time: time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)}
	bot := &gh.User{Login: new("automation[bot]"), Type: new("Bot")}
	human := &gh.User{Login: new("lee"), Type: new("User")}
	replay := newIdentityReplay(t, &mockClient{
		comments: []*gh.IssueComment{
			{ID: new(int64(11)), NodeID: new("IC_11"), User: bot, Body: new("bot comment"), CreatedAt: at, UpdatedAt: at},
			{ID: new(int64(12)), NodeID: new("IC_12"), User: human, Body: new("human comment"), CreatedAt: at, UpdatedAt: at},
		},
		reviews: []*gh.PullRequestReview{
			{ID: new(int64(6459550240)), NodeID: new("PRR_41"), User: bot, State: new("COMMENTED"), Body: new("bot review"), SubmittedAt: at},
		},
	}, identityPullJSON(`
		"comments":{"nodes":[
			{"id":"IC_11","databaseId":11,"fullDatabaseId":"11","author":{"__typename":"Bot","login":"automation"},"body":"bot comment","createdAt":"2026-05-20T12:00:00Z","updatedAt":"2026-05-20T12:00:00Z"},
			{"id":"IC_12","databaseId":12,"fullDatabaseId":"12","author":{"__typename":"User","login":"lee"},"body":"human comment","createdAt":"2026-05-20T12:00:00Z","updatedAt":"2026-05-20T12:00:00Z"}
		]},
		"reviews":{"nodes":[
			{"id":"PRR_41","databaseId":null,"fullDatabaseId":"6459550240","author":{"__typename":"Bot","login":"automation"},"state":"COMMENTED","body":"bot review","submittedAt":"2026-05-20T12:00:00Z"}
		]}`))

	for _, pass := range []struct {
		name string
		sync func()
	}{
		{"REST", replay.syncREST},
		{"GraphQL", replay.syncGraphQL},
		{"REST again", replay.syncREST},
	} {
		pass.sync()
		mr, err := replay.db.GetMergeRequestByRepoIDAndNumber(t.Context(), replay.repoID, 1)
		require.NoError(t, err)
		assert.Equal(t, "automation[bot]", mr.Author, pass.name)
		assert.Equal(t, "automation[bot]", mr.AuthorDisplayName, pass.name)
		assert.Equal(t, []string{"automation[bot]"}, replay.commentAuthors(db.ListActivityOpts{OnlyBots: true}), pass.name)
		assert.Equal(t, []string{"lee"}, replay.commentAuthors(db.ListActivityOpts{HideBots: true}), pass.name)
		ids := replay.reportIDs()
		assert.ElementsMatch(t, []string{"IC_11", "IC_12"}, ids["ordinary_comment"], pass.name)
		assert.Equal(t, []string{"PRR_41"}, ids["review"], pass.name)
		reviews := replay.events("review")
		require.Len(t, reviews, 1, pass.name)
		assert.Equal(t, "automation[bot]", reviews[0].Author, pass.name)
		assert.Equal(t, new(int64(6459550240)), reviews[0].PlatformID, pass.name)
		assert.Equal(t, "review-6459550240", reviews[0].DedupeKey, pass.name)
	}
}

func TestGraphQLReviewsWithoutNumericIDsStaySeparate(t *testing.T) {
	t.Parallel()
	at := &gh.Timestamp{Time: time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)}
	replay := newIdentityReplay(t, &mockClient{reviews: []*gh.PullRequestReview{
		{ID: new(int64(41)), NodeID: new("PRR_41"), User: &gh.User{Login: new("lee")}, State: new("CHANGES_REQUESTED"), SubmittedAt: at},
		{ID: new(int64(42)), NodeID: new("PRR_42"), User: &gh.User{Login: new("sam")}, State: new("APPROVED"), SubmittedAt: at},
	}}, identityPullJSON(`"reviews":{"nodes":[
		{"id":"PRR_41","databaseId":null,"fullDatabaseId":null,"author":{"__typename":"User","login":"lee"},"state":"CHANGES_REQUESTED","submittedAt":"2026-05-20T12:00:00Z"},
		{"id":"PRR_42","databaseId":null,"fullDatabaseId":null,"author":{"__typename":"User","login":"sam"},"state":"APPROVED","submittedAt":"2026-05-20T12:00:00Z"}
	]}`))

	for _, sync := range []func(){replay.syncGraphQL, replay.syncREST, replay.syncGraphQL} {
		sync()
		var authors []string
		for _, review := range replay.events("review") {
			authors = append(authors, review.Author)
		}
		assert.ElementsMatch(t, []string{"lee", "sam"}, authors)
		assert.ElementsMatch(t, []string{"PRR_41", "PRR_42"}, replay.reportIDs()["review"])
	}
}

func TestGraphQLRecordsUseRESTBotLogins(t *testing.T) {
	t.Parallel()
	bot := &platformgithub.GraphQLActorRef{Login: "automation", Typename: "Bot"}
	pull := &platformgithub.GraphQLPR{MergedBy: bot}
	pull.AutoMergeRequest = &struct {
		EnabledAt *time.Time
		EnabledBy *platformgithub.GraphQLActorRef
	}{EnabledBy: bot}
	thread := platformgithub.GraphQLReviewThread{ID: githubv4.ID("PRRT_1")}
	comment := platformgithub.GraphQLReviewThreadComment{ID: githubv4.ID("PRRC_1"), FullDatabaseId: 7, Author: *bot}
	comment.PullRequestReview = &struct {
		DatabaseId     int64
		FullDatabaseId platformgithub.GraphQLInt64
	}{FullDatabaseId: 6459550240}
	thread.Comments.Nodes = []platformgithub.GraphQLReviewThreadComment{comment}
	pull.ReviewThreads.Nodes = []platformgithub.GraphQLReviewThread{thread}
	lifecycle := platformgithub.GraphQLLifecycleEvent{Actor: bot}
	assigned := platformgithub.GraphQLAssignedEvent{Actor: bot, Assignee: platformgithub.GraphQLAssignee{
		Typename: "Bot", Bot: platformgithub.GraphQLAssigneeID{Login: "automation"},
	}}
	pull.TimelineItems.Nodes = []platformgithub.GraphQLPullRequestTimelineItem{
		{Typename: "HeadRefForcePushedEvent", HeadRefForcePushedEvent: platformgithub.GraphQLHeadRefForcePushedEvent{Actor: bot}},
		{Typename: "CommentDeletedEvent", CommentDeletedEvent: platformgithub.GraphQLCommentDeletedEvent{Actor: bot, DeletedCommentAuthor: bot}},
		{Typename: "CrossReferencedEvent", CrossReferencedEvent: platformgithub.GraphQLCrossReferencedEvent{Actor: bot}},
		{Typename: "RenamedTitleEvent", RenamedTitleEvent: platformgithub.GraphQLRenamedTitleEvent{Actor: bot}},
		{Typename: "BaseRefChangedEvent", BaseRefChangedEvent: platformgithub.GraphQLBaseRefChangedEvent{Actor: bot}},
		{Typename: "AssignedEvent", AssignedEvent: assigned},
		{Typename: "UnassignedEvent", UnassignedEvent: assigned},
		{Typename: "AddedToMergeQueueEvent", AddedToMergeQueueEvent: lifecycle},
		{Typename: "MergedEvent", MergedEvent: lifecycle},
		{Typename: "ClosedEvent", ClosedEvent: lifecycle},
		{Typename: "ReopenedEvent", ReopenedEvent: lifecycle},
	}

	bulk := convertGQLPR(pull)

	assert.Equal(t, "automation[bot]", bulk.PR.GetMergedBy().GetLogin())
	assert.Equal(t, "automation[bot]", bulk.PR.GetAutoMerge().GetEnabledBy().GetLogin())
	require.Len(t, bulk.ReviewThreads, 1)
	assert.Equal(t, "automation[bot]", bulk.ReviewThreads[0].AuthorLogin)
	assert.Equal(t, "6459550240", bulk.ReviewThreads[0].ProviderReviewID)
	require.Len(t, bulk.TimelineEvents, len(pull.TimelineItems.Nodes))
	for _, event := range bulk.TimelineEvents {
		assert.Equal(t, "automation[bot]", event.Actor, event.EventType)
	}
	assert.Equal(t, "automation[bot]", bulk.TimelineEvents[1].DeletedCommentAuthor)
	normalized := platformgithub.NormalizeTimelineEvent(platform.RepoRef{}, 1, bulk.TimelineEvents[5])
	require.NotNil(t, normalized)
	assert.Equal(t, "self-assigned this", normalized.Summary)
}
