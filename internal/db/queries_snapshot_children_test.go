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
	applied, err = database.ClearIssueDetailFetchedSnapshot(ctx, issueID, currentIssueRevision)
	require.NoError(err)
	require.True(applied)
	applied, err = database.MarkExistingIssueDetailFetchedSnapshot(ctx, issueID, currentIssueRevision)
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
	require := require.New(t)
	ctx := t.Context()
	database := openTestDB(t)
	repoID := insertTestRepo(t, database, "example", "replay")
	mrID := insertTestMR(t, database, repoID, 1, "PR", baseTime())
	association := "MEMBER"
	event := MREvent{MergeRequestID: mrID, EventType: "issue_comment", Author: "author", AuthorAssociation: &association, DedupeKey: "event", CreatedAt: baseTime()}
	require.NoError(database.UpsertMREvents(ctx, []MREvent{event}))
	_, err := database.WriteDB().ExecContext(ctx, `CREATE TABLE event_audit (id INTEGER); CREATE TRIGGER audit_event AFTER UPDATE ON forge_mr_events BEGIN INSERT INTO event_audit VALUES (NEW.id); END`)
	require.NoError(err)
	event.AuthorAssociation = nil
	require.NoError(database.UpsertMREvents(ctx, []MREvent{event}))
	var count int
	require.NoError(database.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM event_audit`).Scan(&count))
	require.Zero(count)
	var author string
	var storedAssociation *string
	require.NoError(database.ReadDB().QueryRowContext(ctx, `SELECT author, author_association FROM forge_mr_events WHERE merge_request_id = ?`, mrID).Scan(&author, &storedAssociation))
	require.Equal(event.Author, author)
	require.Equal(&association, storedAssociation)
}

func TestUpsertIssueEventsUpdatesChangedFields(t *testing.T) {
	id := int64(42)
	thread := "thread"
	for _, tc := range []struct {
		name   string
		change func(*IssueEvent)
	}{
		{"platform ID", func(e *IssueEvent) { e.PlatformID = &id }},
		{"external ID", func(e *IssueEvent) { e.PlatformExternalID = "external" }},
		{"type", func(e *IssueEvent) { e.EventType = "other" }},
		{"author", func(e *IssueEvent) { e.Author = "author" }},
		{"summary", func(e *IssueEvent) { e.Summary = "summary" }},
		{"body", func(e *IssueEvent) { e.Body = "body" }},
		{"metadata", func(e *IssueEvent) { e.MetadataJSON = `{"value":true}` }},
		{"created", func(e *IssueEvent) { e.CreatedAt = e.CreatedAt.Add(time.Hour) }},
		{"URL", func(e *IssueEvent) { e.DirectURL = "https://example.com" }},
		{"thread", func(e *IssueEvent) { e.ThreadID = &thread }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			ctx := t.Context()
			d := openTestDB(t)
			repoID := insertTestRepo(t, d, "example", "issue-fields")
			issueID := insertTestIssue(t, d, repoID, 1, "issue", baseTime())
			event := IssueEvent{IssueID: issueID, EventType: "issue_comment", DedupeKey: "key", CreatedAt: baseTime()}
			require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{event}))
			_, err := d.WriteDB().ExecContext(ctx, `CREATE TABLE issue_field_audit (id INTEGER); CREATE TRIGGER audit_issue_field AFTER UPDATE ON forge_issue_events BEGIN INSERT INTO issue_field_audit VALUES (NEW.id); END`)
			require.NoError(err)
			tc.change(&event)
			require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{event}))
			var count int
			require.NoError(d.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM issue_field_audit`).Scan(&count))
			require.Equal(1, count)
			stored, err := d.ListIssueEvents(ctx, issueID)
			require.NoError(err)
			require.Len(stored, 1)
			event.ID = stored[0].ID
			require.Equal(event, stored[0])
			if tc.name == "URL" {
				event.DirectURL = ""
			}
			if tc.name == "thread" {
				event.ThreadID = nil
			}
			require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{event}))
			require.NoError(d.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM issue_field_audit`).Scan(&count))
			require.Equal(1, count)
			again, err := d.ListIssueEvents(ctx, issueID)
			require.NoError(err)
			require.Equal(stored, again)
			if tc.name == "platform ID" {
				event.PlatformID = nil
				require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{event}))
				require.NoError(d.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM issue_field_audit`).Scan(&count))
				require.Equal(2, count)
				again, err = d.ListIssueEvents(ctx, issueID)
				require.NoError(err)
				require.Nil(again[0].PlatformID)
			}
		})
	}
}

