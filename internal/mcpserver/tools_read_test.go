package mcpserver

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"uuid"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/platform"
)

func TestRepoFilterInputNormalize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		filter  repoFilterInput
		want    RepositoryIdentity
		wantErr string
	}{
		{
			name: "github default host",
			filter: repoFilterInput{
				Provider: "GH", PlatformRepoID: 1001,
				Owner: "acme", Name: "widget",
			},
			want: testRepository(),
		},
		{
			name: "nested path",
			filter: repoFilterInput{
				Provider: "gitlab", PlatformHost: "git.example.test",
				PlatformRepoID: 42,
				RepoPath:       "group/subgroup/project",
			},
			want: RepositoryIdentity{
				Provider: "gitlab", PlatformHost: "git.example.test",
				Key:      platform.RepositoryIDKey(42),
				RepoPath: "group/subgroup/project", Owner: "group/subgroup", Name: "project",
			},
		},
		{name: "missing provider", filter: repoFilterInput{PlatformRepoID: 1001, Owner: "acme", Name: "widget"}, wantErr: "provider"},
		{
			name:   "missing stable id leaves the key for route resolution",
			filter: repoFilterInput{Provider: "github", Owner: "acme", Name: "widget"},
			want: RepositoryIdentity{
				Provider: "github", PlatformHost: "github.com",
				RepoPath: "acme/widget", Owner: "acme", Name: "widget",
			},
		},
		{
			name:    "bitbucket integer id needs the data center host",
			filter:  repoFilterInput{Provider: "bitbucket", PlatformRepoID: 7, Owner: "acme", Name: "widget"},
			wantErr: "repo.platform_host is required for Bitbucket Data Center",
		},
		{
			name: "bitbucket cloud uuid defaults to bitbucket.org",
			filter: repoFilterInput{
				Provider: "bitbucket", BitbucketRepositoryUUID: "5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f",
				Owner: "acme", Name: "cloud",
			},
			want: RepositoryIdentity{
				Provider: "bitbucket", PlatformHost: "bitbucket.org",
				Key:      platform.RepositoryUUIDKey(uuid.MustParse("5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f")),
				RepoPath: "acme/cloud", Owner: "acme", Name: "cloud",
			},
		},
		{
			name:    "uuid outside bitbucket cloud",
			filter:  repoFilterInput{Provider: "github", BitbucketRepositoryUUID: "5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f", Owner: "acme", Name: "widget"},
			wantErr: "applies only to Bitbucket Cloud",
		},
		{
			name:    "repo path conflicts with name",
			filter:  repoFilterInput{Provider: "github", RepoPath: "acme/widget", Owner: "acme", Name: "other"},
			wantErr: "repo.repo_path conflicts",
		},
		{name: "negative stable id", filter: repoFilterInput{Provider: "github", PlatformRepoID: -1, Owner: "acme", Name: "widget"}, wantErr: "platform_repo_id"},
		{name: "missing name", filter: repoFilterInput{Provider: "github", PlatformRepoID: 1001, Owner: "acme"}, wantErr: "name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.filter.normalize("repo.")
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRepositoryFilterWithoutProvider(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	github := testRepository()
	gitlab := RepositoryIdentity{
		Provider: "gitlab", PlatformHost: "git.example.test", Key: platform.RepositoryIDKey(2001),
		Owner: "Acme", Name: "Widget", RepoPath: "Acme/Widget",
	}
	backend := &fakeBackend{listRepositoriesFn: func(_ context.Context, opts RepositoryListOptions) ([]RepositorySummary, error) {
		assert.False(opts.IncludeSummaries)
		return []RepositorySummary{{Repository: github}, {Repository: gitlab}}, nil
	}}
	s := newMCPTestServer(t, backend)
	filter := repoFilterInput{RepoPath: "acme/widget"}
	_, err := s.repositoryFilter(t.Context(), filter, "repo.")
	var failure *Error
	require.ErrorAs(t, err, &failure)
	assert.Equal("invalid_request", failure.Kind)
	assert.ElementsMatch([]RepositoryIdentity{github, gitlab}, failure.Details["candidates"])

	filter.PlatformHost = "GIT.EXAMPLE.TEST"
	got, err := s.repositoryFilter(t.Context(), filter, "repo.")
	require.NoError(t, err)
	assert.Equal(gitlab, got)

	filter.PlatformHost = "other.example.test"
	_, err = s.repositoryFilter(t.Context(), filter, "repo.")
	require.ErrorAs(t, err, &failure)
	assert.Equal("repoNotFound", failure.Code)
}

func TestListReposUsesBackendSummaries(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	backend := &fakeBackend{listRepositoriesFn: func(_ context.Context, opts RepositoryListOptions) ([]RepositorySummary, error) {
		assert.True(opts.IncludeSummaries)
		return []RepositorySummary{
			{Repository: testRepository(), OpenPRCount: 3, OpenIssueCount: 2, LastSyncCompletedAt: "2026-07-01T10:00:00Z"},
			{Repository: RepositoryIdentity{Provider: "gitlab", Key: platform.RepositoryIDKey(2001), PlatformHost: "git.example.test", RepoPath: "group/project", Owner: "group", Name: "project"}},
		}, nil
	}}
	s := newMCPTestServer(t, backend)

	out, err := s.listRepos(t.Context(), listReposInput{Limit: 1})

	require.NoError(err)
	require.Len(out.Repos, 1)
	assert.Equal(int64(1001), out.Repos[0].PlatformRepoID)
	assert.Equal("acme/widget", out.Repos[0].RepoPath)
	assert.Equal(3, out.Repos[0].OpenPRCount)
	assert.Equal(2, out.Repos[0].OpenIssueCount)
}

func TestSearchItemsForwardsTypedQueriesAndOrdersResults(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	var pullQuery, issueQuery ItemListQuery
	backend := &fakeBackend{
		listPullsFn: func(_ context.Context, query ItemListQuery) ([]Pull, error) {
			pullQuery = query
			return []Pull{{
				Number: 42, Title: "Retry budget", State: "open", Author: "alice",
				URL:            "https://example.test/pulls/42",
				Workspace:      &WorkspaceRef{ID: "ws-pr", Status: "ready", AgentState: new("working")},
				LastActivityAt: time.Date(2026, 7, 1, 14, 0, 0, 0, time.UTC),
				Repository:     testRepository(), Body: "must not be returned",
			}}, nil
		},
		listIssuesFn: func(_ context.Context, query ItemListQuery) ([]Issue, error) {
			issueQuery = query
			return []Issue{{
				Number: 7, Title: "Retry docs", State: "open", Author: "bob",
				URL:            "https://example.test/issues/7",
				Workspace:      &WorkspaceRef{ID: "ws-issue", Status: "ready"},
				LastActivityAt: time.Date(2026, 7, 1, 15, 0, 0, 0, time.UTC),
				Repository:     testRepository(), Body: "must not be returned",
			}}, nil
		},
	}
	s := newMCPTestServer(t, backend)

	out, err := s.searchItems(t.Context(), searchItemsInput{
		Query: "retry", Repo: repoFilterInput{Provider: "github", PlatformRepoID: 1001, Owner: "acme", Name: "widget"},
	})

	require.NoError(err)
	assert.Equal(ItemListQuery{
		Repository: testRepository(), State: "open", Text: "retry", Limit: 26,
	}, pullQuery)
	assert.Equal(pullQuery, issueQuery)
	require.Len(out.Results, 2)
	assert.Equal("issue", out.Results[0].Item.Type)
	raw, err := json.Marshal(out)
	require.NoError(err)
	assert.NotContains(string(raw), "must not be returned")
	var results struct {
		Results []struct {
			Workspace json.RawMessage `json:"workspace"`
		} `json:"results"`
	}
	require.NoError(json.Unmarshal(raw, &results))
	require.Len(results.Results, 2)
	assert.JSONEq(`{"ID":"ws-issue","Status":"ready"}`, string(results.Results[0].Workspace))
	assert.JSONEq(`{"ID":"ws-pr","Status":"ready","agent_state":"working"}`, string(results.Results[1].Workspace))
}

func TestSearchItemsKeepsBackendOrderWithinEachType(t *testing.T) {
	t.Parallel()
	at := func(hour int) time.Time { return time.Date(2026, 7, 1, hour, 0, 0, 0, time.UTC) }
	// A hub orders rows by its own workspace activity and does not send that
	// activity to a spoke, so pull request 1 leads without a visible reason.
	backend := &fakeBackend{
		listPullsFn: func(_ context.Context, query ItemListQuery) ([]Pull, error) {
			rows := []Pull{
				{Number: 1, Repository: testRepository(), LastActivityAt: at(12)},
				{Number: 2, Repository: testRepository(), LastActivityAt: at(14)},
				{Number: 3, Repository: testRepository(), LastActivityAt: at(10)},
			}
			return rows[:min(query.Limit, len(rows))], nil
		},
		listIssuesFn: func(_ context.Context, query ItemListQuery) ([]Issue, error) {
			rows := []Issue{
				{Number: 4, Repository: testRepository(), LastActivityAt: at(13)},
				{Number: 5, Repository: testRepository(), LastActivityAt: at(11)},
			}
			return rows[:min(query.Limit, len(rows))], nil
		},
	}
	s := newMCPTestServer(t, backend)
	want := []int{4, 1, 2, 5, 3}

	for limit := 1; limit <= len(want); limit++ {
		out, err := s.searchItems(t.Context(), searchItemsInput{Query: "retry", Limit: limit})

		require.NoError(t, err)
		numbers := make([]int, len(out.Results))
		for i, result := range out.Results {
			numbers[i] = result.Item.Number
		}
		assert.Equal(t, want[:limit], numbers, "limit %d", limit)
	}
}

func TestSearchItemsSemanticMergesPullsAndIssuesByScore(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	var queries []ItemListQuery
	backend := &fakeBackend{
		listPullsFn: func(_ context.Context, query ItemListQuery) ([]Pull, error) {
			queries = append(queries, query)
			return []Pull{
				{
					Number: 1, State: "open", Repository: testRepository(), SearchScore: new(float32(0.8)),
					LastActivityAt: time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC),
				},
				{
					Number: 2, State: "open", Repository: testRepository(), SearchScore: new(float32(0.2)),
					LastActivityAt: time.Date(2026, 7, 3, 10, 0, 0, 0, time.UTC),
				},
			}, nil
		},
		listIssuesFn: func(_ context.Context, query ItemListQuery) ([]Issue, error) {
			queries = append(queries, query)
			return []Issue{{
				Number: 3, State: "open", Repository: testRepository(), SearchScore: new(float32(0.5)),
				LastActivityAt: time.Date(2026, 7, 2, 10, 0, 0, 0, time.UTC),
			}}, nil
		},
	}
	s := newMCPTestServer(t, backend)

	out, err := s.searchItems(t.Context(), searchItemsInput{Query: "flaky ci", Semantic: true})

	require.NoError(err)
	require.Len(queries, 2)
	for _, query := range queries {
		assert.True(query.Semantic, "the backend ranks by meaning")
	}
	numbers := make([]int, len(out.Results))
	for i, result := range out.Results {
		numbers[i] = result.Item.Number
		require.NotNil(result.Score)
	}
	assert.Equal([]int{1, 3, 2}, numbers, "semantic results order by score, not recent activity")
}

func TestSearchItemsAsksForTheExactPullStateInOneRequest(t *testing.T) {
	t.Parallel()
	for state, listState := range map[string]string{"merged": "merged", "closed": "closed_unmerged"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			var queries []ItemListQuery
			backend := &fakeBackend{listPullsFn: func(_ context.Context, query ItemListQuery) ([]Pull, error) {
				queries = append(queries, query)
				return []Pull{
					{Number: 3, State: state, Repository: testRepository()},
					{Number: 4, State: state, Repository: testRepository()},
				}, nil
			}}
			s := newMCPTestServer(t, backend)

			out, err := s.searchItems(t.Context(), searchItemsInput{
				Query: "flaky ci", State: state, ItemTypes: []string{"pr"}, Limit: 1, Semantic: true,
			})

			require.NoError(err)
			require.Len(queries, 1, "the provider owner filters by state before it ranks")
			assert.Equal(listState, queries[0].State)
			assert.Equal(2, queries[0].Limit)
			require.Len(out.Results, 1)
			assert.Equal(3, out.Results[0].Item.Number)
			assert.True(out.Capped)
		})
	}
}

