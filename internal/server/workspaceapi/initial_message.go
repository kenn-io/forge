package workspaceapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// maxTerminalAgentMessageBytes bounds a message pasted into a terminal
// agent. ACP prompts travel as protocol messages and have no size limit.
const maxTerminalAgentMessageBytes = 64 << 10

const (
	initialMessagePending   = "pending"
	initialMessageDelivered = "delivered"
	initialMessageUncertain = "uncertain"
)

var ErrInitialMessageInputModeNotReady = errors.New("agent terminal input mode is not ready")

type initialMessageKey struct {
	workspaceID       string
	runtimeSessionKey string
}

// initialMessageAttempt is deliberately process-local. The normalized prompt
// is retained only so retries against this daemon can be compared without
// exposing prompt content through the API. Daemon restart clears all attempts.
type initialMessageAttempt struct {
	TargetKey   string
	Message     string
	State       string
	ReservedAt  time.Time
	DeliveredAt *time.Time
}

type initialMessagePathInput struct {
	ID         string `path:"id"`
	SessionKey string `path:"session_key"`
}

type submitInitialMessageInput struct {
	ID         string `path:"id"`
	SessionKey string `path:"session_key"`
	Body       struct {
		TargetKey string `json:"target_key"`
		Message   string `json:"message"`
	}
}

type initialMessageOutput struct {
	Body agentInitialMessageStatusResponse
}

// normalizeAgentMessage validates a message for an agent of the given kind.
// Every agent gets valid, non-blank UTF-8 with normalized line endings; only
// terminal agents, which receive it as pasted input, also refuse control
// characters and large messages.
func normalizeAgentMessage(message string, kind localruntime.LaunchTargetKind) (string, int, error) {
	if !utf8.ValidString(message) {
		return "", 0, errors.New("message must be valid UTF-8")
	}
	message = strings.ReplaceAll(message, "\r\n", "\n")
	message = strings.ReplaceAll(message, "\r", "\n")
	if strings.TrimSpace(message) == "" {
		return "", 0, errors.New("message must not be blank")
	}
	if kind == localruntime.LaunchTargetACP || kind == localruntime.LaunchTargetT3Code {
		return message, len(message), nil
	}
	for _, value := range message {
		if value != '\n' && !unicode.IsPrint(value) {
			return "", 0, fmt.Errorf("message contains unsafe control character U+%04X", value)
		}
	}
	messageBytes := len(message)
	if messageBytes > maxTerminalAgentMessageBytes {
		return "", 0, errors.New("message must not exceed 64 KiB after line-ending normalization")
	}
	return message, messageBytes, nil
}

// runtimeSessionKind is the kind of a workspace's runtime session, or empty
// when there is none; an unknown session gets the terminal rules.
func (s *Handler) runtimeSessionKind(ctx context.Context, workspaceID, sessionKey string) localruntime.LaunchTargetKind {
	for _, session := range s.runtime.ListSessions(workspaceID) {
		if session.Key == sessionKey {
			return session.Kind
		}
	}
	if row, err := s.storedT3CodeSession(ctx, workspaceID, sessionKey); err == nil && row != nil {
		return localruntime.LaunchTargetT3Code
	}
	return ""
}

func (s *Handler) getInitialMessageStatus(
	ctx context.Context,
	input *initialMessagePathInput,
) (*initialMessageOutput, error) {
	result, err := s.GetInitialMessageService(ctx, input.ID, input.SessionKey)
	if err != nil {
		return nil, err
	}
	return &initialMessageOutput{Body: *initialMessageResultResponse(result)}, nil
}

func (s *Handler) submitInitialMessage(
	ctx context.Context,
	input *submitInitialMessageInput,
) (*initialMessageOutput, error) {
	result, err := s.SubmitInitialMessageService(ctx, InitialMessageRequest{
		WorkspaceID: input.ID, RuntimeSessionKey: input.SessionKey,
		TargetKey: input.Body.TargetKey, Message: input.Body.Message,
	})
	if errors.Is(err, ErrInitialMessageInputModeNotReady) {
		return nil, httpapi.Validation("body.message", err.Error())
	}
	if err != nil {
		return nil, err
	}
	return &initialMessageOutput{Body: *initialMessageResultResponse(result)}, nil
}

func (s *Handler) GetInitialMessageService(
	_ context.Context, workspaceID, runtimeSessionKey string,
) (InitialMessageResult, error) {
	attempt, ok := s.initialMessageAttempt(workspaceID, runtimeSessionKey)
	if !ok {
		return InitialMessageResult{}, httpapi.NotFound(
			httpapi.CodeNotFound, "initial message status not found", nil,
		)
	}
	return initialMessageAttemptResult(attempt), nil
}

