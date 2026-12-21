package db_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gitlabapi "gitlab.com/gitlab-org/api/client-go/v3"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitealike"
	"go.kenn.io/forge/platform/gitlab"
)

const (
	renameTestHost   = "code.example.test"
	renameTestCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

var renameTestTime = time.Date(2026, 8, 5, 10, 0, 0, 0, time.UTC)

// eventIdentity names one provider event and the text a refresh stored for it.
type eventIdentity struct {
	eventType  string
	externalID string
	text       string
}

func renameTestRef(kind platform.Kind, name string) platform.RepoRef {
	return platform.RepoRef{
		Platform: kind, Host: renameTestHost, Owner: "demo", Name: name,
		RepoPath: "demo/" + name, Key: platform.RepositoryIDKey(42),
	}
}

func observeRenameTestRepo(t *testing.T, database *db.DB, ref platform.RepoRef) int64 {
	t.Helper()
	entry, err := database.ObserveRepository(t.Context(), platformdb.DBRepoIdentity(ref))
	require.NoError(t, err)
	return entry.Repository.ID
}

func seedRenameTestMR(t *testing.T, database *db.DB, repoID int64, number int) (int64, int64) {
	t.Helper()
	id, revision, accepted, err := database.UpsertMergeRequestSnapshotWithLabels(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: int64(number), Number: number, Title: "Synthetic change",
		State: db.MergeRequestStateOpen, CreatedAt: renameTestTime, UpdatedAt: renameTestTime,
		LastActivityAt: renameTestTime,
	})
	require.NoError(t, err)
	require.True(t, accepted)
	return id, revision
}

func gitealikePullEvents(ref platform.RepoRef, comment string) []platform.MergeRequestEvent {
	user := gitealike.UserDTO{UserName: "reviewer"}
	return append(
		gitealike.NormalizeMergeRequestEvents(ref.Platform, ref, 1,
			[]gitealike.CommentDTO{{ID: 12, User: user, Body: comment, Created: renameTestTime}},
			[]gitealike.ReviewDTO{{ID: 13, User: user, State: "APPROVED", Body: "looks good", Submitted: renameTestTime}},
			[]gitealike.CommitDTO{{SHA: renameTestCommit, AuthorName: "author", Message: "add widget", Created: renameTestTime}},
		),
		gitealike.NormalizeMergeRequestTimelineEvents(ref.Platform, ref, 1, []gitealike.TimelineEventDTO{
			{ID: 14, User: user, Type: "close", Created: renameTestTime},
		})...,
	)
}

func gitlabPullEvents(ref platform.RepoRef, comment string) []platform.MergeRequestEvent {
	return gitlab.NormalizeMergeRequestDiscussions(ref, 1, "", []*gitlabapi.Discussion{
		{ID: "discussion-1", Notes: []*gitlabapi.Note{{ID: 12, Body: comment, CreatedAt: &renameTestTime}}},
		{ID: "discussion-2", Notes: []*gitlabapi.Note{{ID: 14, Body: "closed", System: true, CreatedAt: &renameTestTime}}},
	})
}

