package mcpserver

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type (
	workspaceScopeKey     struct{}
	workspaceTargetsInput struct {
		WorkspaceID *string                     `json:"workspace_id,omitempty" jsonschema:"omit in Forge ACP sessions"`
		Source      *workspaceLookupSourceInput `json:"source,omitempty" jsonschema:"instead of workspace_id outside Forge ACP sessions"`
	}
	workspaceLookupSourceInput struct {
		Type  string                    `json:"type" jsonschema:"item, adhoc or kata"`
		Item  *itemRefInput             `json:"item,omitempty"`
		AdHoc *adHocWorkspaceSource     `json:"adhoc,omitempty"`
		Kata  *workspaceLookupKataInput `json:"kata,omitempty"`
	}
	workspaceLookupKataInput struct {
		DaemonID   string `json:"daemon_id"`
		IssueUID   string `json:"issue_uid"`
		ProjectUID string `json:"project_uid,omitempty" jsonschema:"optional hint only; tasks can move between projects"`
	}
)

type addWorkspaceTargetInput struct {
	WorkspaceID string       `json:"workspace_id,omitempty"`
	Item        itemRefInput `json:"item"`
	URL         string       `json:"url" jsonschema:"canonical URL"`
}
type addWorkspaceKataTargetInput struct {
	WorkspaceID string `json:"workspace_id,omitempty"`
	DaemonID    string `json:"daemon_id"`
	ProjectUID  string `json:"project_uid"`
	IssueUID    string `json:"issue_uid"`
}
type removeWorkspaceTargetInput struct {
	WorkspaceID string `json:"workspace_id,omitempty"`
	Type        string `json:"type" jsonschema:"pr, issue or kata"`
	TargetID    int64  `json:"target_id" jsonschema:"from kenn_forge_list_workspace_targets"`
}
type removeWorkspaceTargetOutput struct {
	Removed bool `json:"removed"`
}

func workspaceScope(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	if scoped, _ := ctx.Value(workspaceScopeKey{}).(string); scoped != "" {
		if id != "" && id != scoped {
			return "", errors.New("workspace_id does not match this ACP session")
		}
		id = scoped
	}
	if id == "" {
		return "", errors.New("workspace_id is required outside a Forge ACP session")
	}
	return id, nil
}

// Workspace target results use an open object schema: repository identities add
// fields during JSON marshaling that Go struct schema inference cannot see.
// A successful tracking write must not fail on additional response properties.
func (s *Server) registerWorkspaceTargetTools() {
	addTool(s.mcp, &mcp.Tool{Name: "kenn_forge_add_workspace_target", OutputSchema: map[string]any{"type": "object"}, Description: "Track a PR or issue right after you create it or start work on it; every PR in a stack. The workspace's own item is already tracked. A successful add needs no confirming list. Tracking never changes the workspace owner or push destination."}, wrapTool(s.addWorkspaceTarget))
	addTool(s.mcp, &mcp.Tool{Name: "kenn_forge_list_workspace_targets", OutputSchema: map[string]any{"type": "object"}, Description: "List this workspace's owning item and tracked PRs, issues and Kata tasks; when you do not know which PR or issue this workspace is for, call it instead of gh pr view. Outside Forge ACP sessions, pass source instead of workspace_id for visible local catalog matches. Use type item for a repository-qualified PR or issue (owner, branch association, tracked), adhoc for an exact recorded branch in a repository (checkout or requested), or kata for daemon_id and issue_uid (owner, tracked, inherited). No Git, task hydration or runtime attachment."}, wrapTool(s.listWorkspaceTargets))
	addTool(s.mcp, &mcp.Tool{Name: "kenn_forge_remove_workspace_target", Description: "Remove an explicit tracking link by type and ID; never closes the item."}, wrapTool(s.removeWorkspaceTarget))
}

// Refresh the catalog at each HTTP request so adding or removing Kata configuration
// changes tools/list without restarting Forge. Tool execution also checks availability.
func (s *Server) syncKataTargetTool() {
	s.kataToolMu.Lock()
	defer s.kataToolMu.Unlock()
	available := s.backend.KataTargetsAvailable()
	if available == s.kataToolEnabled {
		return
	}
	if available {
		addTool(s.mcp, &mcp.Tool{Name: "kenn_forge_add_workspace_kata_target", OutputSchema: map[string]any{"type": "object"}, Description: "Track a Kata task. daemon_id is Forge's Kata daemon ID (not kata's instance_uid or storage_id) from the workspace context or a listed Kata target; a wrong ID is rejected with an error listing the configured IDs."}, wrapTool(s.addWorkspaceKataTarget))
	} else {
		s.mcp.RemoveTools("kenn_forge_add_workspace_kata_target")
	}
	s.kataToolEnabled = available
}

func (s *Server) addWorkspaceTarget(ctx context.Context, in addWorkspaceTargetInput) (WorkspaceTarget, error) {
	id, err := workspaceScope(ctx, in.WorkspaceID)
	if err != nil {
		return WorkspaceTarget{}, err
	}
	item, err := s.itemIdentity(ctx, in.Item, "item.")
	if err != nil {
		return WorkspaceTarget{}, err
	}
	return s.backend.AddWorkspaceTarget(ctx, id, WorkspaceTargetRequest{Item: item, URL: strings.TrimSpace(in.URL)})
}

