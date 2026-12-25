package db

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/platform"
)

func seedNotificationRepo(t *testing.T, d *DB) int64 {
	t.Helper()
	require := require.New(t)
	repoID, err := seedTestRepo(t.Context(), d, verifiedTestRepoIdentity(
		"github", "github.com", "acme", "widget",
	))
	require.NoError(err)
	return repoID
}

func notificationFixture(threadID, reason string, updated time.Time) Notification {
	number := 7
	return Notification{
		Platform:               "github",
		PlatformHost:           "github.com",
		PlatformNotificationID: threadID,
		RepoOwner:              "acme",
		RepoName:               "widget",
		SubjectType:            "PullRequest",
		SubjectTitle:           "Please review the widget",
		WebURL:                 "https://github.com/acme/widget/pull/7",
		ItemNumber:             &number,
		ItemType:               "pr",
		ItemAuthor:             "octocat",
		Reason:                 reason,
		Unread:                 true,
		Participating:          true,
		SourceUpdatedAt:        updated,
		SyncedAt:               updated,
	}
}

func TestLatestOpenPRNotificationActivity(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC)

	repoID := seedNotificationRepo(t, d)
	otherRepoID, err := seedTestRepo(ctx, d, GitHubRepoIdentity("ghe.example.com", "acme", "widget"))
	require.NoError(err)

	seedMR := func(repoID int64, number int, state MergeRequestState, activity time.Time) int64 {
		id, upsertErr := d.UpsertMergeRequest(ctx, &MergeRequest{
			RepoID: repoID, PlatformID: int64(number), Number: number,
			Title: "PR", Author: "octocat", State: state,
			HeadBranch: "feature", BaseBranch: "main",
			CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: activity,
			LastActivityAt: activity,
		})
		require.NoError(upsertErr)
		return id
	}
	oldActivity := now.Add(-2 * time.Hour)
	openID := seedMR(repoID, 7, MergeRequestStateOpen, oldActivity)
	seedMR(repoID, 8, MergeRequestStateClosed, oldActivity)
	otherHostID := seedMR(otherRepoID, 7, MergeRequestStateOpen, oldActivity)
	seedMR(repoID, 9, MergeRequestStateOpen, oldActivity)

	first := notificationFixture("first", "mention", now.Add(-10*time.Minute))
	latest := notificationFixture("latest", "comment", now.Add(-5*time.Minute))
	closed := notificationFixture("closed", "mention", now.Add(-4*time.Minute))
	closed.ItemNumber = new(8)
	issue := notificationFixture("issue", "mention", now.Add(-3*time.Minute))
	issue.ItemType = "issue"
	otherHost := notificationFixture("other-host", "mention", now.Add(-2*time.Minute))
	otherHost.PlatformHost = "ghe.example.com"
	otherHost.RepoID = &otherRepoID
	linkedWithStaleRoute := notificationFixture("stale-route", "mention", now.Add(-time.Minute))
	linkedWithStaleRoute.RepoID = &repoID
	linkedWithStaleRoute.RepoOwner = "former-owner"
	linkedWithStaleRoute.RepoName = "former-name"
	unresolved := notificationFixture("unresolved", "mention", now)
	unresolved.RepoOwner = "missing"
	unresolved.RepoName = "repo"
	expired := notificationFixture("expired", "mention", now.Add(-5*time.Hour))
	expired.ItemNumber = new(9)

	require.NoError(d.UpsertNotifications(ctx, []Notification{
		first, latest, closed, issue, otherHost, linkedWithStaleRoute, unresolved, expired,
	}))

	got, err := d.LatestOpenPRNotificationActivity(ctx, now.Add(-4*time.Hour))
	require.NoError(err)
	assert.ElementsMatch([]MergeRequestNotificationActivity{
		{MergeRequestID: openID, SourceUpdatedAt: linkedWithStaleRoute.SourceUpdatedAt},
		{MergeRequestID: otherHostID, SourceUpdatedAt: otherHost.SourceUpdatedAt},
	}, got)

	stored, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.NotNil(stored)
	assert.Equal(oldActivity, stored.LastActivityAt)
}

func TestLatestOpenPRNotificationActivityFollowsLinkedRepositoryRename(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)

	entry, err := d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	require.NotNil(entry)
	repoID := entry.Repository.ID
	mrID, err := d.UpsertMergeRequest(ctx, &MergeRequest{
		RepoID: repoID, PlatformID: 7, Number: 7,
		Title: "PR", Author: "octocat", State: MergeRequestStateOpen,
		HeadBranch: "feature", BaseBranch: "main",
		CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: now,
		LastActivityAt: now,
	})
	require.NoError(err)
	notification := notificationFixture("rename", "comment", now.Add(time.Minute))
	require.NoError(d.UpsertNotifications(ctx, []Notification{notification}))

	_, err = d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "gadget",
	})
	require.NoError(err)

	got, err := d.LatestOpenPRNotificationActivity(ctx, now.Add(-time.Hour))
	require.NoError(err)
	assert.Equal([]MergeRequestNotificationActivity{{
		MergeRequestID: mrID, SourceUpdatedAt: notification.SourceUpdatedAt,
	}}, got)
}

func TestLatestOpenPRNotificationActivityKeepsLinkedIdentityAcrossRouteReuse(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)

	oldEntry, err := d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	require.NotNil(oldEntry)
	oldMRID, err := d.UpsertMergeRequest(ctx, &MergeRequest{
		RepoID: oldEntry.Repository.ID, PlatformID: 7, Number: 7,
		Title: "Old PR", Author: "octocat", State: MergeRequestStateOpen,
		HeadBranch: "old-feature", BaseBranch: "main",
		CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: now,
		LastActivityAt: now,
	})
	require.NoError(err)
	linked := notificationFixture("linked-old", "comment", now.Add(time.Minute))
	require.NoError(d.UpsertNotifications(ctx, []Notification{linked}))

	_, err = d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "gadget",
	})
	require.NoError(err)
	newEntry, err := d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1002), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	require.NotNil(newEntry)
	newMRID, err := d.UpsertMergeRequest(ctx, &MergeRequest{
		RepoID: newEntry.Repository.ID, PlatformID: 7, Number: 7,
		Title: "New PR", Author: "octocat", State: MergeRequestStateOpen,
		HeadBranch: "new-feature", BaseBranch: "main",
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(3 * time.Minute),
		LastActivityAt: now.Add(3 * time.Minute),
	})
	require.NoError(err)
	legacy := notificationFixture("legacy-new", "mention", now.Add(4*time.Minute))
	require.NoError(d.UpsertNotifications(ctx, []Notification{legacy}))
	_, err = d.rw.ExecContext(ctx, `
		UPDATE forge_notification_items SET repo_id = NULL
		WHERE platform_notification_id = ?`, legacy.PlatformNotificationID)
	require.NoError(err)

	got, err := d.LatestOpenPRNotificationActivity(ctx, now.Add(-time.Hour))
	require.NoError(err)
	assert.ElementsMatch([]MergeRequestNotificationActivity{
		{MergeRequestID: oldMRID, SourceUpdatedAt: linked.SourceUpdatedAt},
		{MergeRequestID: newMRID, SourceUpdatedAt: legacy.SourceUpdatedAt},
	}, got)
}

