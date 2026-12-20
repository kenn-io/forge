package workspaceapi

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/agentprocess"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/projects"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/t3code"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
)

const (
	// externalSessionPassInterval paces adoption and exit checks.
	externalSessionPassInterval = 5 * time.Second
	// externalSessionRecheckInterval bounds how long a quiet agent waits for its
	// pull request to be noticed; a hook event makes it due at once. It keeps a
	// session from costing Git processes on every pass.
	externalSessionRecheckInterval = 30 * time.Second
	// t3CodeThreadCheckTimeout bounds one read-only `t3 thread show` status check.
	t3CodeThreadCheckTimeout = 10 * time.Second
	// externalDeliverTimeout bounds one Herdr or T3 Code CLI call.
	externalDeliverTimeout = 30 * time.Second
	// externalSessionAdoptionAfterExit is how long a session that ended without a
	// workspace stays adoptable, since its pull request may sync after the agent
	// exits.
	externalSessionAdoptionAfterExit = time.Hour
)

type externalSessionID struct{ agent, sessionID string }

// externalSessionCheck paces one session's adoption checks.
type externalSessionCheck struct {
	// due marks a hook event since the last adoption check.
	due       bool
	checkedAt time.Time
	// hook is the latest hook event, which gives the session's new chat the
	// agent's status without waiting for the next one.
	hook *agentactivity.HookEvent
}

type externalSessionTracker struct {
	mu     sync.Mutex
	checks map[externalSessionID]externalSessionCheck
}

func (t *externalSessionTracker) markDue(id externalSessionID, hook agentactivity.HookEvent) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.checks == nil {
		t.checks = make(map[externalSessionID]externalSessionCheck)
	}
	check := t.checks[id]
	check.due = true
	// An idle notice ends a turn whose Stop was missed, but it would replace a
	// pending approval or question with nothing an activity report takes from it
	// alone.
	if check.hook == nil || !agentactivity.IsIdlePrompt(hook) || !agentactivity.AwaitsPerson(*check.hook) {
		check.hook = &hook
	}
	t.checks[id] = check
}

func (t *externalSessionTracker) lastHook(id externalSessionID) (agentactivity.HookEvent, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	check, ok := t.checks[id]
	if !ok || check.hook == nil {
		return agentactivity.HookEvent{}, false
	}
	return *check.hook, true
}

func (t *externalSessionTracker) forget(id externalSessionID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.checks, id)
}

// startCheck reports whether an adoption check is due and, if so, starts its
// recheck interval.
func (t *externalSessionTracker) startCheck(id externalSessionID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.checks == nil {
		t.checks = make(map[externalSessionID]externalSessionCheck)
	}
	check := t.checks[id]
	if !check.due && time.Since(check.checkedAt) < externalSessionRecheckInterval {
		return false
	}
	t.checks[id] = externalSessionCheck{checkedAt: time.Now(), hook: check.hook}
	return true
}

// mirrorDeliveries remembers the prompts typed into each mirrored agent's pane,
// by chat key and submission ID, so a prompt a reconnecting browser sends again
// is typed once, and never runs again in the agent that continues the session.
// Each chat opens its own mirror, so this outlives them.
type mirrorDeliveries struct {
	mu    sync.Mutex
	chats map[string]*mirrorChatDeliveries
}

type mirrorInflight struct {
	done chan struct{}
	err  error
}

type mirrorChatDeliveries struct {
	mu       sync.Mutex // guards sent and inflight
	sendMu   sync.Mutex // one delivery at a time
	sent     map[string]struct{}
	inflight map[string]*mirrorInflight
}

func (d *mirrorDeliveries) chat(key string) *mirrorChatDeliveries {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.chats == nil {
		d.chats = make(map[string]*mirrorChatDeliveries)
	}
	chat := d.chats[key]
	if chat == nil {
		chat = &mirrorChatDeliveries{
			sent:     make(map[string]struct{}),
			inflight: make(map[string]*mirrorInflight),
		}
		d.chats[key] = chat
	}
	return chat
}

// deliver runs send for a prompt with an ID not delivered yet. A reconnect
// resend that arrived while an attempt for the same ID was already in flight
// receives that attempt's outcome without running send a second time.
func (d *mirrorDeliveries) deliver(key, id string, send func() error) error {
	if id == "" {
		return send()
	}
	chat := d.chat(key)
	chat.mu.Lock()
	if _, ok := chat.sent[id]; ok {
		chat.mu.Unlock()
		return nil
	}
	if call := chat.inflight[id]; call != nil {
		chat.mu.Unlock()
		<-call.done
		return call.err
	}
	call := &mirrorInflight{done: make(chan struct{})}
	chat.inflight[id] = call
	chat.mu.Unlock()

	chat.sendMu.Lock()
	err := send()
	chat.sendMu.Unlock()

	chat.mu.Lock()
	call.err = err
	delete(chat.inflight, id)
	if err == nil {
		chat.sent[id] = struct{}{}
	}
	close(call.done)
	chat.mu.Unlock()
	return err
}