func (s *Server) addWorkspaceKataTarget(ctx context.Context, in addWorkspaceKataTargetInput) (WorkspaceTarget, error) {
	id, err := workspaceScope(ctx, in.WorkspaceID)
	if err != nil {
		return WorkspaceTarget{}, err
	}
	return s.backend.AddWorkspaceTarget(ctx, id, WorkspaceTargetRequest{Kata: &WorkspaceKataTarget{DaemonID: in.DaemonID, ProjectUID: in.ProjectUID, IssueUID: in.IssueUID}})
}

// NewWorkspaceLookupResult echoes catalog identity without promoting a
// possibly outdated Kata project hint to a verified task location.
func NewWorkspaceLookupResult(query WorkspaceLookupQuery) WorkspaceLookupResult {
	out := WorkspaceLookupResult{
		Scope: "local", Evidence: "catalog", ObservedAt: formatMCPTime(time.Now()),
		Matches: []WorkspaceMatch{}, Unknowns: []string{},
	}
	switch {
	case query.Item != nil:
		out.Source = workspaceLookupSourceInput{Type: "item", Item: new(spawnItemInput(*query.Item))}
	case query.Repo != nil:
		out.Source = workspaceLookupSourceInput{Type: "adhoc", AdHoc: &adHocWorkspaceSource{Repo: spawnRepoInput(*query.Repo), Branch: query.Branch}}
	case query.Kata != nil:
		out.Source = workspaceLookupSourceInput{Type: "kata", Kata: &workspaceLookupKataInput{DaemonID: query.Kata.DaemonID, IssueUID: query.Kata.IssueUID}}
		out.Unknowns = []string{"task_unverified"}
	}
	return out
}

func (s *Server) workspaceLookupQuery(ctx context.Context, source workspaceLookupSourceInput) (WorkspaceLookupQuery, error) {
	var query WorkspaceLookupQuery
	switch strings.ToLower(strings.TrimSpace(source.Type)) {
	case "item":
		if source.Item == nil || source.AdHoc != nil || source.Kata != nil {
			return query, FieldError("source", "source requires only an item")
		}
		item, err := s.itemIdentity(ctx, *source.Item, "source.item.")
		if err != nil {
			return query, err
		}
		query.Item = &item
	case "adhoc":
		if source.AdHoc == nil || source.Item != nil || source.Kata != nil || strings.TrimSpace(source.AdHoc.Branch) == "" {
			return query, FieldError("source", "source requires only an adhoc repository and branch")
		}
		repo, err := source.AdHoc.Repo.normalize("source.adhoc.repo.")
		if err != nil {
			return query, err
		}
		repo, err = s.resolveRepositoryKey(ctx, repo)
		if err != nil {
			return query, err
		}
		query.Repo = &repo
		query.Branch = strings.TrimSpace(source.AdHoc.Branch)
	case "kata":
		if source.Kata == nil || source.Item != nil || source.AdHoc != nil {
			return query, FieldError("source", "source requires only a Kata task")
		}
		query.Kata = &WorkspaceKataTarget{DaemonID: strings.TrimSpace(source.Kata.DaemonID), IssueUID: strings.TrimSpace(source.Kata.IssueUID)}
		if query.Kata.DaemonID == "" || query.Kata.IssueUID == "" {
			return query, FieldError("source.kata", "source.kata requires daemon_id and issue_uid")
		}
	default:
		return query, FieldError("source.type", "source.type must be item, adhoc or kata")
	}
	return query, nil
}

func (s *Server) listWorkspaceTargets(ctx context.Context, in workspaceTargetsInput) (WorkspaceTargets, error) {
	if in.Source != nil {
		if scoped, _ := ctx.Value(workspaceScopeKey{}).(string); scoped != "" || in.WorkspaceID != nil {
			return WorkspaceTargets{}, FieldError("source", "source cannot be used with workspace_id or in a Forge ACP session")
		}
		query, err := s.workspaceLookupQuery(ctx, *in.Source)
		if err != nil {
			return WorkspaceTargets{}, err
		}
		lookup, err := s.backend.LookupWorkspaces(ctx, query)
		if err != nil {
			return WorkspaceTargets{}, err
		}
		return WorkspaceTargets{Targets: []WorkspaceTarget{}, KataAvailable: s.backend.KataTargetsAvailable(), Lookup: &lookup}, nil
	}
	var workspaceID string
	if in.WorkspaceID != nil {
		workspaceID = *in.WorkspaceID
	}
	id, err := workspaceScope(ctx, workspaceID)
	if err != nil {
		return WorkspaceTargets{}, err
	}
	return s.backend.ListWorkspaceTargets(ctx, id)
}

func (s *Server) removeWorkspaceTarget(ctx context.Context, in removeWorkspaceTargetInput) (removeWorkspaceTargetOutput, error) {
	id, err := workspaceScope(ctx, in.WorkspaceID)
	if err != nil {
		return removeWorkspaceTargetOutput{}, err
	}
	err = s.backend.RemoveWorkspaceTarget(ctx, id, in.Type, in.TargetID)
	return removeWorkspaceTargetOutput{Removed: err == nil}, err
}
