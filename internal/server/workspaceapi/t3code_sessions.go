package workspaceapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/t3code"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

func (s *Handler) launchT3CodeWorkspaceSession(
	ctx context.Context,
	summary *db.WorkspaceSummary,
	target localruntime.LaunchTarget,
	displayRegion string,
	initialMessage string,
) (localruntime.SessionInfo, error) {
	if s.t3Code == nil {
		return localruntime.SessionInfo{}, httpapi.ServiceUnavailable("T3 Code integration is not configured")
	}
	res, err := s.t3Code.LaunchThread(ctx, t3code.LaunchThreadRequest{
		WorktreePath:   summary.WorktreePath,
		Branch:         summary.WorkspaceBranch,
		Title:          workspaceT3ThreadTitle(summary),
		RepoOwner:      summary.RepoOwner,
		RepoName:       summary.RepoName,
		InitialMessage: initialMessage,
		T3CodeHome:     target.Env["T3CODE_HOME"],
		Command:        target.Command,
	})
	if err != nil {
		if errors.Is(err, t3code.ErrServerUnavailable) || errors.Is(err, t3code.ErrCLIUnavailable) {
			return localruntime.SessionInfo{}, httpapi.ServiceUnavailable(err.Error())
		}
		return localruntime.SessionInfo{}, httpapi.Internal("launch T3 Code thread: " + err.Error())
	}
	key, err := localruntime.NewSessionKey(summary.ID)
	if err != nil {
		return localruntime.SessionInfo{}, httpapi.Internal("allocate T3 Code session key: " + err.Error())
	}
	label := strings.TrimSpace(target.Label)
	if label == "" {
		label = target.Key
	}
	session := localruntime.SessionInfo{
		Key:                    key,
		WorkspaceID:            summary.ID,
		TargetKey:              target.Key,
		Label:                  label,
		Kind:                   localruntime.LaunchTargetT3Code,
		Status:                 localruntime.SessionStatusRunning,
		CreatedAt:              s.now().UTC(),
		T3CodeEnvironmentID:    res.EnvironmentID,
		T3CodeThreadID:         res.ThreadID,
		InitialMessageProvided: strings.TrimSpace(initialMessage) != "",
	}
	session.DisplayRegion = normalizeRuntimeDisplayRegion(displayRegion, session)
	if err := s.recordRuntimeSession(ctx, summary.ID, session, "session"); err != nil {
		return localruntime.SessionInfo{}, err
	}
	s.invalidateWorkspaceEnrichment(summary.ID)
	if session.InitialMessageProvided {
		s.reserveInitialMessageAttempt(summary.ID, session.Key, initialMessageAttempt{
			TargetKey: target.Key, Message: initialMessage,
		})
		s.finishInitialMessageAttempt(summary.ID, session.Key, initialMessageDelivered)
	}
	return session, nil
}

func workspaceT3ThreadTitle(summary *db.WorkspaceSummary) string {
	if summary == nil {
		return "Forge workspace"
	}
	repo := strings.Trim(summary.RepoOwner+"/"+summary.RepoName, "/")
	switch {
	case summary.ItemType == db.WorkspaceItemTypePullRequest && summary.ItemNumber > 0:
		if repo != "" {
			return fmt.Sprintf("%s #%d", repo, summary.ItemNumber)
		}
		return fmt.Sprintf("PR #%d", summary.ItemNumber)
	case summary.ItemType == db.WorkspaceItemTypeIssue && summary.ItemNumber > 0:
		if repo != "" {
			return fmt.Sprintf("%s #%d", repo, summary.ItemNumber)
		}
		return fmt.Sprintf("Issue #%d", summary.ItemNumber)
	case strings.TrimSpace(summary.WorkspaceBranch) != "":
		if repo != "" {
			return fmt.Sprintf("%s (%s)", repo, summary.WorkspaceBranch)
		}
		return summary.WorkspaceBranch
	case repo != "":
		return repo
	default:
		return "Forge workspace"
	}
}

func (s *Handler) storedT3CodeSession(
	ctx context.Context, workspaceID, sessionKey string,
) (*db.WorkspaceRuntimeSession, error) {
	if s.workspaces == nil || sessionKey == "" {
		return nil, nil
	}
	stored, err := s.workspaces.RuntimeSessionsForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	for i := range stored {
		if stored[i].SessionKey == sessionKey &&
			stored[i].Kind == string(localruntime.LaunchTargetT3Code) &&
			stored[i].T3CodeThreadID != "" {
			return &stored[i], nil
		}
	}
	return nil, nil
}

func (s *Handler) submitT3CodeAgentMessage(
	ctx context.Context,
	row *db.WorkspaceRuntimeSession,
	message string,
	messageBytes int,
) (AgentMessageResult, error) {
	if err := sendToT3CodeThread(ctx, row.T3CodeThreadID, message); err != nil {
		slog.Warn("deliver prompt to T3 Code runtime session",
			"workspace_id", row.WorkspaceID,
			"session_key", row.SessionKey,
			"thread_id", row.T3CodeThreadID,
			"err", err,
		)
		return AgentMessageResult{}, httpapi.Internal(err.Error())
	}
	return AgentMessageResult{
		TargetKey:    row.TargetKey,
		MessageBytes: messageBytes,
		SubmittedAt:  s.now().UTC(),
	}, nil
}
