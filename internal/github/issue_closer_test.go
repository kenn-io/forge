package github

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gitlabapi "gitlab.com/gitlab-org/api/client-go/v3"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitlab"
)

func TestGitLabIssueCloserReachesTheArchiveReport(t *testing.T) {
	t.Parallel()

	opened := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	firstClose := opened.Add(time.Hour)
	closedAt := opened.Add(3 * time.Hour)
	note := func(id int64, body, author string, at time.Time) *gitlabapi.Discussion {
		return &gitlabapi.Discussion{Notes: []*gitlabapi.Note{{
			ID: id, Body: body, System: true, CreatedAt: &at, Author: gitlabapi.NoteAuthor{Username: author},
		}}}
	}
	earlierCycle := []*gitlabapi.Discussion{
		note(1, "closed", "lee", firstClose),
		note(2, "reopened", "lee", firstClose.Add(time.Hour)),
	}
	type closure struct {
		author string
		at     time.Time
	}
	for _, tt := range []struct {
		name       string
		closedBy   string
		notes      []*gitlabapi.Discussion
		wantActor  string
		wantEvents []closure
	}{
		{
			name:       "no close note",
			closedBy:   "robin",
			wantActor:  "robin",
			wantEvents: []closure{{"robin", closedAt}},
		},
		{
			name:       "close note a moment later",
			closedBy:   "robin",
			notes:      []*gitlabapi.Discussion{note(3, "closed", "robin", closedAt.Add(time.Millisecond))},
			wantActor:  "robin",
			wantEvents: []closure{{"robin", closedAt}},
		},
		{
			name:       "close note names somebody else",
			closedBy:   "robin",
			notes:      []*gitlabapi.Discussion{note(3, "closed", "lee", closedAt)},
			wantActor:  "robin",
			wantEvents: []closure{{"robin", closedAt}},
		},
		{
			name:       "closed again without a note",
			closedBy:   "robin",
			notes:      earlierCycle,
			wantActor:  "robin",
			wantEvents: []closure{{"robin", closedAt}, {"lee", firstClose}},
		},
		{
			name:       "closed again with a note",
			closedBy:   "robin",
			notes:      append(earlierCycle[:2:2], note(3, "closed", "robin", closedAt.Add(time.Millisecond))),
			wantActor:  "robin",
			wantEvents: []closure{{"robin", closedAt}, {"lee", firstClose}},
		},
		{
			name:       "no closer, note at the close time",
			notes:      []*gitlabapi.Discussion{note(3, "closed", "robin", closedAt)},
			wantActor:  "robin",
			wantEvents: []closure{{"robin", closedAt}},
		},
		{
			name:       "no closer, note only from an earlier close",
			notes:      earlierCycle,
			wantActor:  "",
			wantEvents: []closure{{"lee", firstClose}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			ctx := t.Context()
			database := openTestDB(t)
			repo := RepoRef{
				Platform: platform.KindGitLab, PlatformHost: "gitlab.com", Owner: "acme", Name: "widget",
			}
			ref := platformRepoRef(repo)
			issue := &gitlabapi.Issue{
				ID: 2001, IID: 11, Title: "Synthetic issue", State: "closed",
				Author:    &gitlabapi.IssueAuthor{Username: "lee"},
				CreatedAt: &opened, UpdatedAt: &closedAt, ClosedAt: &closedAt,
			}
			if tt.closedBy != "" {
				issue.ClosedBy = &gitlabapi.IssueCloser{Username: tt.closedBy}
			}
			provider := &syncTestReadProvider{
				kind: platform.KindGitLab, host: "gitlab.com",
				issues:              []platform.Issue{gitlab.NormalizeIssue(ref, issue)},
				listIssueReadEvents: gitlab.NormalizeIssueDiscussions(ref, 11, "", tt.notes),
			}
			registry, err := platform.NewRegistry(provider)
			require.NoError(err)
			syncer := NewSyncer(nil, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
			syncer.clients = registry

			// The second pass checks that a repeated refresh adds nothing.
			for range 2 {
				require.NoError(syncer.SyncIssue(ctx, "acme", "widget", 11))
				stored, err := database.GetIssue(ctx, "gitlab", "gitlab.com", "acme", "widget", 11)
				require.NoError(err)
				require.NotNil(stored)
				events, err := database.ListIssueEvents(ctx, stored.ID)
				require.NoError(err)
				var closures []closure
				for _, event := range events {
					if event.EventType == "closed" {
						closures = append(closures, closure{event.Author, event.CreatedAt.UTC()})
					}
				}
				assert.Equal(tt.wantEvents, closures)
				assert.Equal(tt.wantActor, archiveReportIssueCloser(t, database, stored.RepoID, closedAt))
			}
		})
	}
}

// A periodic sync finds the closure first, and a detail refresh runs later.
func TestGitLabIssueCloserSurvivesTheDetailRefreshAfterAPeriodicSync(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := openTestDB(t)
	repo := RepoRef{Platform: platform.KindGitLab, PlatformHost: "gitlab.com", Owner: "acme", Name: "widget"}
	ref := platformRepoRef(repo)
	opened := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	closedAt := opened.Add(time.Hour)
	issue := &gitlabapi.Issue{
		ID: 2001, IID: 11, Title: "Synthetic issue", State: "opened", CreatedAt: &opened, UpdatedAt: &opened,
	}
	provider := &syncTestReadProvider{
		kind: platform.KindGitLab, host: "gitlab.com",
		issues: []platform.Issue{gitlab.NormalizeIssue(ref, issue)},
	}
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	syncer := NewSyncer(nil, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
	syncer.clients = registry
	require.NoError(syncer.SyncIssue(ctx, "acme", "widget", 11))
	stored, err := database.GetIssue(ctx, "gitlab", "gitlab.com", "acme", "widget", 11)
	require.NoError(err)
	require.NotNil(stored)

	issue.State, issue.UpdatedAt, issue.ClosedAt = "closed", &closedAt, &closedAt
	issue.ClosedBy = &gitlabapi.IssueCloser{Username: "robin"}
	provider.issues = []platform.Issue{gitlab.NormalizeIssue(ref, issue)}
	require.NoError(syncer.syncPlatformIssuesFromList(ctx, provider, repo, stored.RepoID, nil, false))
	assert.Equal("robin", archiveReportIssueCloser(t, database, stored.RepoID, closedAt))

	require.NoError(syncer.SyncIssue(ctx, "acme", "widget", 11))
	assert.Equal("robin", archiveReportIssueCloser(t, database, stored.RepoID, closedAt))
	events, err := database.ListIssueEvents(ctx, stored.ID)
	require.NoError(err)
	assert.Len(events, 1)
}

// archiveReportIssueCloser returns the contributor credited for the repository's one closure.
func archiveReportIssueCloser(t *testing.T, database *db.DB, repoID int64, closedAt time.Time) string {
	t.Helper()
	tx, err := database.ReadDB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer tx.Rollback()
	rows, err := db.LoadArchiveReportActivity(t.Context(), tx, []int64{repoID}, closedAt, closedAt.Add(time.Minute))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, db.ArchiveReportActivityIssueClosed, rows[0].Kind)
	return rows[0].Actor
}
