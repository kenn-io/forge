package db

import (
	"testing"
	"uuid"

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
	issue.AssigneesJSON = `["{ann}"]`
	issueID, err := d.UpsertIssue(ctx, issue)
	require.NoError(t, err)
	issue.BitbucketNames = map[string]string{"{one}": "Bob Stone", "{ann}": "Ann Lee"}
	_, err = d.UpsertIssue(ctx, issue)
	require.NoError(t, err)
	other := testIssue(id, 2, withIssueAuthor("{two}"))
	other.BitbucketNames = map[string]string{"{two}": "Bob Stone"}
	_, err = d.UpsertIssue(ctx, other)
	require.NoError(t, err)
	event := IssueEvent{IssueID: issueID, EventType: "issue_comment", Author: "{cat}", DedupeKey: "comment:1", CreatedAt: baseTime()}
	require.NoError(t, d.UpsertIssueEvents(ctx, []IssueEvent{event}))
	event.BitbucketNames = map[string]string{"{cat}": "Cat Ruiz"}
	require.NoError(t, d.UpsertIssueEvents(ctx, []IssueEvent{event}))
	for term, count := range map[string]int{"Bob": 2, "Cat": 1, "Ann": 1, "[": 0} {
		rows, err := d.ListIssues(ctx, ListIssuesOpts{Search: term, Limit: 10})
		require.NoError(t, err)
		require.Len(t, rows, count, term)
	}
	assigned, err := d.ListActivity(ctx, ListActivityOpts{Search: "Ann", Limit: 10})
	require.NoError(t, err)
	require.NotEmpty(t, assigned)
	items, err := d.ListActivity(ctx, ListActivityOpts{Author: "{one}", Search: "Cat", Limit: 10})
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "Cat Ruiz", items[0].Author)
	require.Equal(t, "Bob Stone", items[0].ItemAuthor)
	subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{Author: "{one}", Search: "Bob", Limit: 10})
	require.NoError(t, err)
	require.Len(t, subjects, 1)
	require.Equal(t, "Bob Stone", subjects[0].Subject.Author)
	key := WorkspaceSubjectKey{RepoID: id, ItemType: WorkspaceItemTypeIssue, ItemNumber: 1}
	meta, err := d.ListWorkspaceSubjectMetadata(ctx, []WorkspaceSubjectKey{key})
	require.NoError(t, err)
	require.Equal(t, "{one}", meta[key].AuthorID)
	require.Equal(t, "Bob Stone", meta[key].Author)
}