// delivered reports whether the prompt id was already handled (delivered, or
// finished while this caller waited for an in-flight delivery of it).
func (d *mirrorDeliveries) delivered(key, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	chat := d.chat(key)
	chat.mu.Lock()
	if _, ok := chat.sent[id]; ok {
		chat.mu.Unlock()
		return true, nil
	}
	if call := chat.inflight[id]; call != nil {
		chat.mu.Unlock()
		<-call.done
		return true, call.err
	}
	chat.mu.Unlock()
	return false, nil
}

// recordExternalAgentHook handles a hook event from an agent Forge did not
// launch. Hooks are installed for the whole machine, so such an agent reports
// from anywhere it runs; Forge learns its session, worktree, and transcript
// with no step from the person running it.
func (s *Handler) recordExternalAgentHook(ctx context.Context, agent string, input *receiveAgentHookInput, registration *db.ExternalAgentRegistration) error {
	hook := input.Body
	sessionID := strings.TrimSpace(hook.SessionID)
	if s.db == nil || strings.TrimSpace(input.RuntimeSessionKey) != "" || hook.AgentID != "" ||
		sessionID == "" || strings.TrimSpace(hook.CWD) == "" {
		return nil
	}
	// A T3 Code thread Forge launched or the inventory mapped has a T3 Code
	// runtime session, which takes the thread's hook activity.
	if t3Thread := strings.TrimSpace(input.T3CodeThread); t3Thread != "" && registration == nil {
		owned, ownedErr := s.db.GetWorkspaceRuntimeSessionByT3CodeThread(ctx, t3Thread)
		if ownedErr != nil {
			slog.Warn("lookup forge t3code runtime session", "thread_id", t3Thread, "err", ownedErr)
		} else if owned != nil {
			if s.agentActivity != nil {
				if ws, wsErr := s.db.GetWorkspace(ctx, owned.WorkspaceID); wsErr == nil && ws != nil {
					hook.CWD = ws.WorktreePath
					// The row keeps the conversation after its activity
					// report ends, so it stays held against resume.
					s.recordAgentConversation(ctx, agent, hook, owned.SessionKey)
					if err := s.agentActivity.HandleEvent(ctx, agent, &hook, owned.SessionKey); err != nil {
						slog.Warn("record forge t3code agent activity", "session_key", owned.SessionKey, "err", err)
						if hook.HookEventName == "SessionEnd" {
							return fmt.Errorf("record forge t3code agent activity: %w", err)
						}
					} else if hook.HookEventName == "Stop" || hook.HookEventName == "Interrupt" ||
						hook.HookEventName == "SessionEnd" || agentactivity.IsIdlePrompt(hook) {
						return s.agentActivity.ClearWorking(ctx, owned.Kind, t3Thread, owned.SessionKey)
					}
				}
			}
			return nil
		}
	}
	saved, err := s.db.GetExternalAgentSession(ctx, agent, sessionID)
	if err != nil {
		slog.Warn("read external agent session", "agent", agent, "err", err)
		return nil
	}
	if saved != nil && saved.HandedOffAt != nil {
		s.externalSessions.forget(externalSessionID{agent, sessionID})
		return nil
	}
	// With adoption off, retain hooks for registered conversations and
	// existing mirrors only.
	if saved == nil && registration == nil && !s.configSnapshot().AdoptExternalAgents {
		return nil
	}
	id := externalSessionID{agent, sessionID}
	// A session first seen at its end is recorded too: its pull request may
	// still sync within the adoption window. A bare SessionEnd without
	// T3CODE_THREAD_ID never proves the session left T3 Code, so preserve any
	// recorded T3 Code thread ownership across process exit.
	t3CodeThread := strings.TrimSpace(input.T3CodeThread)
	if (registration != nil || hook.HookEventName == "SessionEnd") && t3CodeThread == "" && saved != nil && saved.T3CodeThreadID != "" {
		t3CodeThread = saved.T3CodeThreadID
	}
	var hookRepoID int64
	var matchesRegistration bool
	if authapi.DirectDaemonRequest(ctx) {
		origin, err := s.externalOrigin(ctx, hook.CWD)
		if err != nil {
			return errors.New("read external hook repository failed")
		}
		if origin != nil {
			hookRepoID = origin.ID
			matchesRegistration = registration != nil && origin.Identity() == registration.Repo
		}
	}
	// A reused native ID in a different checkout cannot replace a
	// protected thread. Two different direct links in the same repository
	// leave the inventory unable to distinguish which thread to protect.
	if registration != nil && saved != nil && saved.T3CodeThreadID != "" {
		if saved.HookRepoID != hookRepoID {
			return nil
		}
		if saved.T3CodeThreadID != t3CodeThread {
			if matchesRegistration {
				if err := s.db.MarkExternalThreadAmbiguous(ctx, agent, sessionID, hookRepoID); err != nil {
					return errors.New("record conflicting external thread reports failed")
				}
			}
			return nil
		}
	}
	// A different repository may own a mirrored session with a reused
	// native ID. Never route a registered hook to that mirror.
	if registration != nil && saved != nil && saved.RuntimeSessionKey != "" && (hookRepoID == 0 || saved.HookRepoID != hookRepoID) {
		return nil
	}
	if saved != nil && saved.HookRepoID != hookRepoID {
		s.externalSessions.forget(id)
	}
	processID, _ := strconv.Atoi(input.AgentPID)
	if err := s.db.RecordExternalAgentSession(ctx, db.ExternalAgentSession{
		Agent: agent, SessionID: sessionID, CWD: hook.CWD, TranscriptPath: hook.TranscriptPath,
		ProcessID: processID, ProcessStart: input.AgentStart,
		HerdrPaneID: input.HerdrPane, HerdrSocketPath: input.HerdrSocket, T3CodeThreadID: t3CodeThread,
		HookRepoID: hookRepoID, Prompted: hookShowsPrompt(hook),
	}); err != nil {
		slog.Warn("record external agent session", "agent", agent, "err", err)
		return nil
	}
	if hook.HookEventName == "SessionEnd" {
		if err := s.db.MarkExternalAgentSessionEnded(ctx, agent, sessionID, time.Now()); err != nil {
			slog.Warn("record external agent session end", "agent", agent, "err", err)
			return nil
		}
		s.externalSessions.forget(id)
	} else if t3CodeThread != "" {
		// Only the T3 Code inventory gives a T3 Code thread a workspace.
		s.externalSessions.forget(id)
	} else {
		s.externalSessions.markDue(id, hook)
	}
	if saved == nil || saved.RuntimeSessionKey == "" || s.agentActivity == nil {
		return nil
	}
	ws, err := s.db.GetWorkspace(ctx, saved.WorkspaceID)
	if err != nil {
		slog.Warn("get mirrored workspace", "session_key", saved.RuntimeSessionKey, "err", err)
		return nil
	}
	if ws == nil {
		return nil
	}
	// The chat's agent status comes from these events, as a launched agent's does.
	hook.CWD = ws.WorktreePath
	if err := s.agentActivity.HandleEvent(ctx, agent, &hook, saved.RuntimeSessionKey); err != nil {
		slog.Warn("record mirrored agent activity", "session_key", saved.RuntimeSessionKey, "err", err)
		// A report SessionEnd fails to clear would show the agent working
		// indefinitely, so the hook fails as a launched agent's does.
		if hook.HookEventName == "SessionEnd" {
			return fmt.Errorf("record mirrored agent activity: %w", err)
		}
	}
	return nil
}

