package mcpserver

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"uuid"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/kata"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/worklist"
)

func TestPutWorklistForwardsTypedInputWithACPWorkspaceOverHTTP(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var got []WorklistPut
	s := newMCPTestServer(t, &fakeBackend{putWorklistFn: func(_ context.Context, put WorklistPut) (WorklistPutResult, error) {
		got = append(got, put)
		return WorklistPutResult{WorklistID: 12, ItemCount: len(put.Items), Created: false}, nil
	}})
	handler := s.HTTPHandler()
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Kenn-Forge-Workspace-ID", "ws-chat")
		handler.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: endpoint.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	require.NoError(err)
	defer session.Close()

	response, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_put_worklist", Arguments: map[string]any{
		"worklist_id": 12, "title": "  Merge today  ", "recipe": "open PRs with green CI", "created_by": "triage-agent",
		"items": []map[string]any{
			{
				"item":  itemRefInput{Type: "pr", Provider: "github", PlatformHost: "github.com", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 42},
				"score": 9, "section": "Ready", "note": "small fix", "caveat": "check docs",
				"caveat_level": "warning",
			},
			{"item": itemRefInput{Type: "issue", Provider: "github", PlatformHost: "github.com", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 7}},
		},
	}})

	require.NoError(err)
	require.False(response.IsError)
	require.Len(got, 1)
	assert.Equal(WorklistPut{
		WorklistID: 12, Title: "Merge today", Recipe: "open PRs with green CI",
		CreatedBy: "triage-agent", WorkspaceID: "ws-chat",
		Items: []WorklistPutItem{
			{Item: testItemIdentity("pr", 42), Score: new(9), Section: "Ready", Note: "small fix", Caveat: "check docs", CaveatLevel: worklist.CaveatWarning},
			{Item: testItemIdentity("issue", 7)},
		},
	}, got[0])
	var result WorklistPutResult
	require.NoError(json.Unmarshal([]byte(response.Content[0].(*mcp.TextContent).Text), &result))
	assert.Equal(WorklistPutResult{WorklistID: 12, ItemCount: 2}, result)
}

func TestPutWorklistRejectsInvalidInputWithFieldDetails(t *testing.T) {
	calls := 0
	s := newMCPTestServer(t, &fakeBackend{putWorklistFn: func(context.Context, WorklistPut) (WorklistPutResult, error) {
		calls++
		return WorklistPutResult{}, nil
	}})
	pull := func(number int) worklist.Item {
		return worklist.Item{Item: worklist.ItemRef{
			Type: "pr", Provider: "github", PlatformHost: "github.com", PlatformRepoID: 1001,
			Owner: "acme", Name: "widget", Number: number,
		}}
	}
	valid := func(mutate func(*putWorklistInput)) putWorklistInput {
		in := putWorklistInput{Title: "List", Recipe: "criteria", Items: []worklist.Item{pull(1)}}
		mutate(&in)
		return in
	}
	tooMany := make([]worklist.Item, 0, 201)
	for number := 1; number <= 201; number++ {
		tooMany = append(tooMany, pull(number))
	}
	tests := []struct {
		name      string
		in        putWorklistInput
		wantField string
	}{
		{"blank title", valid(func(in *putWorklistInput) { in.Title = "   " }), "title"},
		{"long title", valid(func(in *putWorklistInput) { in.Title = strings.Repeat("t", 201) }), "title"},
		{"long recipe", valid(func(in *putWorklistInput) { in.Recipe = strings.Repeat("r", 10001) }), "recipe"},
		{"no items", valid(func(in *putWorklistInput) { in.Items = nil }), "items"},
		{"too many items", valid(func(in *putWorklistInput) { in.Items = tooMany }), "items"},
		{"score below range", valid(func(in *putWorklistInput) { in.Items[0].Score = new(0) }), "items[0].score"},
		{"score above range", valid(func(in *putWorklistInput) { in.Items[0].Score = new(11) }), "items[0].score"},
		{"long section", valid(func(in *putWorklistInput) { in.Items[0].Section = strings.Repeat("s", 81) }), "items[0].section"},
		{"long note", valid(func(in *putWorklistInput) { in.Items[0].Note = strings.Repeat("n", 4001) }), "items[0].note"},
		{"long caveat", valid(func(in *putWorklistInput) { in.Items[0].Caveat = strings.Repeat("c", 4001) }), "items[0].caveat"},
		{"unknown caveat level", valid(func(in *putWorklistInput) { in.Items[0].CaveatLevel = "urgent" }), "items[0].caveat_level"},
		{"kata item", valid(func(in *putWorklistInput) { in.Items[0].Item.Type = "kata" }), "items[0].item.type"},
		{"missing owner", valid(func(in *putWorklistInput) { in.Items[0].Item.Owner = "" }), "items[0].item.owner"},
		{
			"bitbucket data center item without its host",
			valid(func(in *putWorklistInput) {
				in.Items[0].Item.Provider = "bitbucket"
				in.Items[0].Item.PlatformHost = ""
			}),
			"items[0].item.platform_host",
		},
		{
			"duplicate item with default host omitted",
			valid(func(in *putWorklistInput) {
				duplicate := pull(1)
				duplicate.Item.PlatformHost = ""
				in.Items = append(in.Items, pull(2), duplicate)
			}),
			"items[2].item",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := s.putWorklist(t.Context(), tt.in)

			var backendErr *Error
			require.ErrorAs(t, err, &backendErr)
			assert.Equal(t, "invalid_request", backendErr.Kind)
			assert.Equal(t, ErrorCodeValidation, backendErr.Code)
			assert.Equal(t, tt.wantField, backendErr.Details["field"])
		})
	}
	assert.Zero(t, calls, "invalid puts never reach the provider owner")

	_, err := s.putWorklist(t.Context(), valid(func(in *putWorklistInput) {
		in.Title = strings.Repeat("t", 200)
		in.Items[0].Score = new(10)
		in.Items[0].Section = strings.Repeat("s", 80)
	}))
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
}

