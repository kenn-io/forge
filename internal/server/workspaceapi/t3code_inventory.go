package workspaceapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/projects"
	"go.kenn.io/forge/internal/t3code"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
)

// Recheck local changes (a pull request opening, a snooze expiring, or
// settings changing) even when T3 Code sends no events.
const t3CodeInventoryInterval = 30 * time.Second

func (s *Handler) runT3CodeInventoryLoop(ctx context.Context) {
	if s.t3Code == nil || s.db == nil {
		return
	}
	ticker := time.NewTicker(t3CodeInventoryInterval)
	defer ticker.Stop()
	var inventory *t3code.ThreadInventory
	for ctx.Err() == nil {
		if inventory == nil {
			inventory = s.runT3CodeThreadInventory(ctx, nil)
		}
		if inventory != nil {
			inventory = s.watchT3CodeThreads(ctx, inventory, ticker.C)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// The reader owns the socket. This loop alone owns the rows and cursor, so a
// reconnect can resume exactly where it stopped applying changes.
func (s *Handler) watchT3CodeThreads(ctx context.Context, inventory *t3code.ThreadInventory, ticks <-chan time.Time) *t3code.ThreadInventory {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	updates := make(chan t3code.ShellUpdate)
	environment, sequence := inventory.EnvironmentID, inventory.Sequence
	if !s.runBackground(func(context.Context) {
		defer close(updates)
		if err := s.t3Code.SubscribeShell(ctx, environment, sequence, updates); err != nil && ctx.Err() == nil && !t3CodeServerGone(err) {
			slog.Warn("subscribe to T3 Code threads", "err", err)
		}
	}) {
		return nil
	}
	synced := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticks:
			if synced && s.runT3CodeThreadInventory(ctx, inventory) == nil {
				return nil
			}
		case update, ok := <-updates:
			if !ok {
				if s.t3Code.ServerAbsent() {
					s.clearT3CodeActivity(ctx)
					return nil
				}
				return inventory
			}
			id, err := inventory.Apply(&update, s.now())
			if err != nil {
				slog.Warn("apply T3 Code thread update", "err", err)
				return nil
			}
			if update.Kind == t3code.ShellSynchronized || (synced && update.Kind == t3code.ShellSnapshot && update.ResolvedRepositoryIdentityRoots == nil) {
				synced = true
				if s.runT3CodeThreadInventory(ctx, inventory) == nil {
					return nil
				}
			} else if synced && id != "" {
				session, err := s.db.GetWorkspaceRuntimeSessionByT3CodeThread(ctx, id)
				if err == nil && session != nil {
					err = s.reportT3CodeThreadActivity(ctx, session, inventory.Threads[id], s.now())
				}
				if err != nil && ctx.Err() == nil {
					slog.Warn("report T3 Code thread activity", "thread_id", id, "err", err)
				}
			}
		}
	}
}

// runT3CodeThreadInventory gives each mappable T3 Code thread a workspace: the
// workspace already on its worktree, or a new one on the worktree when it holds
// exactly one open pull request. Settled and snoozed threads stay out. It also
// keeps activity for threads Forge holds current, even with adoption or the
// T3 Code agent turned off.
func (s *Handler) runT3CodeThreadInventory(ctx context.Context, inventory *t3code.ThreadInventory) *t3code.ThreadInventory {
	if s.t3Code.ServerAbsent() {
		s.clearT3CodeActivity(ctx)
		return nil
	}
	target, adopt := s.availableT3CodeTarget()
	adopt = adopt && s.configSnapshot().AdoptExternalAgents
	if !adopt {
		if held, err := s.t3CodeThreadSessions(ctx); err != nil || len(held) == 0 {
			return nil
		}
	}
	if inventory == nil {
		var err error
		inventory, err = s.t3Code.ListThreadShells(ctx)
		if err != nil {
			if !t3CodeServerGone(err) && ctx.Err() == nil {
				slog.Warn("list T3 Code threads", "err", err)
			}
			return nil
		}
	}
	now := s.now()
	for _, thread := range inventory.Threads {
		if !adopt || !thread.Mappable(now) || isT3CodeSubagentThread(thread.ID) {
			continue
		}
		if err := s.adoptT3CodeThread(ctx, thread, target); err != nil && ctx.Err() == nil {
			slog.Warn("give T3 Code thread a workspace", "thread_id", thread.ID, "err", err)
		}
	}
	held, err := s.t3CodeThreadSessions(ctx)
	if err != nil {
		slog.Warn("list T3 Code sessions", "err", err)
		return inventory
	}
	for i := range held {
		if err := s.reportT3CodeThreadActivity(ctx, &held[i], inventory.Threads[held[i].T3CodeThreadID], now); err != nil && ctx.Err() == nil {
			slog.Warn("report T3 Code thread activity", "thread_id", held[i].T3CodeThreadID, "err", err)
		}
	}
	return inventory
}

func (s *Handler) clearT3CodeActivity(ctx context.Context) {
	// Only a confirmed exit invalidates the snapshot. Hook reports belong
	// to the underlying agents and have their own lifetimes.
	held, err := s.t3CodeThreadSessions(ctx)
	if err != nil {
		slog.Warn("list T3 Code sessions", "err", err)
		return
	}
	for _, session := range held {
		if err := s.agentActivity.Remove(session.Kind, session.T3CodeThreadID, session.SessionKey); err != nil {
			slog.Warn("clear T3 Code thread activity", "thread_id", session.T3CodeThreadID, "err", err)
		}
	}
}

// t3CodeThreadSessions returns the T3 Code sessions Forge holds, whether Forge
// launched their thread or the inventory mapped it.
func (s *Handler) t3CodeThreadSessions(ctx context.Context) ([]db.WorkspaceRuntimeSession, error) {
	all, err := s.db.ListAllWorkspaceRuntimeSessions(ctx)
	if err != nil {
		return nil, err
	}
	held := all[:0]
	for _, session := range all {
		if session.Kind == string(localruntime.LaunchTargetT3Code) && session.T3CodeThreadID != "" {
			held = append(held, session)
		}
	}
	return held, nil
}

// reportT3CodeThreadActivity covers runs and requests that began before
// Forge mapped the thread or sent no hooks. The snapshot replaces stale
// requests but leaves other hook activity intact.
func (s *Handler) reportT3CodeThreadActivity(
	ctx context.Context, session *db.WorkspaceRuntimeSession, thread *t3code.ThreadShell, now time.Time,
) error {
	if s.agentActivity == nil {
		return nil
	}
	ws, err := s.db.GetWorkspace(ctx, session.WorkspaceID)
	if err != nil || ws == nil {
		return err
	}
	agent := string(localruntime.LaunchTargetT3Code)
	state := agentactivity.State(thread.WorkspaceActivity(now))
	var errs []error
	reported := false
	completedAt := thread.CompletionTime()
	for i, report := range s.agentActivity.LiveReportsForWorkspace(ws.WorktreePath, []string{session.SessionKey}) {
		switch {
		case thread != nil && state == agentactivity.StateDone && report.State == state:
			// A Stop hook may precede T3's completion of the same run.
			// Copy its time to the thread so it survives SessionEnd.
			if i == 0 && (!completedAt.After(report.UpdatedAt) ||
				(thread.LatestRunStartedAt != nil && !thread.LatestRunStartedAt.After(report.UpdatedAt))) {
				completedAt = report.UpdatedAt
			}
			if report.Agent == agent && !completedAt.After(report.UpdatedAt) {
				reported = true
			}
		case report.State == state:
			// Let a working hook's next Stop take effect immediately.
			reported = reported || report.Agent == agent || state == agentactivity.StateWorking
		case report.Agent == agent || report.State == agentactivity.StateApproval || report.State == agentactivity.StateInput:
			errs = append(errs, s.agentActivity.Remove(report.Agent, report.SessionID, session.SessionKey))
		}
	}
	if state == agentactivity.StateDone && !reported {
		errs = append(errs, s.agentActivity.RecordDoneAt(agent, session.T3CodeThreadID, session.SessionKey, ws.WorktreePath, completedAt))
	} else if state != "" && !reported {
		errs = append(errs, s.agentActivity.Record(agent, session.T3CodeThreadID, session.SessionKey, ws.WorktreePath, state))
	}
	return errors.Join(errs...)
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
	defer s.externalThreadLocks.Lock(thread.ID)()
	if held, err := s.db.RegisteredExternalThread(ctx, thread.ID); err != nil || held {
		return err
	}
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
	ws, match, err := s.t3CodeThreadWorkspace(ctx, worktree)
	if err != nil || (ws == nil && match == nil) {
		return err
	}
	// Thread shells carry neither the agent family nor the native session.
	// When adoption was off, a hook before registration was never retained.
	// Check unresolved registrations before creating a workspace or chat.
	repos, err := s.t3CodeThreadRepositories(ctx, worktree, ws, match)
	if err != nil {
		return err
	}
	defer s.lockRegistrationRepositories(repos...)()
	if held, err := s.unresolvedThreadRegistration(ctx, repos); err != nil || held {
		return err
	}
	var created bool
	if match != nil {
		ws, created, err = s.externalWorkspace(ctx, match)
	}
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
	return s.db.IsT3CodeThreadUnlinked(ctx, threadID)
}

// The matching pull request can come from a different remote. Add it to
// the checkout and saved workspace scope before creating or reusing a chat.
func (s *Handler) t3CodeThreadRepositories(ctx context.Context, worktree string, ws *workspace.Workspace, match *workspace.ExternalWorktreePR) (registrationRepositories, error) {
	if ws == nil {
		ws = &workspace.Workspace{WorktreePath: worktree}
	}
	repos, err := s.workspaceRegistrationRepositories(ctx, ws, platform.RepositoryKey{})
	if err != nil || match == nil {
		return repos, err
	}
	route := match.Identity
	target, err := s.db.GetRepoByIdentity(ctx, db.RepoIdentity{Platform: route.Platform, PlatformHost: route.Host, Owner: route.Owner, Name: route.Name})
	if err != nil {
		return nil, err
	}
	if target != nil {
		repos = repos.with(target.Identity())
	}
	return repos, nil
}

// RegisteredExternalThread protects exact thread links independently.
// Hold other threads in scope only while the registration is unresolved.
func (s *Handler) unresolvedThreadRegistration(ctx context.Context, repos registrationRepositories) (bool, error) {
	if len(repos) == 0 {
		return false, nil
	}
	registrations, err := s.db.ListExternalAgentRegistrations(ctx)
	if err != nil {
		return false, err
	}
	for _, r := range registrations {
		if !slices.Contains(repos, r.Repo) {
			continue
		}
		evidence, err := s.registrationHookEvidence(ctx, r.Repo, r.Agent, r.SessionID)
		if err != nil || evidence.hook == nil || evidence.ambiguous {
			return true, err
		}
	}
	return false, nil
}

// t3CodeThreadWorkspace finds an existing workspace or a pull request
// without creating anything before registration checks complete.
func (s *Handler) t3CodeThreadWorkspace(ctx context.Context, worktree string) (*workspace.Workspace, *workspace.ExternalWorktreePR, error) {
	workspaces, err := s.db.ListWorkspaces(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list workspaces: %w", err)
	}
	var existing *workspace.Workspace
	for i := range workspaces {
		// A Forge-made worktree's workspace takes the thread as it is. An
		// external one is checked against its pull request below, since the
		// checkout may have moved to another branch.
		if agentactivity.SameWorkspace(workspaces[i].WorktreePath, worktree) {
			if !workspaces[i].ExternalWorktree {
				return &workspaces[i], nil, nil
			}
			existing = &workspaces[i]
		}
	}
	match, err := s.workspacePRMonitor.FindExternalWorktreePR(ctx, worktree, func(remote string) *db.PlatformIdentity {
		return projects.ParseRemoteURLWithKnownPlatforms(remote, s.knownProjectPlatformHosts())
	})
	if err != nil || match == nil {
		return nil, nil, err
	}
	return existing, match, nil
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
	s.invalidateWorkspaceEnrichment(workspaceID)
	s.broadcastWorkspaceStatus(workspaceID)
	return nil
}
