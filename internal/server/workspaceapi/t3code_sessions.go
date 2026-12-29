package workspaceapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
	"uuid"

	"golang.org/x/sync/singleflight"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"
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
	// The chat embeds this host's T3 Code server, which only a browser on
	// this host's Forge can show, so another fleet member cannot start one.
	if _, peer := federationauth.PrincipalFromContext(ctx); peer {
		return localruntime.SessionInfo{}, httpapi.Conflict(httpapi.CodeConflict,
			"T3 Code is not available on other machines; start it from this host's Forge", nil)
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
	key, err := localruntime.NewSessionKey(summary.ID)
	if err != nil {
		return localruntime.SessionInfo{}, httpapi.Internal("allocate T3 Code session key: " + err.Error())
	}
	threadID := uuid.NewV4().String()
	prepared, err := s.t3Code.PrepareLaunch(ctx, t3code.LaunchThreadRequest{
		ThreadID:       threadID,
		CommandID:      uuid.NewV4().String(),
		WorktreePath:   summary.WorktreePath,
		Title:          workspaceT3ThreadTitle(summary),
		PlatformHost:   summary.PlatformHost,
		RepoOwner:      summary.RepoOwner,
		RepoName:       summary.RepoName,
		InitialMessage: initialMessage,
	})
	if err != nil {
		return localruntime.SessionInfo{}, t3LaunchError(err)
	}
	// Stop takes this lock too, so it waits for the launch's outcome instead
	// of forgetting the session before T3 Code starts its thread.
	unlock := s.workspaceRuntimeLocks.Lock(summary.ID)
	defer unlock()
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
		T3CodeEnvironmentID:    prepared.EnvironmentID,
		T3CodeThreadID:         threadID,
		InitialMessageProvided: strings.TrimSpace(initialMessage) != "",
	}
	session.DisplayRegion = normalizeRuntimeDisplayRegion(displayRegion, session)
	// The opening prompt travels with the launch. It is reserved before the
	// session is recorded, and so visible, so an initial-message request for
	// the session cannot send it a second time, and so a launch with an
	// unknown outcome does not have it sent again.
	attempt := initialMessageAttempt{TargetKey: target.Key, Message: initialMessage}
	if session.InitialMessageProvided {
		s.reserveInitialMessageAttempt(summary.ID, session.Key, attempt)
	}
	if err := s.recordRuntimeSession(ctx, summary.ID, session, "session"); err != nil {
		if session.InitialMessageProvided {
			s.releaseInitialMessageAttempt(summary.ID, session.Key, attempt)
		}
		return localruntime.SessionInfo{}, err
	}
	err = s.t3Code.SendLaunch(ctx, prepared)
	s.invalidateWorkspaceEnrichment(summary.ID)
	if err == nil {
		if session.InitialMessageProvided {
			s.finishInitialMessageAttempt(summary.ID, session.Key, initialMessageDelivered)
		}
		return session, nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t3CleanupTimeout)
	defer cancel()
	if s.t3CodeLaunchStartedNothing(cleanupCtx, threadID, err) {
		if session.InitialMessageProvided {
			s.releaseInitialMessageAttempt(summary.ID, session.Key, attempt)
		}
		s.forgetUnlaunchedT3CodeSession(cleanupCtx, summary.ID, session.Key)
		return localruntime.SessionInfo{}, t3LaunchError(err)
	}
	// T3 Code may have started the thread with its prompt. The session stays
	// and is returned, so the user sees it, can stop it, and is not led to
	// launch a second thread with the same prompt.
	slog.Warn("T3 Code launch outcome unknown; keeping its session",
		"workspace_id", summary.ID, "session_key", session.Key, "thread_id", threadID, "err", err)
	if session.InitialMessageProvided {
		s.finishInitialMessageAttempt(summary.ID, session.Key, initialMessageUncertain)
	}
	return session, nil
}

