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
