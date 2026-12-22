package server

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/issueapi"
	"go.kenn.io/forge/internal/server/pullapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
)

func TestMCPSearchKeepsListOrderAtEveryLimit(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	const pr, issue = db.WorkspaceItemTypePullRequest, db.WorkspaceItemTypeIssue
	type item struct {
		kind        string
		number      int
		activity    time.Duration
		workspaceAt time.Duration // zero means no workspace
	}
	tests := []struct {
		name             string
		items            []item // in insertion order
		workspaceRecency bool
		want             []string
	}{
		{
			name: "tied activity",
			items: []item{
				{kind: pr, number: 1}, {kind: pr, number: 2}, {kind: pr, number: 3}, {kind: pr, number: 4},
			},
			want: []string{"pr 4", "pr 3", "pr 2", "pr 1"},
		},
		{
			name: "activity within one second",
			items: []item{
				{kind: pr, number: 3, activity: 500 * time.Millisecond},
				{kind: issue, number: 2, activity: 300 * time.Millisecond},
				{kind: pr, number: 1, activity: 100 * time.Millisecond},
			},
			want: []string{"pr 3", "issue 2", "pr 1"},
		},
		{
			name: "workspace recency on",
			items: []item{
				{kind: pr, number: 1, activity: 1 * time.Hour, workspaceAt: 5*time.Hour + 500*time.Millisecond},
				{kind: issue, number: 2, activity: 5*time.Hour + 100*time.Millisecond},
				{kind: pr, number: 3, activity: 2 * time.Hour, workspaceAt: 4 * time.Hour},
				{kind: issue, number: 4, activity: 1 * time.Hour, workspaceAt: 3*time.Hour + 30*time.Minute},
				{kind: pr, number: 5, activity: 3 * time.Hour, workspaceAt: 1 * time.Hour},
			},
			workspaceRecency: true,
			want:             []string{"pr 1", "issue 2", "pr 3", "issue 4", "pr 5"},
		},
		{
			name: "workspace recency off",
			items: []item{
				{kind: pr, number: 1, activity: 1 * time.Hour, workspaceAt: 5 * time.Hour},
				{kind: issue, number: 2, activity: 2 * time.Hour, workspaceAt: 4 * time.Hour},
				{kind: pr, number: 3, activity: 3 * time.Hour},
			},
			want: []string{"pr 3", "issue 2", "pr 1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			database := dbtest.Open(t)
			base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
			identity := serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widgets")
			repoID, err := reposeed.Seed(t.Context(), database, identity)
			require.NoError(t, err)
			subjects := map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{}
			for _, it := range tt.items {
				at := base.Add(it.activity)
				if it.kind == pr {
					_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
						RepoID: repoID, PlatformID: int64(it.number), Number: it.number,
						Title: "Retry export", State: db.MergeRequestStateOpen,
						CreatedAt: base, UpdatedAt: at, LastActivityAt: at,
					})
				} else {
					_, err = database.UpsertIssue(t.Context(), &db.Issue{
						RepoID: repoID, PlatformID: int64(it.number), Number: it.number,
						Title: "Retry export", State: "open",
						CreatedAt: base, UpdatedAt: at, LastActivityAt: at,
					})
				}
				require.NoError(t, err)
				if it.workspaceAt == 0 {
					continue
				}
				key := db.WorkspaceSubjectKey{RepoID: repoID, ItemType: it.kind, ItemNumber: it.number}
				subjects[key] = workspaceapi.SubjectActivity{
					Subject: db.WorkspaceSubjectMetadata{
						Key: key, Platform: "github", PlatformHost: "github.com", RepoKey: identity.Key,
					},
					Workspace:  workspaceapi.WorkspaceRef{ID: fmt.Sprintf("ws-%d", it.number), Status: "ready"},
					ActivityAt: new(base.Add(it.workspaceAt)),
				}
			}
			snapshot := func(context.Context) (workspaceapi.WorkspaceSubjectSnapshot, error) {
				return workspaceapi.WorkspaceSubjectSnapshot{Subjects: subjects}, nil
			}
			resolver := httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database})
			session := connectIdentitySession(t, &Server{
				pullAPI: pullapi.New(pullapi.Deps{
					DB: database, Resolver: resolver, WorkspaceSubjects: snapshot,
					Config: pullapi.ConfigSnapshot{UseWorkspaceActivityForRecency: tt.workspaceRecency},
				}),
				issueAPI: issueapi.New(issueapi.Deps{
					DB: database, Resolver: resolver, WorkspaceSubjects: snapshot,
					Config: issueapi.ConfigSnapshot{UseWorkspaceActivityForRecency: tt.workspaceRecency},
				}),
			})

			for limit := 1; limit <= len(tt.want); limit++ {
				result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
					Name: "kenn_forge_search_items", Arguments: map[string]any{"query": "retry", "limit": limit},
				})
				require.NoError(t, err)
				require.False(t, result.IsError, "%v", result.Content)
				encoded, err := json.Marshal(result.StructuredContent)
				require.NoError(t, err)
				var out struct {
					Results []struct {
						Item struct {
							Type   string `json:"type"`
							Number int    `json:"number"`
						} `json:"item"`
					} `json:"results"`
				}
				require.NoError(t, json.Unmarshal(encoded, &out))
				got := make([]string, 0, len(out.Results))
				for _, row := range out.Results {
					got = append(got, fmt.Sprintf("%s %d", row.Item.Type, row.Item.Number))
				}
				assert.Equal(t, tt.want[:limit], got, "limit %d", limit)
			}
		})
	}
}