// t3CodeLaunchStartedNothing reports whether a failed launch is known to
// have started no thread. T3 Code can fail after starting the thread, so a
// failure it answered is checked against the thread itself. A launch that
// got no answer may still be in progress in T3 Code, so it is never assumed
// to have started nothing.
func (s *Handler) t3CodeLaunchStartedNothing(ctx context.Context, threadID string, err error) bool {
	if errors.Is(err, t3code.ErrLaunchNotSent) {
		return true
	}
	if !errors.Is(err, t3code.ErrLaunchFailed) {
		return false
	}
	_, stateErr := readT3CodeThreadState(ctx, s.t3CLI(), threadID)
	return errors.Is(stateErr, errT3CodeThreadMissing)
}

func (s *Handler) forgetUnlaunchedT3CodeSession(ctx context.Context, workspaceID, sessionKey string) {
	if err := s.workspaces.ForgetRuntimeSession(ctx, workspaceID, sessionKey); err != nil {
		slog.Warn("forget T3 Code session that never launched",
			"workspace_id", workspaceID, "session_key", sessionKey, "err", err)
	}
	// It never ran, so it does not count toward the agent Forge prefers.
	if err := s.db.ForgetWorkspaceAgentLaunch(ctx, sessionKey); err != nil {
		slog.Warn("forget usage of T3 Code session that never launched",
			"workspace_id", workspaceID, "session_key", sessionKey, "err", err)
	}
}

func t3LaunchError(err error) error {
	switch {
	case errors.Is(err, t3code.ErrServerUnavailable), errors.Is(err, t3code.ErrCLIUnavailable),
		errors.Is(err, t3code.ErrUnsupportedProtocol):
		return httpapi.ServiceUnavailable(err.Error())
	case errors.Is(err, t3code.ErrLaunchFailed):
		return httpapi.Conflict(httpapi.CodeConflict, err.Error(), nil)
	}
	return httpapi.Internal("launch T3 Code thread: " + err.Error())
}

// stopT3CodeThread stops the agent in a workspace's T3 Code thread, settles
// the thread, and unlinks it so the inventory never maps it again. The thread
// and its history stay in T3 Code. T3 Code continues a cut-short turn when it
// starts again, so a thread cannot be stopped while T3 Code is down. It
// returns the thread's state as read before stopping it.
func (s *Handler) stopT3CodeThread(ctx context.Context, threadID string) (t3CodeThreadState, error) {
	if s.t3Code == nil || s.t3Code.ServerAbsent() {
		return t3CodeThreadState{}, fmt.Errorf("%w: start T3 Code to stop its thread", t3code.ErrServerUnavailable)
	}
	state, err := s.stopRunningT3CodeThread(ctx, threadID)
	if err != nil {
		return t3CodeThreadState{}, err
	}
	// The thread is stopped, so a canceled request must not skip unlinking it.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t3CleanupTimeout)
	defer cancel()
	return state, s.unlinkT3CodeThread(cleanupCtx, threadID)
}

// t3CodeServerDown reports a `t3 thread show` failure that says no T3 Code
// server is running or reachable (ThreadServerNotRunningError and
// ThreadServerUnreachableError in T3 Code v0.1.13's CLI).
func t3CodeServerDown(err error) bool {
	checkErr, ok := errors.AsType[*t3ThreadCheckError](err)
	return ok && (strings.Contains(checkErr.stderr, "No running T3 Code server uses") ||
		strings.Contains(checkErr.stderr, "Could not reach the T3 Code server"))
}

// errT3CodeThreadNotFound refuses to stop a thread T3 Code does not report:
// it may be one a lost launch reply has yet to start, or one deleted in
// T3 Code.
var errT3CodeThreadNotFound = errors.New("T3 Code does not have this thread yet, or it was deleted in T3 Code; try again shortly, or force the workspace deletion")