func TestListActivityForwardsTypedFiltersAndAppliesOutputLimit(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	var got ActivityQuery
	backend := &fakeBackend{listActivityFn: func(_ context.Context, query ActivityQuery) (ActivityPage, error) {
		got = query
		return ActivityPage{Items: []ActivityItem{
			{
				ID: "a1", Cursor: "c1", ActivityType: "comment", Repository: testRepository(),
				ItemType: "pr", ItemNumber: 42, ItemTitle: "Retry budget",
				ItemURL: "https://example.test/pulls/42", ItemState: "open",
				Author: "bob", ItemAuthor: "alice", CreatedAt: "2026-07-01T15:00:00Z",
				BodyPreview: "please retry",
			},
			{ID: "a2", ActivityType: "commit", Repository: testRepository()},
		}}, nil
	}}
	s := newMCPTestServer(t, backend)

	out, err := s.listActivity(t.Context(), listActivityInput{
		Since: "2026-07-01T00:00:00Z",
		Repo:  repoFilterInput{Provider: "github", PlatformRepoID: 1001, Owner: "acme", Name: "widget"},
		Types: []string{"comment", "commit"}, Search: "retry", Limit: 1, After: "cursor-1",
	})

	require.NoError(err)
	assert.Equal(ActivityQuery{
		Since: "2026-07-01T00:00:00Z", Repository: testRepository(),
		ActivityTypes: []string{"comment", "commit"}, Search: "retry", After: "cursor-1",
	}, got)
	require.Len(out.Items, 1)
	assert.True(out.Capped)
	assert.Equal("please retry", out.Items[0].BodyPreview)
}