func TestNotificationsListFiltersSearchAndPriority(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	doneAt := now.Add(-time.Hour)
	notifications := []Notification{
		notificationFixture("comment", "comment", now.Add(-time.Minute)),
		notificationFixture("mention", "mention", now.Add(-2*time.Minute)),
		notificationFixture("review", "review_requested", now.Add(-3*time.Minute)),
		notificationFixture("done", "mention", now.Add(-4*time.Minute)),
	}
	notifications[3].DoneAt = &doneAt
	notifications[3].DoneReason = "user"
	require.NoError(d.UpsertNotifications(t.Context(), notifications))

	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread", Sort: "priority"})
	require.NoError(err)
	require.Len(items, 3)
	assert := assert.New(t)
	assert.Equal("mention", items[0].PlatformNotificationID)
	assert.Equal("review", items[1].PlatformNotificationID)
	assert.Equal("comment", items[2].PlatformNotificationID)

	items, err = d.ListNotifications(t.Context(), ListNotificationsOpts{State: "done"})
	require.NoError(err)
	require.Len(items, 1)
	assert.Equal("done", items[0].PlatformNotificationID)

	notifications[1].SubjectTitle = "Needle migration plan"
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notifications[1]}))
	items, err = d.ListNotifications(t.Context(), ListNotificationsOpts{State: "all", Search: "needle"})
	require.NoError(err)
	require.Len(items, 1)
	assert.Equal("mention", items[0].PlatformNotificationID)
}