func (s *Handler) SubmitInitialMessageService(
	ctx context.Context, req InitialMessageRequest,
) (InitialMessageResult, error) {
	if s.workspaces == nil || s.runtime == nil {
		return InitialMessageResult{}, httpapi.ServiceUnavailable("initial message delivery not configured")
	}
	targetKey := strings.ToLower(strings.TrimSpace(req.TargetKey))
	if targetKey == "" {
		return InitialMessageResult{}, httpapi.Validation("body.target_key", "target_key is required")
	}
	message, _, err := normalizeAgentMessage(req.Message, s.runtimeSessionKind(ctx, req.WorkspaceID, req.RuntimeSessionKey))
	if err != nil {
		return InitialMessageResult{}, httpapi.Validation("body.message", err.Error())
	}
	proposed := initialMessageAttempt{TargetKey: targetKey, Message: message}
	if existing, ok := s.initialMessageAttempt(req.WorkspaceID, req.RuntimeSessionKey); ok {
		return existingInitialMessageAttemptResult(existing, proposed)
	}
	summary, err := s.workspaces.GetSummary(ctx, req.WorkspaceID)
	if err != nil {
		return InitialMessageResult{}, httpapi.Internal("get workspace failed")
	}
	if summary == nil {
		return InitialMessageResult{}, httpapi.NotFound(
			httpapi.CodeWorkspaceNotFound, "workspace not found", nil,
		)
	}
	liveTarget := ""
	for _, runtimeSession := range s.runtime.ListSessions(req.WorkspaceID) {
		if runtimeSession.Key == req.RuntimeSessionKey &&
			runtimeSession.Kind.IsAgent() &&
			(runtimeSession.Status == localruntime.SessionStatusStarting ||
				runtimeSession.Status == localruntime.SessionStatusRunning) {
			liveTarget = strings.ToLower(strings.TrimSpace(runtimeSession.TargetKey))
			break
		}
	}
	// A T3 Code thread is recorded but never in the runtime manager.
	var t3Row *db.WorkspaceRuntimeSession
	if liveTarget == "" {
		if t3Row, err = s.storedT3CodeSession(ctx, req.WorkspaceID, req.RuntimeSessionKey); err != nil {
			return InitialMessageResult{}, httpapi.Internal("read T3 Code session failed")
		}
		if t3Row != nil {
			liveTarget = strings.ToLower(strings.TrimSpace(t3Row.TargetKey))
		}
	}
	if liveTarget == "" {
		return InitialMessageResult{}, httpapi.Conflict(
			httpapi.CodeConflict, "agent runtime session is not live", nil,
		)
	}
	if liveTarget != targetKey {
		return InitialMessageResult{}, httpapi.Conflict(
			httpapi.CodeConflict, "target_key does not match the live agent runtime", nil,
		)
	}
	attempt, reserved := s.reserveInitialMessageAttempt(req.WorkspaceID, req.RuntimeSessionKey, proposed)
	if !reserved {
		return existingInitialMessageAttemptResult(attempt, proposed)
	}
	if t3Row != nil {
		err = s.deliverToT3CodeThread(ctx, t3Row.T3CodeThreadID, localruntime.ACPCommand{Type: "prompt", Text: message})
		if errors.Is(err, errT3CodeUnlinked) {
			s.endT3CodeSession(ctx, req.WorkspaceID, req.RuntimeSessionKey)
		}
	} else {
		err = s.runtime.SubmitInitialMessage(ctx, req.WorkspaceID, req.RuntimeSessionKey, message, messageSender(req.FromAgent))
	}
	if err != nil {
		return s.handleInitialMessageSubmitError(
			req.WorkspaceID, req.RuntimeSessionKey, proposed, err,
		)
	}
	delivered := s.finishInitialMessageAttempt(
		req.WorkspaceID, req.RuntimeSessionKey, initialMessageDelivered,
	)
	return initialMessageAttemptResult(delivered), nil
}

// messageSender names who sends a message through these services. An agent's
// is a coordinator's; ACP chats tag the prompt with it.
func messageSender(fromAgent bool) localruntime.ACPSender {
	if fromAgent {
		return localruntime.ACPSender{Kind: localruntime.ACPSenderCoordinator}
	}
	return localruntime.ACPSender{Kind: localruntime.ACPSenderUser}
}

// SubmitAgentMessageService delivers a follow-up message an agent sends
// through a Forge tool.
func (s *Handler) SubmitAgentMessageService(
	ctx context.Context, workspaceID, runtimeSessionKey, message string,
) (AgentMessageResult, error) {
	return s.submitAgentMessage(ctx, workspaceID, runtimeSessionKey, message, messageSender(true), true)
}

