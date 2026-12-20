package mcpserver

import (
	"context"
	"maps"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const fullOutputSchemasKey = "io.kenn.forge/fullOutputSchemas"

// compactToolCatalog changes discovery only. The SDK lists shared tool
// pointers and uses the registered schemas to validate calls and results.
func compactToolCatalog(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		page, ok := result.(*mcp.ListToolsResult)
		if err != nil || method != "tools/list" || !ok || page == nil {
			return result, err
		}
		if list, ok := req.(*mcp.ListToolsRequest); ok && list != nil && list.Params != nil && list.Params.Meta[fullOutputSchemasKey] == true {
			return result, nil
		}
		compact := *page
		compact.Tools = slices.Clone(page.Tools)
		changed := false
		for i, tool := range page.Tools {
			if projected := catalogTool(tool); projected != tool {
				compact.Tools[i] = projected
				changed = true
			}
		}
		if !changed {
			return result, nil
		}
		compact.Meta = maps.Clone(page.Meta)
		if compact.Meta == nil {
			compact.Meta = mcp.Meta{}
		}
		compact.Meta[fullOutputSchemasKey] = false
		return &compact, nil
	}
}

func catalogTool(tool *mcp.Tool) *mcp.Tool {
	schema, ok := tool.OutputSchema.(*jsonschema.Schema)
	if !ok || schema == nil {
		return tool
	}
	var output *jsonschema.Schema
	var changed bool
	// Only open optional objects. Keep their parent, including required
	// siblings such as history.status, exactly as registered.
	summarize := func(parent *jsonschema.Schema, field string) {
		if parent == nil {
			return
		}
		child := parent.Properties[field]
		if child == nil || len(child.Properties) == 0 || !slices.Equal(child.Types, []string{"null", "object"}) {
			return
		}
		parent.Properties[field] = &jsonschema.Schema{Types: []string{"null", "object"}}
		changed = true
	}
	switch tool.Name {
	case "kenn_forge_list_pull_contexts":
		rows := schema.Properties["items"]
		if rows == nil || rows.Items == nil || rows.Items.Type != "object" || len(rows.Items.Properties) == 0 {
			return tool
		}
		output = schema.CloneSchemas()
		output.Properties["items"].Items = &jsonschema.Schema{
			Type: "object", Description: "Same shape as kenn_forge_get_item_context.",
		}
		changed = true
	case "kenn_forge_list_workspace_agent_sessions":
		output = schema.CloneSchemas()
		summarize(output, "dispatch")
		summarize(output, "inventory")
		summarize(output.Properties["history"], "measurements")
	case "kenn_forge_send_agent_message":
		output = schema.CloneSchemas()
		summarize(output, "revision")
	case "kenn_forge_spawn_workspace_with_agent":
		output = schema.CloneSchemas()
		summarize(output, "source")
		summarize(output, "revision")
	}
	if !changed {
		return tool
	}
	projected := *tool
	projected.OutputSchema = output
	return &projected
}
