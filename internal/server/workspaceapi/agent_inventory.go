package workspaceapi

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace/agentinventory"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// AgentInventory reads the connected node without opening a workspace. The
// interactive runtime lookup reattaches ACP owners and refreshes targets.
func (h *Handler) AgentInventory(ctx context.Context) (agentinventory.Snapshot, error) {
	var out agentinventory.Snapshot
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if h == nil || h.db == nil || h.runtime == nil {
		return out, httpapi.ServiceUnavailable("workspace agent inventory not configured")
	}
	summaries, err := h.db.ListWorkspaceSummaries(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, httpapi.Internal("list local workspaces failed")
	}
	slices.SortFunc(summaries, func(a, b db.WorkspaceSummary) int { return strings.Compare(a.ID, b.ID) })
	stored, storedErr := h.db.ListAllWorkspaceRuntimeSessions(ctx)
	external, externalErr := h.db.ListMirroredAgentSessions(ctx)
	reports, partial, reportErr := h.agentActivity.SnapshotReports(ctx)
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if externalErr != nil {
		out.Unknowns = append(out.Unknowns, "adoptions_unavailable")
	}
	var reportGap string
	switch {
	case reportErr != nil:
		reportGap = "reports_unavailable"
	case partial:
		reportGap = "reports_partial"
	}
	if reportGap != "" {
		out.Unknowns = append(out.Unknowns, reportGap)
	}
	if storedErr != nil {
		out.Unknowns = append(out.Unknowns, "stored_unavailable")
	}

	liveByWorkspace := make(map[string][]localruntime.SessionInfo)
	for _, live := range h.runtime.SnapshotSessions() {
		liveByWorkspace[live.WorkspaceID] = append(liveByWorkspace[live.WorkspaceID], live)
	}
	storedByWorkspace := make(map[string][]db.WorkspaceRuntimeSession)
	conversations := make(map[string]db.RuntimeConversation)
	for _, row := range h.retainedRuntimeSessions(stored) {
		storedByWorkspace[row.WorkspaceID] = append(storedByWorkspace[row.WorkspaceID], row)
		if row.ConversationID != "" {
			conversations[row.SessionKey] = db.RuntimeConversation{Agent: row.ConversationAgent, ID: row.ConversationID}
		}
	}
	adopted := make(map[string]db.ExternalAgentSession)
	for _, row := range external {
		adopted[row.RuntimeSessionKey] = row
	}
	byRuntime := make(map[string][]agentactivity.Report)
	for _, report := range reports {
		byRuntime[report.RuntimeSessionKey] = append(byRuntime[report.RuntimeSessionKey], report)
	}
	for _, ws := range summaries {
		if err := ctx.Err(); err != nil {
			return agentinventory.Snapshot{}, err
		}
		w := agentinventory.Workspace{WorkspaceID: ws.ID, Unknowns: slices.Clone(out.Unknowns)}
		w.Associations = inventoryAssociations(ws, h.executionWorker.Enabled)
		if len(w.Associations) == 0 {
			w.Unknowns = append(w.Unknowns, "association_unknown")
		}
		if strings.TrimSpace(ws.WorktreePath) == "" {
			w.Unknowns = append(w.Unknowns, "worktree_unavailable")
		}
		slices.Sort(w.Unknowns)
		live := liveByWorkspace[ws.ID]
		attached := make(map[string]bool, len(live))
		for _, info := range live {
			attached[info.Key] = true
		}
		for _, info := range mergeStoredRuntimeSessions(live, storedByWorkspace[ws.ID]) {
			if !info.Kind.IsAgent() || info.Status == localruntime.SessionStatusExited {
				continue
			}
			if !attached[info.Key] {
				info.Status = "unknown"
				if parked, ok := h.runtime.ParkedSession(info.Key); ok && parked.WorkspaceID == ws.ID {
					info.Status = localruntime.SessionStatusParked
				}
			}
			origin := "unknown"
			mirror := adopted[info.Key]
			switch {
			case info.Kind == localruntime.LaunchTargetT3Code && info.T3CodeThreadID != "":
				origin = "t3code"
			case mirror.WorkspaceID == ws.ID && info.Kind == localruntime.LaunchTargetACP:
				origin = "external"
			case info.Kind == localruntime.LaunchTargetAgent ||
				(info.Kind == localruntime.LaunchTargetACP && externalErr == nil):
				// Only ACP chats can mirror external agents. The runtime
				// record still identifies the origin after a daemon restart.
				origin = "forge"
			}
			conversation := conversations[info.Key]
			if origin == "external" {
				conversation = db.RuntimeConversation{Agent: mirror.Agent, ID: mirror.SessionID}
			}
			w.Agents = append(w.Agents, observeAgent(ws.WorktreePath, info, origin, conversation, byRuntime[info.Key], reportGap))
		}
		slices.SortFunc(w.Agents, func(a, b agentinventory.Agent) int {
			return strings.Compare(a.RuntimeSessionKey, b.RuntimeSessionKey)
		})
		out.Workspaces = append(out.Workspaces, w)
	}
	out.ObservedAt = h.now().UTC()
	return out, ctx.Err()
}