// hookShowsPrompt reports whether a hook shows the agent had a prompt, even one
// whose own hook Forge missed: any turn activity does, as does resuming a
// session. Startup, exit, and Claude Code's idle notice also come from an agent
// never prompted.
func hookShowsPrompt(hook agentactivity.HookEvent) bool {
	switch hook.HookEventName {
	case "SessionStart":
		return hook.Source == "resume" || hook.Source == "fork"
	case "SessionEnd":
		return false
	case "Notification":
		return hook.NotificationType == "permission_prompt" || hook.NotificationType == "elicitation_dialog"
	default:
		return true
	}
}

func (s *Handler) runExternalAgentSessionLoop(ctx context.Context) {
	ticker := time.NewTicker(externalSessionPassInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runExternalAgentSessionPass(ctx)
		}
	}
}

// runExternalAgentSessionPass notices agents that exited without a SessionEnd
// hook and adopts sessions whose worktree now holds an open pull request,
// including sessions that ended recently, whose pull request may sync after.
func (s *Handler) runExternalAgentSessionPass(ctx context.Context) {
	sessions, err := s.db.ListActiveExternalAgentSessions(ctx)
	if err != nil {
		slog.Warn("list external agent sessions", "err", err)
		return
	}
	adoptableSince := time.Now().Add(-externalSessionAdoptionAfterExit)
	ended, err := s.db.ListEndedUnadoptedExternalAgentSessions(ctx, adoptableSince)
	if err != nil {
		slog.Warn("list ended external agent sessions", "err", err)
		return
	}
	sessions = append(sessions, ended...)
	adopt := s.configSnapshot().AdoptExternalAgents
	for i := range sessions {
		session := &sessions[i]
		id := externalSessionID{session.Agent, session.SessionID}
		if session.EndedAt == nil && externalProcessGone(*session) {
			s.endExternalSession(ctx, id, *session)
			continue
		}
		// T3 Code threads get workspaces from the T3 Code inventory, which
		// reads T3 Code's own state, not from their hooks.
		if !adopt || session.WorkspaceID != "" || session.T3CodeThreadID != "" ||
			(session.EndedAt != nil && session.EndedAt.Before(adoptableSince)) ||
			!s.externalSessions.startCheck(id) {
			continue
		}
		if err := s.adoptExternalSession(ctx, session, sessions); err != nil {
			slog.Warn("adopt external agent session", "agent", session.Agent, "err", err)
		}
	}
	if err := s.db.DeleteEndedUnadoptedExternalAgentSessions(ctx, adoptableSince); err != nil {
		slog.Warn("forget ended external agent sessions", "err", err)
	}
}