// submitAgentMessage delivers one message from sender to a live agent
// session. With startStoredChat it first starts the agent of a stored chat
// that is not running.
func (s *Handler) submitAgentMessage(
	ctx context.Context, workspaceID, runtimeSessionKey, message string,
	sender localruntime.ACPSender, startStoredChat bool,
) (AgentMessageResult, error) {
	if s.runtime == nil {
		return AgentMessageResult{}, httpapi.ServiceUnavailable("agent message delivery not configured")
	}
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" {
		return AgentMessageResult{}, httpapi.Validation("workspace_id", "workspace_id is required")
	}
	runtimeSessionKey = strings.TrimSpace(runtimeSessionKey)
	if runtimeSessionKey == "" {
		return AgentMessageResult{}, httpapi.Validation(
			"runtime_session_key", "runtime_session_key is required",
		)
	}
	if startStoredChat {
		if err := s.startStoredChatForMessage(ctx, workspaceID, runtimeSessionKey); err != nil {
			return AgentMessageResult{}, err
		}
	}
	message, messageBytes, err := normalizeAgentMessage(message, s.runtimeSessionKind(ctx, workspaceID, runtimeSessionKey))
	if err != nil {
		return AgentMessageResult{}, httpapi.Validation("message", err.Error())
	}
	if t3Row, t3Err := s.storedT3CodeSession(ctx, workspaceID, runtimeSessionKey); t3Err != nil {
		return AgentMessageResult{}, httpapi.Internal("read T3 Code runtime session: " + t3Err.Error())
	} else if t3Row != nil {
		return s.submitT3CodeAgentMessage(ctx, t3Row, message, messageBytes)
	}
	targetKey := ""
	for _, session := range s.runtime.ListSessions(workspaceID) {
		if session.Key == runtimeSessionKey && session.Kind.IsAgent() &&
			(session.Status == localruntime.SessionStatusStarting ||
				session.Status == localruntime.SessionStatusRunning) {
			targetKey = session.TargetKey
			break
		}
	}
	if targetKey == "" {
		return AgentMessageResult{}, httpapi.Conflict(
			httpapi.CodeConflict, "agent runtime session is not live", nil,
		)
	}
	if err := s.runtime.SubmitAgentMessage(ctx, workspaceID, runtimeSessionKey, message, sender); err != nil {
		if errors.Is(err, localruntime.ErrBracketedPasteInactive) {
			return AgentMessageResult{}, ErrInitialMessageInputModeNotReady
		}
		if errors.Is(err, localruntime.ErrInitialMessageNotWritten) ||
			errors.Is(err, localruntime.ErrACPSupervised) {
			return AgentMessageResult{}, httpapi.Conflict(httpapi.CodeConflict, err.Error(), nil)
		}
		return AgentMessageResult{}, httpapi.Internal("submit agent message failed")
	}
	return AgentMessageResult{
		TargetKey: targetKey, MessageBytes: messageBytes, SubmittedAt: s.now().UTC(),
	}, nil
}

// startStoredChatForMessage starts the agent of a stored chat that is not
// running, since a message needs it. Other runtimes are left to the caller's
// liveness check.
func (s *Handler) startStoredChatForMessage(ctx context.Context, workspaceID, key string) error {
	if _, err := s.runtime.ACP(workspaceID, key); err == nil || s.workspaces == nil {
		return nil
	}
	summary, err := s.getRuntimeWorkspace(ctx, workspaceID)
	if err != nil {
		return err
	}
	stored, err := s.workspaces.RuntimeSessionsForWorkspace(ctx, workspaceID)
	if err != nil {
		return httpapi.Internal("list runtime sessions: " + err.Error())
	}
	if _, ok := storedChat(stored, key); !ok {
		return nil
	}
	if s.db != nil {
		external, err := s.db.GetExternalAgentSessionByRuntimeKey(ctx, key)
		if err != nil {
			return httpapi.Internal("read mirrored chat: " + err.Error())
		}
		if external != nil && external.HandedOffAt == nil {
			return httpapi.Conflict(httpapi.CodeConflict, "a coordinator cannot send input to an agent running outside Forge", nil)
		}
	}
	if _, err := s.startWorkspaceChat(ctx, &summary.Workspace, key); err != nil {
		return httpapi.Conflict(httpapi.CodeConflict, "start chat agent: "+err.Error(), nil)
	}
	return nil
}

