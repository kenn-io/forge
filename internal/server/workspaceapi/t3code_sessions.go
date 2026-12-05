package workspaceapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"uuid"

	"golang.org/x/sync/singleflight"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/t3code"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// t3LaunchTimeout bounds one shared T3 Code launch. It runs detached from the
// requests waiting on it, so a disconnect cannot strand a started thread.
const t3LaunchTimeout = 2 * time.Minute

// t3CleanupTimeout bounds forgetting a session whose launch failed, which
// may run after the launch's own deadline.
const t3CleanupTimeout = 30 * time.Second

// launchT3CodeWorkspaceSession starts a T3 Code thread in the workspace
// worktree. A double-click sends the same launch twice, so requests that
// overlap an identical launch in flight share its thread instead of starting
// another.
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
	key := strings.Join([]string{summary.ID, target.Key, displayRegion, initialMessage}, "\x00")
	launch := s.t3Launches.DoChan(key, func() (any, error) {
		launchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t3LaunchTimeout)
		defer cancel()
		return s.launchT3CodeThread(launchCtx, summary, target, displayRegion, initialMessage)
	})
	return awaitT3Launch(ctx, launch)
}

func awaitT3Launch(ctx context.Context, launch <-chan singleflight.Result) (localruntime.SessionInfo, error) {
	select {
	case <-ctx.Done():
		return localruntime.SessionInfo{}, ctx.Err()
	case result := <-launch:
		if result.Err != nil {
			return localruntime.SessionInfo{}, result.Err
		}
		session, _ := result.Val.(localruntime.SessionInfo)
		return session, nil
	}
}

// launchT3CodeThread starts and records one thread. Workspace deletion waits
// for it through the runtime manager's launch admission, then stops the
// recorded thread.
func (s *Handler) launchT3CodeThread(
	ctx context.Context,
	summary *db.WorkspaceSummary,
	target localruntime.LaunchTarget,
	displayRegion string,
	initialMessage string,
) (localruntime.SessionInfo, error) {
	if err := s.runtime.BeginLaunch(summary.ID); err != nil {
		return localruntime.SessionInfo{}, httpapi.Conflict(httpapi.CodeConflict, "workspace is being stopped", nil)
	}
	defer s.runtime.EndLaunch(summary.ID)
	// Stop takes this lock too, so it waits for the launch's outcome instead
	// of forgetting the session before T3 Code starts its thread.
	unlock := s.workspaceRuntimeLocks.Lock(summary.ID)
	defer unlock()
	key, err := localruntime.NewSessionKey(summary.ID)
	if err != nil {
		return localruntime.SessionInfo{}, httpapi.Internal("allocate T3 Code session key: " + err.Error())
	}
	environmentID, err := s.t3Code.EnvironmentID(ctx)
	if err != nil {
		return localruntime.SessionInfo{}, t3LaunchError(err)
	}
	label := strings.TrimSpace(target.Label)
	if label == "" {
		label = target.Key
	}
	// Forge names the thread and records it before T3 Code starts it, so
	// stopping the session or deleting the workspace can always find it.
	session := localruntime.SessionInfo{
		Key:                    key,
		WorkspaceID:            summary.ID,
		TargetKey:              target.Key,
		Label:                  label,
		Kind:                   localruntime.LaunchTargetT3Code,
		Status:                 localruntime.SessionStatusRunning,
		CreatedAt:              s.now().UTC(),
		T3CodeEnvironmentID:    environmentID,
		T3CodeThreadID:         uuid.NewV4().String(),
		InitialMessageProvided: strings.TrimSpace(initialMessage) != "",
	}
	session.DisplayRegion = normalizeRuntimeDisplayRegion(displayRegion, session)
	if err := s.recordRuntimeSession(ctx, summary.ID, session, "session"); err != nil {
		return localruntime.SessionInfo{}, err
	}
	// The opening prompt travels with the launch. Reserving it first keeps a
	// launch with an unknown outcome from having its prompt sent again.
	attempt := initialMessageAttempt{TargetKey: target.Key, Message: initialMessage}
	if session.InitialMessageProvided {
		s.reserveInitialMessageAttempt(summary.ID, session.Key, attempt)
	}
	_, err = s.t3Code.LaunchThread(ctx, t3code.LaunchThreadRequest{
		ThreadID:       session.T3CodeThreadID,
		CommandID:      uuid.NewV4().String(),
		WorktreePath:   summary.WorktreePath,
		Branch:         summary.WorkspaceBranch,
		Title:          workspaceT3ThreadTitle(summary),
		PlatformHost:   summary.PlatformHost,
		RepoOwner:      summary.RepoOwner,
		RepoName:       summary.RepoName,
		InitialMessage: initialMessage,
	})
	s.invalidateWorkspaceEnrichment(summary.ID)
	if err == nil {
		if session.InitialMessageProvided {
			s.finishInitialMessageAttempt(summary.ID, session.Key, initialMessageDelivered)
		}
		return session, nil
	}
	if errors.Is(err, t3code.ErrLaunchNotSent) || errors.Is(err, t3code.ErrLaunchRefused) {
		// T3 Code has no such thread, so the session is gone too.
		if session.InitialMessageProvided {
			s.releaseInitialMessageAttempt(summary.ID, session.Key, attempt)
		}
		forgetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t3CleanupTimeout)
		defer cancel()
		if forgetErr := s.workspaces.ForgetRuntimeSession(forgetCtx, summary.ID, session.Key); forgetErr != nil {
			slog.Warn("forget T3 Code session that never launched",
				"workspace_id", summary.ID, "session_key", session.Key, "err", forgetErr)
		}
		// It never ran, so it does not count toward the agent Forge prefers.
		if forgetErr := s.db.ForgetWorkspaceAgentLaunch(forgetCtx, session.Key); forgetErr != nil {
			slog.Warn("forget usage of T3 Code session that never launched",
				"workspace_id", summary.ID, "session_key", session.Key, "err", forgetErr)
		}
	} else if session.InitialMessageProvided {
		// T3 Code may have started the thread with its prompt: the session
		// stays, so Stop or deletion can still stop it.
		s.finishInitialMessageAttempt(summary.ID, session.Key, initialMessageUncertain)
	}
	return localruntime.SessionInfo{}, t3LaunchError(err)
}