// unlinkT3CodeThread records that Forge stopped following a T3 Code thread, so
// the inventory never maps it again and Forge sends it no more prompts.
func (s *Handler) unlinkT3CodeThread(ctx context.Context, threadID string) error {
	if s.db == nil || threadID == "" {
		return nil
	}
	return s.db.UnlinkT3CodeThread(ctx, threadID, time.Now())
}

func externalProcessGone(session db.ExternalAgentSession) bool {
	return agentprocess.Identity{PID: session.ProcessID, Start: session.ProcessStart}.Gone()
}

// externalSessionHasConversation reports whether session has received a prompt
// or written conversation messages to its transcript, so an unprompted startup
// or probe session does not create an empty chat.
func externalSessionHasConversation(session db.ExternalAgentSession) bool {
	return session.Prompted || localruntime.MirroredTranscriptHasMessages(session.Agent, session.TranscriptPath)
}

func (s *Handler) endExternalSession(ctx context.Context, id externalSessionID, session db.ExternalAgentSession) {
	ended, err := s.db.MarkExternalAgentProcessEnded(
		ctx, id.agent, id.sessionID, session.ProcessID, session.ProcessStart, time.Now(),
	)
	if err != nil {
		slog.Warn("record external agent exit", "agent", id.agent, "err", err)
		return
	}
	// A report since the check named another process: the session was resumed
	// and runs again, so its tracked hooks and activity stay.
	if !ended {
		return
	}
	s.externalSessions.forget(id)
	if session.RuntimeSessionKey != "" && s.agentActivity != nil {
		if err := s.agentActivity.Remove(id.agent, id.sessionID, session.RuntimeSessionKey); err != nil {
			slog.Warn("clear mirrored agent activity", "session_key", session.RuntimeSessionKey, "err", err)
		}
	}
}

// adoptExternalSession gives the session a workspace on its own worktree when
// that worktree holds an open pull request's head. A worktree's chat follows
// one agent at a time, so an agent started inside another agent waits its turn.
func (s *Handler) adoptExternalSession(
	ctx context.Context, session *db.ExternalAgentSession, running []db.ExternalAgentSession,
) error {
	unlock := s.externalOwnershipLocks.Lock(session.SessionID)
	defer unlock()
	registration, err := s.db.GetExternalAgentRegistration(ctx, session.Agent, session.SessionID)
	if err != nil {
		return err
	}
	var origin platform.RepositoryIdentity
	if registration != nil {
		origin, err = s.hookRepository(ctx, session)
		if err != nil || !origin.Valid() || origin == registration.Repo {
			return err
		}
		// A hook may have superseded this candidate before the lock.
		latest, err := s.db.GetExternalAgentSession(ctx, session.Agent, session.SessionID)
		if err != nil || latest == nil || latest.HookRepoID != session.HookRepoID || latest.CWD != session.CWD || latest.T3CodeThreadID != "" || externalSessionOwned(latest) {
			return err
		}
		// If the route changed hands, it cannot establish an unrelated worker.
		current, err := s.db.GetActiveRepoByProviderID(ctx, registration.Repo)
		if err != nil || current == nil {
			return err
		}
	}
	if localruntime.MirroredTranscriptIsRoborev(session.Agent, session.TranscriptPath) ||
		!externalSessionHasConversation(*session) {
		return nil
	}
	match, err := s.workspacePRMonitor.FindExternalWorktreePR(ctx, session.CWD, func(remote string) *db.PlatformIdentity {
		return projects.ParseRemoteURLWithKnownPlatforms(remote, s.knownProjectPlatformHosts())
	})
	if err != nil || match == nil {
		return err
	}
	if registration != nil {
		// A second remote may have supplied the PR. Only adopt a positively
		// disambiguated conversation from another repository.
		target, err := s.db.GetRepoByIdentity(ctx, db.RepoIdentity{Platform: match.Identity.Platform, PlatformHost: match.Identity.Host, Owner: match.Identity.Owner, Name: match.Identity.Name})
		if err != nil || target == nil || target.Identity() != origin {
			return err
		}
	}
	ws, created, err := s.externalWorkspace(ctx, match)
	if err != nil || ws == nil {
		return err
	}
	if !created {
		for _, other := range running {
			if other.WorkspaceID == ws.ID {
				return nil
			}
		}
		// A chat may have resumed the session from the picker while it waited,
		// and two chats would drive the one conversation over each other.
		chats, err := s.workspaceChats(ctx, ws.ID)
		if err != nil {
			return err
		}
		if held, err := s.runtime.ACPSessionHeld(ws.ID, session.SessionID, chats); err != nil || held {
			return err
		}
	} else {
		// Setup runs even when recording the chat fails below, or the new
		// workspace stays creating; a later pass adds the chat.
		defer func() {
			s.PublishWorkspaceCreated(ws.ID, true)
			s.runWorkspaceSetup(ws)
		}()
	}
	key, err := localruntime.NewSessionKey(ws.ID)
	if err != nil {
		return err
	}
	targetKey, label := session.Agent, session.Agent
	if target, ok := s.externalChatTarget(session.Agent); ok {
		targetKey, label = target.Key, target.Label
	}
	if err := s.workspaces.RecordRuntimeSession(ctx, db.WorkspaceRuntimeSession{
		WorkspaceID: ws.ID, SessionKey: key, TargetKey: targetKey, Label: label,
		Kind: string(localruntime.LaunchTargetACP), Scope: "session", CreatedAt: time.Now().UTC(),
	}); err != nil {
		return fmt.Errorf("record mirrored chat: %w", err)
	}
	if err := s.db.AdoptExternalAgentSession(ctx, session.Agent, session.SessionID, ws.ID, key); err != nil {
		// The next pass adds a chat for the still unadopted session, so this
		// one would stay as a chat that follows nothing. The link fails when
		// shutdown cancels ctx, and the removal must still run then.
		if removeErr := s.db.DeleteWorkspaceRuntimeSession(context.WithoutCancel(ctx), ws.ID, key); removeErr != nil {
			return errors.Join(err, fmt.Errorf("remove unadopted chat: %w", removeErr))
		}
		return err
	}
	// Later sessions in this pass read running, so they see this adoption.
	session.WorkspaceID = ws.ID
	if hook, ok := s.externalSessions.lastHook(externalSessionID{session.Agent, session.SessionID}); ok && s.agentActivity != nil {
		// Hooks before adoption had no chat to report to; the latest one says
		// whether the agent is mid-turn now.
		hook.CWD = ws.WorktreePath
		if err := s.agentActivity.HandleEvent(ctx, session.Agent, &hook, key); err != nil {
			slog.Warn("record mirrored agent activity", "session_key", key, "err", err)
		}
	}
	if !created {
		s.broadcastWorkspaceStatus(ws.ID)
	}
	return nil
}