func TestMergeRequestSnapshotRefreshesAfterRepositoryRename(t *testing.T) {
	t.Parallel()

	gitealikeEvents := func(comment string) []eventIdentity {
		return []eventIdentity{
			{"issue_comment", "12", comment},
			{"review", "13", "looks good"},
			{"commit", renameTestCommit, ""},
			{"closed", "14", ""},
		}
	}
	for _, tt := range []struct {
		kind   platform.Kind
		events func(ref platform.RepoRef, comment string) []platform.MergeRequestEvent
		want   func(comment string) []eventIdentity
	}{
		{platform.KindGitea, gitealikePullEvents, gitealikeEvents},
		{platform.KindForgejo, gitealikePullEvents, gitealikeEvents},
		{platform.KindGitLab, gitlabPullEvents, func(comment string) []eventIdentity {
			return []eventIdentity{{"issue_comment", "12", comment}, {"closed", "14", ""}}
		}},
	} {
		t.Run(string(tt.kind), func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			database := dbtest.Open(t)
			repoID := observeRenameTestRepo(t, database, renameTestRef(tt.kind, "widgets"))
			mrID, revision := seedRenameTestMR(t, database, repoID, 1)

			save := func(name, comment string) map[string]int64 {
				t.Helper()
				snapshot := db.MergeRequestChildSnapshot{
					MergeRequestID: mrID, ExpectedRevision: revision, CommentsComplete: true,
				}
				var wantKeys, gotKeys []string
				for _, event := range tt.events(renameTestRef(tt.kind, name), comment) {
					row := platformdb.DBMREvent(mrID, event)
					wantKeys = append(wantKeys, row.DedupeKey)
					switch row.EventType {
					case "issue_comment":
						snapshot.Comments = append(snapshot.Comments, row)
					case "review":
						snapshot.Reviews = append(snapshot.Reviews, row)
					default:
						snapshot.OtherEvents = append(snapshot.OtherEvents, row)
					}
				}
				applied, err := database.CommitMergeRequestChildSnapshot(t.Context(), snapshot)
				require.NoError(err)
				require.True(applied)

				stored, err := database.ListMREvents(t.Context(), mrID)
				require.NoError(err)
				got := make([]eventIdentity, 0, len(stored))
				ids := make(map[string]int64, len(stored))
				for _, event := range stored {
					got = append(got, eventIdentity{event.EventType, event.PlatformExternalID, event.Body})
					ids[event.EventType] = event.ID
					gotKeys = append(gotKeys, event.DedupeKey)
				}
				require.ElementsMatch(tt.want(comment), got)
				require.ElementsMatch(wantKeys, gotKeys, "later writes find stored events by the keys of the last refresh")
				return ids
			}

			original := save("widgets", "first draft")
			assert.Equal(original, save("widgets", "first draft"), "an ordinary refresh keeps every row")

			assert.Equal(repoID, observeRenameTestRepo(t, database, renameTestRef(tt.kind, "gadgets")))
			renamed := save("gadgets", "edited after rename")
			assert.Equal(renamed, save("gadgets", "edited after rename"), "a repeated refresh keeps every row")

			// Comments are replaced as a set, so only the other events keep
			// their rows across the rename itself.
			delete(original, "issue_comment")
			delete(renamed, "issue_comment")
			assert.Equal(original, renamed)
		})
	}
}

func TestIssueSnapshotRefreshesAfterRepositoryRename(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		kind   platform.Kind
		events func(ref platform.RepoRef) []platform.IssueEvent
	}{
		{platform.KindGitea, func(ref platform.RepoRef) []platform.IssueEvent {
			return gitealike.NormalizeIssueTimelineEvents(ref.Platform, ref, 1, []gitealike.TimelineEventDTO{{
				ID: 21, Type: "pull_ref", Created: renameTestTime,
				Reference: &gitealike.IssueReferenceDTO{
					Owner: ref.Owner, Repo: ref.Name, Number: 5, IsPullRequest: true,
					HTMLURL: "https://" + ref.Host + "/" + ref.RepoPath + "/pulls/5",
				},
			}})
		}},
		{platform.KindGitLab, func(ref platform.RepoRef) []platform.IssueEvent {
			return gitlab.NormalizeIssueRelatedMergeRequests(ref, 1, []*gitlabapi.BasicMergeRequest{{
				ID: 21, IID: 5, UpdatedAt: &renameTestTime,
				WebURL: "https://" + ref.Host + "/" + ref.RepoPath + "/-/merge_requests/5",
			}})
		}},
	} {
		t.Run(string(tt.kind), func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			database := dbtest.Open(t)
			repoID := observeRenameTestRepo(t, database, renameTestRef(tt.kind, "widgets"))
			mrID, _ := seedRenameTestMR(t, database, repoID, 5)
			issueID, revision, accepted, err := database.UpsertIssueSnapshotWithLabels(t.Context(), &db.Issue{
				RepoID: repoID, PlatformID: 1, Number: 1, Title: "Synthetic issue", State: "open",
				CreatedAt: renameTestTime, UpdatedAt: renameTestTime, LastActivityAt: renameTestTime,
			})
			require.NoError(err)
			require.True(accepted)

			save := func(name string) db.IssueEvent {
				t.Helper()
				snapshot := db.IssueChildSnapshot{IssueID: issueID, ExpectedRevision: revision}
				for _, event := range tt.events(renameTestRef(tt.kind, name)) {
					snapshot.OtherEvents = append(snapshot.OtherEvents, platformdb.DBIssueEvent(issueID, event))
				}
				applied, err := database.CommitIssueChildSnapshot(t.Context(), snapshot)
				require.NoError(err)
				require.True(applied)
				stored, err := database.ListIssueEvents(t.Context(), issueID)
				require.NoError(err)
				require.Len(stored, 1)
				assert.Equal("21", stored[0].PlatformExternalID)
				return stored[0]
			}

			original := save("widgets")
			assert.Equal(original.ID, save("widgets").ID)
			assert.Equal(repoID, observeRenameTestRepo(t, database, renameTestRef(tt.kind, "gadgets")))
			renamed := save("gadgets")
			assert.Equal(original.ID, renamed.ID)
			assert.Contains(renamed.DirectURL+renamed.Summary, "demo/gadgets")
			assert.Equal(renamed, save("gadgets"))

			tx, err := database.ReadDB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
			require.NoError(err)
			defer tx.Rollback()
			links, err := db.LoadArchiveSnapshotReferences(t.Context(), tx, []int64{repoID}, []int64{mrID})
			require.NoError(err)
			require.Len(links, 1, "one reference stays one link after the rename")
			assert.Equal(renamed.DedupeKey, links[0].EventKey)
		})
	}
}