func TestCommentSnapshotSkipsUnchangedWrites(t *testing.T) {
	for _, issue := range []bool{false, true} {
		name := "pull request"
		if issue {
			name = "issue"
		}
		t.Run(name, func(t *testing.T) {
			require := require.New(t)
			ctx := t.Context()
			d := openTestDB(t)
			repoID := insertTestRepo(t, d, "example", "comments")
			var parentID, revision int64
			var accepted bool
			var err error
			parentTable, eventTable, parentColumn := "forge_merge_requests", "forge_mr_events", "merge_request_id"
			if issue {
				parentTable, eventTable, parentColumn = "forge_issues", "forge_issue_events", "issue_id"
				parentID, revision, accepted, err = d.UpsertIssueSnapshotWithLabels(ctx, &Issue{RepoID: repoID, PlatformID: 1, Number: 1, Title: "issue", State: "open", CreatedAt: baseTime(), UpdatedAt: baseTime(), LastActivityAt: baseTime()})
			} else {
				parentID, revision, accepted, err = d.UpsertMergeRequestSnapshotWithLabels(ctx, &MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, Title: "PR", State: MergeRequestStateOpen, CreatedAt: baseTime(), UpdatedAt: baseTime(), LastActivityAt: baseTime()})
			}
			require.NoError(err)
			require.True(accepted)
			mrEvents := make([]MREvent, 2001)
			issueEvents := make([]IssueEvent, 2001)
			updates := make([]CommentMetadataUpdate, 2001)
			for i := range updates {
				id := int64(i + 1)
				visibility := platformgithub.NormalizeCommentVisibilityMetadata(platformgithub.CommentVisibility{Hidden: i%2 == 0, Reason: "reason"})
				metadata := platformgithub.WithActorAccountType(visibility, []string{"User", "Bot", ""}[i%3])
				mrEvents[i] = MREvent{MergeRequestID: parentID, PlatformID: &id, EventType: "issue_comment", DedupeKey: fmt.Sprint(id), Body: "body", CreatedAt: baseTime(), MetadataJSON: metadata}
				issueEvents[i] = IssueEvent{IssueID: parentID, PlatformID: &id, EventType: "issue_comment", DedupeKey: fmt.Sprint(id), Body: "body", CreatedAt: baseTime(), MetadataJSON: metadata}
				updates[i] = CommentMetadataUpdate{PlatformID: id, MetadataJSON: visibility}
			}
			var activity *time.Time
			save := func() {
				var applied bool
				var err error
				if issue {
					snapshot := IssueChildSnapshot{IssueID: parentID, ExpectedRevision: revision, Comments: issueEvents}
					if activity != nil {
						snapshot.DerivedFields = &IssueDerivedFields{LastActivityAt: *activity}
					}
					applied, err = d.CommitIssueChildSnapshot(ctx, snapshot)
				} else {
					applied, err = d.CommitMergeRequestChildSnapshot(ctx, MergeRequestChildSnapshot{MergeRequestID: parentID, ExpectedRevision: revision, CommentsComplete: true, Comments: mrEvents})
				}
				require.NoError(err)
				require.True(applied)
			}
			refresh := func(values []CommentMetadataUpdate) {
				var applied bool
				var err error
				if issue {
					applied, err = d.UpdateIssueCommentMetadataSnapshot(ctx, parentID, revision, values)
				} else {
					applied, err = d.UpdateMergeRequestCommentMetadataSnapshot(ctx, parentID, revision, values)
				}
				require.NoError(err)
				require.True(applied)
			}
			save()
			otherID := int64(0)
			if issue {
				otherID = insertTestIssue(t, d, repoID, 2, "other issue", baseTime())
				require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{{IssueID: otherID, EventType: "issue_comment", DedupeKey: "other", CreatedAt: baseTime()}}))
			}
			rows := func() map[string]int64 {
				result, err := d.ReadDB().QueryContext(ctx, fmt.Sprintf(`SELECT dedupe_key, id FROM %s WHERE %s = ?`, eventTable, parentColumn), parentID)
				require.NoError(err)
				defer result.Close()
				ids := map[string]int64{}
				for result.Next() {
					var key string
					var id int64
					require.NoError(result.Scan(&key, &id))
					ids[key] = id
				}
				require.NoError(result.Err())
				return ids
			}
			original := rows()
			require.Len(original, 2001)
			_, err = d.WriteDB().ExecContext(ctx, fmt.Sprintf(`CREATE TABLE comment_audit (kind TEXT); CREATE TRIGGER audit_event AFTER UPDATE ON %s BEGIN INSERT INTO comment_audit VALUES ('event'); END; CREATE TRIGGER audit_count AFTER UPDATE OF comment_count ON %s BEGIN INSERT INTO comment_audit VALUES ('count'); END`, eventTable, parentTable))
			require.NoError(err)
			check := func(events, counts int) {
				var got int
				require.NoError(d.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM comment_audit WHERE kind = 'event'`).Scan(&got))
				require.Equal(events, got)
				require.NoError(d.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM comment_audit WHERE kind = 'count'`).Scan(&got))
				require.Equal(counts, got)
				_, err := d.WriteDB().ExecContext(ctx, `DELETE FROM comment_audit`)
				require.NoError(err)
			}
			for range 2 {
				save()
				refresh(updates)
				check(0, 0)
			}
			require.Equal(original, rows())
			mrEvents[0].Body, issueEvents[0].Body = "edited", "edited"
			save()
			check(1, 0)
			for _, visibility := range []platformgithub.CommentVisibility{{Hidden: true, Reason: "changed"}, {}, {Hidden: true, Reason: "reason"}} {
				metadata := platformgithub.NormalizeCommentVisibilityMetadata(visibility)
				refresh([]CommentMetadataUpdate{{PlatformID: 1, MetadataJSON: metadata}})
				check(1, 0)
				merged := platformgithub.WithActorAccountType(metadata, "User")
				mrEvents[0].MetadataJSON, issueEvents[0].MetadataJSON = merged, merged
				var got string
				require.NoError(d.ReadDB().QueryRowContext(ctx, fmt.Sprintf(`SELECT metadata_json FROM %s WHERE %s = ? AND platform_id = 1`, eventTable, parentColumn), parentID).Scan(&got))
				require.Equal(merged, got)
				save()
				refresh([]CommentMetadataUpdate{{PlatformID: 1, MetadataJSON: metadata}})
				check(0, 0)
			}
			mrEvents, issueEvents = mrEvents[:2000], issueEvents[:2000]
			save()
			check(0, 1)
			deleted := rows()
			require.Len(deleted, 2000)
			require.NotContains(deleted, "2001")
			mrEvents = append(mrEvents, MREvent{MergeRequestID: parentID, EventType: "issue_comment", DedupeKey: "new", CreatedAt: baseTime()})
			issueEvents = append(issueEvents, IssueEvent{IssueID: parentID, EventType: "issue_comment", DedupeKey: "new", CreatedAt: baseTime()})
			save()
			check(0, 1)
			final := rows()
			require.Len(final, 2001)
			require.Contains(final, "new")
			for key, id := range deleted {
				require.Equal(id, final[key])
			}
			var count int
			require.NoError(d.ReadDB().QueryRowContext(ctx, fmt.Sprintf(`SELECT comment_count FROM %s WHERE id = ?`, parentTable), parentID).Scan(&count))
			require.Equal(2001, count)
			_, err = d.WriteDB().ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET comment_count = 7 WHERE id = ?`, parentTable), parentID)
			require.NoError(err)
			check(0, 1)
			save()
			check(0, 1)
			require.NoError(d.ReadDB().QueryRowContext(ctx, fmt.Sprintf(`SELECT comment_count FROM %s WHERE id = ?`, parentTable), parentID).Scan(&count))
			require.Equal(2001, count)
			if issue {
				other, err := d.ListIssueEvents(ctx, otherID)
				require.NoError(err)
				require.Len(other, 1)
				require.Equal("other", other[0].DedupeKey)
				equalTime, changedTime := baseTime(), baseTime().Add(time.Hour)
				activity = &equalTime
				save()
				check(0, 0)
				activity = &changedTime
				save()
				check(0, 1)
				stored, err := d.GetIssueByRepoIDAndNumber(ctx, repoID, 1)
				require.NoError(err)
				require.Equal(changedTime, stored.LastActivityAt)
			}
		})
	}
}
