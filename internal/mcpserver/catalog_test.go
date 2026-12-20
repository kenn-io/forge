package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalogDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kata  bool
		count int
	}{{"default", false, 23}, {"kata", true, 24}} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			backend := &fakeBackend{kataTargetsAvailableFn: func() bool { return tc.kata }}
			cs := connectMCPTestSession(t, newMCPTestServer(t, backend))
			compact, n, report := toolCatalogSize(t, cs)
			require.Empty(report)
			require.Len(compact.Tools, tc.count)
			require.Zero(compact.GetTTLMs())
			key := "io.kenn.forge/fullOutputSchemas"
			require.Contains(compact.Meta, key)
			require.False(compact.Meta[key].(bool))

			// The same registrations without discovery middleware are the
			// reference for every input, description and original output.
			original := &Server{backend: backend, mcp: mcp.NewServer(&mcp.Implementation{Name: "kenn-forge", Version: "test"}, nil)}
			original.registerTools()
			want, err := connectMCPTestSession(t, original).ListTools(t.Context(), nil)
			require.NoError(err)
			list := func(value any) *mcp.ListToolsResult {
				t.Helper()
				page, err := cs.ListTools(t.Context(), &mcp.ListToolsParams{Meta: mcp.Meta{key: value}})
				require.NoError(err)
				return page
			}
			full := list(true)
			require.Zero(full.GetTTLMs())
			require.Equal(want, full)
			require.Equal(compact, list(false))
			require.Equal(compact, list("true"))
			require.Equal(full, list(true))

			var buf strings.Builder
			encoder := json.NewEncoder(&buf)
			encoder.SetEscapeHTML(false)
			require.NoError(encoder.Encode(full))
			t.Logf("%d tools, compact %d bytes, full %d bytes", tc.count, n, buf.Len()-1)

			// Alter only the expected paths on the client-side reference.
			schemas := make(map[string]map[string]any)
			for _, tool := range want.Tools {
				if schema, ok := tool.OutputSchema.(map[string]any); ok {
					schemas[tool.Name] = schema
				}
			}
			pulls := schemas["kenn_forge_list_pull_contexts"]["properties"].(map[string]any)
			items := pulls["items"].(map[string]any)
			require.Equal(schemas["kenn_forge_get_item_context"], items["items"])
			items["items"] = map[string]any{"type": "object", "description": "Same shape as kenn_forge_get_item_context."}
			spawn := schemas["kenn_forge_spawn_workspace_with_agent"]["properties"].(map[string]any)
			sessions := schemas["kenn_forge_list_workspace_agent_sessions"]["properties"].(map[string]any)
			nullable := map[string]any{"type": []any{"null", "object"}}
			spawn["source"] = nullable
			for _, field := range []string{"dispatch", "inventory"} {
				if _, ok := sessions[field]; ok {
					sessions[field] = nullable
				}
			}
			if history, ok := sessions["history"].(map[string]any); ok {
				fields := history["properties"].(map[string]any)
				require.Contains(fields, "status")
				if _, ok := fields["measurements"]; ok {
					fields["measurements"] = nullable
				}
			}
			send := schemas["kenn_forge_send_agent_message"]["properties"].(map[string]any)
			for _, output := range []map[string]any{send, spawn} {
				if _, ok := output["revision"]; ok {
					output["revision"] = nullable
				}
			}
			require.Equal(want.Tools, compact.Tools)
		})
	}
}