// externalWorkspace returns the workspace a match belongs in, creating it on the
// external worktree when the pull request has none. It returns nil when the pull
// request already has a workspace elsewhere or Forge owns the checkout.
func (s *Handler) externalWorkspace(ctx context.Context, match *workspace.ExternalWorktreePR) (*workspace.Workspace, bool, error) {
	workspaces, err := s.db.ListWorkspaces(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("list workspaces: %w", err)
	}
	for i := range workspaces {
		if !agentactivity.SameWorkspace(workspaces[i].WorktreePath, match.WorktreePath) {
			continue
		}
		// A checkout that moved to another pull request's branch keeps its
		// first workspace, which the new conversation does not belong in.
		if workspaces[i].ExternalWorktree && externalWorkspaceHolds(&workspaces[i], match) {
			return &workspaces[i], false, nil
		}
		return nil, false, nil
	}
	provider, err := platform.NormalizeKind(match.Identity.Platform)
	if err != nil {
		return nil, false, fmt.Errorf("external worktree provider: %w", err)
	}
	spec, err := s.resolveWorkspaceLaunchSpec(ctx, providerplane.RepositoryRoute{
		Provider: string(provider), PlatformHost: match.Identity.Host,
		Owner: match.Identity.Owner, Name: match.Identity.Name,
	}, platform.RepositoryKey{}, db.WorkspaceItemTypePullRequest, match.Number, "", false)
	if err != nil {
		return nil, false, fmt.Errorf("resolve launch specification: %w", err)
	}
	ws, err := s.workspaces.CreateExternalFromLaunchSpec(ctx, spec, match.WorktreePath, match.Branch)
	if errors.Is(err, workspace.ErrWorkspaceDuplicate) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("create workspace: %w", err)
	}
	return ws, true, nil
}

func externalWorkspaceHolds(ws *db.Workspace, match *workspace.ExternalWorktreePR) bool {
	return ws.ItemType == db.WorkspaceItemTypePullRequest && ws.ItemNumber == match.Number &&
		strings.EqualFold(ws.Platform, match.Identity.Platform) && strings.EqualFold(ws.PlatformHost, match.Identity.Host) &&
		strings.EqualFold(ws.RepoOwner, match.Identity.Owner) && strings.EqualFold(ws.RepoName, match.Identity.Name)
}

// externalChatTarget finds the configured chat agent of an agent family, which
// takes over the session once the external agent exits.
func (s *Handler) externalChatTarget(agent string) (localruntime.LaunchTarget, bool) {
	for _, target := range s.runtime.LaunchTargets() {
		if target.Kind == localruntime.LaunchTargetACP && target.Available &&
			strings.HasPrefix(strings.ToLower(target.Key), agent) {
			return target, true
		}
	}
	return localruntime.LaunchTarget{}, false
}

