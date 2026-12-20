package workspaceapi

import (
	"context"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/kit/agenthook"
)

type listWorkspaceAgentSessionsInput struct {
	ID string `path:"id"`
}

type agentInitialMessageStatusResponse struct {
	TargetKey    string     `json:"target_key"`
	State        string     `json:"state"`
	MessageBytes int        `json:"message_bytes"`
	ReservedAt   time.Time  `json:"reserved_at"`
	DeliveredAt  *time.Time `json:"delivered_at,omitempty"`
}

type workspaceAgentSessionResponse struct {
	Agent             string                             `json:"agent"`
	SessionID         string                             `json:"session_id"`
	RuntimeSessionKey string                             `json:"runtime_session_key"`
	TargetKey         string                             `json:"target_key"`
	State             agentactivity.State                `json:"state"`
	UpdatedAt         time.Time                          `json:"updated_at"`
	InitialMessage    *agentInitialMessageStatusResponse `json:"initial_message,omitempty"`
}

type listWorkspaceAgentSessionsOutput struct {
	Body struct {
		Sessions []workspaceAgentSessionResponse `json:"sessions"`
	}
}

func (s *Handler) listWorkspaceAgentSessions(
	ctx context.Context,
	input *listWorkspaceAgentSessionsInput,
) (*listWorkspaceAgentSessionsOutput, error) {
	sessions, err := s.ListWorkspaceAgentSessionsService(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	output := &listWorkspaceAgentSessionsOutput{}
	output.Body.Sessions = make([]workspaceAgentSessionResponse, 0, len(sessions))
	for _, session := range sessions {
		response := workspaceAgentSessionResponse{
			Agent: session.Agent, SessionID: session.SessionID,
			RuntimeSessionKey: session.RuntimeSessionKey, TargetKey: session.TargetKey,
			State: session.State, UpdatedAt: session.UpdatedAt,
		}
		if session.InitialMessage != nil {
			response.InitialMessage = initialMessageResultResponse(*session.InitialMessage)
		}
		output.Body.Sessions = append(output.Body.Sessions, response)
	}
	return output, nil
}

func (s *Handler) WorkspaceAgentHistoryService(
	ctx context.Context, workspaceID, key string,
) (localruntime.ACPWorkload, error) {
	summary, err := s.getRuntimeWorkspace(ctx, workspaceID)
	if err != nil {
		return localruntime.ACPWorkload{}, err
	}
	return s.runtime.ACPWorkload(ctx, summary.ID, key)
}

func (s *Handler) ListWorkspaceAgentSessionsService(
	ctx context.Context, workspaceID string,
) ([]AgentSessionResult, error) {
	if s.workspaces == nil || s.runtime == nil || s.agentActivity == nil || s.db == nil {
		return nil, httpapi.ServiceUnavailable("workspace agent sessions not configured")
	}
	summary, err := s.workspaces.GetSummary(ctx, workspaceID)
	if err != nil {
		return nil, httpapi.Internal("get workspace failed")
	}
	if summary == nil {
		return nil, httpapi.NotFound(
			httpapi.CodeWorkspaceNotFound, "workspace not found", nil,
		)
	}
	// The merged inventory includes T3 Code threads, which run outside the
	// runtime manager.
	sessions, err := s.workspaceRuntimeSessions(ctx, summary.ID)
	if err != nil {
		return nil, httpapi.Internal("list workspace runtime sessions failed")
	}
	liveByKey := make(map[string]localruntime.SessionInfo)
	for _, session := range sessions {
		if !session.Kind.IsAgent() ||
			(session.Status != localruntime.SessionStatusStarting &&
				session.Status != localruntime.SessionStatusRunning) {
			continue
		}
		liveByKey[session.Key] = session
	}
	liveKeys := make([]string, 0, len(liveByKey))
	for key := range liveByKey {
		liveKeys = append(liveKeys, key)
	}
	results := make([]AgentSessionResult, 0)
	for _, report := range s.agentActivity.LiveReportsForWorkspace(summary.WorktreePath, liveKeys) {
		live, ok := liveByKey[report.RuntimeSessionKey]
		if !ok {
			continue
		}
		agent, ok := reportedAgent(report, live)
		if !ok {
			continue
		}
		result := AgentSessionResult{
			Agent: agent, SessionID: report.SessionID,
			RuntimeSessionKey: report.RuntimeSessionKey, TargetKey: live.TargetKey,
			State: report.State, UpdatedAt: report.UpdatedAt.UTC(),
		}
		if attempt, found := s.initialMessageAttempt(
			summary.ID, report.RuntimeSessionKey,
		); found && attempt.TargetKey == live.TargetKey {
			message := initialMessageAttemptResult(attempt)
			result.InitialMessage = &message
		}
		results = append(results, result)
	}
	slices.SortFunc(results, func(a, b AgentSessionResult) int {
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
	})
	return results, nil
}

// reportedAgent accepts hook reports from supported coding agents on terminal
// runtimes and ACP owner reports on ACP runtimes.
func reportedAgent(report agentactivity.Report, live localruntime.SessionInfo) (string, bool) {
	if live.Kind == localruntime.LaunchTargetACP {
		return report.Agent, report.Agent == localruntime.ACPActivityAgent
	}
	agent, err := agenthook.ParseAgent(report.Agent)
	if err != nil {
		return "", false
	}
	return string(agent), true
}

func initialMessageAttemptResult(attempt initialMessageAttempt) InitialMessageResult {
	result := InitialMessageResult{
		TargetKey: attempt.TargetKey, State: attempt.State,
		MessageBytes: len(attempt.Message), ReservedAt: attempt.ReservedAt.UTC(),
	}
	if attempt.DeliveredAt != nil {
		deliveredAt := attempt.DeliveredAt.UTC()
		result.DeliveredAt = &deliveredAt
	}
	return result
}

func initialMessageResultResponse(result InitialMessageResult) *agentInitialMessageStatusResponse {
	return &agentInitialMessageStatusResponse{
		TargetKey: result.TargetKey, State: result.State,
		MessageBytes: result.MessageBytes, ReservedAt: result.ReservedAt,
		DeliveredAt: result.DeliveredAt,
	}
}