func TestGetWorklistReturnsKeyedItemIdentityThroughClientSession(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var gotID int64
	s := newMCPTestServer(t, &fakeBackend{getWorklistFn: func(_ context.Context, id int64) (Worklist, error) {
		gotID = id
		return Worklist{
			ID: id, Title: "Merge today", Recipe: "green CI", CreatedAt: "2026-03-04T05:06:07Z", UpdatedAt: "2026-03-04T05:06:07Z",
			Items: []WorklistItem{{
				Item: testItemIdentity("pr", 42), Title: "Fix widget", Freshness: "changed",
				Snapshot:  WorklistItemState{State: "open", HeadSHA: "aaa"},
				Live:      &WorklistItemState{State: "open", HeadSHA: "bbb"},
				Changes:   WorklistChanges{NewCommits: true},
				HandledAt: new("2026-03-05T00:00:00Z"),
			}, {
				Item: testItemIdentity("issue", 7), Title: "Crash on start", Freshness: "fresh",
				Snapshot: WorklistItemState{State: "open"}, Live: &WorklistItemState{State: "open"},
			}},
		}, nil
	}})

	result, err := connectMCPTestSession(t, s).CallTool(t.Context(), &mcp.CallToolParams{
		Name: "kenn_forge_get_worklist", Arguments: map[string]any{"worklist_id": 5},
	})

	require.NoError(err)
	require.False(result.IsError)
	assert.Equal(int64(5), gotID)
	raw, err := json.Marshal(result.StructuredContent)
	require.NoError(err)
	var decoded struct {
		Items []struct {
			Item struct {
				Type           string `json:"type"`
				PlatformRepoID int64  `json:"platform_repo_id"`
			} `json:"item"`
			Freshness string         `json:"freshness"`
			Changes   map[string]any `json:"changes"`
			HandledAt any            `json:"handled_at"`
		} `json:"items"`
	}
	require.NoError(json.Unmarshal(raw, &decoded))
	require.Len(decoded.Items, 2)
	assert.Equal("2026-03-05T00:00:00Z", decoded.Items[0].HandledAt)
	assert.Nil(decoded.Items[1].HandledAt, "an unhandled item reports null")
	assert.Contains(string(raw), `"handled_at":null`)
	assert.Equal(int64(1001), decoded.Items[0].Item.PlatformRepoID)
	assert.Equal("pr", decoded.Items[0].Item.Type)
	assert.Equal("changed", decoded.Items[0].Freshness)
	assert.Equal(map[string]any{"new_commits": true, "new_comments": float64(0)}, decoded.Items[0].Changes)
}