// mirroredWorkspaceChat serves a chat that follows an agent running outside
// Forge, for as long as ctx lasts. It returns nil when key is not such a chat.
func (s *Handler) mirroredWorkspaceChat(
	ctx context.Context, ws *db.Workspace, item db.WorkspaceRuntimeSession,
) (*localruntime.DormantACP, error) {
	session, err := s.db.GetExternalAgentSessionByRuntimeKey(ctx, item.SessionKey)
	if err != nil {
		return nil, fmt.Errorf("get mirrored session: %w", err)
	}
	if session == nil || session.HandedOffAt != nil {
		return nil, nil
	}
	background := context.WithoutCancel(ctx)
	chat := s.runtime.MirrorACP(localruntime.ACPMirror{
		Key: item.SessionKey, Agent: session.Agent, SessionID: session.SessionID,
		TranscriptPath: session.TranscriptPath,
		Status:         func() localruntime.ACPMirrorStatus { return s.mirrorStatus(background, ws, item, *session) },
		Deliver: func(command localruntime.ACPCommand) error {
			id := ""
			if command.Type == "prompt" {
				id = command.ID
			}
			return s.mirrorDeliveries.deliver(item.SessionKey, id, func() error {
				return s.deliverToExternalAgent(background, *session, command)
			})
		},
		Start: func() (localruntime.ACPChat, error) {
			return s.startMirroredChat(background, ws, item, *session)
		},
		Delivered: func(id string) (bool, error) { return s.mirrorDeliveries.delivered(item.SessionKey, id) },
		Live: func() localruntime.ACPChat {
			live, err := s.runtime.ACP(ws.ID, item.SessionKey)
			if err != nil {
				return nil
			}
			return live
		},
	})
	s.runBackground(func(bgCtx context.Context) {
		followCtx, cancel := context.WithCancel(bgCtx)
		defer cancel()
		defer context.AfterFunc(ctx, cancel)()
		chat.Follow(followCtx)
	})
	return chat, nil
}

// mirrorStatus reads the agent's state. Anything unknown reads as still running,
// so a second process never starts on the session.
func (s *Handler) mirrorStatus(
	ctx context.Context, ws *db.Workspace, item db.WorkspaceRuntimeSession, session db.ExternalAgentSession,
) localruntime.ACPMirrorStatus {
	current, err := s.db.GetExternalAgentSession(ctx, session.Agent, session.SessionID)
	if err != nil || current == nil {
		return localruntime.ACPMirrorStatus{Running: true}
	}
	if current.EndedAt != nil || externalProcessGone(*current) {
		return localruntime.ACPMirrorStatus{TranscriptPath: current.TranscriptPath, Prompted: current.Prompted}
	}
	status := localruntime.ACPMirrorStatus{
		Running: true, Writable: current.HerdrPaneID != "",
		TranscriptPath: current.TranscriptPath, Prompted: current.Prompted,
	}
	for _, report := range s.agentActivity.LiveReportsForWorkspace(ws.WorktreePath, []string{item.SessionKey}) {
		switch report.State {
		case agentactivity.StateWorking:
			status.Busy = true
		case agentactivity.StateApproval, agentactivity.StateInput:
			status.Busy, status.AwaitingInput = true, true
		case agentactivity.StateIdle, agentactivity.StateWaiting, agentactivity.StateDone:
		}
	}
	return status
}

// deliverToExternalAgent types a person's prompt or stop into the agent's Herdr
// pane. The agent's transcript then shows it, the same as if it had been typed
// there.
func (s *Handler) deliverToExternalAgent(
	ctx context.Context, session db.ExternalAgentSession, command localruntime.ACPCommand,
) error {
	current, err := s.db.GetExternalAgentSession(ctx, session.Agent, session.SessionID)
	if err != nil {
		return err
	}
	if current == nil || current.HerdrPaneID == "" {
		return localruntime.ErrACPMirrorReadOnly
	}
	args := []string{"agent", "send-keys", current.HerdrPaneID, "esc"}
	if command.Type == "prompt" {
		args = []string{"agent", "prompt", current.HerdrPaneID, command.Text}
	}
	ctx, cancel := context.WithTimeout(ctx, externalDeliverTimeout)
	defer cancel()
	cmd := procutil.CommandContext(ctx, "herdr", args...)
	cmd.Env = append(localruntime.SessionEnvironment(os.Environ(), nil), "HERDR_SOCKET_PATH="+current.HerdrSocketPath)
	output, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("herdr isn't on the Forge daemon's PATH, so Forge can't type into this agent's pane")
	}
	var failure struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(output, &failure) == nil && failure.Error.Message != "" {
		return fmt.Errorf("herdr: %s", failure.Error.Message)
	}
	return fmt.Errorf("herdr: %w: %s", err, strings.TrimSpace(string(output)))
}

// sending to a finished child thread starts a new subagent task on its parent.

// errT3CodeUnlinked refuses a prompt to a T3 Code thread that was settled or
// that Forge stopped following.
const errT3CodeUnlinked = localruntime.ACPMirrorRefusalError("this chat is disconnected from T3 Code; start a new chat in Forge to continue")