func TestCatalogIsolation(t *testing.T) {
	type observation struct {
		State string `json:"state"`
	}
	type history struct {
		Status       string       `json:"status"`
		Measurements *observation `json:"measurements,omitempty"`
	}
	schema, err := jsonschema.For[struct {
		Dispatch  *observation `json:"dispatch,omitempty"`
		Inventory *observation `json:"inventory,omitempty"`
		History   *history     `json:"history,omitempty"`
	}](nil)
	require.NoError(t, err)
	source := &mcp.ListToolsResult{
		Meta: mcp.Meta{"other": "value"}, NextCursor: "page-two", Cacheable: mcp.Cacheable{TTLMs: 10},
		Tools: []*mcp.Tool{
			{Name: "kenn_forge_list_workspace_agent_sessions", OutputSchema: schema},
			{Name: "unknown", OutputSchema: schema},
			{Name: "kenn_forge_list_pull_contexts", OutputSchema: map[string]any{"type": "object"}},
		},
	}
	before, err := json.Marshal(source)
	require.NoError(t, err)
	list := compactToolCatalog(func(context.Context, string, mcp.Request) (mcp.Result, error) { return source, nil })
	t.Run("shared page", func(t *testing.T) {
		for _, mode := range []string{"full", "compact", "nil params"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				assert := assert.New(t)
				req := &mcp.ListToolsRequest{}
				if mode != "nil params" {
					req.Params = &mcp.ListToolsParams{Cursor: "page-one", Meta: mcp.Meta{fullOutputSchemasKey: mode == "full"}}
				}
				result, err := list(t.Context(), "tools/list", req)
				require.NoError(t, err)
				page := result.(*mcp.ListToolsResult)
				if mode == "full" {
					assert.Same(source, page)
					assert.Contains(schema.Properties["inventory"].Properties, "state")
					return
				}
				assert.Equal("page-two", page.NextCursor)
				assert.Equal(source.Cacheable, page.Cacheable)
				assert.Equal(mcp.Meta{"other": "value", fullOutputSchemasKey: false}, page.Meta)
				assert.Same(source.Tools[1], page.Tools[1])
				assert.Same(source.Tools[2], page.Tools[2])
				out := page.Tools[0].OutputSchema.(*jsonschema.Schema)
				for _, field := range []string{"dispatch", "inventory"} {
					assert.Equal(&jsonschema.Schema{Types: []string{"null", "object"}}, out.Properties[field])
				}
				history := out.Properties["history"]
				assert.Equal([]string{"status"}, history.Required)
				assert.Equal("string", history.Properties["status"].Type)
				assert.Equal(&jsonschema.Schema{Types: []string{"null", "object"}}, history.Properties["measurements"])
			})
		}
	})
	after, err := json.Marshal(source)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
	got, err := list(t.Context(), "tools/call", &mcp.CallToolRequest{})
	require.NoError(t, err)
	assert.Same(t, source, got)
	failure := errors.New("invalid cursor")
	failed := compactToolCatalog(func(context.Context, string, mcp.Request) (mcp.Result, error) { return source, failure })
	got, err = failed(t.Context(), "tools/list", &mcp.ListToolsRequest{})
	require.ErrorIs(t, err, failure)
	assert.Same(t, source, got)
}

func TestCatalogRevision(t *testing.T) {
	type revision struct {
		Head string `json:"diff_head_sha"`
	}
	schema, err := jsonschema.For[struct {
		Revision *revision `json:"revision,omitempty"`
	}](nil)
	require.NoError(t, err)
	for _, name := range []string{"kenn_forge_send_agent_message", "kenn_forge_spawn_workspace_with_agent"} {
		tool := &mcp.Tool{Name: name, InputSchema: schema, OutputSchema: schema}
		projected := catalogTool(tool)
		require.Same(t, schema, projected.InputSchema)
		assert.Equal(t, &jsonschema.Schema{Types: []string{"null", "object"}}, projected.OutputSchema.(*jsonschema.Schema).Properties["revision"])
	}
	diff := &mcp.Tool{Name: "kenn_forge_get_item_diff", OutputSchema: schema}
	assert.Same(t, diff, catalogTool(diff))
	assert.Contains(t, schema.Properties["revision"].Properties, "diff_head_sha")
}

