package server

import (
	"context"

	"go.kenn.io/forge/internal/server/mcpapi"
	"go.kenn.io/forge/internal/workspace/agentinventory"
)

func (b mcpBackend) AgentInventory(ctx context.Context) (agentinventory.Snapshot, error) {
	snapshot, err := b.server.workspaceAPI.AgentInventory(ctx)
	return snapshot, mcpapi.McpBackendError(err)
}