var errT3CLINotFound = errors.New("t3 isn't on the Forge daemon's PATH, so Forge can't send this prompt to the agent's T3 Code thread")

// t3CLIMissing reports a t3 that could not be run because it is gone: not
// on PATH, or removed from the path Forge resolved.
func t3CLIMissing(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)
}

type t3ThreadCheckError struct {
	stderr string
	err    error
}

func (e *t3ThreadCheckError) Error() string {
	return "t3 thread show: " + e.stderr
}

func (e *t3ThreadCheckError) Unwrap() error { return e.err }

// isT3CodeSubagentThread reports whether threadID names a T3 Code child thread
// (a delegated task or provider subagent).
func isT3CodeSubagentThread(threadID string) bool {
	threadID = strings.TrimSpace(threadID)
	return strings.HasPrefix(threadID, "thread:delegated-task:") ||
		strings.HasPrefix(threadID, "thread:subagent:")
}

// deliverToT3CodeThread verifies thread is still unsettled, then sends prompt
// through T3 Code's CLI. Any status-check failure fails closed so a settled
// thread is never reopened.
func (s *Handler) deliverToT3CodeThread(ctx context.Context, thread, prompt string) error {
	settled, err := checkT3CodeThreadSettled(ctx, s.t3CLI(), thread)
	// T3 Code reports a thread it has not committed yet as missing, as it
	// does one deleted from T3 Code, so a missing thread is not ended: a
	// prompt can read it while a launch is in flight, or after a launch
	// whose reply was lost, before T3 Code commits it.
	if errors.Is(err, errT3CodeThreadMissing) {
		return t3PromptNotSentError{errors.New("T3 Code has no such thread yet, or it was deleted in T3 Code, so Forge didn't send this prompt")}
	}
	if err != nil {
		if t3CLIMissing(err) {
			return t3PromptNotSentError{errT3CLINotFound}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return t3PromptNotSentError{errors.New("T3 Code didn't answer in time, so Forge didn't send this prompt. Try again")}
		}
		if checkErr, ok := errors.AsType[*t3ThreadCheckError](err); ok && checkErr.stderr != "" {
			return t3PromptNotSentError{fmt.Errorf("T3 Code didn't confirm thread status, so Forge didn't send this prompt: %s", checkErr.stderr)}
		}
		slog.Warn("check t3code thread settled state before delivery", "thread_id", thread, "err", err)
		return t3PromptNotSentError{errors.New("T3 Code sent an answer Forge couldn't read, so Forge didn't send this prompt. Try again")}
	}
	if settled {
		if unlinkErr := s.unlinkT3CodeThread(ctx, thread); unlinkErr != nil {
			slog.Warn("unlink settled t3code thread", "thread_id", thread, "err", unlinkErr)
		}
		return errT3CodeUnlinked
	}
	// Deleting the workspace while `t3 thread show` runs unlinks the thread;
	// recheck before delivering the prompt.
	if unlinked, err := s.db.IsT3CodeThreadUnlinked(ctx, thread); err != nil {
		return t3PromptNotSentError{err}
	} else if unlinked {
		return errT3CodeUnlinked
	}
	return sendToT3CodeThread(ctx, s.t3CLI(), thread, prompt)
}

// t3PromptNotSentError is a delivery failure before Forge handed the prompt to
// T3 Code, so the prompt can be sent again.
type t3PromptNotSentError struct{ err error }

func (e t3PromptNotSentError) Error() string { return e.err.Error() }
func (e t3PromptNotSentError) Unwrap() error { return e.err }

// t3CLI returns the t3 executable for the host's T3 Code server, falling back
// to t3 on PATH.
func (s *Handler) t3CLI() string {
	if s.t3Code != nil {
		if bin, _ := s.t3Code.ResolveBinary(); bin != "" {
			return bin
		}
	}
	return "t3"
}

// checkT3CodeThreadSettled asks T3 Code's CLI, bin, whether thread is settled.
func checkT3CodeThreadSettled(ctx context.Context, bin, thread string) (bool, error) {
	state, err := readT3CodeThreadState(ctx, bin, thread)
	return state.Settled, err
}

// errT3CodeThreadMissing reports that T3 Code has no thread with the id.
var errT3CodeThreadMissing = errors.New("T3 Code has no such thread")

// t3CodeThreadState is what `t3 thread show` reports about a thread.
type t3CodeThreadState struct {
	Settled      bool   `json:"settled"`
	ProjectID    string `json:"projectId"`
	Branch       string `json:"branch"`
	WorktreePath string `json:"worktreePath"`
}

