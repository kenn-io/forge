package db

import (
	"fmt"
	"testing"
	"time"

	platformgithub "go.kenn.io/forge/platform/github"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChildSnapshotRejectsRevisionBeforeCommentUpsert(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		issue bool
	}{
		{name: "pull request"},
		{name: "issue", issue: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert := assert.New(t)
			database := openTestDB(t)
			ctx := t.Context()
			now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
			repoID := insertTestRepo(t, database, "acme", "comment-revision")

			if tt.issue {
				issueID, revision, accepted, err := database.UpsertIssueSnapshotWithLabels(ctx, &Issue{
					RepoID: repoID, PlatformID: 1, Number: 1, Title: "comment revision", State: "open",
					CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
				})
				require.NoError(t, err)
				require.True(t, accepted)
				require.NoError(t, database.UpsertIssueEvents(ctx, []IssueEvent{{
					IssueID: issueID, EventType: "issue_comment", Body: "posted comment",
					CreatedAt: now, DedupeKey: "issue_comment:1",
				}}))
				stored, err := database.GetIssueByRepoIDAndNumber(ctx, repoID, 1)
				require.NoError(t, err)
				require.NotNil(t, stored)
				assert.Greater(stored.SnapshotRevision, revision)

				applied, err := database.CommitIssueChildSnapshot(ctx, IssueChildSnapshot{
					IssueID: issueID, ExpectedRevision: revision,
				})
				require.NoError(t, err)
				assert.False(applied)
			} else {
				mrID, revision, accepted, err := database.UpsertMergeRequestSnapshotWithLabels(ctx, &MergeRequest{
					RepoID: repoID, PlatformID: 1, Number: 1, Title: "comment revision", State: MergeRequestStateOpen,
					CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
				})
				require.NoError(t, err)
				require.True(t, accepted)
				require.NoError(t, database.UpsertMREvents(ctx, []MREvent{{
					MergeRequestID: mrID, EventType: "issue_comment", Body: "posted comment",
					CreatedAt: now, DedupeKey: "issue_comment:1",
				}}))
				stored, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
				require.NoError(t, err)
				require.NotNil(t, stored)
				assert.Greater(stored.SnapshotRevision, revision)

				applied, err := database.CommitMergeRequestChildSnapshot(ctx, MergeRequestChildSnapshot{
					MergeRequestID: mrID, ExpectedRevision: revision, CommentsComplete: true,
				})
				require.NoError(t, err)
				assert.False(applied)
				events, err := database.ListMREvents(ctx, mrID)
				require.NoError(t, err)
				require.Len(t, events, 1)
				assert.Equal("posted comment", events[0].Body)
			}
		})
	}
}

