package workspaceapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/projects"
	"go.kenn.io/forge/internal/t3code"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// t3CodeInventoryInterval bounds how often Forge reads T3 Code's threads to
// give an open pull request's thread a workspace. An idle thread sends no
// hooks, so this read is the only way Forge learns of it.
const t3CodeInventoryInterval = 30 * time.Second

// t3CodeInventoryPacer runs at most one inventory per interval.
type t3CodeInventoryPacer struct {
	mu     sync.Mutex
	lastAt time.Time
}

func (p *t3CodeInventoryPacer) start(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.lastAt.IsZero() && now.Sub(p.lastAt) < t3CodeInventoryInterval {
		return false
	}
	p.lastAt = now
	return true
}

// runT3CodeThreadInventory gives each mappable T3 Code thread a workspace: the
// workspace already on its worktree, or a new one on the worktree when it holds
// exactly one open pull request. Settled and snoozed threads stay out.
func (s *Handler) runT3CodeThreadInventory(ctx context.Context) {
	if s.t3Code == nil || s.db == nil || !s.configSnapshot().AdoptExternalAgents {
		return
	}
	target, ok := s.availableT3CodeTarget()
	if !ok || s.t3Code.ServerAbsent() || !s.t3Inventory.start(s.now()) {
		return
	}
	if err := s.mapT3CodeThreads(ctx, target); err != nil && !t3CodeServerGone(err) && ctx.Err() == nil {
		slog.Warn("list T3 Code threads", "err", err)
	}
}

// mapT3CodeThreads reads T3 Code's threads and gives each mappable one a
// workspace. It fails only when it cannot read the threads.
func (s *Handler) mapT3CodeThreads(ctx context.Context, target localruntime.LaunchTarget) error {
	shells, err := s.t3Code.ListThreadShells(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	for i := range shells {
		thread := &shells[i]
		if !thread.Mappable(now) || isT3CodeSubagentThread(thread.ID) {
			continue
		}
		if err := s.adoptT3CodeThread(ctx, thread, target); err != nil && ctx.Err() == nil {
			slog.Warn("give T3 Code thread a workspace", "thread_id", thread.ID, "err", err)
		}
	}
	return nil
}

// t3CodeInventoryKeeps runs the inventory before hook adoption mirrors a
// thread whose worktree holds a pull request, since the pull request may have
// opened after the last inventory. It reports whether the thread stays with
// the inventory: it now has a T3 Code session, or T3 Code's threads could not
// be read, so a mirror would be a guess. The thread's next hook tries again.
func (s *Handler) t3CodeInventoryKeeps(ctx context.Context, threadID string) (bool, error) {
	target, ok := s.availableT3CodeTarget()
	if !ok || s.t3Code == nil {
		return false, nil
	}
	if err := s.mapT3CodeThreads(ctx, target); err != nil {
		if t3CodeServerGone(err) {
			return true, nil
		}
		return true, fmt.Errorf("list T3 Code threads: %w", err)
	}
	owned, err := s.db.GetWorkspaceRuntimeSessionByT3CodeThread(ctx, threadID)
	return owned != nil, err
}

// t3CodeServerGone reports whether err means T3 Code is not running or not
// installed, which needs no warning.
func t3CodeServerGone(err error) bool {
	return errors.Is(err, t3code.ErrServerUnavailable) || errors.Is(err, t3code.ErrCLIUnavailable)
}

// availableT3CodeTarget returns the T3 Code launch target when the user has it
// turned on and the host's T3 Code server can run it.
func (s *Handler) availableT3CodeTarget() (localruntime.LaunchTarget, bool) {
	if s.runtime == nil {
		return localruntime.LaunchTarget{}, false
	}
	for _, target := range s.runtime.LaunchTargets() {
		if target.Kind == localruntime.LaunchTargetT3Code && target.Available {
			return target, true
		}
	}
	return localruntime.LaunchTarget{}, false
}

func (s *Handler) adoptT3CodeThread(ctx context.Context, thread *t3code.ThreadShell, target localruntime.LaunchTarget) error {
	if skip, err := s.t3CodeThreadHasHome(ctx, thread.ID); err != nil || skip {
		return err
	}
	// A thread in a repository's main checkout follows whatever branch that
	// checkout moves to, so it has no stable workspace. A thread may run in a
	// folder inside its worktree, so the worktree's root names the workspace.
	worktree, err := workspace.LinkedWorktreeRoot(ctx, thread.Dir)
	if err != nil || worktree == "" {
		return err
	}
	ws, created, err := s.t3CodeThreadWorkspace(ctx, worktree)
	if err != nil || ws == nil || !workspaceTakesT3CodeThreads(ws) {
		return err
	}
	if created {
		// Setup runs even when recording the session fails below, or the new
		// workspace stays creating; a later pass records the session.
		defer func() {
			s.PublishWorkspaceCreated(ws.ID, true)
			s.runWorkspaceSetup(ws)
		}()
	}
	return s.recordAdoptedT3CodeThread(ctx, ws, thread.ID, target)
}

// workspaceTakesT3CodeThreads reports whether a thread may join the workspace.
// One that failed setup or is being deleted would stop the thread when the
// user retries the deletion.
func workspaceTakesT3CodeThreads(ws *workspace.Workspace) bool {
	switch ws.Status {
	case "error", "deleting", "deletion_failed":
		return false
	}
	return true
}

// t3CodeThreadHasHome reports whether Forge already follows the thread, or was
// told to stop following it when its workspace was deleted or it was settled.
func (s *Handler) t3CodeThreadHasHome(ctx context.Context, threadID string) (bool, error) {
	owned, err := s.db.GetWorkspaceRuntimeSessionByT3CodeThread(ctx, threadID)
	if err != nil || owned != nil {
		return true, err
	}
	if unlinked, err := s.db.IsT3CodeThreadUnlinked(ctx, threadID); err != nil || unlinked {
		return true, err
	}
	// A hook from the thread's agent may already have given it a mirrored chat.
	mirrored, err := s.db.ListExternalAgentSessionsByT3CodeThread(ctx, threadID)
	if err != nil {
		return true, err
	}
	for _, session := range mirrored {
		if session.WorkspaceID != "" && !session.T3CodeUnlinked && session.HandedOffAt == nil {
			return true, nil
		}
	}
	return false, nil
}

// t3CodeThreadWorkspace returns the workspace for a thread's worktree: the
// workspace already on it, or a new external workspace when the worktree holds
// exactly one open pull request's head. It returns nil when neither applies.
func (s *Handler) t3CodeThreadWorkspace(ctx context.Context, worktree string) (*workspace.Workspace, bool, error) {
	workspaces, err := s.db.ListWorkspaces(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("list workspaces: %w", err)
	}
	for i := range workspaces {
		// A Forge-made worktree's workspace takes the thread as it is. An
		// external one is checked against its pull request below, since the
		// checkout may have moved to another branch.
		if agentactivity.SameWorkspace(workspaces[i].WorktreePath, worktree) && !workspaces[i].ExternalWorktree {
			return &workspaces[i], false, nil
		}
	}
	match, err := s.workspacePRMonitor.FindExternalWorktreePR(ctx, worktree, func(remote string) *db.PlatformIdentity {
		return projects.ParseRemoteURLWithKnownPlatforms(remote, s.knownProjectPlatformHosts())
	})
	if err != nil || match == nil {
		return nil, false, err
	}
	return s.externalWorkspace(ctx, match)
}

// recordAdoptedT3CodeThread records the thread as the workspace's T3 Code
// session, as if Forge had launched it, so the workspace shows its chat and
// stopping or deleting the workspace stops it.
func (s *Handler) recordAdoptedT3CodeThread(
	ctx context.Context, ws *workspace.Workspace, threadID string, target localruntime.LaunchTarget,
) error {
	workspaceID := ws.ID
	if err := s.runtime.BeginLaunch(workspaceID); err != nil {
		// The workspace is being stopped or deleted.
		return nil
	}
	defer s.runtime.EndLaunch(workspaceID)
	session, err := s.t3Code.EnsureSession(ctx, false)
	if err != nil {
		return err
	}
	key, err := localruntime.NewSessionKey(workspaceID)
	if err != nil {
		return err
	}
	unlock := s.workspaceRuntimeLocks.Lock(workspaceID)
	defer unlock()
	label := target.Label
	if label == "" {
		label = target.Key
	}
	// The thread's hooks wait while it is recorded and its earlier hooks are
	// replayed, so a replayed hook never lands after a newer one.
	defer s.workspaceRuntimeLocks.Lock(t3CodeThreadLockKey(threadID))()
	// Forge did not launch the thread, so it is no launch that should sway
	// which agent Forge picks by default.
	if err := s.db.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
		WorkspaceID:         workspaceID,
		SessionKey:          key,
		TargetKey:           target.Key,
		Label:               label,
		Kind:                string(localruntime.LaunchTargetT3Code),
		Scope:               "session",
		T3CodeEnvironmentID: session.EnvironmentID,
		T3CodeThreadID:      threadID,
		CreatedAt:           s.now().UTC(),
	}); err != nil {
		return fmt.Errorf("record T3 Code session: %w", err)
	}
	s.replayEarlyT3CodeHooks(ctx, ws, threadID, key)
	s.invalidateWorkspaceEnrichment(workspaceID)
	s.broadcastWorkspaceStatus(workspaceID)
	return nil
}

