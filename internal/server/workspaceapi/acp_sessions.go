package workspaceapi

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

type listWorkspaceACPSessionsInput struct {
	ID        string `path:"id"`
	TargetKey string `query:"target_key" required:"true" doc:"ACP agent target whose sessions to list."`
}

// WorkspaceACPSessionResponse is one session an ACP agent keeps for the
// workspace's worktree.
type WorkspaceACPSessionResponse struct {
	SessionID string     `json:"session_id" doc:"The agent's session ID; pass it as acp_session_id to resume the session in a new chat."`
	Title     string     `json:"title,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty" doc:"When the agent last updated the session, if it says."`
}

// WorkspaceACPSessionsResponse lists the sessions a chat can resume.
type WorkspaceACPSessionsResponse struct {
	Sessions []WorkspaceACPSessionResponse `json:"sessions"`
}

type listWorkspaceACPSessionsOutput struct {
	Body WorkspaceACPSessionsResponse
}

// listWorkspaceACPSessions lists the sessions an ACP agent keeps for the
// workspace's worktree, from any client, that no chat of the workspace holds.
func (s *Handler) listWorkspaceACPSessions(
	ctx context.Context,
	input *listWorkspaceACPSessionsInput,
) (*listWorkspaceACPSessionsOutput, error) {
	summary, err := s.getReadyRuntimeWorkspace(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	targetKey := strings.TrimSpace(input.TargetKey)
	if s.runtime == nil {
		return nil, httpapi.ServiceUnavailable("workspace runtime not configured")
	}
	chats, err := s.heldWorkspaceChats(ctx, summary, targetKey)
	if err != nil {
		return nil, err
	}
	sessions, err := s.runtime.ListACPSessions(ctx, summary.ID, summary.WorktreePath, targetKey, chats)
	if err != nil {
		return nil, acpSessionsError(err)
	}
	output := &listWorkspaceACPSessionsOutput{}
	output.Body.Sessions = make([]WorkspaceACPSessionResponse, 0, len(sessions))
	for _, session := range sessions {
		response := WorkspaceACPSessionResponse{SessionID: session.SessionID, Title: session.Title}
		if !session.UpdatedAt.IsZero() {
			updated := session.UpdatedAt.UTC()
			response.UpdatedAt = &updated
		}
		output.Body.Sessions = append(output.Body.Sessions, response)
	}
	return output, nil
}

// workspaceChats returns the workspace's stored ACP chats and the sessions
// its mirrored chats follow. Their records, not a leftover saved session,
// decide which agent sessions the workspace holds: a chat forgotten after its
// agent exited no longer holds one.
func (s *Handler) workspaceChats(ctx context.Context, workspaceID string) (localruntime.ACPWorkspaceChats, error) {
	var chats localruntime.ACPWorkspaceChats
	if s.db == nil {
		return chats, nil
	}
	rows, err := s.db.ListWorkspaceRuntimeSessions(ctx, workspaceID)
	if err != nil {
		return chats, httpapi.Internal("list workspace chats: " + err.Error())
	}
	for _, row := range rows {
		if localruntime.LaunchTargetKind(strings.TrimSpace(row.Kind)) != localruntime.LaunchTargetACP {
			continue
		}
		chats.Keys = append(chats.Keys, row.SessionKey)
		mirrored, err := s.db.GetExternalAgentSessionByRuntimeKey(ctx, row.SessionKey)
		if err != nil {
			return chats, httpapi.Internal("read mirrored chat: " + err.Error())
		}
		if mirrored != nil {
			chats.Mirrored = append(chats.Mirrored, mirrored.SessionID)
		}
	}
	return chats, nil
}

// heldWorkspaceChats returns the workspace's stored chats plus active external
// sessions (live processes or T3 Code-owned threads) that still hold a native
// session in this workspace or worktree. Resume and listing use this so Forge
// never opens a second agent on a session T3 Code or another external host
// still owns, even after its mirrored chat tab was closed or before adoption.
func (s *Handler) heldWorkspaceChats(ctx context.Context, summary *db.WorkspaceSummary, targetKey string) (localruntime.ACPWorkspaceChats, error) {
	workspaceID, worktreePath := summary.ID, summary.WorktreePath
	chats, err := s.workspaceChats(ctx, workspaceID)
	if err != nil || s.db == nil {
		return chats, err
	}
	registrations, err := s.db.ListExternalAgentRegistrations(ctx)
	if err != nil {
		return chats, httpapi.Internal("read external agent registrations failed")
	}
	var registered map[externalSessionID]bool
	if len(registrations) > 0 {
		repos, err := s.workspaceRegistrationRepositories(ctx, &summary.Workspace, summary.RepoKey)
		if err != nil {
			return chats, httpapi.Internal("read workspace repository failed")
		}
		target, _ := workspaceRuntimeTarget(s.runtime, targetKey)
		registered = make(map[externalSessionID]bool, len(registrations))
		chats.External = make(map[string]string)
		for _, r := range registrations {
			if !slices.Contains(repos, r.Repo) {
				continue
			}
			matches := registrationTarget(target, r.Agent)
			registered[externalSessionID{r.Agent, r.SessionID}] = matches
			if matches {
				chats.External[r.SessionID] = ""
			}
		}
	}
	active, err := s.db.ListActiveExternalAgentSessions(ctx)
	if err != nil {
		return chats, httpapi.Internal("list active external sessions: " + err.Error())
	}
	for _, session := range active {
		if matches, known := registered[externalSessionID{session.Agent, session.SessionID}]; known {
			// Only add the owner label to a matching registered agent.
			if !matches || session.T3CodeThreadID == "" {
				continue
			}
		} else if session.T3CodeThreadID == "" && externalProcessGone(session) {
			continue
		}
		if session.WorkspaceID == workspaceID || sameOrSubdirWorkspace(session.CWD, worktreePath) {
			if chats.External == nil {
				chats.External = make(map[string]string)
			}
			if session.T3CodeThreadID != "" {
				chats.External[session.SessionID] = "T3 Code"
			} else if _, ok := chats.External[session.SessionID]; !ok {
				chats.External[session.SessionID] = ""
			}
		}
	}
	// A thread Forge launched in T3 Code saves its agent's conversation on
	// its runtime row, not as an external session, and T3 Code still owns
	// that conversation, even while its agent is idle.
	if s.workspaces != nil {
		stored, err := s.workspaces.RuntimeSessionsForWorkspace(ctx, workspaceID)
		if err != nil {
			return chats, httpapi.Internal("list runtime sessions: " + err.Error())
		}
		// The row saves the thread's own conversation; an agent it starts in
		// the same worktree reports under the same session, so live activity
		// adds those.
		var held []string
		var keys []string
		for _, item := range stored {
			if item.Kind != string(localruntime.LaunchTargetT3Code) {
				continue
			}
			keys = append(keys, item.SessionKey)
			if item.ConversationID != "" {
				held = append(held, item.ConversationID)
			}
		}
		if s.agentActivity != nil {
			for _, report := range s.agentActivity.LiveReportsForWorkspace(worktreePath, keys) {
				held = append(held, report.SessionID)
			}
		}
		for _, id := range held {
			if chats.External == nil {
				chats.External = make(map[string]string)
			}
			chats.External[id] = "T3 Code"
		}
	}
	return chats, nil
}

func sameOrSubdirWorkspace(cwd, worktreePath string) bool {
	target, errA := canonicalExternalPath(cwd)
	root, errB := canonicalExternalPath(worktreePath)
	if errA != nil || errB != nil {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func canonicalExternalPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("empty path")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return abs, nil
}

func acpSessionsError(err error) error {
	if errors.Is(err, localruntime.ErrACPCannotListSessions) {
		return httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), nil)
	}
	return workspaceRuntimeLaunchError(err)
}