func TestSnapshotBoundUpdatesRejectAdvancedRevision(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 7, 15, 1, 0, 0, 0, time.UTC)
	repoID := insertTestRepo(t, database, "acme", "snapshot-guards")
	mr := &MergeRequest{
		RepoID: repoID, PlatformID: 1, Number: 1, Title: "old",
		State: MergeRequestStateOpen, PlatformHeadSHA: "head", PlatformBaseSHA: "base",
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now, LastActivityAt: now,
	}
	mrID, staleRevision, accepted, err := database.UpsertMergeRequestSnapshotWithLabels(ctx, mr)
	require.NoError(err)
	require.True(accepted)
	mr.Title = "current"
	_, currentRevision, accepted, err := database.UpsertMergeRequestSnapshotWithLabels(ctx, mr)
	require.NoError(err)
	require.True(accepted)
	require.Greater(currentRevision, staleRevision)

	applied, err := database.UpdateMergeRequestCISnapshot(ctx, mrID, currentRevision, "success", `[{"name":"current"}]`, nil)
	require.NoError(err)
	require.True(applied)
	applied, err = database.MarkMergeRequestDetailFetchedSnapshot(ctx, mrID, currentRevision, true, nil)
	require.NoError(err)
	require.True(applied)

	applied, err = database.UpdateMergeRequestCISnapshot(ctx, mrID, staleRevision, "failure", `[{"name":"stale"}]`, nil)
	require.NoError(err)
	assert.False(applied)
	applied, err = database.UpdateDiffSHAsSnapshot(
		ctx, mrID, staleRevision, "head", "base", "stale-head", "stale-base", "stale-merge-base",
	)
	require.NoError(err)
	assert.False(applied)
	applied, err = database.ClearMRDetailFetchedSnapshot(ctx, mrID, staleRevision)
	require.NoError(err)
	assert.False(applied)

	current, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
	require.NoError(err)
	require.NotNil(current)
	assert.Equal("success", current.CIStatus)
	assert.NotNil(current.DetailFetchedAt)

	issueID, staleIssueRevision, accepted, err := database.UpsertIssueSnapshotWithLabels(ctx, &Issue{
		RepoID: repoID, PlatformID: 2, Number: 2, Title: "old issue", State: "open",
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	require.True(accepted)
	_, currentIssueRevision, accepted, err := database.UpsertIssueSnapshotWithLabels(ctx, &Issue{
		RepoID: repoID, PlatformID: 2, Number: 2, Title: "current issue", State: "open",
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	require.True(accepted)
	applied, err = database.MarkIssueDetailFetchedSnapshot(ctx, issueID, currentIssueRevision)
	require.NoError(err)
	require.True(applied)
	applied, err = database.ClearIssueDetailFetchedSnapshot(ctx, issueID, staleIssueRevision)
	require.NoError(err)
	assert.False(applied)
}

func TestMergeRequestChildSnapshotCommitsProviderActivityAndEventAtomically(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	repoID := insertTestRepo(t, database, "acme", "provider-activity")
	mrID, revision, accepted, err := database.UpsertMergeRequestSnapshotWithLabels(ctx, &MergeRequest{
		RepoID: repoID, PlatformID: 1, Number: 1, Title: "provider activity",
		State: MergeRequestStateOpen, CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		LastActivityAt: now.Add(time.Hour),
	})
	require.NoError(err)
	require.True(accepted)

	providerUpdatedAt := now.Add(time.Minute)
	applied, err := database.CommitMergeRequestChildSnapshot(ctx, MergeRequestChildSnapshot{
		MergeRequestID:    mrID,
		ExpectedRevision:  revision,
		ProviderUpdatedAt: &providerUpdatedAt,
		OtherEvents: []MREvent{{
			MergeRequestID: mrID,
			EventType:      "review_comment",
			Body:           "provider reply",
			CreatedAt:      now.Add(30 * time.Second),
			DedupeKey:      "review_comment:1",
		}},
	})
	require.NoError(err)
	require.True(applied)

	stored, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
	require.NoError(err)
	require.NotNil(stored)
	assert.Equal(providerUpdatedAt, stored.UpdatedAt)
	assert.Equal(providerUpdatedAt, stored.LastActivityAt)
	assert.Greater(stored.SnapshotRevision, revision)
	events, err := database.ListMREvents(ctx, mrID)
	require.NoError(err)
	require.Len(events, 1)
	assert.Equal("provider reply", events[0].Body)

	newerProviderUpdatedAt := providerUpdatedAt.Add(time.Minute)
	applied, err = database.CommitMergeRequestChildSnapshot(ctx, MergeRequestChildSnapshot{
		MergeRequestID:    mrID,
		ExpectedRevision:  revision,
		ProviderUpdatedAt: &newerProviderUpdatedAt,
		OtherEvents: []MREvent{{
			MergeRequestID: mrID,
			EventType:      "review_comment",
			Body:           "stale reply",
			CreatedAt:      now.Add(90 * time.Second),
			DedupeKey:      "review_comment:2",
		}},
	})
	require.NoError(err)
	assert.False(applied)

	stored, err = database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
	require.NoError(err)
	require.NotNil(stored)
	assert.Equal(providerUpdatedAt, stored.UpdatedAt)
	assert.Equal(providerUpdatedAt, stored.LastActivityAt)
	events, err = database.ListMREvents(ctx, mrID)
	require.NoError(err)
	require.Len(events, 1)
	assert.Equal("provider reply", events[0].Body)
}

func TestCommentSnapshotSkipsUnchangedWrites(t *testing.T) {
	require := require.New(t)
	ctx := t.Context()
	database := openTestDB(t)
	repoID := insertTestRepo(t, database, "example", "comments")
	mrID, revision, accepted, err := database.UpsertMergeRequestSnapshotWithLabels(ctx, &MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Title: "PR", State: MergeRequestStateOpen, CreatedAt: baseTime(), UpdatedAt: baseTime(), LastActivityAt: baseTime()})
	require.NoError(err)
	require.True(accepted)
	comments := make([]MREvent, 2001)
	updates := make([]CommentMetadataUpdate, len(comments))
	for i := range comments {
		id := int64(i + 1)
		visibility := platformgithub.NormalizeCommentVisibilityMetadata(platformgithub.CommentVisibility{Hidden: i%2 == 0, Reason: "reason"})
		actor := []string{"User", "Bot", ""}[i%3]
		comments[i] = MREvent{MergeRequestID: mrID, PlatformID: &id, EventType: "issue_comment", DedupeKey: fmt.Sprint(id), Body: "body", CreatedAt: baseTime(), MetadataJSON: platformgithub.WithActorAccountType(visibility, actor)}
		updates[i] = CommentMetadataUpdate{PlatformID: id, MetadataJSON: visibility}
	}
	snapshot := MergeRequestChildSnapshot{MergeRequestID: mrID, ExpectedRevision: revision, CommentsComplete: true, Comments: comments}
	applied, err := database.CommitMergeRequestChildSnapshot(ctx, snapshot)
	require.NoError(err)
	require.True(applied)
	stored, err := database.ListMREvents(ctx, mrID)
	require.NoError(err)
	require.Len(stored, len(comments))
	_, err = database.WriteDB().ExecContext(ctx, `CREATE TABLE comment_audit (kind TEXT, event_id INTEGER); CREATE TRIGGER audit_event AFTER UPDATE ON forge_mr_events BEGIN INSERT INTO comment_audit VALUES ('event', NEW.id); END; CREATE TRIGGER audit_count AFTER UPDATE OF comment_count ON forge_merge_requests BEGIN INSERT INTO comment_audit VALUES ('count', NEW.id); END`)
	require.NoError(err)
	checkWrites := func(expected int) {
		var count int
		require.NoError(database.WriteDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM comment_audit`).Scan(&count))
		require.Equal(expected, count)
		_, err := database.WriteDB().ExecContext(ctx, `DELETE FROM comment_audit`)
		require.NoError(err)
	}
	for range 2 {
		applied, err = database.CommitMergeRequestChildSnapshot(ctx, snapshot)
		require.NoError(err)
		require.True(applied)
		applied, err = database.UpdateMergeRequestCommentMetadataSnapshot(ctx, mrID, revision, updates)
		require.NoError(err)
		require.True(applied)
		checkWrites(0)
	}
	again, err := database.ListMREvents(ctx, mrID)
	require.NoError(err)
	require.Equal(stored, again)
	comments[0].Body = "edited"
	applied, err = database.CommitMergeRequestChildSnapshot(ctx, snapshot)
	require.NoError(err)
	require.True(applied)
	checkWrites(1)
	for _, visibility := range []platformgithub.CommentVisibility{{Hidden: true, Reason: "changed"}, {}, {Hidden: true, Reason: "reason"}} {
		metadata := platformgithub.NormalizeCommentVisibilityMetadata(visibility)
		applied, err = database.UpdateMergeRequestCommentMetadataSnapshot(ctx, mrID, revision, []CommentMetadataUpdate{{PlatformID: 1, MetadataJSON: metadata}})
		require.NoError(err)
		require.True(applied)
		checkWrites(1)
		comments[0].MetadataJSON = platformgithub.WithActorAccountType(metadata, "User")
		var storedMetadata string
		require.NoError(database.WriteDB().QueryRowContext(ctx, `SELECT metadata_json FROM forge_mr_events WHERE merge_request_id = ? AND platform_id = 1`, mrID).Scan(&storedMetadata))
		require.Equal(comments[0].MetadataJSON, storedMetadata)
		applied, err = database.CommitMergeRequestChildSnapshot(ctx, snapshot)
		require.NoError(err)
		require.True(applied)
		applied, err = database.UpdateMergeRequestCommentMetadataSnapshot(ctx, mrID, revision, []CommentMetadataUpdate{{PlatformID: 1, MetadataJSON: metadata}})
		require.NoError(err)
		require.True(applied)
		checkWrites(0)
	}
	comments = comments[:2000]
	snapshot.Comments = comments
	applied, err = database.CommitMergeRequestChildSnapshot(ctx, snapshot)
	require.NoError(err)
	require.True(applied)
	checkWrites(1)
	mr, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
	require.NoError(err)
	require.Equal(2000, mr.CommentCount)
	again, err = database.ListMREvents(ctx, mrID)
	require.NoError(err)
	require.Len(again, 2000)
	for _, event := range again {
		require.NotEqual("2001", event.DedupeKey)
	}
	comments = append(comments, MREvent{MergeRequestID: mrID, EventType: "issue_comment", DedupeKey: "new", CreatedAt: baseTime()})
	snapshot.Comments = comments
	applied, err = database.CommitMergeRequestChildSnapshot(ctx, snapshot)
	require.NoError(err)
	require.True(applied)
	checkWrites(1)
	again, err = database.ListMREvents(ctx, mrID)
	require.NoError(err)
	require.Len(again, 2001)
	keys := make(map[string]bool, len(again))
	for _, event := range again {
		keys[event.DedupeKey] = true
	}
	for _, event := range comments {
		require.True(keys[event.DedupeKey])
	}
	mr, err = database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
	require.NoError(err)
	require.Equal(2001, mr.CommentCount)
	_, err = database.WriteDB().ExecContext(ctx, `UPDATE forge_merge_requests SET comment_count = 7 WHERE id = ?`, mrID)
	require.NoError(err)
	checkWrites(1)
	applied, err = database.CommitMergeRequestChildSnapshot(ctx, snapshot)
	require.NoError(err)
	require.True(applied)
	checkWrites(1)
	mr, err = database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 1)
	require.NoError(err)
	require.Equal(2001, mr.CommentCount)
}

func TestCommentMetadataSnapshotActorTypes(t *testing.T) {
	for _, issue := range []bool{false, true} {
		for _, tc := range []struct{ stored, want string }{
			{`{"actor_account_type":"Bot"}`, `{"actor_account_type":"Bot","provider_hidden":true}`},
			{`{}`, `{"provider_hidden":true}`},
			{`{"actor_account_type":null}`, `{"provider_hidden":true}`},
			{`{"actor_account_type":7}`, `{"provider_hidden":true}`},
			{`invalid`, `{"provider_hidden":true}`},
		} {
			t.Run(fmt.Sprintf("issue=%t/%s", issue, tc.stored), func(t *testing.T) {
				require := require.New(t)
				ctx := t.Context()
				database := openTestDB(t)
				repoID := insertTestRepo(t, database, "example", "metadata")
				id := int64(1)
				var parentID, revision int64
				var accepted bool
				var err error
				if issue {
					parentID, revision, accepted, err = database.UpsertIssueSnapshotWithLabels(ctx, &Issue{RepoID: repoID, PlatformID: 1, Number: 1, Title: "issue", State: "open", CreatedAt: baseTime(), UpdatedAt: baseTime(), LastActivityAt: baseTime()})
				} else {
					parentID, revision, accepted, err = database.UpsertMergeRequestSnapshotWithLabels(ctx, &MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Title: "PR", State: MergeRequestStateOpen, CreatedAt: baseTime(), UpdatedAt: baseTime(), LastActivityAt: baseTime()})
				}
				require.NoError(err)
				require.True(accepted)
				table, parentColumn := "forge_mr_events", "merge_request_id"
				if issue {
					table, parentColumn = "forge_issue_events", "issue_id"
				}
				_, err = database.WriteDB().ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (%s, platform_id, event_type, metadata_json, created_at, dedupe_key) VALUES (?, ?, 'issue_comment', ?, ?, 'key')`, table, parentColumn), parentID, id, tc.stored, baseTime())
				require.NoError(err)
				update := []CommentMetadataUpdate{{PlatformID: id, MetadataJSON: `{"provider_hidden":true}`}}
				apply := func(rev int64) (bool, error) {
					if issue {
						return database.UpdateIssueCommentMetadataSnapshot(ctx, parentID, rev, update)
					}
					return database.UpdateMergeRequestCommentMetadataSnapshot(ctx, parentID, rev, update)
				}
				applied, err := apply(revision - 1)
				require.NoError(err)
				require.False(applied)
				applied, err = apply(revision)
				require.NoError(err)
				require.True(applied)
				var got string
				require.NoError(database.WriteDB().QueryRowContext(ctx, fmt.Sprintf(`SELECT metadata_json FROM %s WHERE %s = ?`, table, parentColumn), parentID).Scan(&got))
				require.Equal(tc.want, got)
			})
		}
	}
}