// t3CodeThreadLockKey is the workspaceRuntimeLocks key that orders a T3 Code
// thread's hooks with Forge mapping the thread to a workspace.
func t3CodeThreadLockKey(threadID string) string {
	return "t3code-thread:" + threadID
}

// replayEarlyT3CodeHooks gives the new session the latest hook each of the
// thread's agents reported before Forge mapped the thread, as hook adoption
// does, so the workspace shows an agent mid-turn or waiting on an approval
// without waiting for its next hook.
func (s *Handler) replayEarlyT3CodeHooks(ctx context.Context, ws *workspace.Workspace, threadID, sessionKey string) {
	sessions, err := s.db.ListExternalAgentSessionsByT3CodeThread(ctx, threadID)
	if err != nil {
		slog.Warn("list early hooks of T3 Code thread", "thread_id", threadID, "err", err)
		return
	}
	for _, session := range sessions {
		id := externalSessionID{session.Agent, session.SessionID}
		hook, ok := s.externalSessions.lastHook(id)
		s.externalSessions.forget(id)
		if !ok {
			continue
		}
		// T3 Code owns the conversation even after it ends an idle agent, so
		// the row holds it against resume either way.
		hook.CWD = ws.WorktreePath
		s.recordAgentConversation(ctx, session.Agent, hook, sessionKey)
		// An agent that ended, or died without saying so, is not mid-turn, and
		// nothing would clear a report replayed for it.
		if s.agentActivity == nil || session.EndedAt != nil || externalProcessGone(session) {
			continue
		}
		// Hooks reach the session as soon as it is recorded, so a report there
		// is newer than the cached hook.
		if _, reported := s.agentActivity.ReportUpdatedAt(session.Agent, session.SessionID, sessionKey); reported {
			continue
		}
		if err := s.agentActivity.HandleEvent(ctx, session.Agent, &hook, sessionKey); err != nil {
			slog.Warn("record early T3 Code agent activity", "session_key", sessionKey, "err", err)
		}
	}
}