// readT3CodeThreadState asks T3 Code's CLI, bin, for thread's state.
func readT3CodeThreadState(ctx context.Context, bin, thread string) (t3CodeThreadState, error) {
	checkCtx, cancel := context.WithTimeout(ctx, t3CodeThreadCheckTimeout)
	defer cancel()
	cmd := t3code.CLICommand(checkCtx, bin, "thread", "show", "--json", "--messages", "0", "--", thread)
	cmd.Env = localruntime.SessionEnvironment(cmd.Environ(), nil)
	output, err := cmd.Output()
	if err != nil {
		if errors.Is(checkCtx.Err(), context.DeadlineExceeded) {
			return t3CodeThreadState{}, context.DeadlineExceeded
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			if message := strings.TrimSpace(string(exitErr.Stderr)); message != "" {
				// T3 Code v0.1.13 answers an unknown thread this way.
				if strings.Contains(message, "is no longer available") {
					err = fmt.Errorf("%w: %w", errT3CodeThreadMissing, err)
				}
				return t3CodeThreadState{}, &t3ThreadCheckError{stderr: message, err: err}
			}
		}
		return t3CodeThreadState{}, err
	}
	var reply struct {
		Thread t3CodeThreadState `json:"thread"`
	}
	if err := json.Unmarshal(output, &reply); err != nil {
		return t3CodeThreadState{}, fmt.Errorf("decode t3 thread show: %w", err)
	}
	return reply.Thread, nil
}

// sendToT3CodeThread gives a prompt to a T3 Code thread through T3 Code's CLI,
// which signs in on its own. T3 Code runs it as the thread's next turn, so the
// thread and the agent's transcript both record it.
func sendToT3CodeThread(ctx context.Context, bin, thread, text string) error {
	ctx, cancel := context.WithTimeout(ctx, externalDeliverTimeout)
	defer cancel()
	// The prompt goes on stdin, so text that starts with a dash is never read
	// as a flag.
	cmd := t3code.CLICommand(ctx, bin, "thread", "send", "--", thread, "-")
	cmd.Stdin = strings.NewReader(text)
	cmd.Env = localruntime.SessionEnvironment(cmd.Environ(), nil)
	output, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	// A t3 that disappeared after the thread check never received the prompt.
	if t3CLIMissing(err) {
		return t3PromptNotSentError{errT3CLINotFound}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("T3 Code didn't confirm it got this prompt in time. Check the T3 Code thread, including its queued messages, before you send it again")
	}
	if message := strings.TrimSpace(string(output)); message != "" {
		return fmt.Errorf("T3 Code: %s", message)
	}
	return fmt.Errorf("T3 Code: %w", err)
}

// startMirroredChat starts a Forge-run agent on the session once its external
// agent has exited, and records that Forge now holds it.
func (s *Handler) startMirroredChat(
	ctx context.Context, ws *db.Workspace, item db.WorkspaceRuntimeSession, session db.ExternalAgentSession,
) (localruntime.ACPChat, error) {
	current, err := s.db.GetExternalAgentSession(ctx, session.Agent, session.SessionID)
	if err != nil {
		return nil, fmt.Errorf("read external agent session: %w", err)
	}
	if current == nil || (current.EndedAt == nil && !externalProcessGone(*current)) {
		return nil, localruntime.ErrACPMirrorStillRunning
	}
	target, ok := s.externalChatTarget(session.Agent)
	if !ok {
		return nil, fmt.Errorf("To continue this session in Forge, add a chat agent in Settings whose key starts with %q, such as %s-chat.", session.Agent, session.Agent) //nolint:staticcheck // ST1005: the chat shows this text verbatim as a full sentence.
	}
	// The handoff launches an agent that never ran here, so it passes the
	// repository check every launch does.
	if err := s.workspaces.PrepareAgentLaunchContext(ctx, workspace.PrepareAgentLaunchContextOptions{
		WorkspaceID: ws.ID, TargetKey: target.Key,
	}); err != nil {
		return nil, fmt.Errorf("check the workspace's repository: %w", err)
	}
	// The chat's row is re-read under the runtime lock: a Stop that removed it
	// must not see this write bring it back and the agent start anyway.
	err = s.withWorkspaceACP(ctx, ws.ID, func(stored []db.WorkspaceRuntimeSession) error {
		current, ok := storedChat(stored, item.SessionKey)
		if !ok {
			return localruntime.ErrSessionNotFound
		}
		if current.TargetKey == target.Key {
			return nil
		}
		current.TargetKey, current.Label = target.Key, target.Label
		if err := s.workspaces.RecordRuntimeSession(ctx, current); err != nil {
			return fmt.Errorf("record chat agent: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.runtime.PrepareMirroredACP(ctx, target.Key, ws.ID, item.SessionKey, ws.WorktreePath); err != nil {
		return nil, fmt.Errorf("prepare chat agent: %w", err)
	}
	chat, err := s.startWorkspaceChat(ctx, ws, item.SessionKey)
	if err != nil {
		return nil, err
	}
	if err := s.db.MarkExternalAgentSessionHandedOff(ctx, session.Agent, session.SessionID, time.Now()); err != nil {
		slog.Warn("record mirrored chat handoff", "session_key", item.SessionKey, "err", err)
	}
	s.externalSessions.forget(externalSessionID{session.Agent, session.SessionID})
	return chat, nil
}