func TestUpsertMREventsUpdatesChangedFields(t *testing.T) {
	id := int64(42)
	association, thread := "MEMBER", "thread"
	for _, tc := range []struct {
		name   string
		change func(*MREvent)
	}{
		{"platform ID", func(e *MREvent) { e.PlatformID = &id }},
		{"external ID", func(e *MREvent) { e.PlatformExternalID = "external" }},
		{"type", func(e *MREvent) { e.EventType = "review" }},
		{"author", func(e *MREvent) { e.Author = "author" }},
		{"association", func(e *MREvent) { e.AuthorAssociation = &association }},
		{"summary", func(e *MREvent) { e.Summary = "summary" }},
		{"body", func(e *MREvent) { e.Body = "body" }},
		{"metadata", func(e *MREvent) { e.MetadataJSON = `{"commit_author":"author"}` }},
		{"created", func(e *MREvent) { e.CreatedAt = e.CreatedAt.Add(time.Hour) }},
		{"URL", func(e *MREvent) { e.DirectURL = "https://example.com" }},
		{"thread", func(e *MREvent) { changed := "other"; e.ThreadID = &changed }},
		{"position", func(e *MREvent) { e.PositionJSON = `{"line":1}` }},
		{"resolvable", func(e *MREvent) { e.Resolvable = true }},
		{"resolved", func(e *MREvent) { e.Resolved = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			ctx := t.Context()
			database := openTestDB(t)
			repoID := insertTestRepo(t, database, "example", "events")
			mrID := insertTestMR(t, database, repoID, 1, "PR", baseTime())
			event := MREvent{MergeRequestID: mrID, EventType: "commit", DedupeKey: "key", CreatedAt: baseTime(), ThreadID: &thread}
			require.NoError(database.UpsertMREvents(ctx, []MREvent{event}))
			_, err := database.WriteDB().ExecContext(ctx, `CREATE TABLE event_audit (id INTEGER); CREATE TRIGGER audit_event AFTER UPDATE ON forge_mr_events BEGIN INSERT INTO event_audit VALUES (NEW.id); END`)
			require.NoError(err)
			tc.change(&event)
			require.NoError(database.UpsertMREvents(ctx, []MREvent{event}))
			var count int
			require.NoError(database.WriteDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM event_audit`).Scan(&count))
			require.Equal(1, count)
			stored, err := database.ListMREvents(ctx, mrID)
			require.NoError(err)
			require.Len(stored, 1)
			event.ID = stored[0].ID
			if tc.name == "association" {
				var got string
				require.NoError(database.WriteDB().QueryRowContext(ctx, `SELECT author_association FROM forge_mr_events WHERE id = ?`, event.ID).Scan(&got))
				require.Equal(association, got)
				event.AuthorAssociation = nil // ListMREvents does not return the association.
			}
			require.Equal(event, stored[0])
			if tc.name == "metadata" {
				var author string
				require.NoError(database.WriteDB().QueryRowContext(ctx, `SELECT commit_author FROM forge_mr_events WHERE id = ?`, event.ID).Scan(&author))
				require.Equal("author", author)
			}
		})
	}
}

func TestUpsertMREventsSkipsUnchangedEffectiveValues(t *testing.T) {
	association := "MEMBER"
	for _, tc := range []struct {
		name   string
		event  MREvent
		change func(*MREvent)
	}{
		{"null association", MREvent{EventType: "issue_comment", Author: "author", AuthorAssociation: &association}, func(e *MREvent) { e.AuthorAssociation = nil }},
		{"actorless merge", MREvent{EventType: "merged"}, func(*MREvent) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			ctx := t.Context()
			database := openTestDB(t)
			repoID := insertTestRepo(t, database, "example", "replay")
			mrID := insertTestMR(t, database, repoID, 1, "PR", baseTime())
			event := tc.event
			event.MergeRequestID, event.DedupeKey, event.CreatedAt = mrID, "event", baseTime()
			require.NoError(database.UpsertMREvents(ctx, []MREvent{event}))
			_, err := database.WriteDB().ExecContext(ctx, `CREATE TABLE event_audit (id INTEGER); CREATE TRIGGER audit_event AFTER UPDATE ON forge_mr_events BEGIN INSERT INTO event_audit VALUES (NEW.id); END`)
			require.NoError(err)
			tc.change(&event)
			require.NoError(database.UpsertMREvents(ctx, []MREvent{event}))
			var count int
			require.NoError(database.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM event_audit`).Scan(&count))
			require.Zero(count)
			var author string
			var storedAssociation *string
			require.NoError(database.ReadDB().QueryRowContext(ctx, `SELECT author, author_association FROM forge_mr_events WHERE merge_request_id = ?`, mrID).Scan(&author, &storedAssociation))
			require.Equal(tc.event.Author, author)
			require.Equal(tc.event.AuthorAssociation, storedAssociation)
		})
	}
}