func t3LaunchError(err error) error {
	if errors.Is(err, t3code.ErrServerUnavailable) || errors.Is(err, t3code.ErrCLIUnavailable) {
		return httpapi.ServiceUnavailable(err.Error())
	}
	return httpapi.Internal("launch T3 Code thread: " + err.Error())
}

// stopT3CodeThread ends the agent in a Forge-launched T3 Code thread, settles
// the thread, and unlinks it so its later hooks are not adopted as a new
// external session. The thread and its history stay in T3 Code. With no T3
// Code server running, nothing is left to stop; a server that runs but does
// not answer may still be running the agent, so that is an error.
func (s *Handler) stopT3CodeThread(ctx context.Context, threadID string) error {
	if s.t3Code != nil {
		err := s.t3Code.ForceStopThread(ctx, threadID)
		switch {
		case errors.Is(err, t3code.ErrThreadNotFound):
			// A launch T3 Code never started has nothing to stop.
		case err != nil && !s.t3Code.ServerAbsent():
			return err
		case err != nil:
		default:
			// The agent is already stopped, so a refused settle, such as for
			// a queued message, leaves nothing running.
			if err := s.t3Code.SettleThread(ctx, threadID); err != nil {
				slog.Warn("settle stopped T3 Code thread", "thread_id", threadID, "err", err)
			}
		}
	}
	return s.unlinkT3CodeThread(ctx, threadID)
}

// stopWorkspaceT3CodeThreads stops every T3 Code thread recorded for the
// workspace. Callers hold BeginStopping and have waited for admitted launches,
// so no thread is recorded after this reads the rows.
func (s *Handler) stopWorkspaceT3CodeThreads(ctx context.Context, workspaceID string) error {
	stored, err := s.workspaces.RuntimeSessionsForWorkspace(ctx, workspaceID)
	if err != nil {
		return err
	}
	for _, item := range stored {
		if item.Kind != string(localruntime.LaunchTargetT3Code) || item.T3CodeThreadID == "" {
			continue
		}
		if err := s.stopT3CodeThread(ctx, item.T3CodeThreadID); err != nil {
			return fmt.Errorf("stop T3 Code thread %s: %w", item.T3CodeThreadID, err)
		}
	}
	return nil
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
	command := localruntime.ACPCommand{Type: "prompt", Text: message}
	if err := s.deliverToT3CodeThread(ctx, row.T3CodeThreadID, command); err != nil {
		slog.Warn("deliver prompt to T3 Code runtime session",
			"workspace_id", row.WorkspaceID,
			"session_key", row.SessionKey,
			"thread_id", row.T3CodeThreadID,
			"err", err,
		)
		if refusal, ok := errors.AsType[localruntime.ACPMirrorRefusalError](err); ok {
			return AgentMessageResult{}, httpapi.Conflict(httpapi.CodeConflict, string(refusal), nil)
		}
		return AgentMessageResult{}, httpapi.Internal(err.Error())
	}
	return AgentMessageResult{
		TargetKey:    row.TargetKey,
		MessageBytes: messageBytes,
		SubmittedAt:  s.now().UTC(),
	}, nil
}