// A project path can move to another project. The new project's merge request
// must not take over the reference stored for the old one.
func TestIssueReferencesStaySeparateWhenAProjectPathIsReused(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := dbtest.Open(t)
	ref := renameTestRef(platform.KindGitLab, "tracker")
	repoID := observeRenameTestRepo(t, database, ref)
	issueID, revision, accepted, err := database.UpsertIssueSnapshotWithLabels(t.Context(), &db.Issue{
		RepoID: repoID, PlatformID: 1, Number: 1, Title: "Synthetic issue", State: "open",
		CreatedAt: renameTestTime, UpdatedAt: renameTestTime, LastActivityAt: renameTestTime,
	})
	require.NoError(err)
	require.True(accepted)

	save := func(mergeRequests ...*gitlabapi.BasicMergeRequest) map[string]db.IssueEvent {
		t.Helper()
		snapshot := db.IssueChildSnapshot{IssueID: issueID, ExpectedRevision: revision}
		for _, event := range gitlab.NormalizeIssueRelatedMergeRequests(ref, 1, mergeRequests) {
			snapshot.OtherEvents = append(snapshot.OtherEvents, platformdb.DBIssueEvent(issueID, event))
		}
		applied, err := database.CommitIssueChildSnapshot(t.Context(), snapshot)
		require.NoError(err)
		require.True(applied)
		stored, err := database.ListIssueEvents(t.Context(), issueID)
		require.NoError(err)
		byID := make(map[string]db.IssueEvent, len(stored))
		for _, event := range stored {
			byID[event.PlatformExternalID] = event
		}
		require.Len(byID, len(stored))
		return byID
	}
	mergeRequest := func(id int64, project string) *gitlabapi.BasicMergeRequest {
		return &gitlabapi.BasicMergeRequest{
			ID: id, IID: 5, UpdatedAt: &renameTestTime,
			WebURL: "https://" + renameTestHost + "/demo/" + project + "/-/merge_requests/5",
		}
	}

	before := save(mergeRequest(100, "widgets"))
	after := save(mergeRequest(100, "gadgets"), mergeRequest(200, "widgets"))
	require.Len(after, 2)
	assert.Equal(before["100"].ID, after["100"].ID)
	assert.Equal("Referenced from demo/gadgets#5", after["100"].Summary)
	assert.Equal("Referenced from demo/widgets#5", after["200"].Summary)
}

func TestMergeRequestEventsWithoutASharedIdentityStaySeparate(t *testing.T) {
	t.Parallel()

	const approval = "approval:7:" + renameTestCommit
	for _, tt := range []struct {
		name   string
		events func(first, second int64) []db.MREvent
	}{
		{"one ID in two event types", func(first, _ int64) []db.MREvent {
			return []db.MREvent{
				{MergeRequestID: first, EventType: "review", PlatformExternalID: "13", DedupeKey: "review/13"},
				{MergeRequestID: first, EventType: "issue_comment", PlatformExternalID: "13", DedupeKey: "issue_comment/13"},
			}
		}},
		{"events without a provider ID", func(first, _ int64) []db.MREvent {
			return []db.MREvent{
				{MergeRequestID: first, EventType: "assigned", DedupeKey: "timeline-a"},
				{MergeRequestID: first, EventType: "assigned", DedupeKey: "timeline-b"},
			}
		}},
		{"an ID scoped to one pull request", func(first, second int64) []db.MREvent {
			return []db.MREvent{
				{MergeRequestID: first, EventType: "review", PlatformExternalID: approval, DedupeKey: approval},
				{MergeRequestID: second, EventType: "review", PlatformExternalID: approval, DedupeKey: approval},
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			database := dbtest.Open(t)
			repoID := observeRenameTestRepo(t, database, renameTestRef(platform.KindBitbucket, "widgets"))
			first, _ := seedRenameTestMR(t, database, repoID, 1)
			second, _ := seedRenameTestMR(t, database, repoID, 2)
			events := tt.events(first, second)
			for i := range events {
				events[i].CreatedAt = renameTestTime
			}
			for range 2 {
				require.NoError(database.UpsertMREvents(t.Context(), events))
				got, err := database.ListMREvents(t.Context(), first)
				require.NoError(err)
				other, err := database.ListMREvents(t.Context(), second)
				require.NoError(err)
				require.Len(append(got, other...), 2)
			}
		})
	}
}
