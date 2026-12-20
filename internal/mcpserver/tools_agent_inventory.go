package mcpserver

import "context"

type agentInventoryOutput struct {
	ObservedAt string                  `json:"observed_at"`
	Workspaces []inventoryWorkspaceRow `json:"workspaces"`
	Unknowns   []string                `json:"unknowns"`
}

type inventoryWorkspaceRow struct {
	WorkspaceID  string                    `json:"workspace_id"`
	Associations []inventoryAssociationRow `json:"associations"`
	Agents       []inventoryAgentRow       `json:"agents"`
	Unknowns     []string                  `json:"unknowns"`
}

type inventoryAssociationRow struct {
	Type                    string `json:"type"`
	Provider                string `json:"provider,omitempty"`
	PlatformHost            string `json:"platform_host,omitempty"`
	PlatformRepoID          int64  `json:"platform_repo_id,omitempty"`
	BitbucketRepositoryUUID string `json:"bitbucket_repository_uuid,omitempty"`
	Number                  int    `json:"number,omitempty"`
	DaemonID                string `json:"daemon_id,omitempty"`
	ProjectUID              string `json:"project_uid,omitempty"`
	IssueUID                string `json:"issue_uid,omitempty"`
	ProjectID               string `json:"project_id,omitempty"`
}

type inventoryAgentRow struct {
	RuntimeSessionKey string   `json:"runtime_session_key"`
	TargetKey         string   `json:"target_key,omitempty"`
	Protocol          string   `json:"protocol"`
	Status            string   `json:"status"`
	Origin            string   `json:"origin"`
	Agent             string   `json:"agent,omitempty"`
	State             string   `json:"state"`
	LastActivityAt    string   `json:"last_activity_at,omitempty"`
	Unknowns          []string `json:"unknowns"`
}

func (s *Server) listAgentInventory(ctx context.Context) (listWorkspaceAgentSessionsOutput, error) {
	snapshot, err := s.backend.AgentInventory(ctx)
	if err != nil {
		return listWorkspaceAgentSessionsOutput{}, err
	}
	out := &agentInventoryOutput{
		ObservedAt: formatMCPTime(snapshot.ObservedAt),
		Workspaces: make([]inventoryWorkspaceRow, 0, len(snapshot.Workspaces)),
		Unknowns:   append([]string{}, snapshot.Unknowns...),
	}
	for _, workspace := range snapshot.Workspaces {
		w := inventoryWorkspaceRow{
			WorkspaceID:  workspace.WorkspaceID,
			Associations: make([]inventoryAssociationRow, 0, len(workspace.Associations)),
			Agents:       make([]inventoryAgentRow, 0, len(workspace.Agents)),
			Unknowns:     append([]string{}, workspace.Unknowns...),
		}
		for _, ref := range workspace.Associations {
			id, uuid := repositoryKeyFields(ref.RepoKey)
			w.Associations = append(w.Associations, inventoryAssociationRow{
				Type: ref.Type, Provider: ref.Provider, PlatformHost: ref.PlatformHost,
				PlatformRepoID: id, BitbucketRepositoryUUID: uuid, Number: ref.Number,
				ProjectID: ref.ProjectID, DaemonID: ref.DaemonID, ProjectUID: ref.ProjectUID, IssueUID: ref.IssueUID,
			})
		}
		for _, a := range workspace.Agents {
			protocol, _ := agentProtocol(a.Kind)
			row := inventoryAgentRow{
				RuntimeSessionKey: a.RuntimeSessionKey, TargetKey: a.TargetKey, Protocol: protocol,
				Status: a.Status, Origin: a.Origin, Agent: a.Agent, State: a.State,
				Unknowns: append([]string{}, a.Unknowns...),
			}
			if a.LastActivityAt != nil {
				row.LastActivityAt = formatMCPTime(*a.LastActivityAt)
			}
			w.Agents = append(w.Agents, row)
		}
		out.Workspaces = append(out.Workspaces, w)
	}
	return listWorkspaceAgentSessionsOutput{
		Inventory: out, Runtimes: []workspaceAgentRuntimeRow{}, Sessions: []workspaceAgentSessionRow{},
	}, nil
}