func TestNotificationSearchMatchesPunctuationLiterally(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	// Oldest first, so the default order lists them in reverse.
	threads := []struct{ id, title string }{
		{"10", "Reduce build_time by 50%"},
		{"11", "Reduce build-time by 500 ms"},
		{"12", "Update docs"},
		{"13", `Escape C:\tmp paths`},
		{"14", "Straße closure"},
		{"15", "Ship the parser"},
	}
	for i, thread := range threads {
		n := notificationFixture(thread.id, "mention", baseTime().Add(time.Duration(i)*time.Minute))
		n.SubjectTitle = thread.title
		if thread.id == "15" {
			n.ItemAuthor = "Müller"
		}
		require.NoError(t, d.UpsertNotifications(t.Context(), []Notification{n}))
	}

	for _, tc := range []struct {
		search string
		want   []string
	}{
		{"build_time", []string{"10"}},
		{"BUILD_TIME", []string{"10"}},
		{"50%", []string{"10"}},
		{"%", []string{"10"}},
		{"_", []string{"10"}},
		{`\`, []string{"13"}},
		{"500 ms", []string{"11"}},
		{"reduce", []string{"11", "10"}},
		{"strasse", []string{"14"}},
		{"muller", []string{"15"}},
	} {
		t.Run(tc.search, func(t *testing.T) {
			t.Parallel()
			var got []string
			for offset := range threads {
				page, err := d.ListNotifications(t.Context(), ListNotificationsOpts{Search: tc.search, Limit: 1, Offset: offset})
				require.NoError(t, err)
				for _, n := range page {
					got = append(got, n.PlatformNotificationID)
				}
			}
			assert.Equal(t, tc.want, got)

			summary, err := d.NotificationSummary(t.Context(), ListNotificationsOpts{Search: tc.search})
			require.NoError(t, err)
			assert.Equal(t, len(tc.want), summary.Unread)
		})
	}
}

func TestNotificationSummaryIgnoresListState(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	doneAt := now.Add(-time.Hour)
	unread := notificationFixture("unread", "mention", now)
	read := notificationFixture("read", "comment", now.Add(-time.Minute))
	read.Unread = false
	done := notificationFixture("done", "review_requested", now.Add(-2*time.Minute))
	done.DoneAt = &doneAt
	done.DoneReason = "user"
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{unread, read, done}))

	summary, err := d.NotificationSummary(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	assert.Equal(2, summary.TotalActive)
	assert.Equal(1, summary.Unread)
	assert.Equal(1, summary.Done)
	assert.Equal(map[string]int{
		"mention":          1,
		"comment":          1,
		"review_requested": 1,
	}, summary.ByReason)
}

func TestNotificationSummaryUsesCoveringIndex(t *testing.T) {
	d := openDBWithMigrations(t)
	repoID := seedNotificationRepo(t, d)
	otherID, err := seedTestRepo(t.Context(), d, GitHubRepoIdentity("github.com", "acme", "other"))
	require.NoError(t, err)
	var notifications []Notification
	for i := range 200 {
		n := notificationFixture(fmt.Sprintf("thread-%d", i), "mention", time.Now().UTC())
		if i < 10 {
			n.RepoID = &repoID
		} else {
			n.RepoID = &otherID
			n.RepoName = "other"
		}
		notifications = append(notifications, n)
	}
	require.NoError(t, d.UpsertNotifications(t.Context(), notifications))
	opts := ListNotificationsOpts{State: "all", Repos: []NotificationRepoFilter{
		{Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget"},
		{Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "other"},
	}}
	require.NoError(t, d.Optimize(t.Context()))
	opts.Platform, opts.PlatformHost, opts.RepoOwner, opts.RepoName = "github", "github.com", "acme", "widget"
	query, args, err := notificationSummaryStatement(opts)
	require.NoError(t, err)
	plan := strings.Join(explainQueryPlan(t, d.ro, query, args...), " | ")
	assert.Equal(t, 2, strings.Count(plan, "SEARCH n USING COVERING INDEX idx_forge_notification_items_summary"), plan)
	assert.NotContains(t, plan, "SCAN n", plan)
}

func TestNotificationsReadQueuesWithoutDone(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)

	readAt := now.Add(time.Minute)
	queued, err := d.QueueNotificationIDsRead(t.Context(), []int64{items[0].ID}, readAt)
	require.NoError(err)
	assert.Equal([]int64{items[0].ID}, queued)

	readItems, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "read"})
	require.NoError(err)
	require.Len(readItems, 1)

	assert.Nil(readItems[0].DoneAt)
	assert.Nil(readItems[0].SourceLastAcknowledgedAt)
	if assert.NotNil(readItems[0].SourceAckQueuedAt) {
		assert.True(readAt.Equal(*readItems[0].SourceAckQueuedAt))
	}

	doneItems, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "done"})
	require.NoError(err)
	assert.Empty(doneItems)
}

func TestMarkNotificationsAcknowledgedScopesThreadIDsToPlatformHost(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	repoID, err := seedTestRepo(t.Context(), d, verifiedTestRepoIdentity(
		"github", "ghe.example.com", "acme", "widget",
	))
	require.NoError(err)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	githubNotification := notificationFixture("shared-thread", "mention", now)
	gheNotification := notificationFixture("shared-thread", "mention", now)
	gheNotification.PlatformHost = "ghe.example.com"
	gheNotification.RepoID = &repoID
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{githubNotification, gheNotification}))

	readAt := now.Add(time.Minute)
	require.NoError(d.MarkNotificationsAcknowledged(t.Context(), "github", "github.com", []string{"shared-thread"}, readAt))

	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "all"})
	require.NoError(err)
	require.Len(items, 2)
	readByHost := map[string]bool{}
	for _, item := range items {
		readByHost[item.PlatformHost] = !item.Unread
	}
	assert.True(readByHost["github.com"])
	assert.False(readByHost["ghe.example.com"])
}

func TestNotificationsQueueReadPropagation(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)

	done, err := d.MarkNotificationsDone(t.Context(), []int64{items[0].ID}, now.Add(time.Minute), true)
	require.NoError(err)
	assert.Equal([]int64{items[0].ID}, done)
	queued, err := d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, now.Add(2*time.Minute))
	require.NoError(err)
	require.Len(queued, 1)
	assert.Equal("mention", queued[0].PlatformNotificationID)

	next := now.Add(10 * time.Minute)
	require.NoError(d.MarkNotificationAckPropagationResult(t.Context(), queued[0].ID, queued[0].SourceAckQueuedAt, queued[0].SourceUpdatedAt, nil, "rate limited", &next))
	queued, err = d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, now.Add(2*time.Minute))
	require.NoError(err)
	assert.Empty(queued)

	queued, err = d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, now.Add(11*time.Minute))
	require.NoError(err)
	require.Len(queued, 1)
	assert.Equal("rate limited", queued[0].SourceAckError)
	assert.Equal(1, queued[0].SourceAckAttempts)
	assert.NotNil(queued[0].SourceAckLastAttemptAt)
	if assert.NotNil(queued[0].SourceAckNextAttemptAt) {
		assert.True(next.Equal(*queued[0].SourceAckNextAttemptAt))
	}

	synced := now.Add(12 * time.Minute)
	require.NoError(d.MarkNotificationAckPropagationResult(t.Context(), queued[0].ID, queued[0].SourceAckQueuedAt, queued[0].SourceUpdatedAt, &synced, "", nil))
	queued, err = d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, now.Add(13*time.Minute))
	require.NoError(err)
	assert.Empty(queued)

	readItems, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "all"})
	require.NoError(err)
	require.Len(readItems, 1)
	if assert.NotNil(readItems[0].SourceLastAcknowledgedAt) {
		assert.True(synced.Equal(*readItems[0].SourceLastAcknowledgedAt))
	}
	if assert.NotNil(readItems[0].SourceAckSyncedAt) {
		assert.True(synced.Equal(*readItems[0].SourceAckSyncedAt))
	}
	if assert.NotNil(readItems[0].SourceAckGenerationAt) {
		assert.True(now.Equal(*readItems[0].SourceAckGenerationAt))
	}
	assert.Empty(readItems[0].SourceAckError)
}

func TestSpokePreparationDrainsOnlyFrozenNotificationAckGeneration(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	seedNotificationRepo(t, database)
	now := time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)
	first := notificationFixture("before-quiesce", "mention", now)
	second := notificationFixture("after-freeze", "mention", now.Add(time.Second))
	require.NoError(database.UpsertNotifications(t.Context(), []Notification{first, second}))
	items, err := database.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 2)
	ids := make(map[string]int64, len(items))
	for _, item := range items {
		ids[item.PlatformNotificationID] = item.ID
	}
	_, err = database.QueueNotificationIDsRead(
		t.Context(), []int64{ids["before-quiesce"]}, now.Add(time.Minute),
	)
	require.NoError(err)
	_, err = database.BeginSpokePreparation(t.Context(), spokePreparationBindingForTest())
	require.NoError(err)
	generation, err := database.FreezeSpokePreparationAckGeneration(t.Context())
	require.NoError(err)
	assert.Equal(int64(1), generation)

	// The HTTP admission gate prevents this in production. A later DB-level
	// admission remains visible as a blocker but is never mistaken for work
	// admitted into the frozen drain generation.
	_, err = database.QueueNotificationIDsRead(
		t.Context(), []int64{ids["after-freeze"]}, now.Add(2*time.Minute),
	)
	require.NoError(err)
	queued, err := database.ListQueuedNotificationAcks(
		t.Context(), "github", "github.com", 10, now.Add(3*time.Minute),
	)
	require.NoError(err)
	require.Len(queued, 1)
	assert.Equal("before-quiesce", queued[0].PlatformNotificationID)
	undrained, err := database.CountUndrainedNotificationAcks(t.Context())
	require.NoError(err)
	assert.Equal(1, undrained)
}

func TestSpokePreparationCountsUndeliverableNotificationAcks(t *testing.T) {
	require := require.New(t)
	database := openTestDB(t)
	repoID := seedNotificationRepo(t, database)
	now := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	require.NoError(database.UpsertNotifications(
		t.Context(), []Notification{notificationFixture("dead-letter", "mention", now)},
	))
	items, err := database.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)
	_, err = database.QueueNotificationIDsRead(
		t.Context(), []int64{items[0].ID}, now.Add(time.Minute),
	)
	require.NoError(err)
	_, err = database.BeginSpokePreparation(t.Context(), spokePreparationBindingForTest())
	require.NoError(err)
	_, err = database.FreezeSpokePreparationAckGeneration(t.Context())
	require.NoError(err)
	queued, err := database.ListQueuedNotificationAcks(
		t.Context(), "github", "github.com", 10, now.Add(2*time.Minute),
	)
	require.NoError(err)
	require.Len(queued, 1)
	require.NoError(database.MarkNotificationAckPropagationResult(
		t.Context(), queued[0].ID, queued[0].SourceAckQueuedAt,
		queued[0].SourceUpdatedAt, nil, "max_attempts_exceeded", nil,
	))
	repo, err := database.GetRepoByID(t.Context(), repoID)
	require.NoError(err)
	require.NotNil(repo)
	_, err = database.DeactivateRepository(t.Context(), platform.RepositoryIdentity{
		Provider: repo.Platform, PlatformHost: repo.PlatformHost,
		Key: repo.Key,
	})
	require.NoError(err)

	undrained, err := database.CountUndrainedNotificationAcks(t.Context())
	require.NoError(err)
	require.Equal(1, undrained)
}

func TestReadPropagationGenerationPreservesReadStateForStaleUnreadSync(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)

	queuedAt := now.Add(time.Minute)
	queuedIDs, err := d.QueueNotificationIDsRead(t.Context(), []int64{items[0].ID}, queuedAt)
	require.NoError(err)
	require.Len(queuedIDs, 1)
	queued, err := d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, queuedAt)
	require.NoError(err)
	require.Len(queued, 1)

	syncedAt := queuedAt.Add(time.Minute)
	require.NoError(d.MarkNotificationAckPropagationResult(t.Context(), queued[0].ID, queued[0].SourceAckQueuedAt, queued[0].SourceUpdatedAt, &syncedAt, "", nil))
	staleUnread := notificationFixture("mention", "mention", now)
	staleUnread.Unread = true
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{staleUnread}))

	read, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "read"})
	require.NoError(err)
	require.Len(read, 1)
	assert.False(read[0].Unread)
	if assert.NotNil(read[0].SourceAckSyncedAt) {
		assert.True(syncedAt.Equal(*read[0].SourceAckSyncedAt))
	}
	if assert.NotNil(read[0].SourceAckGenerationAt) {
		assert.True(now.Equal(*read[0].SourceAckGenerationAt))
	}
	unread, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	assert.Empty(unread)
}

func TestReadPropagationGenerationKeepsDoneWhenGitHubShowsNewerReadActivity(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)

	doneAt := now.Add(time.Minute)
	done, err := d.MarkNotificationsDone(t.Context(), []int64{items[0].ID}, doneAt, true)
	require.NoError(err)
	assert.Equal([]int64{items[0].ID}, done)
	queued, err := d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, doneAt)
	require.NoError(err)
	require.Len(queued, 1)

	syncedAt := doneAt.Add(time.Minute)
	require.NoError(d.MarkNotificationAckPropagationResult(t.Context(), queued[0].ID, queued[0].SourceAckQueuedAt, queued[0].SourceUpdatedAt, &syncedAt, "", nil))

	newRead := notificationFixture("mention", "mention", doneAt.Add(time.Minute))
	newRead.Unread = false
	lastReadAt := doneAt.Add(2 * time.Minute)
	newRead.SourceLastAcknowledgedAt = &lastReadAt
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{newRead}))

	active, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "active"})
	require.NoError(err)
	assert.Empty(active)

	doneItems, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "done"})
	require.NoError(err)
	require.Len(doneItems, 1)
	assert.Equal("mention", doneItems[0].PlatformNotificationID)
	assert.False(doneItems[0].Unread)
	if assert.NotNil(doneItems[0].DoneAt) {
		assert.True(doneAt.Equal(*doneItems[0].DoneAt))
	}
	if assert.NotNil(doneItems[0].SourceAckGenerationAt) {
		assert.True(newRead.SourceUpdatedAt.Equal(*doneItems[0].SourceAckGenerationAt))
	}
}

func TestGitHubReportedReadRecordsGenerationForStaleUnreadSync(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	reportedReadAt := now.Add(time.Minute)
	read := notificationFixture("mention", "mention", now)
	read.Unread = false
	read.SourceLastAcknowledgedAt = &reportedReadAt
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{read}))

	staleUnread := notificationFixture("mention", "mention", now)
	staleUnread.Unread = true
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{staleUnread}))

	readItems, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "read"})
	require.NoError(err)
	require.Len(readItems, 1)
	assert.False(readItems[0].Unread)
	if assert.NotNil(readItems[0].SourceAckGenerationAt) {
		assert.True(now.Equal(*readItems[0].SourceAckGenerationAt))
	}
	unreadItems, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	assert.Empty(unreadItems)
}

func TestReadPropagationFailureDoesNotMarkNewerUnreadActivityForRetry(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)

	queuedAt := now.Add(time.Minute)
	queuedIDs, err := d.QueueNotificationIDsRead(t.Context(), []int64{items[0].ID}, queuedAt)
	require.NoError(err)
	require.Len(queuedIDs, 1)
	queued, err := d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, queuedAt)
	require.NoError(err)
	require.Len(queued, 1)

	newUnread := notificationFixture("mention", "mention", queuedAt.Add(time.Minute))
	newUnread.Unread = true
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{newUnread}))
	nextAttempt := queuedAt.Add(2 * time.Minute)
	require.NoError(d.MarkNotificationAckPropagationResult(t.Context(), queued[0].ID, queued[0].SourceAckQueuedAt, queued[0].SourceUpdatedAt, nil, "temporary failure", &nextAttempt))

	unread, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(unread, 1)
	assert.Empty(unread[0].SourceAckError)
	assert.Equal(0, unread[0].SourceAckAttempts)
	assert.Nil(unread[0].SourceAckNextAttemptAt)
}

func TestReadPropagationSuccessDoesNotClearNewerUnreadActivity(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)

	queuedAt := now.Add(time.Minute)
	queuedIDs, err := d.QueueNotificationIDsRead(t.Context(), []int64{items[0].ID}, queuedAt)
	require.NoError(err)
	require.Len(queuedIDs, 1)
	queued, err := d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, queuedAt)
	require.NoError(err)
	require.Len(queued, 1)

	newUnread := notificationFixture("mention", "mention", queuedAt.Add(time.Minute))
	newUnread.Unread = true
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{newUnread}))
	syncedAt := queuedAt.Add(2 * time.Minute)
	require.NoError(d.MarkNotificationAckPropagationResult(t.Context(), queued[0].ID, queued[0].SourceAckQueuedAt, queued[0].SourceUpdatedAt, &syncedAt, "", nil))

	unread, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(unread, 1)
	assert.Equal("mention", unread[0].PlatformNotificationID)
	assert.Nil(unread[0].SourceAckQueuedAt)
}

func TestReopenNotificationAckPropagationRestoresUnreadAndClearsGeneration(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)

	queuedAt := now.Add(time.Minute)
	queuedIDs, err := d.QueueNotificationIDsRead(t.Context(), []int64{items[0].ID}, queuedAt)
	require.NoError(err)
	require.Len(queuedIDs, 1)
	queued, err := d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, queuedAt)
	require.NoError(err)
	require.Len(queued, 1)

	require.NoError(d.ReopenNotificationAckPropagation(t.Context(), queued[0].ID, queued[0].SourceAckQueuedAt, queued[0].SourceUpdatedAt))

	unread, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(unread, 1)
	assert.Equal("mention", unread[0].PlatformNotificationID)
	assert.Nil(unread[0].SourceAckQueuedAt)
	assert.Nil(unread[0].SourceAckSyncedAt)
	assert.Nil(unread[0].SourceAckGenerationAt)
	assert.Empty(unread[0].SourceAckError)
	assert.Equal(0, unread[0].SourceAckAttempts)
}

func TestUpsertNotificationsIgnoresStaleSourceUpdates(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	newerUnread := notificationFixture("mention", "mention", now.Add(time.Minute))
	newerUnread.SubjectTitle = "newer unread activity"
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{newerUnread}))

	staleRead := notificationFixture("mention", "mention", now)
	staleRead.SubjectTitle = "stale read payload"
	staleRead.Unread = false
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{staleRead}))

	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "all"})
	require.NoError(err)
	require.Len(items, 1)
	assert.True(items[0].Unread)
	assert.Equal("newer unread activity", items[0].SubjectTitle)
	assert.True(newerUnread.SourceUpdatedAt.Equal(items[0].SourceUpdatedAt))
}

func TestNotificationMutationsReturnOnlyUpdatedIDs(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)
	id := items[0].ID
	missingID := id + 999

	queued, err := d.QueueNotificationIDsRead(t.Context(), []int64{id, missingID}, now.Add(time.Minute))
	require.NoError(err)
	undone, err := d.MarkNotificationsUndone(t.Context(), []int64{id, missingID})
	require.NoError(err)
	done, err := d.MarkNotificationsDone(t.Context(), []int64{id, missingID}, now.Add(2*time.Minute), false)
	require.NoError(err)

	assert := assert.New(t)
	assert.ElementsMatch([]int64{id}, queued)
	assert.ElementsMatch([]int64{id}, undone)
	assert.ElementsMatch([]int64{id}, done)
}

func TestNotificationRepoScopeUsesUncorrelatedRepoSubqueries(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	var repos []NotificationRepoFilter
	for _, name := range []string{"widget", "tools", "gadget"} {
		repos = append(repos, NotificationRepoFilter{Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: name})
	}
	where, args, _, err := notificationWhere(ListNotificationsOpts{State: "all", Repos: repos})
	require.NoError(err)
	plan := explainQueryPlan(t, d.ReadDB(), "SELECT n.id FROM forge_notification_items n WHERE "+where, args...)
	assert.NotEmpty(plan)
	for _, detail := range plan {
		assert.NotContains(strings.ToUpper(detail), "CORRELATED", "plan step: %s", detail)
	}
}

func TestNotificationsRepoScopeMatchesLinkedLegacyAndActiveRows(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	seedNotificationRepo(t, d)
	for _, name := range []string{"tools", "inactive"} {
		_, err := seedTestRepo(ctx, d, verifiedTestRepoIdentity("github", "github.com", "acme", name))
		require.NoError(err)
	}
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	linked := notificationFixture("linked", "mention", now)
	tools := notificationFixture("tools", "comment", now)
	tools.RepoName = "tools"
	tools.Unread = false
	legacy := notificationFixture("legacy", "comment", now)
	legacy.RepoName = "tools"
	legacy.DoneAt = &now
	untracked := notificationFixture("untracked", "mention", now)
	untracked.RepoName = "untracked"
	inactive := notificationFixture("inactive", "mention", now)
	inactive.RepoName = "inactive"
	require.NoError(d.UpsertNotifications(ctx, []Notification{linked, tools, legacy, untracked, inactive}))
	_, err := d.WriteDB().ExecContext(ctx, "UPDATE forge_notification_items SET repo_id = NULL WHERE platform_notification_id IN ('legacy', 'untracked')")
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, "UPDATE forge_repos SET lifecycle_state = 'inactive' WHERE name_key = 'inactive'")
	require.NoError(err)
	identity := verifiedTestRepoIdentity("github", "github.com", "acme", "widget")
	identity.Name = "gadget"
	_, err = d.ObserveRepository(ctx, identity)
	require.NoError(err)
	repos := []NotificationRepoFilter{
		{Platform: " GitHub ", RepoOwner: "ACME", RepoName: "GADGET"},
		{Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "tools"},
		{Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "inactive"},
		{},
	}
	opts := ListNotificationsOpts{State: "all", Repos: repos}
	items, err := d.ListNotifications(ctx, opts)
	require.NoError(err)
	var threadIDs []string
	var ids []int64
	for _, item := range items {
		threadIDs = append(threadIDs, item.PlatformNotificationID)
		ids = append(ids, item.ID)
	}
	assert.ElementsMatch([]string{"linked", "tools", "legacy"}, threadIDs)
	summary, err := d.NotificationSummary(ctx, opts)
	require.NoError(err)
	assert.Equal(NotificationSummary{
		TotalActive: 2, Unread: 1, Done: 1,
		ByReason: map[string]int{"mention": 1, "comment": 2},
		ByRepo:   map[string]int{"github.com/acme/gadget": 1, "github.com/acme/tools": 2},
	}, summary)
	rows, err := d.ReadDB().QueryContext(ctx, "SELECT id FROM forge_notification_items")
	require.NoError(err)
	candidates, err := scanReturnedNotificationIDs(rows, "test notification")
	require.NoError(err)
	filtered, err := d.FilterNotificationIDs(ctx, candidates, repos)
	require.NoError(err)
	assert.ElementsMatch(ids, filtered)

	allTracked, err := d.ListNotifications(ctx, ListNotificationsOpts{State: "all"})
	require.NoError(err)
	assert.ElementsMatch(items, allTracked)

	emptyRepoSet := []NotificationRepoFilter{{}}
	items, err = d.ListNotifications(ctx, ListNotificationsOpts{State: "all", Repos: emptyRepoSet})
	require.NoError(err)
	assert.Empty(items)
	summary, err = d.NotificationSummary(ctx, ListNotificationsOpts{State: "all", Repos: emptyRepoSet})
	require.NoError(err)
	assert.Zero(summary.Unread)
}

func TestNotificationSummaryRepoFacetsIncludePlatformHost(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	repoID, err := seedTestRepo(t.Context(), d, verifiedTestRepoIdentity(
		"github", "ghe.example.com", "acme", "widget",
	))
	require.NoError(err)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	githubNotification := notificationFixture("github", "mention", now)
	gheNotification := notificationFixture("ghe", "mention", now)
	gheNotification.PlatformHost = "ghe.example.com"
	gheNotification.RepoID = &repoID
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{githubNotification, gheNotification}))

	summary, err := d.NotificationSummary(t.Context(), ListNotificationsOpts{State: "all"})
	require.NoError(err)
	assert.Equal(map[string]int{
		"github.com/acme/widget":      1,
		"ghe.example.com/acme/widget": 1,
	}, summary.ByRepo)
}

func TestUpsertNotificationsPreservesQueuedReadUntilNewerActivity(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)

	queuedAt := now.Add(time.Minute)
	queued, err := d.QueueNotificationIDsRead(t.Context(), []int64{items[0].ID}, queuedAt)
	require.NoError(err)
	assert.Equal([]int64{items[0].ID}, queued)

	staleUnread := notificationFixture("mention", "mention", now)
	staleUnread.Unread = true
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{staleUnread}))
	readItems, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "read"})
	require.NoError(err)
	require.Len(readItems, 1)
	if assert.NotNil(readItems[0].SourceAckQueuedAt) {
		assert.True(queuedAt.Equal(*readItems[0].SourceAckQueuedAt))
	}
	unreadItems, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	assert.Empty(unreadItems)

	newUnread := notificationFixture("mention", "mention", queuedAt.Add(time.Minute))
	newUnread.Unread = true
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{newUnread}))
	unreadItems, err = d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(unreadItems, 1)
	assert.Nil(unreadItems[0].SourceAckQueuedAt)
}

func TestUpsertNotificationsClearsQueuedReadForActivityAfterQueuedGeneration(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)

	queuedAt := now.Add(time.Minute)
	queued, err := d.QueueNotificationIDsRead(t.Context(), []int64{items[0].ID}, queuedAt)
	require.NoError(err)
	assert.Equal([]int64{items[0].ID}, queued)

	newUnread := notificationFixture("mention", "mention", now.Add(30*time.Second))
	newUnread.Unread = true
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{newUnread}))

	unreadItems, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(unreadItems, 1)
	assert.Nil(unreadItems[0].SourceAckQueuedAt)
	assert.Nil(unreadItems[0].SourceAckGenerationAt)
}

func TestUpsertNotificationsRejectsBlankPlatform(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	repoID := seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	itemNumber := 42

	err := d.UpsertNotifications(t.Context(), []Notification{{
		Platform:               "  ",
		PlatformHost:           "github.com",
		PlatformNotificationID: "thread-42",
		RepoID:                 &repoID,
		RepoOwner:              "acme",
		RepoName:               "widget",
		SubjectType:            "PullRequest",
		SubjectTitle:           "Review requested",
		WebURL:                 "https://github.com/acme/widget/pull/42",
		ItemNumber:             &itemNumber,
		ItemType:               "pr",
		ItemAuthor:             "octocat",
		Reason:                 "review_requested",
		Unread:                 true,
		Participating:          true,
		SourceUpdatedAt:        now,
		SyncedAt:               now,
	}})
	require.ErrorContains(err, "notification platform is required")
}

func TestNotificationPlatformScopedOperationsRejectBlankPlatform(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	_, err := d.GetNotificationSyncWatermark(t.Context(), "", "github.com", "acme", "widget")
	require.ErrorContains(err, "notification platform is required")

	err = d.UpdateNotificationSyncWatermark(t.Context(), "", "github.com", "acme", "widget", now, nil)
	require.ErrorContains(err, "notification platform is required")

	_, err = d.GetNotificationSyncWatermark(t.Context(), "github", "github.com", "", "widget")
	require.ErrorContains(err, "repository owner and name")

	err = d.UpdateNotificationSyncWatermark(t.Context(), "github", "github.com", "acme", "", now, nil)
	require.ErrorContains(err, "repository owner and name")

	err = d.MarkNotificationsAcknowledged(t.Context(), "", "github.com", []string{"thread-1"}, now)
	require.ErrorContains(err, "notification platform is required")

	_, err = d.ListQueuedNotificationAcks(t.Context(), "", "github.com", 10, now)
	require.ErrorContains(err, "notification platform is required")

	err = d.DeferQueuedNotificationAcksForRepos(
		t.Context(), "", "github.com",
		[]NotificationRepoRef{{Owner: "acme", Name: "widget"}}, now, "later",
	)
	require.ErrorContains(err, "notification platform is required")
}

func TestNotificationSyncWatermarksAreScopedByRepoIdentity(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	full := now.Add(-time.Hour)

	require.NoError(d.UpdateNotificationSyncWatermark(t.Context(), "github", "code.example.com", "acme", "widget", now, &full))
	require.NoError(d.UpdateNotificationSyncWatermark(t.Context(), "gitlab", "code.example.com", "acme", "widget", now.Add(time.Minute), nil))
	require.NoError(d.UpdateNotificationSyncWatermark(t.Context(), "github", "code.example.com", "acme", "gadget", now.Add(2*time.Minute), nil))

	githubWatermark, err := d.GetNotificationSyncWatermark(t.Context(), "github", "code.example.com", "Acme", "Widget")
	require.NoError(err)
	require.NotNil(githubWatermark)
	require.Equal("github", githubWatermark.Platform)
	require.Equal("acme", githubWatermark.RepoOwner)
	require.Equal(now, githubWatermark.LastSuccessfulSyncAt)
	require.NotNil(githubWatermark.LastFullSyncAt)

	gitlabWatermark, err := d.GetNotificationSyncWatermark(t.Context(), "gitlab", "code.example.com", "acme", "widget")
	require.NoError(err)
	require.NotNil(gitlabWatermark)
	require.Equal("gitlab", gitlabWatermark.Platform)
	require.Equal(now.Add(time.Minute), gitlabWatermark.LastSuccessfulSyncAt)

	siblingWatermark, err := d.GetNotificationSyncWatermark(t.Context(), "github", "code.example.com", "acme", "gadget")
	require.NoError(err)
	require.NotNil(siblingWatermark)
	require.Equal(now.Add(2*time.Minute), siblingWatermark.LastSuccessfulSyncAt)

	missing, err := d.GetNotificationSyncWatermark(t.Context(), "github", "code.example.com", "acme", "other")
	require.NoError(err)
	require.Nil(missing)
}

func TestQueuedNotificationAcksStayWithinPlatformAndHost(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	repoID := seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	githubItem := notificationFixture("shared-thread", "mention", now)
	githubItem.Platform = "github"
	githubItem.PlatformNotificationID = "shared-thread"
	githubItem.RepoID = &repoID

	gitlabItem := notificationFixture("shared-thread", "mention", now)
	gitlabItem.Platform = "gitlab"
	gitlabItem.PlatformHost = "code.example.com"
	gitlabItem.PlatformNotificationID = "shared-thread"
	gitlabItem.RepoID = &repoID

	require.NoError(d.UpsertNotifications(t.Context(), []Notification{githubItem, gitlabItem}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "all", Repos: []NotificationRepoFilter{
		{Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget"},
		{Platform: "gitlab", PlatformHost: "code.example.com", RepoOwner: "acme", RepoName: "widget"},
	}})
	require.NoError(err)
	require.Len(items, 2)

	var githubID int64
	for _, item := range items {
		if item.Platform == "github" {
			githubID = item.ID
		}
	}
	require.NotZero(githubID)

	queuedAt := now.Add(time.Minute)
	queuedIDs, err := d.QueueNotificationIDsRead(t.Context(), []int64{githubID}, queuedAt)
	require.NoError(err)
	require.Len(queuedIDs, 1)

	queued, err := d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, queuedAt)
	require.NoError(err)
	require.Len(queued, 1)
	require.Equal("github", queued[0].Platform)
	other, err := d.ListQueuedNotificationAcks(t.Context(), "gitlab", "code.example.com", 10, queuedAt)
	require.NoError(err)
	require.Empty(other)
}

func TestMarkClosedLinkedNotificationsDoneRespectsNotificationPlatform(t *testing.T) {
	require := require.New(t)
	d := openTestDB(t)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	githubRepoID, err := seedTestRepo(t.Context(), d, verifiedTestRepoIdentity(
		"github", "code.example.com", "acme", "widget",
	))
	require.NoError(err)
	_, err = seedTestRepo(t.Context(), d, verifiedTestRepoIdentity(
		"gitlab", "code.example.com", "acme", "widget",
	))
	require.NoError(err)
	_, err = d.UpsertMergeRequest(t.Context(), &MergeRequest{
		RepoID:         githubRepoID,
		PlatformID:     100,
		Number:         7,
		URL:            "https://code.example.com/acme/widget/pull/7",
		Title:          "Closed PR",
		Author:         "octocat",
		State:          "closed",
		CreatedAt:      now,
		UpdatedAt:      now,
		LastActivityAt: now,
		ClosedAt:       &now,
	})
	require.NoError(err)

	githubItem := notificationFixture("github-thread", "mention", now)
	githubItem.Platform = "github"
	githubItem.PlatformHost = "code.example.com"
	githubItem.PlatformNotificationID = "github-thread"

	gitlabItem := notificationFixture("gitlab-thread", "mention", now)
	gitlabItem.Platform = "gitlab"
	gitlabItem.PlatformHost = "code.example.com"
	gitlabItem.PlatformNotificationID = "gitlab-thread"

	require.NoError(d.UpsertNotifications(t.Context(), []Notification{githubItem, gitlabItem}))
	require.NoError(d.MarkClosedLinkedNotificationsDone(t.Context(), now.Add(time.Minute)))

	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "all", Repos: []NotificationRepoFilter{
		{Platform: "github", PlatformHost: "code.example.com", RepoOwner: "acme", RepoName: "widget"},
		{Platform: "gitlab", PlatformHost: "code.example.com", RepoOwner: "acme", RepoName: "widget"},
	}})
	require.NoError(err)
	require.Len(items, 2)

	for _, item := range items {
		switch item.Platform {
		case "github":
			require.NotNil(item.DoneAt)
			require.Equal("closed", item.DoneReason)
		case "gitlab":
			require.Nil(item.DoneAt)
			require.Empty(item.DoneReason)
		}
	}
}

func TestUpsertNotificationsReopensDoneReadForActivityAfterDoneGeneration(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	seedNotificationRepo(t, d)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{notificationFixture("mention", "mention", now)}))
	items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)

	doneAt := now.Add(time.Minute)
	done, err := d.MarkNotificationsDone(t.Context(), []int64{items[0].ID}, doneAt, true)
	require.NoError(err)
	assert.Equal([]int64{items[0].ID}, done)

	newUnread := notificationFixture("mention", "mention", now.Add(30*time.Second))
	newUnread.Unread = true
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{newUnread}))

	active, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "active"})
	require.NoError(err)
	require.Len(active, 1)
	assert.Equal("mention", active[0].PlatformNotificationID)
	assert.Nil(active[0].DoneAt)
	assert.Nil(active[0].SourceAckQueuedAt)
	assert.Nil(active[0].SourceAckGenerationAt)
}

func TestDoneWithoutMarkReadHidesOnlyTheDismissedVersion(t *testing.T) {
	type step struct {
		action string
		at     time.Time
	}
	at := func(minute int) time.Time { return time.Date(2026, 5, 1, 12, minute, 0, 0, time.UTC) }
	tests := []struct {
		name      string
		steps     []step
		wantState string
	}{
		{
			name:      "unseen update from before the click returns",
			steps:     []step{{"unread", at(0)}, {"done", at(30)}, {"unread", at(15)}},
			wantState: "active",
		},
		{
			name:      "replayed version stays done",
			steps:     []step{{"unread", at(0)}, {"done", at(30)}, {"unread", at(0)}},
			wantState: "done",
		},
		{
			name:      "second click does not dismiss more",
			steps:     []step{{"unread", at(0)}, {"done", at(30)}, {"done", at(40)}, {"unread", at(15)}},
			wantState: "active",
		},
		{
			name:      "undo then done dismisses the same version",
			steps:     []step{{"unread", at(0)}, {"done", at(30)}, {"undone", at(35)}, {"done", at(40)}, {"unread", at(15)}},
			wantState: "active",
		},
		{
			name:      "returned update can be dismissed",
			steps:     []step{{"unread", at(0)}, {"done", at(30)}, {"unread", at(15)}, {"done", at(40)}, {"unread", at(15)}},
			wantState: "done",
		},
		{
			name:      "version read at the provider stays done",
			steps:     []step{{"unread", at(0)}, {"done", at(30)}, {"read", at(10)}, {"unread", at(10)}},
			wantState: "done",
		},
		{
			name:      "update after a provider read returns",
			steps:     []step{{"unread", at(0)}, {"done", at(30)}, {"read", at(10)}, {"unread", at(15)}},
			wantState: "active",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)
			d := openTestDB(t)
			seedNotificationRepo(t, d)
			for _, step := range tt.steps {
				if step.action == "unread" || step.action == "read" {
					n := notificationFixture("mention", "mention", step.at)
					n.Unread = step.action == "unread"
					require.NoError(d.UpsertNotifications(t.Context(), []Notification{n}))
					continue
				}
				items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: "all"})
				require.NoError(err)
				require.Len(items, 1)
				ids := []int64{items[0].ID}
				if step.action == "undone" {
					_, err = d.MarkNotificationsUndone(t.Context(), ids)
				} else {
					_, err = d.MarkNotificationsDone(t.Context(), ids, step.at, false)
				}
				require.NoError(err)
			}

			items, err := d.ListNotifications(t.Context(), ListNotificationsOpts{State: tt.wantState})
			require.NoError(err)
			require.Len(items, 1)
			if tt.wantState == "active" {
				require.True(items[0].Unread)
				require.Empty(items[0].DoneReason)
			}
			queued, err := d.ListQueuedNotificationAcks(t.Context(), "github", "github.com", 10, at(59))
			require.NoError(err)
			require.Empty(queued)
		})
	}
}

func TestNotificationsRouteFilterFollowsRepositoryRename(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	_, err := d.ObserveRepository(t.Context(), RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{
		notificationFixture("thread-rename", "mention", now),
	}))

	_, err = d.ObserveRepository(t.Context(), RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "gadget",
	})
	require.NoError(err)

	renamed, err := d.ListNotifications(t.Context(), ListNotificationsOpts{
		RepoOwner: "acme", RepoName: "gadget",
	})
	require.NoError(err)
	require.Len(renamed, 1,
		"linked notification must be filterable by the current route")
	assert.Equal("thread-rename", renamed[0].PlatformNotificationID)

	stale, err := d.ListNotifications(t.Context(), ListNotificationsOpts{
		RepoName: "widget",
	})
	require.NoError(err)
	assert.Empty(stale,
		"linked notifications must not answer to historical routes")
}

func TestNotificationSummaryGroupsByCurrentRoute(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	_, err := d.ObserveRepository(t.Context(), RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{
		notificationFixture("thread-summary", "mention", now),
	}))
	_, err = d.ObserveRepository(t.Context(), RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "gadget",
	})
	require.NoError(err)

	summary, err := d.NotificationSummary(t.Context(), ListNotificationsOpts{})
	require.NoError(err)
	assert.Equal(1, summary.ByRepo["github.com/acme/gadget"],
		"summary must group linked rows by the current route")
	assert.NotContains(summary.ByRepo, "github.com/acme/widget")

	legacy := notificationFixture("thread-legacy", "mention", now)
	legacy.RepoName = "gadget"
	require.NoError(d.UpsertNotifications(t.Context(), []Notification{legacy}))
	_, err = d.rw.ExecContext(t.Context(), `UPDATE forge_notification_items SET repo_id = NULL, done_at = '2026-05-01T10:00:00Z' WHERE platform_notification_id = 'thread-legacy'`)
	require.NoError(err)
	opts := ListNotificationsOpts{
		Platform: " GitHub ", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "gadget",
		Repos: []NotificationRepoFilter{{Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "gadget"}},
	}
	summary, err = d.NotificationSummary(t.Context(), opts)
	require.NoError(err)
	assert.Equal(1, summary.TotalActive)
	assert.Equal(1, summary.Unread)
	assert.Equal(1, summary.Done)
	assert.Equal(map[string]int{"mention": 2}, summary.ByReason)
	assert.Equal(map[string]int{"github.com/acme/gadget": 2}, summary.ByRepo)
}

// TestListQueuedNotificationAcksFollowsRenamedRepositoryRoute pins the queued
// acknowledgement listing to the repository's current route: rows resolved to
// a stable repository must carry its live owner/name after a rename so
// propagation fences and routed mark-read calls do not fail against the
// cached historical route.
func TestListQueuedNotificationAcksFollowsRenamedRepositoryRoute(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	entry, err := d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	repoID := entry.Repository.ID
	number := 7
	require.NoError(d.UpsertNotifications(ctx, []Notification{{
		Platform: "github", PlatformHost: "github.com",
		PlatformNotificationID: "thread-1",
		RepoID:                 &repoID, RepoOwner: "acme", RepoName: "widget",
		SubjectType: "PullRequest", SubjectTitle: "Please review",
		WebURL:     "https://github.com/acme/widget/pull/7",
		ItemNumber: &number, ItemType: "pr", Reason: "mention",
		Unread: true, SourceUpdatedAt: now, SyncedAt: now,
	}}))
	items, err := d.ListNotifications(ctx, ListNotificationsOpts{State: "unread"})
	require.NoError(err)
	require.Len(items, 1)
	_, err = d.MarkNotificationsDone(ctx, []int64{items[0].ID}, now.Add(time.Minute), true)
	require.NoError(err)

	_, err = d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "renamed",
	})
	require.NoError(err)

	queued, err := d.ListQueuedNotificationAcks(
		ctx, "github", "github.com", 10, now.Add(3*time.Minute),
	)
	require.NoError(err)
	require.Len(queued, 1)
	assert.Equal("acme", queued[0].RepoOwner)
	assert.Equal("renamed", queued[0].RepoName)
}

func TestListQueuedNotificationAcksDoesNotLetUnroutableLinkedRowsConsumeLimit(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	stale, err := d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	staleNotification := notificationFixture("stale-thread", "mention", now)
	staleNotification.RepoID = &stale.Repository.ID
	require.NoError(d.UpsertNotifications(ctx, []Notification{staleNotification}))
	var staleNotificationID int64
	require.NoError(d.ReadDB().QueryRowContext(ctx, `
		SELECT id FROM forge_notification_items
		WHERE platform_notification_id = 'stale-thread'
	`).Scan(&staleNotificationID))
	_, err = d.MarkNotificationsDone(
		ctx, []int64{staleNotificationID}, now.Add(time.Minute), true,
	)
	require.NoError(err)

	// Reusing the route leaves the original repository and its queued
	// acknowledgement linked by stable ID, but without a current route.
	_, err = d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1002), Owner: "acme", Name: "widget",
	})
	require.NoError(err)

	current, err := d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1003), Owner: "acme", Name: "gadget",
	})
	require.NoError(err)
	currentNotification := notificationFixture(
		"current-thread", "mention", now.Add(3*time.Minute),
	)
	currentNotification.RepoID = &current.Repository.ID
	currentNotification.RepoName = "gadget"
	require.NoError(d.UpsertNotifications(ctx, []Notification{currentNotification}))
	var currentNotificationID int64
	require.NoError(d.ReadDB().QueryRowContext(ctx, `
		SELECT id FROM forge_notification_items
		WHERE platform_notification_id = 'current-thread'
	`).Scan(&currentNotificationID))
	_, err = d.MarkNotificationsDone(
		ctx, []int64{currentNotificationID}, now.Add(4*time.Minute), true,
	)
	require.NoError(err)

	queued, err := d.ListQueuedNotificationAcks(
		ctx, "github", "github.com", 1, now.Add(5*time.Minute),
	)
	require.NoError(err)
	require.Len(queued, 1)
	assert.Equal("current-thread", queued[0].PlatformNotificationID)

	var staleStillQueued int
	require.NoError(d.ReadDB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM forge_notification_items
		WHERE platform_notification_id = 'stale-thread'
		  AND source_ack_queued_at IS NOT NULL
		  AND source_ack_synced_at IS NULL
	`).Scan(&staleStillQueued))
	assert.Equal(1, staleStillQueued)
}