func TestListAndDismissWorklistsForwardToBackend(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var includeDismissed []bool
	var dismissed []int64
	s := newMCPTestServer(t, &fakeBackend{
		listWorklistsFn: func(_ context.Context, include bool) ([]WorklistSummary, error) {
			includeDismissed = append(includeDismissed, include)
			return nil, nil
		},
		dismissWorklistFn: func(_ context.Context, id int64) (WorklistDismissal, error) {
			dismissed = append(dismissed, id)
			return WorklistDismissal{WorklistID: id, DismissedAt: "2026-03-04T05:06:07Z"}, nil
		},
	})
	session := connectMCPTestSession(t, s)

	listed, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "kenn_forge_list_worklists", Arguments: map[string]any{"include_dismissed": true},
	})
	require.NoError(err)
	require.False(listed.IsError)
	raw, err := json.Marshal(listed.StructuredContent)
	require.NoError(err)
	assert.JSONEq(`{"worklists":[]}`, string(raw))

	out, err := s.dismissWorklist(t.Context(), worklistIDInput{WorklistID: 3})
	require.NoError(err)
	assert.Equal("2026-03-04T05:06:07Z", out.DismissedAt)
	_, err = s.dismissWorklist(t.Context(), worklistIDInput{})
	var backendErr *Error
	require.ErrorAs(err, &backendErr)
	assert.Equal("worklist_id", backendErr.Details["field"])

	assert.Equal([]bool{true}, includeDismissed)
	assert.Equal([]int64{3}, dismissed)
}

func TestClearWorklistMarksForwardsToBackend(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var cleared []int64
	s := newMCPTestServer(t, &fakeBackend{
		clearWorklistMarksFn: func(_ context.Context, id int64) (WorklistMarksCleared, error) {
			cleared = append(cleared, id)
			return WorklistMarksCleared{WorklistID: id, Cleared: 3}, nil
		},
	})
	session := connectMCPTestSession(t, s)

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "kenn_forge_clear_worklist_marks", Arguments: map[string]any{"worklist_id": 4},
	})

	require.NoError(err)
	require.False(result.IsError)
	assert.JSONEq(`{"worklist_id":4,"cleared":3}`, result.Content[0].(*mcp.TextContent).Text)
	rejected, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "kenn_forge_clear_worklist_marks", Arguments: map[string]any{"worklist_id": 0},
	})
	require.NoError(err)
	assert.True(rejected.IsError)
	assert.Equal([]int64{4}, cleared, "an invalid id never reaches the backend")
}

func TestImportWorklistAcceptsEveryLinkFormAndRejectsOtherLinks(t *testing.T) {
	var fragments []string
	s := newMCPTestServer(t, &fakeBackend{importWorklistFn: func(_ context.Context, fragment string) (WorklistImportResult, error) {
		fragments = append(fragments, fragment)
		return WorklistImportResult{WorklistID: 8, ItemCount: 1, SkippedCount: 2}, nil
	}})
	accepted := []string{
		"kenn://kenn-forge/worklists/import#v1.abc",
		"https://forge.example.com/worklists/import#v1.abc",
		"http://127.0.0.1:8091/forge/worklists/import#v1.abc",
		"  v1.abc  ",
		"#v1.abc",
	}
	for _, link := range accepted {
		t.Run("accepts "+strings.TrimSpace(link), func(t *testing.T) {
			result, err := s.importWorklist(t.Context(), importWorklistInput{Link: link})

			require.NoError(t, err)
			assert.Equal(t, WorklistImportResult{WorklistID: 8, ItemCount: 1, SkippedCount: 2}, result)
		})
	}
	assert.Equal(t, []string{"v1.abc", "v1.abc", "v1.abc", "v1.abc", "v1.abc"}, fragments)

	rejected := []string{
		"",
		"https://forge.example.com/worklists/import",
		"https://forge.example.com/worklists/import#",
		"https://forge.example.com/pulls#v1.abc",
		"https://forge.example.com/myworklists/import#v1.abc",
		"ftp://forge.example.com/worklists/import#v1.abc",
		"kenn://kenn-forge/pulls#v1.abc",
		"/worklists/import#v1.abc",
	}
	for _, link := range rejected {
		t.Run("rejects "+link, func(t *testing.T) {
			_, err := s.importWorklist(t.Context(), importWorklistInput{Link: link})

			var backendErr *Error
			require.ErrorAs(t, err, &backendErr)
			assert.Equal(t, "invalid_request", backendErr.Kind)
			assert.Equal(t, ErrorCodeValidation, backendErr.Code)
			assert.Equal(t, "link", backendErr.Details["field"])
		})
	}
	assert.Len(t, fragments, len(accepted), "a link that is not a worklist link never reaches the backend")
}