func TestListReposEncodesBitbucketCloudUUIDBesideIntegerIDs(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	backend := &fakeBackend{listRepositoriesFn: func(context.Context, RepositoryListOptions) ([]RepositorySummary, error) {
		return []RepositorySummary{
			{Repository: testRepository(), OpenPRCount: 3},
			{Repository: RepositoryIdentity{
				Provider: "bitbucket", PlatformHost: "bitbucket.org",
				Key:      platform.RepositoryUUIDKey(uuid.MustParse("5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f")),
				RepoPath: "acme/cloud", Owner: "acme", Name: "cloud",
			}},
		}, nil
	}}
	client := connectMCPTestSession(t, newMCPTestServer(t, backend))

	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_list_repos"})

	require.NoError(err)
	require.False(result.IsError, "%v", result.Content)
	encoded, err := json.Marshal(result.StructuredContent)
	require.NoError(err)
	var out struct {
		Repos []json.RawMessage `json:"repos"`
	}
	require.NoError(json.Unmarshal(encoded, &out))
	require.Len(out.Repos, 2)
	assert.JSONEq(t, `{
		"provider": "github", "platform_host": "github.com", "platform_repo_id": 1001,
		"owner": "acme", "name": "widget", "repo_path": "acme/widget",
		"open_pr_count": 3, "open_issue_count": 0
	}`, string(out.Repos[0]))
	assert.JSONEq(t, `{
		"provider": "bitbucket", "platform_host": "bitbucket.org", "platform_repo_id": 0,
		"bitbucket_repository_uuid": "5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f",
		"owner": "acme", "name": "cloud", "repo_path": "acme/cloud",
		"open_pr_count": 0, "open_issue_count": 0
	}`, string(out.Repos[1]))
}