func (s *Handler) stopRunningT3CodeThread(ctx context.Context, threadID string) (t3CodeThreadState, error) {
	state, err := readT3CodeThreadState(ctx, s.t3CLI(), threadID)
	switch {
	case errors.Is(err, errT3CodeThreadMissing):
		// T3 Code reports a thread it has not committed yet as missing. A
		// launch whose reply was lost releases the workspace lock, so Stop
		// can read the thread before T3 Code commits it; Forge keeps
		// tracking it. A forced deletion lets it go.
		return state, errT3CodeThreadNotFound
	case err != nil && ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || t3CLIMissing(err) ||
		t3CodeServerDown(err)):
		// T3 Code's CLI did not answer, is gone, or found no server it could
		// reach, so trying again later can work.
		return state, fmt.Errorf("%w: read T3 Code thread: %w", t3code.ErrServerUnavailable, err)
	case err != nil:
		return state, fmt.Errorf("read T3 Code thread: %w", err)
	case state.Settled:
		return state, nil
	}
	// Stop holds the thread's queue, so a queued follow-up does not start in
	// place of the stopped turn. Force stop then ends an agent that ignored
	// Stop.
	if err := s.t3Code.StopThread(ctx, threadID); err != nil {
		return state, err
	}
	if err := s.t3Code.ForceStopThread(ctx, threadID); err != nil {
		return state, err
	}
	// Nothing runs now. T3 Code refuses to settle a thread with a held
	// queued message, which stays for the user to resume or remove in T3 Code.
	if err := s.t3Code.SettleThread(ctx, threadID); err != nil {
		slog.Info("T3 Code thread stopped but not settled", "thread_id", threadID, "err", err)
	}
	return state, nil
}

// requireT3CodeToStopThreads fails when the workspace has T3 Code threads
// and T3 Code is down, so they cannot be stopped.
func (s *Handler) requireT3CodeToStopThreads(ctx context.Context, workspaceID string) error {
	if s.t3Code != nil && !s.t3Code.ServerAbsent() {
		return nil
	}
	stored, err := s.workspaces.RuntimeSessionsForWorkspace(ctx, workspaceID)
	if err != nil {
		return err
	}
	for _, item := range stored {
		if item.Kind == string(localruntime.LaunchTargetT3Code) && item.T3CodeThreadID != "" {
			return fmt.Errorf("%w: start T3 Code to stop its thread", t3code.ErrServerUnavailable)
		}
	}
	return nil
}

// stoppedT3CodeThread is a thread a workspace deletion stopped, with its state
// from before the stop.
type stoppedT3CodeThread struct {
	id    string
	state t3CodeThreadState
}

// stopWorkspaceT3CodeThreads stops every T3 Code thread recorded for the
// workspace and holds the threads it stopped until the deletion removes the
// worktree, which a later attempt may do. Callers hold BeginStopping and have
// waited for admitted launches, so no thread is recorded after this reads
// the rows. A forced deletion goes ahead even when T3 Code cannot be told to
// stop a thread.
func (s *Handler) stopWorkspaceT3CodeThreads(
	ctx context.Context, workspaceID string, force bool,
) error {
	stored, err := s.workspaces.RuntimeSessionsForWorkspace(ctx, workspaceID)
	if err != nil {
		return err
	}
	for _, item := range stored {
		if item.Kind != string(localruntime.LaunchTargetT3Code) || item.T3CodeThreadID == "" {
			continue
		}
		state, err := s.stopT3CodeThread(ctx, item.T3CodeThreadID)
		switch {
		case err != nil && force:
			slog.Warn("force-deleting a workspace whose T3 Code thread could not be stopped",
				"workspace_id", workspaceID, "thread_id", item.T3CodeThreadID, "err", err)
			if unlinkErr := s.unlinkT3CodeThread(ctx, item.T3CodeThreadID); unlinkErr != nil {
				return unlinkErr
			}
		case err != nil:
			return fmt.Errorf("stop T3 Code thread %s: %w", item.T3CodeThreadID, err)
		default:
			// The thread is settled and unlinked, so its session has ended
			// even if a later step refuses the deletion.
			s.endT3CodeSession(ctx, workspaceID, item.SessionKey)
			s.stoppedT3ThreadsMu.Lock()
			s.stoppedT3Threads[workspaceID] = append(
				s.stoppedT3Threads[workspaceID], stoppedT3CodeThread{id: item.T3CodeThreadID, state: state})
			s.stoppedT3ThreadsMu.Unlock()
		}
	}
	return nil
}