func TestImportWorklistNamesTheLinkInImportValidationErrors(t *testing.T) {
	importErr := &Error{
		Kind: "invalid_request", Code: ErrorCodeValidation, Message: "no item in the link is tracked",
		Details: map[string]any{"field": "body.fragment"},
	}
	s := newMCPTestServer(t, &fakeBackend{importWorklistFn: func(context.Context, string) (WorklistImportResult, error) {
		return WorklistImportResult{}, importErr
	}})

	result, err := connectMCPTestSession(t, s).CallTool(t.Context(), &mcp.CallToolParams{
		Name: "kenn_forge_import_worklist", Arguments: map[string]any{"link": "#v1.abc"},
	})

	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(*mcp.TextContent).Text, `"field":"link"`)
	assert.Equal(t, "body.fragment", importErr.Details["field"], "the backend's error is not modified")
}

func TestPutWorklistResolvesRouteOnlyItems(t *testing.T) {
	var put WorklistPut
	s := newMCPTestServer(t, &fakeBackend{
		resolveRepositoryRouteFn: func(_ context.Context, repo RepositoryIdentity) (RepositoryIdentity, error) {
			if repo.Owner != "acme" || repo.Name != "widget" || repo.PlatformHost != "github.com" {
				return RepositoryIdentity{}, &Error{Kind: "not_found", Message: "unexpected route"}
			}
			return testRepository(), nil
		},
		putWorklistFn: func(_ context.Context, got WorklistPut) (WorklistPutResult, error) {
			put = got
			return WorklistPutResult{WorklistID: 3, ItemCount: len(got.Items)}, nil
		},
	})

	_, err := s.putWorklist(t.Context(), putWorklistInput{
		Title: "List", Recipe: "criteria",
		Items: []worklist.Item{{Item: worklist.ItemRef{
			Type: "pr", Provider: "github", Owner: "acme", Name: "widget", Number: 9,
		}}},
	})

	require.NoError(t, err)
	require.Len(t, put.Items, 1)
	assert.Equal(t, platform.RepositoryIDKey(1001), put.Items[0].Item.RepoKey)
	assert.Equal(t, 9, put.Items[0].Item.Number)
}

func TestPutWorklistRejectsInvalidRouteOnlyListBeforeResolvingRoutes(t *testing.T) {
	lookups := 0
	s := newMCPTestServer(t, &fakeBackend{
		resolveRepositoryRouteFn: func(context.Context, RepositoryIdentity) (RepositoryIdentity, error) {
			lookups++
			return RepositoryIdentity{}, &Error{Kind: "not_found", Message: "no tracked repository"}
		},
	})
	items := make([]worklist.Item, 0, 201)
	for number := 1; number <= 201; number++ {
		items = append(items, worklist.Item{Item: worklist.ItemRef{
			Type: "pr", Provider: "github", Owner: "acme", Name: "widget", Number: number,
		}})
	}

	_, err := s.putWorklist(t.Context(), putWorklistInput{Title: "List", Recipe: "criteria", Items: items})

	var backendErr *Error
	require.ErrorAs(t, err, &backendErr)
	assert.Equal(t, "invalid_request", backendErr.Kind)
	assert.Equal(t, "items", backendErr.Details["field"])
	assert.Zero(t, lookups)
}

