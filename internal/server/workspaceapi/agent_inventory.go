package workspaceapi

import (
	"context"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

type WorkspaceAgentReports struct {
	WorkspaceID string
	Agents      []AgentReport
	Incomplete  bool
}

// AgentReport is one agent runtime and its last matching report. Agent, State
// and UpdatedAt are empty when there is none.
type AgentReport struct {
	Runtime   localruntime.SessionInfo
	Agent     string
	State     agentactivity.State
	UpdatedAt time.Time
}

// ListAllWorkspaceAgentSessions reads the local workspace list without opening
// chats. GetWorkspaceRuntimeService would attach ACP owners even for a non-viewer.
func (h *Handler) ListAllWorkspaceAgentSessions(ctx context.Context) ([]WorkspaceAgentReports, error) {
	if h.workspaces == nil || h.runtime == nil || h.db == nil {
		return nil, httpapi.ServiceUnavailable("workspace agent sessions not configured")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	summaries, err := h.workspaces.ListSummaries(ctx)
	if err != nil {
		return nil, httpapi.Internal("list local workspaces failed")
	}
	stored, err := h.workspaces.AllRuntimeSessions(ctx)
	if err != nil {
		return nil, httpapi.Internal("list workspace runtime sessions failed")
	}
	reports, complete := h.agentActivity.ReportsByRuntime()
	byWorkspace := make(map[string][]db.WorkspaceRuntimeSession)
	for _, row := range stored {
		byWorkspace[row.WorkspaceID] = append(byWorkspace[row.WorkspaceID], row)
		// Nested agents can inherit a terminal key or T3 Code thread.
		// The thread's own reports use the thread ID, checked below.
		if reports != nil && row.ConversationID != "" && row.Kind != string(localruntime.LaunchTargetACP) {
			reports[row.SessionKey] = slices.DeleteFunc(reports[row.SessionKey], func(r agentactivity.Report) bool {
				if row.Kind == string(localruntime.LaunchTargetT3Code) && r.Agent == row.Kind {
					return false
				}
				return r.SessionID != row.ConversationID || r.Agent != row.ConversationAgent
			})
		}
	}
	out := make([]WorkspaceAgentReports, 0, len(summaries))
	slices.SortFunc(summaries, func(a, b db.WorkspaceSummary) int { return strings.Compare(a.ID, b.ID) })
	for _, ws := range summaries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		w := WorkspaceAgentReports{
			WorkspaceID: ws.ID,
			Incomplete:  !complete || strings.TrimSpace(ws.WorktreePath) == "",
		}
		sessions := h.withStoredRuntimeSessions(ctx, h.runtime.ListSessions(ws.ID), byWorkspace[ws.ID])
		for _, info := range sessions {
			if !info.Kind.IsAgent() || info.Status == localruntime.SessionStatusExited {
				continue
			}
			latest := AgentReport{Runtime: info}
			var mirror *db.ExternalAgentSession
			if info.Kind == localruntime.LaunchTargetACP && len(reports[info.Key]) > 0 {
				mirror, err = h.db.GetExternalAgentSessionByRuntimeKey(ctx, info.Key)
				if err != nil {
					return nil, httpapi.Internal("read mirrored chat: " + err.Error())
				}
			}
			for _, report := range reports[info.Key] {
				if !agentactivity.SameWorkspace(ws.WorktreePath, report.CWD) {
					continue
				}
				pending := false
				if mirror != nil && mirror.HandedOffAt == nil {
					if mirror.WorkspaceID != ws.ID || report.Agent != mirror.Agent || report.SessionID != mirror.SessionID {
						continue
					}
				} else if info.Kind == localruntime.LaunchTargetT3Code && report.Agent == "t3code" {
					if report.SessionID != info.T3CodeThreadID {
						continue
					}
					// The thread's report stands until T3 Code clears the request.
					// The native agent's hooks can report other work meanwhile.
					pending = report.State == agentactivity.StateApproval || report.State == agentactivity.StateInput
				} else if _, ok := reportedAgent(report, info); !ok {
					continue
				}
				if !pending && !report.UpdatedAt.After(latest.UpdatedAt) {
					continue
				}
				latest.Agent, latest.State, latest.UpdatedAt = report.Agent, report.State, report.UpdatedAt.UTC()
				if pending {
					break
				}
			}
			w.Agents = append(w.Agents, latest)
		}
		slices.SortFunc(w.Agents, func(a, b AgentReport) int { return strings.Compare(a.Runtime.Key, b.Runtime.Key) })
		out = append(out, w)
	}
	return out, ctx.Err()
}
