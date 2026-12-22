package server

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
)

func TestMCPListActivitySinceOffsetPreservesCommitAuthorAndActor(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, database, _ := setupTestServer(t)
	mrID := serverfake.SeedPR(t, database, "acme", "widgets", 1)
	cut := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, database.UpsertMREvents(t.Context(), []db.MREvent{{
		MergeRequestID: mrID, EventType: "commit", Summary: "1234567890abcdef1234567890abcdef12345678",
		Author: "integrator", MetadataJSON: `{"commit_author":"original-login"}`,
		CreatedAt: time.Now().UTC(), DedupeKey: "original-author",
	}, {
		MergeRequestID: mrID, EventType: "commit", Summary: "abcdef1234567890abcdef1234567890abcdef12", Author: "before",
		CreatedAt: cut.Add(-time.Hour), DedupeKey: "before",
	}}))
	//nolint:forbidigo // Exercise a negative offset through MCP.
	since := cut.In(time.FixedZone("-05:00", -5*60*60)).Format(time.RFC3339)
	result, err := connectForgeMCP(t, srv).CallTool(t.Context(), &mcp.CallToolParams{
		Name: "kenn_forge_list_activity", Arguments: map[string]any{"types": []string{"commit"}, "since": since},
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	payload, err := json.Marshal(result.StructuredContent)
	require.NoError(t, err)
	var output struct {
		Items []struct {
			Author       string `json:"author"`
			CommitAuthor string `json:"commit_author"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(payload, &output))
	require.Len(t, output.Items, 1)
	assert.Equal(t, "integrator", output.Items[0].Author)
	assert.Equal(t, "original-login", output.Items[0].CommitAuthor)
}

func TestMCPListActivityReportsItemStateBesideNotificationStatus(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, database := setupNotificationsEnabledTestServer(t)
	now := time.Now().UTC().Truncate(time.Second)
	serverfake.SeedPR(t, database, "acme", "widget", 1,
		serverfake.WithSeedPRLifecycle(db.MergeRequestStateMerged, &now, &now))
	serverfake.SeedPR(t, database, "acme", "widget", 2)
	serverfake.SeedIssue(t, database, "acme", "widget", 3, "closed")
	for _, n := range []struct {
		id, itemType string
		number       int
	}{
		{"merged-pull", "pr", 1},
		{"open-pull", "pr", 2},
		{"closed-issue", "issue", 3},
		{"unsynced-pull", "pr", 4},
	} {
		require.NoError(t, database.UpsertNotifications(t.Context(), []db.Notification{{
			Platform: "github", PlatformHost: "github.com", PlatformNotificationID: n.id,
			RepoOwner: "acme", RepoName: "widget", SubjectTitle: n.id,
			ItemNumber: &n.number, ItemType: n.itemType, ItemAuthor: "carol",
			Reason: "mention", Unread: true, SourceUpdatedAt: now, SyncedAt: now,
		}}))
	}

	client := connectForgeMCP(t, srv)
	type rowState struct{ activity, item, notification string }
	states := func() map[int][]rowState {
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "kenn_forge_list_activity", Arguments: map[string]any{"types": []string{"new_pr", "new_issue", "notification"}},
		})
		require.NoError(t, err)
		require.False(t, result.IsError)
		payload, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		var output struct {
			Items []struct {
				ActivityType string `json:"activity_type"`
				Item         struct {
					Number int    `json:"number"`
					State  string `json:"state"`
				} `json:"item"`
				NotificationStatus *string `json:"notification_status"`
			} `json:"items"`
		}
		require.NoError(t, json.Unmarshal(payload, &output))
		got := map[int][]rowState{}
		for _, row := range output.Items {
			status := "absent"
			if row.NotificationStatus != nil {
				status = *row.NotificationStatus
			}
			got[row.Item.Number] = append(got[row.Item.Number], rowState{row.ActivityType, row.Item.State, status})
		}
		return got
	}
	want := func(status string) map[int][]rowState {
		return map[int][]rowState{
			1: {{"new_pr", "merged", "absent"}, {"notification", "merged", status}},
			2: {{"new_pr", "open", "absent"}, {"notification", "open", status}},
			3: {{"new_issue", "closed", "absent"}, {"notification", "closed", status}},
			// An item that Forge has not synced has no known state.
			4: {{"notification", "", status}},
		}
	}
	unread := states()
	require.Len(t, unread, 4)
	for number, rows := range want("unread") {
		assert.ElementsMatch(t, rows, unread[number], "unread, item %d", number)
	}

	notifications, err := database.ListNotifications(t.Context(), db.ListNotificationsOpts{State: "unread"})
	require.NoError(t, err)
	var ids []int64
	for _, n := range notifications {
		ids = append(ids, n.ID)
	}
	read, err := database.QueueNotificationIDsRead(t.Context(), ids, now)
	require.NoError(t, err)
	require.Len(t, read, 4)
	afterRead := states()
	require.Len(t, afterRead, 4)
	for number, rows := range want("read") {
		assert.ElementsMatch(t, rows, afterRead[number], "read, item %d", number)
	}
}
