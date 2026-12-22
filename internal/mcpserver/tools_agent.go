package mcpserver

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type listAgentTargetsInput struct{}

type agentTargetRow struct {
	Key            string `json:"key"`
	Label          string `json:"label"`
	Protocol       string `json:"protocol"`
	Source         string `json:"source"`
	Available      bool   `json:"available"`
	DisabledReason string `json:"disabled_reason,omitempty"`
	configOrder    int
}

type listAgentTargetsOutput struct {
	Targets []agentTargetRow `json:"targets"`
}

type listWorkspaceAgentSessionsInput struct {
	WorkspaceID   string `json:"workspace_id,omitempty"`
	AllWorkspaces bool   `json:"all_workspaces,omitempty"`
	DispatchID    string `json:"dispatch_id,omitempty"`
}

type sendAgentMessageInput struct {
	WorkspaceID       string `json:"workspace_id"`
	RuntimeSessionKey string `json:"runtime_session_key"`
	Message           string `json:"message"`
}

type sendAgentMessageOutput struct {
	WorkspaceID       string `json:"workspace_id"`
	RuntimeSessionKey string `json:"runtime_session_key"`
	TargetKey         string `json:"target_key"`
	MessageBytes      int    `json:"message_bytes"`
	SubmittedAt       string `json:"submitted_at"`
}

type agentInitialMessageRow struct {
	State        string `json:"state"`
	MessageBytes int    `json:"message_bytes"`
	DeliveredAt  string `json:"delivered_at,omitempty"`
}

type workspaceAgentSessionRow struct {
	Agent             string                  `json:"agent"`
	SessionID         string                  `json:"session_id"`
	RuntimeSessionKey string                  `json:"runtime_session_key"`
	TargetKey         string                  `json:"target_key"`
	State             string                  `json:"state"`
	UpdatedAt         string                  `json:"updated_at"`
	InitialMessage    *agentInitialMessageRow `json:"initial_message,omitempty"`
}

type listWorkspaceAgentSessionsOutput struct {
	Dispatch   *agentDispatchReceipt       `json:"dispatch,omitempty"`
	ObservedAt string                      `json:"observed_at,omitempty"`
	Workspaces *[]workspaceAgentReportsRow `json:"workspaces,omitempty"`
	Runtimes   []workspaceAgentRuntimeRow  `json:"runtimes"`
	Sessions   []workspaceAgentSessionRow  `json:"sessions"`
}

type workspaceAgentReportsRow struct {
	WorkspaceID string           `json:"workspace_id"`
	Agents      []agentReportRow `json:"agents"`
	Incomplete  bool             `json:"incomplete,omitempty"`
}

type agentReportRow struct {
	RuntimeSessionKey string `json:"runtime_session_key"`
	TargetKey         string `json:"target_key"`
	Protocol          string `json:"protocol"`
	Status            string `json:"status"`
	Agent             string `json:"agent,omitempty"`
	State             string `json:"state,omitempty"`
	UpdatedAt         string `json:"updated_at,omitempty"`
}

type workspaceAgentRuntimeRow struct {
	RuntimeSessionKey string `json:"runtime_session_key"`
	TargetKey         string `json:"target_key"`
	Protocol          string `json:"protocol"`
	Status            string `json:"status"`
	CreatedAt         string `json:"created_at"`
	HookObserved      bool   `json:"hook_observed"`
}