func (s *Handler) handleInitialMessageSubmitError(
	workspaceID string,
	runtimeSessionKey string,
	proposed initialMessageAttempt,
	err error,
) (InitialMessageResult, error) {
	if errors.Is(err, localruntime.ErrBracketedPasteInactive) {
		s.releaseInitialMessageAttempt(workspaceID, runtimeSessionKey, proposed)
		return InitialMessageResult{}, ErrInitialMessageInputModeNotReady
	}
	// A supervised chat, or a settled or unlinked T3 Code thread, refuses the
	// message before anything is written. A T3 Code failure before sending
	// leaves the message unsent too, so it can be submitted again.
	_, refused := errors.AsType[localruntime.ACPMirrorRefusalError](err)
	_, notSent := errors.AsType[t3PromptNotSentError](err)
	if refused || notSent || errors.Is(err, localruntime.ErrInitialMessageNotWritten) ||
		errors.Is(err, localruntime.ErrACPSupervised) {
		s.releaseInitialMessageAttempt(workspaceID, runtimeSessionKey, proposed)
		return InitialMessageResult{}, httpapi.Conflict(
			httpapi.CodeConflict, err.Error(), nil,
		)
	}
	uncertain := s.finishInitialMessageAttempt(
		workspaceID, runtimeSessionKey, initialMessageUncertain,
	)
	return initialMessageAttemptResult(uncertain), httpapi.Internal("submit initial message failed")
}

func existingInitialMessageAttemptResult(
	existing initialMessageAttempt,
	proposed initialMessageAttempt,
) (InitialMessageResult, error) {
	if existing.TargetKey != proposed.TargetKey ||
		existing.Message != proposed.Message {
		return initialMessageAttemptConflict(existing)
	}
	return initialMessageAttemptResult(existing), nil
}

func initialMessageAttemptConflict(
	existing initialMessageAttempt,
) (InitialMessageResult, error) {
	return InitialMessageResult{}, httpapi.Conflict(
		httpapi.CodeConflict,
		"an initial message attempt already exists for this runtime session",
		map[string]any{
			"target_key":    existing.TargetKey,
			"message_bytes": len(existing.Message),
			"state":         existing.State,
		},
	)
}

func (s *Handler) initialMessageAttempt(
	workspaceID string,
	runtimeSessionKey string,
) (initialMessageAttempt, bool) {
	s.initialMessagesMu.Lock()
	defer s.initialMessagesMu.Unlock()
	attempt, ok := s.initialMessages[initialMessageKey{
		workspaceID: workspaceID, runtimeSessionKey: runtimeSessionKey,
	}]
	return attempt, ok
}

func (s *Handler) reserveInitialMessageAttempt(
	workspaceID string,
	runtimeSessionKey string,
	proposed initialMessageAttempt,
) (initialMessageAttempt, bool) {
	s.initialMessagesMu.Lock()
	defer s.initialMessagesMu.Unlock()
	if s.initialMessages == nil {
		s.initialMessages = make(map[initialMessageKey]initialMessageAttempt)
	}
	key := initialMessageKey{
		workspaceID: workspaceID, runtimeSessionKey: runtimeSessionKey,
	}
	if existing, ok := s.initialMessages[key]; ok {
		return existing, false
	}
	proposed.State = initialMessagePending
	proposed.ReservedAt = s.now().UTC()
	s.initialMessages[key] = proposed
	return proposed, true
}

func (s *Handler) releaseInitialMessageAttempt(
	workspaceID string,
	runtimeSessionKey string,
	proposed initialMessageAttempt,
) {
	s.initialMessagesMu.Lock()
	defer s.initialMessagesMu.Unlock()
	key := initialMessageKey{
		workspaceID: workspaceID, runtimeSessionKey: runtimeSessionKey,
	}
	existing, ok := s.initialMessages[key]
	if ok && existing.State == initialMessagePending &&
		existing.TargetKey == proposed.TargetKey &&
		existing.Message == proposed.Message {
		delete(s.initialMessages, key)
	}
}

func (s *Handler) finishInitialMessageAttempt(
	workspaceID string,
	runtimeSessionKey string,
	state string,
) initialMessageAttempt {
	s.initialMessagesMu.Lock()
	defer s.initialMessagesMu.Unlock()
	key := initialMessageKey{
		workspaceID: workspaceID, runtimeSessionKey: runtimeSessionKey,
	}
	attempt := s.initialMessages[key]
	attempt.State = state
	if state == initialMessageDelivered {
		deliveredAt := s.now().UTC()
		attempt.DeliveredAt = &deliveredAt
	}
	s.initialMessages[key] = attempt
	return attempt
}

func (s *Handler) clearInitialMessageAttempts(workspaceID string) {
	s.initialMessagesMu.Lock()
	defer s.initialMessagesMu.Unlock()
	for key := range s.initialMessages {
		if key.workspaceID == workspaceID {
			delete(s.initialMessages, key)
		}
	}
}