func TestDeferQueuedNotificationAcksUsesStableRepoIDAfterRename(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	entry, err := d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	repoID := entry.Repository.ID
	number := 7
	require.NoError(d.UpsertNotifications(ctx, []Notification{{
		Platform: "github", PlatformHost: "github.com",
		PlatformNotificationID: "linked-old-route",
		RepoID:                 &repoID, RepoOwner: "acme", RepoName: "widget",
		SubjectType: "PullRequest", SubjectTitle: "linked",
		ItemNumber: &number, ItemType: "pr", Reason: "mention",
		Unread: true, SourceUpdatedAt: now, SyncedAt: now,
	}}))

	_, err = d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "renamed",
	})
	require.NoError(err)
	require.NoError(d.UpsertNotifications(ctx, []Notification{{
		Platform: "github", PlatformHost: "github.com",
		PlatformNotificationID: "legacy-current-route",
		RepoOwner:              "acme", RepoName: "renamed",
		SubjectType: "PullRequest", SubjectTitle: "legacy current",
		ItemNumber: &number, ItemType: "pr", Reason: "mention",
		Unread: true, SourceUpdatedAt: now.Add(time.Minute), SyncedAt: now.Add(time.Minute),
	}}))
	_, err = d.WriteDB().ExecContext(ctx, `
		UPDATE forge_notification_items SET repo_id = NULL
		WHERE platform_notification_id = 'legacy-current-route'
	`)
	require.NoError(err)

	items, err := d.ListNotifications(ctx, ListNotificationsOpts{State: "all"})
	require.NoError(err)
	require.Len(items, 2)
	ids := make([]int64, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	_, err = d.QueueNotificationIDsRead(ctx, ids, now.Add(2*time.Minute))
	require.NoError(err)
	nextAttemptAt := now.Add(time.Hour)
	require.NoError(d.DeferQueuedNotificationAcksForRepos(
		ctx, "github", "github.com",
		[]NotificationRepoRef{{RepoID: repoID, Owner: "acme", Name: "renamed"}},
		nextAttemptAt, "rate_limited",
	))

	items, err = d.ListNotifications(ctx, ListNotificationsOpts{State: "all"})
	require.NoError(err)
	byThread := make(map[string]Notification, len(items))
	for _, item := range items {
		byThread[item.PlatformNotificationID] = item
	}
	for _, thread := range []string{"linked-old-route", "legacy-current-route"} {
		assert.Equal("rate_limited", byThread[thread].SourceAckError)
		if assert.NotNil(byThread[thread].SourceAckNextAttemptAt) {
			assert.Equal(nextAttemptAt, *byThread[thread].SourceAckNextAttemptAt)
		}
	}
}