func (s *Server) registerAgentTools() {
	addTool(s.mcp, &mcp.Tool{
		Name:        "kenn_forge_list_agent_targets",
		Meta:        mcp.Meta{"ui": map[string]any{"visibility": []string{"model"}}},
		Description: "List configured coding-agent targets.",
	}, wrapTool(s.listAgentTargets))
	addTool(s.mcp, &mcp.Tool{
		Name: "kenn_forge_list_workspace_agent_sessions", OutputSchema: map[string]any{"type": "object"},
		Meta:        mcp.Meta{"ui": map[string]any{"visibility": []string{"model"}}},
		Description: "Pass workspace_id for live agents (hook_observed=false means no report yet), all_workspaces=true for every local agent's status and last report, or dispatch_id for the recorded outcome of a spawn on this node. A record does not prove the agent is live; a missing one does not prove nothing launched. With all_workspaces, a chat nothing has opened since Forge started can read parked while it runs; check it with workspace_id. status error means unavailable; missing state means no matching report unless incomplete.",
	}, wrapTool(s.listWorkspaceAgentSessions))
	addTool(s.mcp, &mcp.Tool{
		Name:        "kenn_forge_send_agent_message",
		Meta:        mcp.Meta{"ui": map[string]any{"visibility": []string{"model"}}},
		Description: "Send a follow-up message to a live agent runtime; never launches one.",
	}, wrapTool(s.sendAgentMessage))
	addTool(s.mcp, &mcp.Tool{
		Name: "kenn_forge_spawn_workspace_with_agent", OutputSchema: map[string]any{"type": "object"},
		Meta:        mcp.Meta{"ui": map[string]any{"visibility": []string{"model"}}},
		Description: "Create or reuse a workspace for a PR, issue, Kata task (source.type kata, same IDs as kenn_forge_add_workspace_kata_target) or ad-hoc branch, launch one coding agent with one initial message, and wait for its session. With source, save a fresh UUID and pass it as dispatch_id. After a lost or unclear reply, repeat the identical call with the same ID on the same node, which launches at most once, or look the ID up with kenn_forge_list_workspace_agent_sessions; never switch to a new ID or none. If no reply was lost, an invalid_request, not_found or tool_error error without workspace_id and not ambiguous launched nothing: fix the input and retry with a new ID. After a timeout or any other failure, never repeat a source call without dispatch_id: each one launches a runtime. If the error has workspace_id and runtime_session_key, call again with resume, agent_target set to its target_key, and the same initial_message. Without them, for a PR or issue get the workspace from kenn_forge_get_item_context, check kenn_forge_list_workspace_agent_sessions at most twice, then resume or report it; for a Kata task or ad-hoc work report the outcome as unknown. Before resuming a call that had dispatch_id, read its record and the live sessions; never resend a prompt that was or may have been delivered. Report the returned IDs. Do not register the handed-off item in your workspace.",
	}, wrapTool(s.spawnWorkspaceWithAgent))
}

func (s *Server) sendAgentMessage(
	ctx context.Context,
	in sendAgentMessageInput,
) (sendAgentMessageOutput, error) {
	workspaceID := strings.TrimSpace(in.WorkspaceID)
	runtimeSessionKey := strings.TrimSpace(in.RuntimeSessionKey)
	runtime, err := s.backend.GetWorkspaceRuntime(ctx, workspaceID)
	if err != nil {
		return sendAgentMessageOutput{}, err
	}
	liveAgent := slices.ContainsFunc(runtime.Sessions, func(session RuntimeSession) bool {
		return session.Key == runtimeSessionKey && isLiveAgentRuntime(session)
	})
	if !liveAgent {
		return sendAgentMessageOutput{}, errors.New("runtime session is not a live coding agent")
	}
	result, err := s.backend.SubmitAgentMessage(ctx, AgentMessageRequest{
		WorkspaceID: workspaceID, RuntimeSessionKey: runtimeSessionKey, Message: in.Message,
	})
	if err != nil {
		return sendAgentMessageOutput{}, err
	}
	return sendAgentMessageOutput{
		WorkspaceID: workspaceID, RuntimeSessionKey: runtimeSessionKey,
		TargetKey: result.TargetKey, MessageBytes: result.MessageBytes,
		SubmittedAt: formatMCPTime(result.SubmittedAt),
	}, nil
}

func (s *Server) listAgentTargets(
	ctx context.Context,
	_ listAgentTargetsInput,
) (listAgentTargetsOutput, error) {
	targets, err := s.backend.ListLaunchTargets(ctx)
	if err != nil {
		return listAgentTargetsOutput{}, err
	}
	out := listAgentTargetsOutput{Targets: make([]agentTargetRow, 0)}
	for index, target := range targets {
		key := strings.ToLower(strings.TrimSpace(target.Key))
		protocol, ok := agentProtocol(target.Kind)
		if !ok {
			continue
		}
		out.Targets = append(out.Targets, agentTargetRow{
			Key:            key,
			Label:          target.Label,
			Protocol:       protocol,
			Source:         target.Source,
			Available:      target.Available,
			DisabledReason: target.DisabledReason,
			configOrder:    index,
		})
	}
	slices.SortFunc(out.Targets, func(a, b agentTargetRow) int {
		return strings.Compare(a.Key, b.Key)
	})
	return out, nil
}