func TestGetWorklistKataChecks(t *testing.T) {
	const project = "01J00000000000000000000001"
	const task = "01J00000000000000000000002"
	item := testItemIdentity("issue", 7)
	item.Provider, item.PlatformHost = "bitbucket", "bitbucket.org"
	item.RepoKey = platform.RepositoryUUIDKey(uuid.MustParse("5f0c6a1e-2b7d-4c3a-9e8f-0a1b2c3d4e5f"))
	handled := "2026-03-05T00:00:00Z"
	calls := 0
	backend := &fakeBackend{
		getWorklistFn: func(context.Context, int64) (Worklist, error) {
			return Worklist{Items: []WorklistItem{
				{Item: testItemIdentity("pr", 7)},
				{Item: item, Section: "Waiting", HandledAt: &handled, Snapshot: WorklistItemState{State: "closed"}, Live: &WorklistItemState{State: "closed"}},
			}}, nil
		},
		checkWorklistKataFn: func(_ context.Context, checks []WorklistKataCheck) ([]kata.WorklistEvidence, error) {
			calls++
			assert.Equal(t, []WorklistKataCheck{{Item: item, DaemonID: "primary", Task: kata.TaskKey{ProjectUID: project, IssueUID: task}, Requires: []kata.TaskKey{}}}, checks)
			return []kata.WorklistEvidence{{Ready: new(false), LinksMatch: new(true), Requires: []kata.PrerequisiteEvidence{}}}, nil
		},
	}
	session := connectMCPTestSession(t, newMCPTestServer(t, backend))
	read := func(checks ...any) *mcp.CallToolResult {
		t.Helper()
		arguments := map[string]any{"worklist_id": 5}
		if checks != nil {
			arguments["kata_checks"] = checks
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_get_worklist", Arguments: arguments})
		require.NoError(t, err)
		return result
	}
	assert := assert.New(t)
	ordinary := read()
	require.False(t, ordinary.IsError)
	assert.NotContains(ordinary.Content[0].(*mcp.TextContent).Text, "kata_evidence")
	assert.Zero(calls)
	check := map[string]any{"item": item, "daemon_id": "primary", "project_uid": project, "issue_uid": task, "requires": []any{}}
	checked := read(check)
	require.False(t, checked.IsError, "%v", checked.Content)
	raw, err := json.Marshal(checked.StructuredContent)
	require.NoError(t, err)
	var got Worklist
	require.NoError(t, json.Unmarshal(raw, &got))
	require.Len(t, got.Items, 2)
	assert.Nil(got.Items[0].KataEvidence)
	row := got.Items[1]
	require.NotNil(t, row.KataEvidence)
	assert.Equal(new(false), row.KataEvidence.Ready)
	assert.Equal("Waiting", row.Section)
	assert.Equal("closed", row.Snapshot.State)
	assert.Equal(&handled, row.HandledAt)
	assert.JSONEq(string(raw), checked.Content[0].(*mcp.TextContent).Text)
	require.True(t, read(check, check).IsError)
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"item", testItemIdentity("pr", 8)},
		{"item", map[string]any{"type": "issue", "provider": "bitbucket", "owner": "acme", "name": "widget", "number": 7}},
		{"issue_uid", "short"},
		{"issue_uid", strings.ToLower(task)},
		{"daemon_id", " "},
		{"requires", []kata.TaskKey{{ProjectUID: project, IssueUID: project}, {ProjectUID: project, IssueUID: project}}},
		{"requires", nil},
		{"requires", []kata.TaskKey{{ProjectUID: project, IssueUID: task}}},
	} {
		original := check[tc.key]
		check[tc.key] = tc.value
		result := read(check)
		assert.True(result.IsError, "%s: %v", tc.key, result.Content)
		check[tc.key] = original
	}
	delete(check, "requires")
	assert.True(read(check).IsError)
	assert.Equal(1, calls)
}

func FuzzWorklistKataUID(f *testing.F) {
	f.Add("01J00000000000000000000001")
	f.Add("01j00000000000000000000001")
	f.Add("81J00000000000000000000001")
	f.Add("01J0000000000000000000000I")
	f.Add("")
	f.Fuzz(func(t *testing.T, uid string) {
		valid := len(uid) == 26 && uid[0] >= '0' && uid[0] <= '7' && strings.Trim(uid, "0123456789ABCDEFGHJKMNPQRSTVWXYZ") == ""
		assert.Equal(t, valid, fullKataUID(uid))
	})
}
