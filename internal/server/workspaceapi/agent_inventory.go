package workspaceapi

import (
	"context"
	"slices"
	"strings"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

type WorkspaceAgentReports struct {
	WorkspaceID string
	Sessions    []AgentSessionResult
	Incomplete  bool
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
	stored, storedErr := h.workspaces.AllRuntimeSessions(ctx)
	reports, complete := h.agentActivity.ReportsByRuntime()
	byWorkspace := make(map[string][]db.WorkspaceRuntimeSession)
	for _, row := range h.retainedRuntimeSessions(stored) {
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
			Incomplete:  storedErr != nil || !complete || strings.TrimSpace(ws.WorktreePath) == "",
		}
		sessions := mergeStoredRuntimeSessions(h.RuntimeSnapshot(ws.ID), byWorkspace[ws.ID])
		for _, info := range sessions {
			if !info.Kind.IsAgent() || info.Status == localruntime.SessionStatusExited {
				continue
			}
			latest := AgentSessionResult{RuntimeSessionKey: info.Key}
			var mirror *db.ExternalAgentSession
			if info.Kind == localruntime.LaunchTargetACP && len(reports[info.Key]) > 0 {
				mirror, err = h.db.GetExternalAgentSessionByRuntimeKey(ctx, info.Key)
				if err != nil {
					w.Incomplete = true
				}
			}
			for _, report := range reports[info.Key] {
				if !agentactivity.SameWorkspace(ws.WorktreePath, report.CWD) || !report.UpdatedAt.After(latest.UpdatedAt) {
					continue
				}
				if mirror != nil && mirror.HandedOffAt == nil {
					if mirror.WorkspaceID != ws.ID || report.Agent != mirror.Agent || report.SessionID != mirror.SessionID {
						continue
					}
				} else if info.Kind == localruntime.LaunchTargetT3Code && report.Agent == "t3code" {
					if report.SessionID != info.T3CodeThreadID {
						continue
					}
				} else if _, ok := reportedAgent(report, info); !ok {
					continue
				}
				latest.State, latest.UpdatedAt = report.State, report.UpdatedAt.UTC()
			}
			w.Sessions = append(w.Sessions, latest)
		}
		slices.SortFunc(w.Sessions, func(a, b AgentSessionResult) int { return strings.Compare(a.RuntimeSessionKey, b.RuntimeSessionKey) })
		out = append(out, w)
	}
	return out, ctx.Err()
}