func (s *Server) listWorkspaceAgentSessions(
	ctx context.Context,
	in listWorkspaceAgentSessionsInput,
) (listWorkspaceAgentSessionsOutput, error) {
	workspaceID := strings.TrimSpace(in.WorkspaceID)
	if in.DispatchID != "" {
		if in.WorkspaceID != "" || in.AllWorkspaces {
			return listWorkspaceAgentSessionsOutput{}, FieldError("dispatch_id", "omit other fields when using dispatch_id")
		}
		return s.lookupAgentDispatch(ctx, in.DispatchID)
	}
	if in.AllWorkspaces {
		if in.WorkspaceID != "" {
			return listWorkspaceAgentSessionsOutput{}, FieldError("workspace_id", "omit workspace_id when using all_workspaces")
		}
		workspaces, err := s.backend.ListAllWorkspaceAgentSessions(ctx)
		if err != nil {
			return listWorkspaceAgentSessionsOutput{}, err
		}
		rows := make([]workspaceAgentReportsRow, 0, len(workspaces))
		for _, ws := range workspaces {
			row := workspaceAgentReportsRow{
				WorkspaceID: ws.WorkspaceID, Incomplete: ws.Incomplete,
				Agents: make([]agentReportRow, 0, len(ws.Agents)),
			}
			for _, agent := range ws.Agents {
				protocol, _ := agentProtocol(agent.Runtime.Kind)
				row.Agents = append(row.Agents, agentReportRow{
					RuntimeSessionKey: agent.Runtime.Key, TargetKey: agent.Runtime.TargetKey,
					Protocol: protocol, Status: agent.Runtime.Status,
					Agent: agent.Agent, State: agent.State, UpdatedAt: formatMCPTime(agent.UpdatedAt),
				})
			}
			rows = append(rows, row)
		}
		return listWorkspaceAgentSessionsOutput{
			ObservedAt: formatMCPTime(time.Now()), Workspaces: &rows,
			Runtimes: []workspaceAgentRuntimeRow{}, Sessions: []workspaceAgentSessionRow{},
		}, nil
	}
	if workspaceID == "" {
		return listWorkspaceAgentSessionsOutput{}, FieldError("workspace_id", "provide workspace_id, all_workspaces or dispatch_id")
	}
	runtime, err := s.backend.GetWorkspaceRuntime(ctx, workspaceID)
	if err != nil {
		return listWorkspaceAgentSessionsOutput{}, err
	}
	sessions, err := s.backend.ListWorkspaceAgentSessions(ctx, workspaceID)
	if err != nil {
		return listWorkspaceAgentSessionsOutput{}, err
	}
	slices.SortFunc(sessions, compareWorkspaceAgentSessions)
	out := listWorkspaceAgentSessionsOutput{
		Runtimes: make([]workspaceAgentRuntimeRow, 0),
		Sessions: make([]workspaceAgentSessionRow, 0, len(sessions)),
	}
	observedRuntimeKeys := make(map[string]struct{}, len(sessions))
	for _, session := range sessions {
		observedRuntimeKeys[session.RuntimeSessionKey] = struct{}{}
		row := workspaceAgentSessionRow{
			Agent:             session.Agent,
			SessionID:         session.SessionID,
			RuntimeSessionKey: session.RuntimeSessionKey,
			TargetKey:         session.TargetKey,
			State:             session.State,
			UpdatedAt:         formatMCPTime(session.UpdatedAt),
		}
		if session.InitialMessage != nil {
			row.InitialMessage = &agentInitialMessageRow{
				State:        session.InitialMessage.State,
				MessageBytes: session.InitialMessage.MessageBytes,
			}
			if session.InitialMessage.DeliveredAt != nil {
				row.InitialMessage.DeliveredAt = formatMCPTime(
					*session.InitialMessage.DeliveredAt,
				)
			}
		}
		out.Sessions = append(out.Sessions, row)
	}
	for _, session := range runtime.Sessions {
		if !isLiveAgentRuntime(session) {
			continue
		}
		_, hookObserved := observedRuntimeKeys[session.Key]
		protocol, _ := agentProtocol(session.Kind)
		out.Runtimes = append(out.Runtimes, workspaceAgentRuntimeRow{
			RuntimeSessionKey: session.Key,
			TargetKey:         session.TargetKey,
			Protocol:          protocol,
			Status:            session.Status,
			CreatedAt:         formatMCPTime(session.CreatedAt),
			HookObserved:      hookObserved,
		})
	}
	slices.SortFunc(out.Runtimes, func(a, b workspaceAgentRuntimeRow) int {
		if order := strings.Compare(a.CreatedAt, b.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.RuntimeSessionKey, b.RuntimeSessionKey)
	})
	return out, nil
}

// agentProtocol maps a runtime launch kind to the MCP agent protocol. Terminal
// agents are driven through their PTY, ACP agents through their chat session,
// and T3 Code agents through their T3 Code thread.
func agentProtocol(kind string) (string, bool) {
	switch kind {
	case "agent":
		return "terminal", true
	case "acp":
		return "acp", true
	case "t3code":
		return "t3code", true
	}
	return "", false
}

func isLiveAgentRuntime(session RuntimeSession) bool {
	_, agent := agentProtocol(session.Kind)
	return agent && (session.Status == "starting" || session.Status == "running")
}

func compareWorkspaceAgentSessions(a, b WorkspaceAgentSession) int {
	if order := b.UpdatedAt.Compare(a.UpdatedAt); order != 0 {
		return order
	}
	if order := strings.Compare(a.Agent, b.Agent); order != 0 {
		return order
	}
	if order := strings.Compare(a.SessionID, b.SessionID); order != 0 {
		return order
	}
	return strings.Compare(a.RuntimeSessionKey, b.RuntimeSessionKey)
}
