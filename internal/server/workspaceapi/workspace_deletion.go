package workspaceapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

const (
	interruptedWorkspaceDeletionMessage = "workspace deletion was interrupted by a server restart; retry deletion to continue"
	interruptedWorkspaceSetupMessage    = "workspace setup was interrupted by a server restart; retry setup or delete the workspace"
)

var errWorkspaceDeletionInProgress = errors.New("workspace deletion already in progress")

type workspaceDirtyDeletionError struct {
	files []string
}

func (e *workspaceDirtyDeletionError) Error() string {
	return "workspace has uncommitted changes: " + strings.Join(e.files, ", ")
}

type workspaceDeletedEventData struct {
	WorkspaceID  string `json:"workspace_id"`
	Provider     string `json:"provider"`
	PlatformHost string `json:"platform_host"`
	Owner        string `json:"owner"`
	Name         string `json:"name"`
	RepoPath     string `json:"repo_path"`
	Number       int    `json:"number"`
	ItemType     string `json:"item_type"`
}

func workspaceDeletedEvent(ws *db.Workspace) workspaceDeletedEventData {
	return workspaceDeletedEventData{
		WorkspaceID:  ws.ID,
		Provider:     ws.Platform,
		PlatformHost: ws.PlatformHost,
		Owner:        ws.RepoOwner,
		Name:         ws.RepoName,
		RepoPath:     db.RepoPath(ws.RepoOwner, ws.RepoName),
		Number:       ws.ItemNumber,
		ItemType:     ws.ItemType,
	}
}

// QueueWorkspaceDeletion durably admits teardown before returning, then runs
// the destructive work under the workspace domain's lifecycle.
func (s *Handler) QueueWorkspaceDeletion(id string) error {
	return s.queueWorkspaceDeletion(id, false, false)
}

func (s *Handler) queueWorkspaceForceDeletion(id string) error {
	return s.queueWorkspaceDeletion(id, true, false)
}

func (s *Handler) queueWorkspaceRetirement(id string) error {
	return s.queueWorkspaceDeletion(id, false, true)
}

func (s *Handler) queueWorkspaceDeletion(
	id string, force, preserveDeletionFailure bool,
) error {
	if s == nil || s.workspaces == nil || s.db == nil {
		return errors.New("workspace cleanup is unavailable")
	}
	ctx := s.lifecycleCtx
	ws, err := s.db.GetWorkspace(ctx, id)
	if err != nil {
		return fmt.Errorf("get workspace: %w", err)
	}
	if ws == nil {
		return nil
	}
	if ws.Status == "deleting" {
		return nil
	}
	if ws.Status == "creating" {
		return db.ErrWorkspaceSetupInProgress
	}
	var started bool
	if preserveDeletionFailure {
		started, err = s.db.BeginWorkspaceRetirement(ctx, id)
	} else {
		started, err = s.db.BeginWorkspaceDeletion(ctx, id)
	}
	if err != nil {
		return err
	}
	if !started {
		return nil
	}
	setupDone := s.markWorkspaceDeleting(id)
	s.broadcastWorkspaceStatus(id)
	if s.runBackground(func(ctx context.Context) {
		s.finishQueuedWorkspaceDeletion(ctx, ws, setupDone, force)
	}) {
		return nil
	}

	s.finishWorkspaceDeleting(id, false)
	s.persistWorkspaceDeletionFailure(ctx, id, "workspace deletion could not start because the server is shutting down")
	return errors.New("workspace deletion could not start because the server is shutting down")
}