func TestCatalogUnchangedPage(t *testing.T) {
	source := &mcp.ListToolsResult{
		NextCursor: "page-three",
		Meta:       mcp.Meta{"other": "value"},
		Tools:      []*mcp.Tool{{Name: "kenn_forge_get_item_context"}},
	}
	list := compactToolCatalog(func(context.Context, string, mcp.Request) (mcp.Result, error) { return source, nil })
	result, err := list(t.Context(), "tools/list", &mcp.ListToolsRequest{Params: &mcp.ListToolsParams{Cursor: "page-two"}})
	require.NoError(t, err)
	page := result.(*mcp.ListToolsResult)
	assert.Equal(t, mcp.Meta{"other": "value"}, page.Meta)
	assert.Equal(t, "page-three", page.NextCursor)
	assert.Equal(t, source.Tools, page.Tools)
}

func TestCatalogPreservesOutputValidation(t *testing.T) {
	require := require.New(t)
	s := &Server{mcp: mcp.NewServer(&mcp.Implementation{Name: "validation", Version: "test"}, nil)}
	s.mcp.AddReceivingMiddleware(compactToolCatalog)
	schema, err := jsonschema.For[listPullContextsOutput](nil)
	require.NoError(err)
	name := "kenn_forge_list_pull_contexts"
	mcp.AddTool(s.mcp, &mcp.Tool{Name: name, OutputSchema: schema}, func(_ context.Context, _ *mcp.CallToolRequest, in listPullContextsInput) (*mcp.CallToolResult, any, error) {
		if in.IncludeBody {
			return nil, map[string]any{"items": []any{map[string]any{"item": 42, "cache": candidateCache{}}}}, nil
		}
		return nil, listPullContextsOutput{Items: []getItemContextOutput{{}}}, nil
	})
	cs := connectMCPTestSession(t, s)
	page, err := cs.ListTools(t.Context(), nil)
	require.NoError(err)
	require.Len(page.Tools, 1)
	props := page.Tools[0].OutputSchema.(map[string]any)["properties"].(map[string]any)
	row := props["items"].(map[string]any)["items"].(map[string]any)
	require.Equal("object", row["type"])
	require.NotContains(row, "properties")
	result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: listPullContextsInput{}})
	require.NoError(err)
	require.False(result.IsError)
	_, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: listPullContextsInput{IncludeBody: true}})
	require.ErrorContains(err, "validating tool output")
}

func TestCatalogPreservesToolReplies(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	backend := successfulSpawnBackend("ws", "runtime", "coding")
	backend.listPullsFn = func(context.Context, ItemListQuery) ([]Pull, error) {
		return []Pull{{Number: 42, Repository: testRepository(), State: "open"}}, nil
	}
	cs := connectMCPTestSession(t, newMCPTestServer(t, backend))
	_, err := cs.ListTools(t.Context(), nil)
	require.NoError(err)
	call := func(name string, args, out any) {
		t.Helper()
		result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(err)
		require.False(result.IsError)
		raw, err := json.Marshal(result.StructuredContent)
		require.NoError(err)
		require.NotEmpty(result.Content)
		assert.JSONEq(string(raw), result.Content[0].(*mcp.TextContent).Text)
		require.NoError(json.Unmarshal(raw, out))
	}
	var pulls listPullContextsOutput
	call("kenn_forge_list_pull_contexts", listPullContextsInput{MergeQueue: true}, &pulls)
	require.Len(pulls.Items, 1)
	assert.Equal(42, pulls.Items[0].Item.Number)
	var spawn spawnWorkspaceWithAgentOutput
	call("kenn_forge_spawn_workspace_with_agent", prSpawnInput("review"), &spawn)
	require.NotNil(spawn.Source)
	require.NotNil(spawn.Source.Item)
	assert.Equal("pr", spawn.Source.Item.Type)
	var sessions listWorkspaceAgentSessionsOutput
	call("kenn_forge_list_workspace_agent_sessions", listWorkspaceAgentSessionsInput{WorkspaceID: "ws"}, &sessions)
	require.Len(sessions.Sessions, 1)
	assert.Equal("coding", sessions.Sessions[0].SessionID)
}
