package db

import (
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/platform"
)

func TestBitbucketNames(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := openTestDB(t)
	repo, err := d.ObserveRepository(ctx, RepoIdentity{Platform: "bitbucket", PlatformHost: "bitbucket.org", Key: platform.RepositoryUUIDKey(uuid.MustParse("11111111-1111-4111-8111-111111111111")), Owner: "team", Name: "widgets"})
	require.NoError(t, err)
	id := repo.Repository.ID
	issue := testIssue(id, 1, withIssueAuthor("{one}"))
	issue.Title = "élan vital"
	issue.AssigneesJSON = `["{ann}"]`
	issueID, err := d.UpsertIssue(ctx, issue)
	require.NoError(t, err)
	issue.BitbucketNames = map[string]string{"{one}": "Bob Éric Stone", "{ann}": "Ann LÉA"}
	_, err = d.UpsertIssue(ctx, issue)
	require.NoError(t, err)
	other := testIssue(id, 2, withIssueAuthor("{two}"))
	other.BitbucketNames = map[string]string{"{two}": "Bob Éric Stone"}
	_, err = d.UpsertIssue(ctx, other)
	require.NoError(t, err)
	event := IssueEvent{IssueID: issueID, EventType: "issue_comment", Author: "{cat}", DedupeKey: "comment:1", CreatedAt: baseTime()}
	require.NoError(t, d.UpsertIssueEvents(ctx, []IssueEvent{event}))
	event.BitbucketNames = map[string]string{"{cat}": "Cat Élodie Ruiz"}
	require.NoError(t, d.UpsertIssueEvents(ctx, []IssueEvent{event}))
	matches, err := d.ListActivity(ctx, ListActivityOpts{Search: "Élodie", Limit: 10})
	require.NoError(t, err)
	assert.Len(t, matches, 1)
	for _, term := range []string{"ÉLAN", "élodie", "éric", "léa"} {
		rows, err := d.ListActivity(ctx, ListActivityOpts{Search: term, Limit: 10})
		require.NoError(t, err)
		assert.NotEmpty(t, rows, term)
	}
	for term, count := range map[string]int{"élodie": 1, "éric": 2, "léa": 1, "Bob": 2, "Cat": 1, "Ann": 1, "[": 0} {
		rows, err := d.ListIssues(ctx, ListIssuesOpts{Search: term, Limit: 10})
		require.NoError(t, err)
		require.Len(t, rows, count, term)
	}
	summary := &RepoSummary{}
	require.NoError(t, d.loadRepoSummaryIssues(ctx, map[int64]*RepoSummary{id: summary}))
	require.Len(t, summary.RecentIssues, 2)
	require.Equal(t, "Bob Éric Stone", summary.RecentIssues[0].Author)
	require.NoError(t, d.UpsertNotifications(ctx, []Notification{closeoutNotification("123", "issue", 1, &id, baseTime())}))
	for _, term := range []string{"{one}", "{cat}"} {
		events, err := d.ListActivity(ctx, ListActivityOpts{Search: term, Limit: 10})
		require.NoError(t, err, term)
		require.NotEmpty(t, events, term)
	}
	for _, term := range []string{"léa élodie", "Ann Cat", "Ann mention", "{one}", "Ann {cat}"} {
		rows, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{Search: term, SearchEventOpts: &ListActivityOpts{}, Limit: 10})
		require.NoError(t, err, term)
		require.Len(t, rows, 1, term)
	}
	assigned, err := d.ListActivity(ctx, ListActivityOpts{Search: "Ann", Limit: 10})
	require.NoError(t, err)
	require.NotEmpty(t, assigned)
	items, err := d.ListActivity(ctx, ListActivityOpts{Author: "{one}", Search: "Cat", Limit: 10})
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "Cat Élodie Ruiz", items[0].Author)
	require.Equal(t, "Bob Éric Stone", items[0].ItemAuthor)
	subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{Author: "{one}", Search: "Bob", Limit: 10})
	require.NoError(t, err)
	require.Len(t, subjects, 1)
	require.Equal(t, "Bob Éric Stone", subjects[0].Subject.Author)
	key := WorkspaceSubjectKey{RepoID: id, ItemType: WorkspaceItemTypeIssue, ItemNumber: 1}
	meta, err := d.ListWorkspaceSubjectMetadata(ctx, []WorkspaceSubjectKey{key})
	require.NoError(t, err)
	require.Equal(t, "{one}", meta[key].AuthorID)
	require.Equal(t, "Bob Éric Stone", meta[key].Author)

	require.NoError(t, d.InsertWorkspace(ctx, &Workspace{
		ID: "ws", Platform: "bitbucket", PlatformHost: "bitbucket.org", RepoOwner: "team", RepoName: "widgets",
		ItemType: WorkspaceItemTypeIssue, ItemNumber: 1, ItemKey: "1", GitHeadRef: "fix",
		WorktreePath: "/tmp/ws", TmuxSession: "ws", Status: "ready",
	}))
	ws, err := d.GetWorkspaceSummary(ctx, "ws")
	require.NoError(t, err)
	require.NotNil(t, ws.ItemAuthor)
	assert.Equal(t, "Bob Éric Stone", *ws.ItemAuthor)

	mr := testMR(id, 3, withMRAuthor("{two}"))
	_, err = d.UpsertMergeRequest(ctx, mr)
	require.NoError(t, err)
	require.NoError(t, d.InsertWorkspace(ctx, &Workspace{
		ID: "pr", Platform: "bitbucket", PlatformHost: "bitbucket.org", RepoOwner: "team", RepoName: "widgets",
		ItemType: WorkspaceItemTypePullRequest, ItemNumber: 3, ItemKey: "3", GitHeadRef: "pr",
		WorktreePath: "/tmp/pr", TmuxSession: "pr", Status: "ready",
	}))
	pr, err := d.GetWorkspaceSummary(ctx, "pr")
	require.NoError(t, err)
	require.NotNil(t, pr.ItemAuthor)
	assert.Equal(t, "Bob Éric Stone", *pr.ItemAuthor)
	mr.UpdatedAt = mr.UpdatedAt.Add(-time.Hour)
	mr.BitbucketNames = map[string]string{"{two}": "Old PR author"}
	_, err = d.UpsertMergeRequest(ctx, mr)
	require.NoError(t, err)
	issue.UpdatedAt = issue.UpdatedAt.Add(-time.Hour)
	issue.BitbucketNames = map[string]string{"{one}": "Old issue author"}
	_, err = d.UpsertIssue(ctx, issue)
	require.NoError(t, err)
	names, err := d.BitbucketDisplayNames(ctx, []string{"{one}", "{two}"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"{one}": "Bob Éric Stone", "{two}": "Bob Éric Stone"}, names)
}