// A target can be user-configured, including a path. Only expose simple IDs.
var inventoryTargetKey = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9._-]*$`)

func observeAgent(
	cwd string, info localruntime.SessionInfo, origin string, conversation db.RuntimeConversation,
	reports []agentactivity.Report, reportGap string,
) agentinventory.Agent {
	a := agentinventory.Agent{
		RuntimeSessionKey: info.Key, Kind: string(info.Kind), Status: string(info.Status),
		Origin: origin, State: "unknown",
	}
	if inventoryTargetKey.MatchString(info.TargetKey) {
		a.TargetKey = info.TargetKey
	}
	if info.Status == "unknown" {
		a.Unknowns = append(a.Unknowns, "stored_only")
	}
	if strings.TrimSpace(cwd) == "" {
		a.Unknowns = append(a.Unknowns, "worktree_unavailable")
		return a
	}
	// A mirrored chat gets hooks from the external agent, not an ACP owner.
	if origin == "external" {
		info.Kind = localruntime.LaunchTargetAgent
	}
	var matches []agentactivity.Report
	var thread agentactivity.Report
	for _, report := range reports {
		if !agentactivity.SameWorkspace(cwd, report.CWD) {
			continue
		}
		if origin == "t3code" && report.Agent == "t3code" {
			if report.SessionID == info.T3CodeThreadID {
				thread = report
			}
			continue
		}
		agent, ok := reportedAgent(report, info)
		if !ok {
			continue
		}
		// A nested agent inherits its parent's runtime key. The saved
		// conversation identifies the parent even after its hook file is gone.
		if info.Kind != localruntime.LaunchTargetACP && conversation.ID != "" &&
			(agent != conversation.Agent || report.SessionID != conversation.ID) {
			continue
		}
		report.Agent = agent
		matches = append(matches, report)
	}
	// A T3 Code thread report and a hook describe the same runtime with
	// different native IDs. Prefer the latest verified observation.
	var report agentactivity.Report
	if len(matches) > 0 && singleConversation(matches) {
		report = matches[0]
	}
	if !thread.UpdatedAt.IsZero() && !thread.UpdatedAt.Before(report.UpdatedAt) {
		report = thread
	}
	switch {
	case !report.UpdatedAt.IsZero():
		at := report.UpdatedAt.UTC()
		a.Agent, a.State, a.LastActivityAt = report.Agent, string(report.State), &at
	case len(matches) > 0:
		a.Unknowns = append(a.Unknowns, "ambiguous_report")
	default:
		if reportGap == "" {
			reportGap = "no_report"
		}
		a.Unknowns = append(a.Unknowns, reportGap)
	}
	slices.Sort(a.Unknowns)
	return a
}

func inventoryAssociations(ws db.WorkspaceSummary, worker bool) []agentinventory.Association {
	var items []agentinventory.Association
	if ws.ItemType == db.WorkspaceItemTypeKataTask && ws.KataMetadata != nil && db.KataWorkspaceItemKey(*ws.KataMetadata) != "" {
		k := ws.KataMetadata
		items = append(items, agentinventory.Association{Type: "kata", DaemonID: k.DaemonID, ProjectUID: k.ProjectUID, IssueUID: k.IssueUID})
	}
	// The bulk local query lacks the execution worker's hub visibility overlay.
	if worker {
		return items
	}
	repo := agentinventory.Association{Provider: ws.Platform, PlatformHost: ws.PlatformHost, RepoKey: ws.RepoKey}
	if ws.ItemType == db.WorkspaceItemTypeAdHoc {
		if !ws.RepoKey.IsZero() && ws.SourceItemVisible {
			repo.Type = "adhoc"
			items = append(items, repo)
		} else if ws.ProjectID != "" {
			items = append(items, agentinventory.Association{Type: "adhoc", ProjectID: ws.ProjectID})
		}
	}
	if ws.RepoKey.IsZero() {
		return items
	}
	own, ok := ownWorkspaceSubjectKey(ws)
	if ok && ws.SourceItemVisible {
		repo.Type = "issue"
		if own.ItemType == db.WorkspaceItemTypePullRequest {
			repo.Type = "pr"
		}
		repo.Number = own.ItemNumber
		items = append(items, repo)
	}
	if pr, ok := resolvedWorkspaceSubjectKey(ws); ok && pr != own {
		repo.Type, repo.Number = "pr", pr.ItemNumber
		items = append(items, repo)
	}
	return items
}