// moveT3CodeThreadsOffRemovedWorktrees hands each stopped thread whose
// worktree the deletion removed to T3 Code's own worktrees folder, so
// unsettling it in T3 Code checks its branch out again instead of failing on
// a missing folder. A thread without a branch, or whose folder is still
// there, keeps its folder.
func (s *Handler) moveT3CodeThreadsOffRemovedWorktrees(ctx context.Context, workspaceID string) {
	s.stoppedT3ThreadsMu.Lock()
	threads := s.stoppedT3Threads[workspaceID]
	delete(s.stoppedT3Threads, workspaceID)
	s.stoppedT3ThreadsMu.Unlock()
	if s.t3Code == nil || len(threads) == 0 {
		return
	}
	// The worktree is already gone, so a canceled request must not skip this.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t3CleanupTimeout)
	defer cancel()
	// Git checks a branch out in only one worktree, so the threads of one
	// worktree share a folder. It is chosen once: a thread resumed before the
	// next move creates it, and a second check would pick another folder.
	targets := make(map[[3]string]string)
	for _, thread := range threads {
		state := thread.state
		if state.Branch == "" || state.WorktreePath == "" || state.ProjectID == "" {
			continue
		}
		if _, err := os.Lstat(state.WorktreePath); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		key := [3]string{state.ProjectID, state.WorktreePath, state.Branch}
		target, ok := targets[key]
		if !ok {
			var err error
			target, err = s.t3Code.ManagedWorktreePath(ctx, state.ProjectID, state.WorktreePath, state.Branch)
			if err != nil {
				slog.Warn("choose a T3 Code worktree for a removed worktree", "thread_id", thread.id, "err", err)
				continue
			}
			targets[key] = target
		}
		if err := s.t3Code.MoveThreadWorktree(ctx, thread.id, state.WorktreePath, target, state.Branch); err != nil {
			slog.Warn("move T3 Code thread off its removed worktree", "thread_id", thread.id, "err", err)
		}
	}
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

// endT3CodeSession forgets a session whose thread was settled or deleted in
// T3 Code, because the thread can never run again.
func (s *Handler) endT3CodeSession(ctx context.Context, workspaceID, sessionKey string) {
	// The thread has already ended, so a canceled request must not keep its
	// session listed.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t3CleanupTimeout)
	defer cancel()
	if err := s.workspaces.ForgetRuntimeSession(ctx, workspaceID, sessionKey); err != nil {
		slog.Warn("forget ended T3 Code session", "session_key", sessionKey, "err", err)
	}
	s.removeAgentActivityRuntimeSession(sessionKey)
	s.invalidateWorkspaceEnrichment(workspaceID)
}

func (s *Handler) submitT3CodeAgentMessage(
	ctx context.Context,
	row *db.WorkspaceRuntimeSession,
	message string,
	messageBytes int,
) (AgentMessageResult, error) {
	if err := s.deliverToT3CodeThread(ctx, row.T3CodeThreadID, message); err != nil {
		slog.Warn("deliver prompt to T3 Code runtime session",
			"workspace_id", row.WorkspaceID,
			"session_key", row.SessionKey,
			"thread_id", row.T3CodeThreadID,
			"err", err,
		)
		if errors.Is(err, errT3CodeUnlinked) {
			s.endT3CodeSession(ctx, row.WorkspaceID, row.SessionKey)
		}
		if refusal, ok := errors.AsType[localruntime.ACPMirrorRefusalError](err); ok {
			return AgentMessageResult{}, httpapi.Conflict(httpapi.CodeConflict, string(refusal), nil)
		}
		// Nothing reached T3 Code, so sending again later can work.
		if _, ok := errors.AsType[t3PromptNotSentError](err); ok {
			return AgentMessageResult{}, httpapi.ServiceUnavailable(err.Error())
		}
		return AgentMessageResult{}, httpapi.Internal(err.Error())
	}
	return AgentMessageResult{
		TargetKey:    row.TargetKey,
		MessageBytes: messageBytes,
		SubmittedAt:  s.now().UTC(),
	}, nil
}