func (s *Handler) finishQueuedWorkspaceDeletion(
	ctx context.Context, ws *db.Workspace, setupDone <-chan struct{}, force bool,
) {
	deleted := false
	defer func() { s.finishWorkspaceDeleting(ws.ID, deleted) }()
	// A queued deletion has no confirmation that showed the workspace's
	// commits, as the interactive one does.
	failurePersisted := false
	opts := workspace.DeleteOptions{
		Force:       force,
		KeepCommits: !force,
		OnLockedFailure: func(lockCtx context.Context, lockErr error) {
			if failurePersisted {
				return
			}
			s.persistWorkspaceDeletionFailure(lockCtx, ws.ID, lockErr.Error())
			failurePersisted = true
		},
	}
	err := s.runWorkspaceDeletion(ctx, ws.ID, setupDone, opts, nil)
	if err != nil {
		if !failurePersisted {
			s.persistWorkspaceDeletionFailure(ctx, ws.ID, err.Error())
		}
		slog.Warn("delete queued workspace", "workspace_id", ws.ID, "err", err)
		return
	}
	deleted = true
	s.publishWorkspaceDeleted(ws)
}

func (s *Handler) runWorkspaceDeletion(
	ctx context.Context, id string, setupDone <-chan struct{}, opts workspace.DeleteOptions,
	admit func(context.Context) error,
) error {
	if s.runtime != nil {
		s.runtime.BeginStopping(id)
		defer s.runtime.EndStopping(id)
	}
	if err := waitForWorkspaceSetup(ctx, setupDone); err != nil {
		return fmt.Errorf("wait for workspace setup: %w", err)
	}
	dirty, err := s.workspaces.DeleteWithOptions(
		ctx, id, opts,
		func(stopCtx context.Context) error {
			// Refuse before anything is stopped or marked as deleting.
			if !opts.Force {
				if err := s.requireT3CodeToStopThreads(stopCtx, id); err != nil {
					return err
				}
			}
			if admit != nil {
				if err := admit(stopCtx); err != nil {
					return err
				}
			}
			if s.runtime == nil {
				return nil
			}
			// T3 Code threads run outside the runtime manager. Wait for
			// launches still starting, then stop every recorded thread
			// before the worktree is removed. This goes first because it can
			// refuse the deletion, which must not stop the other sessions.
			if err := s.runtime.WaitLaunches(stopCtx, id); err != nil {
				return err
			}
			if err := s.stopWorkspaceT3CodeThreads(stopCtx, id, opts.Force); err != nil {
				return err
			}
			stored, err := s.workspaces.RuntimeSessionsForWorkspace(stopCtx, id)
			if err != nil {
				return err
			}
			for _, item := range stored {
				if item.Kind == string(localruntime.LaunchTargetACP) {
					if err := s.runtime.StopDormantACP(stopCtx, id, item.SessionKey); err != nil {
						return err
					}
				}
			}
			sessions := s.runtime.ListSessions(id)
			s.runtime.StopWorkspace(stopCtx, id)
			removed := make(map[string]struct{}, len(sessions))
			for _, session := range sessions {
				s.removeAgentActivityRuntimeSession(session.Key)
				removed[session.Key] = struct{}{}
			}
			for _, item := range stored {
				if _, ok := removed[item.SessionKey]; !ok {
					s.removeAgentActivityRuntimeSession(item.SessionKey)
				}
				if err := s.runtime.ClearStopMark(item.SessionKey); err != nil {
					slog.Warn("remove stop mark of stopped runtime", "session_key", item.SessionKey, "err", err)
				}
			}
			s.idle.Load().Forget(id)
			return nil
		},
	)
	if err != nil {
		return err
	}
	if len(dirty) > 0 {
		return &workspaceDirtyDeletionError{files: dirty}
	}
	s.moveT3CodeThreadsOffRemovedWorktrees(ctx, id)
	return nil
}

func (s *Handler) persistWorkspaceDeletionFailure(ctx context.Context, id, message string) {
	if s == nil || s.db == nil {
		return
	}
	// Record the failure even when ctx's cancellation is what ended the
	// deletion.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.db.FailWorkspaceDeletion(ctx, id, message); err != nil {
		slog.Error("persist workspace deletion failure", "workspace_id", id, "err", err)
		return
	}
	s.broadcastWorkspaceStatus(id)
}

func (s *Handler) publishWorkspaceDeleted(ws *db.Workspace) {
	s.hub.Broadcast(Event{Type: "workspace_deleted", Data: workspaceDeletedEvent(ws)})
	s.broadcastWorkspaceStatus(ws.ID)
}