func TestItemIdentityJSONKeepsIntegerEncodingAndAddsBitbucketUUID(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	integer := testItemIdentity("pr", 42)
	cloud := integer
	cloud.RepoKey = platform.RepositoryUUIDKey(uuid.MustParse("5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f"))

	integerJSON, err := json.Marshal(integer)
	require.NoError(err)
	cloudJSON, err := json.Marshal(cloud)
	require.NoError(err)

	assert.JSONEq(t, `{"type":"pr","provider":"github","platform_host":"github.com",`+
		`"platform_repo_id":1001,"owner":"acme","name":"widget","number":42}`, string(integerJSON))
	assert.JSONEq(t, `{"type":"pr","provider":"github","platform_host":"github.com",`+
		`"platform_repo_id":0,"bitbucket_repository_uuid":"5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f",`+
		`"owner":"acme","name":"widget","number":42}`, string(cloudJSON))
	var decoded ItemIdentity
	require.NoError(json.Unmarshal(cloudJSON, &decoded))
	assert.Equal(t, cloud, decoded)
}

func TestSearchItemsFallsBackForMissingModelOrOff(t *testing.T) {
	problem := &Error{Details: map[string]any{"reason": "semanticSearchUnavailable"}, Message: "Ollama is unavailable."}
	backend := &fakeBackend{
		listPullsFn: func(_ context.Context, q ItemListQuery) ([]Pull, error) {
			if q.Semantic {
				return nil, nil
			}
			assert.Equal(t, "cache", q.Text)
			return []Pull{{Number: 1, Repository: testRepository()}}, nil
		},
		listIssuesFn: func(_ context.Context, q ItemListQuery) ([]Issue, error) {
			if q.Semantic {
				return nil, problem
			}
			return nil, nil
		},
	}
	s := newMCPTestServer(t, backend)
	input := searchItemsInput{Query: "cache", Semantic: true}
	out, err := s.searchItems(t.Context(), input)
	require.NoError(t, err)
	require.Len(t, out.Results, 1)
	assert.Equal(t, []resultHint{{Code: "keyword_results", Message: problem.Message}}, out.Hints)
	problem.Details["reason"] = "semanticSearchOff"
	problem.Message = "Search by meaning is off."
	out, err = s.searchItems(t.Context(), input)
	require.NoError(t, err)
	require.Len(t, out.Results, 1)
	assert.Equal(t, []resultHint{{Code: "keyword_results", Message: problem.Message}}, out.Hints)
	problem.Details["reason"] = "other"
	_, err = s.searchItems(t.Context(), input)
	require.ErrorIs(t, err, problem)
}
