package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.kenn.io/forge/internal/workspace/agenthandoff"
)

const (
	defaultAgentHandoffTimeout     = 5 * time.Minute
	maxAgentHandoffTimeout         = 15 * time.Minute
	messageStatusRecoveryTimeout   = 6 * time.Second
	maxTerminalInitialMessage      = 64 << 10
	workspaceAgentPreferenceWindow = 14 * 24 * time.Hour
)

type workspaceSourceInput struct {
	Type  string                `json:"type" jsonschema:"item, adhoc or kata"`
	Item  *itemRefInput         `json:"item,omitempty"`
	AdHoc *adHocWorkspaceSource `json:"adhoc,omitempty"`
	Kata  *kataWorkspaceSource  `json:"kata,omitempty"`
}

// kataWorkspaceSource names a Kata task by the IDs workspace creation
// consumes; the output-only qualified reference is not an input.
type kataWorkspaceSource struct {
	DaemonID   string `json:"daemon_id"`
	ProjectUID string `json:"project_uid"`
	IssueUID   string `json:"issue_uid"`
}

type adHocWorkspaceSource struct {
	Repo   repoFilterInput `json:"repo"`
	Branch string          `json:"branch,omitempty"`
}

type spawnWorkspaceWithAgentInput struct {
	ExpectedRevision *DiffRevision         `json:"expected_revision,omitempty"`
	Source           *workspaceSourceInput `json:"source,omitempty"`
	Resume           *agentHandoffResume   `json:"resume,omitempty"`
	AgentTarget      string                `json:"agent_target,omitempty" jsonschema:"omit for the most used agent"`
	InitialMessage   string                `json:"initial_message"`
	Timeout          string                `json:"timeout,omitempty"`
}

type agentHandoffResume struct {
	WorkspaceID       string `json:"workspace_id"`
	RuntimeSessionKey string `json:"runtime_session_key"`
}

type spawnedWorkspace struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Reused bool   `json:"reused"`
}

type spawnedRuntime struct {
	SessionKey string `json:"session_key"`
	TargetKey  string `json:"target_key"`
	Status     string `json:"status"`
	CreatedAt  string `json:"created_at"`
}

type spawnWorkspaceWithAgentOutput struct {
	Revision       *DiffRevision             `json:"revision,omitempty"`
	Stage          string                    `json:"stage"`
	Source         *workspaceSourceInput     `json:"source,omitempty"`
	Workspace      spawnedWorkspace          `json:"workspace"`
	Runtime        spawnedRuntime            `json:"runtime"`
	CodingSession  *workspaceAgentSessionRow `json:"coding_session,omitempty"`
	InitialMessage *agentInitialMessageRow   `json:"initial_message,omitempty"`
}

func (s *Server) spawnWorkspaceWithAgent(
	ctx context.Context,
	in spawnWorkspaceWithAgentInput,
) (spawnWorkspaceWithAgentOutput, error) {
	normalized, timeout, err := validateSpawnWorkspaceInput(in)
	if err != nil {
		return spawnWorkspaceWithAgentOutput{}, err
	}
	in = normalized
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if in.Source != nil {
		if err := s.resolveSpawnSource(ctx, in.Source); err != nil {
			return spawnWorkspaceWithAgentOutput{}, err
		}
	}

	out := spawnWorkspaceWithAgentOutput{Source: in.Source, Revision: in.ExpectedRevision}
	workspace, runtime, err := s.prepareAgentHandoff(ctx, in, &out)
	if err != nil {
		return out, err
	}

	messageStatus, err := s.submitInitialAgentMessage(
		ctx, workspace, runtime, in.InitialMessage, in.ExpectedRevision,
	)
	if messageStatus.State != "" {
		out.InitialMessage = &messageStatus
	}
	if err != nil {
		failure := handoffFailure(ctx, err, out, "runtime_launched", "message_delivered")
		// The launch used our prompt. On a rejected resume, a delivered
		// status can belong to a different initial message on this runtime.
		if in.ExpectedRevision != nil && (in.Resume != nil || messageStatus.State != "delivered") {
			failure.Ambiguous = true
		}
		return out, failure
	}
	if messageStatus.State != "delivered" {
		stateErr := &Error{
			Kind:      "agent_handoff_failed",
			Message:   "initial message state is " + messageStatus.State,
			Ambiguous: messageStatus.State == "pending" || messageStatus.State == "uncertain",
			Details:   map[string]any{"initial_message_state": messageStatus.State},
		}
		return out, handoffFailure(
			ctx, stateErr, out, "runtime_launched", "message_delivered",
		)
	}
	out.Stage = "message_delivered"

	codingSession, err := s.waitForCodingSession(
		ctx, workspace.ID, runtime.Key, runtime.TargetKey,
	)
	if err != nil {
		return out, handoffFailure(ctx, err, out, "message_delivered", "coding_session_observed")
	}
	out.Stage = "coding_session_observed"
	out.CodingSession = &codingSession
	return out, nil
}

func validateSpawnWorkspaceInput(
	in spawnWorkspaceWithAgentInput,
) (spawnWorkspaceWithAgentInput, time.Duration, error) {
	timeout := defaultAgentHandoffTimeout
	if strings.TrimSpace(in.Timeout) != "" {
		parsed, err := time.ParseDuration(strings.TrimSpace(in.Timeout))
		if err != nil || parsed <= 0 {
			return in, 0, errors.New("timeout must be a positive duration")
		}
		timeout = parsed
	}
	if timeout > maxAgentHandoffTimeout {
		return in, 0, errors.New("timeout must not exceed 15m")
	}
	in.AgentTarget = strings.ToLower(strings.TrimSpace(in.AgentTarget))
	message, err := normalizeSpawnInitialMessage(in.InitialMessage)
	if err != nil {
		return in, 0, err
	}
	if in.ExpectedRevision != nil {
		message, err = bindRevision(message, *in.ExpectedRevision)
		if err != nil {
			return in, 0, err
		}
	}
	in.InitialMessage = message
	if (in.Source == nil) == (in.Resume == nil) {
		return in, 0, errors.New("provide exactly one of source or resume")
	}
	if in.Resume != nil {
		if in.AgentTarget == "" {
			return in, 0, errors.New("agent_target is required when resume is provided")
		}
		in.Resume.WorkspaceID = strings.TrimSpace(in.Resume.WorkspaceID)
		in.Resume.RuntimeSessionKey = strings.TrimSpace(in.Resume.RuntimeSessionKey)
		if in.Resume.WorkspaceID == "" {
			return in, 0, errors.New("resume.workspace_id is required")
		}
		if in.Resume.RuntimeSessionKey == "" {
			return in, 0, errors.New("resume.runtime_session_key is required")
		}
		return in, timeout, nil
	}
	in.Source.Type = strings.ToLower(strings.TrimSpace(in.Source.Type))
	if in.ExpectedRevision != nil && (in.Source.Type != "item" || in.Source.Item == nil ||
		!strings.EqualFold(strings.TrimSpace(in.Source.Item.Type), "pr")) {
		return in, 0, FieldError("source", "expected_revision requires a PR source")
	}
	switch in.Source.Type {
	case "item":
		if in.Source.Item == nil || in.Source.AdHoc != nil || in.Source.Kata != nil {
			return in, 0, errors.New("source must contain exactly one tagged item")
		}
	case "adhoc":
		if in.Source.AdHoc == nil || in.Source.Item != nil || in.Source.Kata != nil {
			return in, 0, errors.New("source must contain exactly one tagged adhoc repo")
		}
		in.Source.AdHoc.Branch = strings.TrimSpace(in.Source.AdHoc.Branch)
	case "kata":
		kata := in.Source.Kata
		if kata == nil || in.Source.Item != nil || in.Source.AdHoc != nil {
			return in, 0, errors.New("source must contain exactly one tagged kata task")
		}
		kata.DaemonID = strings.TrimSpace(kata.DaemonID)
		kata.ProjectUID = strings.TrimSpace(kata.ProjectUID)
		kata.IssueUID = strings.TrimSpace(kata.IssueUID)
		if kata.DaemonID == "" || kata.ProjectUID == "" || kata.IssueUID == "" {
			return in, 0, errors.New("source.kata requires daemon_id, project_uid and issue_uid")
		}
	default:
		return in, 0, errors.New("source.type must be item, adhoc or kata")
	}
	return in, timeout, nil
}

func (s *Server) prepareAgentHandoff(
	ctx context.Context,
	in spawnWorkspaceWithAgentInput,
	out *spawnWorkspaceWithAgentOutput,
) (Workspace, RuntimeSession, error) {
	if in.Resume != nil {
		return s.resumeAgentHandoff(ctx, in, out)
	}
	targets, err := s.listAgentTargets(ctx, listAgentTargetsInput{})
	if err != nil {
		return Workspace{}, RuntimeSession{}, handoffFailure(ctx, err, *out, "", "")
	}
	if in.AgentTarget == "" {
		in.AgentTarget, err = s.defaultAgentTarget(ctx, targets.Targets)
		if err != nil {
			return Workspace{}, RuntimeSession{}, handoffFailure(ctx, err, *out, "", "")
		}
	}
	target, ok := findAgentTarget(targets.Targets, in.AgentTarget)
	if !ok {
		return Workspace{}, RuntimeSession{}, fmt.Errorf(
			"agent_target %q is not a configured coding-agent target", in.AgentTarget,
		)
	}
	if !target.Available {
		return Workspace{}, RuntimeSession{}, fmt.Errorf(
			"agent_target %q is unavailable: %s", in.AgentTarget, target.DisabledReason,
		)
	}
	// Refuse a message the target cannot take before creating anything.
	if err := checkInitialMessageForProtocol(in.InitialMessage, target.Protocol); err != nil {
		return Workspace{}, RuntimeSession{}, err
	}

	workspace, reused, err := s.resolveOrCreateWorkspace(ctx, *in.Source, in.ExpectedRevision)
	if err != nil {
		return Workspace{}, RuntimeSession{}, handoffFailure(
			ctx, err, *out, "", "workspace_created",
		)
	}
	if in.Source.AdHoc != nil && in.Source.AdHoc.Branch == "" {
		out.Source.AdHoc.Branch = workspace.GitHeadRef
	}
	out.Stage = "workspace_created"
	out.Workspace = spawnedWorkspace{ID: workspace.ID, Status: workspace.Status, Reused: reused}

	workspace, err = s.waitForWorkspaceReady(ctx, workspace.ID)
	out.Workspace.Status = workspace.Status
	if err != nil {
		return workspace, RuntimeSession{}, handoffFailure(
			ctx, err, *out, "workspace_created", "workspace_ready",
		)
	}
	out.Stage = "workspace_ready"
	if err := s.checkRevision(ctx, workspace.PrimaryPR, in.ExpectedRevision); err != nil {
		return workspace, RuntimeSession{}, handoffFailure(ctx, err, *out, "workspace_ready", "runtime_launched")
	}

	runtime, err := s.backend.LaunchWorkspaceRuntime(ctx, workspace.ID, in.AgentTarget, in.InitialMessage)
	if err != nil {
		return workspace, RuntimeSession{}, handoffFailure(
			ctx, err, *out, "workspace_ready", "runtime_launched",
		)
	}
	out.Stage = "runtime_launched"
	out.Runtime = spawnedRuntimeFrom(runtime)
	return workspace, runtime, nil
}

func (s *Server) resumeAgentHandoff(
	ctx context.Context,
	in spawnWorkspaceWithAgentInput,
	out *spawnWorkspaceWithAgentOutput,
) (Workspace, RuntimeSession, error) {
	workspace, err := s.backend.GetWorkspace(ctx, in.Resume.WorkspaceID)
	if err != nil {
		return Workspace{}, RuntimeSession{}, handoffFailure(
			ctx, err, *out, "", "workspace_ready",
		)
	}
	out.Workspace = spawnedWorkspace{ID: workspace.ID, Status: workspace.Status, Reused: true}
	if workspace.Status != "ready" {
		return workspace, RuntimeSession{}, handoffFailure(
			ctx, fmt.Errorf("workspace is not ready: %s", workspace.Status), *out, "", "workspace_ready",
		)
	}
	out.Stage = "workspace_ready"

	runtimeState, err := s.backend.GetWorkspaceRuntime(ctx, workspace.ID)
	if err != nil {
		return workspace, RuntimeSession{}, handoffFailure(
			ctx, err, *out, "workspace_ready", "runtime_launched",
		)
	}
	for _, runtime := range runtimeState.Sessions {
		if runtime.Key != in.Resume.RuntimeSessionKey {
			continue
		}
		out.Runtime = spawnedRuntimeFrom(runtime)
		if runtime.TargetKey != in.AgentTarget {
			return workspace, runtime, handoffFailure(
				ctx, errors.New("agent_target does not match the existing runtime"),
				*out, "workspace_ready", "runtime_launched",
			)
		}
		if !isLiveAgentRuntime(runtime) {
			return workspace, runtime, handoffFailure(
				ctx, errors.New("agent runtime is not live"), *out,
				"workspace_ready", "runtime_launched",
			)
		}
		protocol, _ := agentProtocol(runtime.Kind)
		if err := checkInitialMessageForProtocol(in.InitialMessage, protocol); err != nil {
			return workspace, runtime, handoffFailure(ctx, err, *out, "workspace_ready", "runtime_launched")
		}
		out.Stage = "runtime_launched"
		return workspace, runtime, nil
	}
	return workspace, RuntimeSession{}, handoffFailure(
		ctx, errors.New("agent runtime was not found"), *out,
		"workspace_ready", "runtime_launched",
	)
}

func spawnedRuntimeFrom(runtime RuntimeSession) spawnedRuntime {
	return spawnedRuntime{
		SessionKey: runtime.Key,
		TargetKey:  runtime.TargetKey,
		Status:     runtime.Status,
		CreatedAt:  formatMCPTime(runtime.CreatedAt),
	}
}

// spawnItemInput encodes a normalized item as the canonical flat source
// echoed in the handoff output.
func spawnItemInput(identity ItemIdentity) itemRefInput {
	item := itemRefInput{
		Type: identity.Type, Provider: identity.Provider, PlatformHost: identity.PlatformHost,
		Owner: identity.Owner, Name: identity.Name, Number: identity.Number,
	}
	item.PlatformRepoID, item.BitbucketRepositoryUUID = repositoryKeyFields(identity.RepoKey)
	return item
}

func spawnRepoInput(identity RepositoryIdentity) repoFilterInput {
	repo := repoFilterInput{
		Provider: identity.Provider, PlatformHost: identity.PlatformHost,
		RepoPath: repositoryPath(identity), Owner: identity.Owner, Name: identity.Name,
	}
	repo.PlatformRepoID, repo.BitbucketRepositoryUUID = repositoryKeyFields(identity.Key)
	return repo
}

// resolveSpawnSource fills the repository key of a normalized source that
// named only a route, before the source is echoed or used.
func (s *Server) resolveSpawnSource(ctx context.Context, source *workspaceSourceInput) error {
	if source.Item != nil {
		identity, err := s.itemIdentity(ctx, *source.Item, "source.item.")
		if err != nil {
			return err
		}
		item := spawnItemInput(identity)
		source.Item = &item
	}
	if source.AdHoc != nil {
		identity, err := source.AdHoc.Repo.normalize("source.adhoc.repo.")
		if err != nil {
			return err
		}
		identity, err = s.resolveRepositoryKey(ctx, identity)
		if err != nil {
			return err
		}
		source.AdHoc.Repo = spawnRepoInput(identity)
	}
	return nil
}

func normalizeSpawnInitialMessage(message string) (string, error) {
	if !utf8.ValidString(message) {
		return "", errors.New("initial_message must be valid UTF-8")
	}
	message = strings.ReplaceAll(message, "\r\n", "\n")
	message = strings.ReplaceAll(message, "\r", "\n")
	if strings.TrimSpace(message) == "" {
		return "", errors.New("initial_message must not be blank")
	}
	return message, nil
}

// checkInitialMessageForProtocol applies the limits of pasted terminal input.
// ACP and T3 Code prompts are protocol messages with no further limits.
func checkInitialMessageForProtocol(message, protocol string) error {
	if protocol == "acp" || protocol == "t3code" {
		return nil
	}
	for _, value := range message {
		if value != '\n' && !unicode.IsPrint(value) {
			return errors.New("initial_message contains an unsafe control character")
		}
	}
	if len(message) > maxTerminalInitialMessage {
		return errors.New("initial_message must not exceed 64 KiB for a terminal agent")
	}
	return nil
}

func findAgentTarget(targets []agentTargetRow, key string) (agentTargetRow, bool) {
	for _, target := range targets {
		if target.Key == key {
			return target, true
		}
	}
	return agentTargetRow{}, false
}

func (s *Server) defaultAgentTarget(
	ctx context.Context,
	targets []agentTargetRow,
) (string, error) {
	available := make([]agentTargetRow, 0, len(targets))
	keys := make([]string, 0, len(targets))
	for _, target := range targets {
		if !target.Available {
			continue
		}
		available = append(available, target)
		keys = append(keys, target.Key)
	}
	if len(available) == 0 {
		return "", errors.New("no available coding-agent targets are configured")
	}
	preferred, found, err := s.backend.PreferredWorkspaceAgentTarget(
		ctx, time.Now().UTC().Add(-workspaceAgentPreferenceWindow), keys,
	)
	if err != nil {
		return "", err
	}
	if found {
		return preferred, nil
	}
	slices.SortFunc(available, func(a, b agentTargetRow) int {
		return cmp.Compare(a.configOrder, b.configOrder)
	})
	return available[0].Key, nil
}

func (s *Server) resolveOrCreateWorkspace(
	ctx context.Context,
	source workspaceSourceInput, expected *DiffRevision,
) (Workspace, bool, error) {
	if source.Item != nil {
		item, err := source.Item.normalize("source.item.")
		if err != nil {
			return Workspace{}, false, err
		}
		switch item.Type {
		case "pr":
			return s.resolveOrCreatePRWorkspace(ctx, item, expected)
		case "issue":
			return s.resolveOrCreateIssueWorkspace(ctx, item)
		}
	}
	if source.AdHoc != nil {
		return s.createAdHocWorkspace(ctx, *source.AdHoc)
	}
	if source.Kata != nil {
		workspace, err := s.backend.CreateKataWorkspace(ctx, WorkspaceKataTarget{
			DaemonID: source.Kata.DaemonID, ProjectUID: source.Kata.ProjectUID, IssueUID: source.Kata.IssueUID,
		})
		if err != nil {
			return Workspace{}, false, err
		}
		return workspace, !workspace.Created, nil
	}
	return Workspace{}, false, errors.New("unsupported workspace source")
}

func (s *Server) resolveOrCreatePRWorkspace(
	ctx context.Context,
	item ItemIdentity, expected *DiffRevision,
) (Workspace, bool, error) {
	detail, err := s.pullForHandoff(ctx, item, expected)
	if err != nil {
		return Workspace{}, false, err
	}
	if detail.Workspace != nil {
		return Workspace{ID: detail.Workspace.ID, Status: detail.Workspace.Status}, true, nil
	}
	workspace, err := s.backend.CreatePullWorkspace(ctx, item, true)
	if err == nil {
		return workspace, !workspace.Created, nil
	}
	if !isWorkspaceAlreadyExistsError(err) {
		return Workspace{}, false, err
	}
	detail, readErr := s.pullForHandoff(ctx, item, expected)
	if readErr != nil {
		return Workspace{}, false, readErr
	}
	if detail.Workspace == nil {
		return Workspace{}, false, err
	}
	return Workspace{ID: detail.Workspace.ID, Status: detail.Workspace.Status}, true, nil
}

func isWorkspaceAlreadyExistsError(err error) bool {
	backendErr, ok := errors.AsType[*Error](err)
	if !ok || backendErr == nil {
		return false
	}
	return backendErr.Kind == "conflict" &&
		backendErr.Code == ErrorCodeWorkspaceAlreadyExists
}

func (s *Server) resolveOrCreateIssueWorkspace(
	ctx context.Context,
	item ItemIdentity,
) (Workspace, bool, error) {
	detail, err := s.backend.GetIssue(ctx, item)
	if err != nil {
		return Workspace{}, false, err
	}
	if detail.Workspace != nil {
		return Workspace{ID: detail.Workspace.ID, Status: detail.Workspace.Status}, true, nil
	}
	workspace, err := s.backend.CreateIssueWorkspace(ctx, item, true)
	if err != nil {
		return Workspace{}, false, err
	}
	return workspace, !workspace.Created, nil
}

func (s *Server) createAdHocWorkspace(
	ctx context.Context,
	source adHocWorkspaceSource,
) (Workspace, bool, error) {
	repository, err := source.Repo.normalize("source.adhoc.repo.")
	if err != nil {
		return Workspace{}, false, err
	}
	workspace, err := s.backend.CreateAdHocWorkspace(ctx, repository, source.Branch)
	if err != nil {
		return Workspace{}, false, err
	}
	return workspace, !workspace.Created, nil
}

func (s *Server) waitForWorkspaceReady(
	ctx context.Context,
	workspaceID string,
) (Workspace, error) {
	var workspace Workspace
	err := s.agentHandoffPoller().WaitForWorkspace(ctx, func(ctx context.Context) (agenthandoff.WorkspaceState, error) {
		var err error
		workspace, err = s.backend.GetWorkspace(ctx, workspaceID)
		if err != nil {
			return agenthandoff.WorkspaceState{}, err
		}
		state := agenthandoff.WorkspaceState{Status: workspace.Status}
		if workspace.ErrorMessage != nil {
			state.ErrorMessage = *workspace.ErrorMessage
		}
		return state, nil
	})
	if errors.Is(err, agenthandoff.ErrWorkspaceSetupFailed) {
		err = errors.New(strings.ReplaceAll(err.Error(), "\n", ": "))
	}
	return workspace, err
}

func (s *Server) waitForCodingSession(
	ctx context.Context,
	workspaceID string,
	runtimeSessionKey string,
	targetKey string,
) (workspaceAgentSessionRow, error) {
	var found workspaceAgentSessionRow
	err := s.agentHandoffPoller().Until(ctx, func(ctx context.Context) (bool, error) {
		response, err := s.listWorkspaceAgentSessions(
			ctx, listWorkspaceAgentSessionsInput{WorkspaceID: workspaceID},
		)
		if err != nil {
			return false, err
		}
		for _, session := range response.Sessions {
			if session.RuntimeSessionKey == runtimeSessionKey &&
				session.TargetKey == targetKey {
				found = session
				return true, nil
			}
		}
		return false, s.ensureRuntimeStillLive(ctx, workspaceID, runtimeSessionKey)
	})
	if err != nil {
		return workspaceAgentSessionRow{}, err
	}
	return found, nil
}

func (s *Server) ensureRuntimeStillLive(
	ctx context.Context,
	workspaceID string,
	runtimeSessionKey string,
) error {
	runtime, err := s.backend.GetWorkspaceRuntime(ctx, workspaceID)
	if err != nil {
		return err
	}
	for _, session := range runtime.Sessions {
		if session.Key != runtimeSessionKey {
			continue
		}
		if session.Status == "starting" || session.Status == "running" {
			return nil
		}
		break
	}
	return errors.New("agent runtime exited before its coding session was observed")
}

func (s *Server) agentHandoffPoller() agenthandoff.Poller {
	return agenthandoff.Poller{Interval: s.agentHandoffPollInterval}
}

func (s *Server) submitInitialAgentMessage(
	ctx context.Context,
	workspace Workspace, runtime RuntimeSession,
	message string, expected *DiffRevision,
) (agentInitialMessageRow, error) {
	var guardErr error
	messageStatus, err := agenthandoff.Deliver(ctx, s.agentHandoffPoller(),
		func(ctx context.Context) (InitialMessageStatus, error) {
			guardErr = s.checkRevision(ctx, workspace.PrimaryPR, expected)
			if guardErr != nil {
				return InitialMessageStatus{}, guardErr
			}
			return s.backend.SubmitInitialMessage(ctx, InitialMessageRequest{
				WorkspaceID: workspace.ID, RuntimeSessionKey: runtime.Key,
				TargetKey: runtime.TargetKey, Message: message,
			})
		},
		func(err error) bool { return guardErr == nil && isInputModeNotReady(err) },
	)
	if guardErr != nil {
		// Launch may itself have sent the message. A runtime status is
		// evidence only, never proof that this particular prompt matched.
		statusCtx, cancel := context.WithTimeout(ctx, messageStatusRecoveryTimeout)
		defer cancel()
		status, statusErr := s.backend.GetInitialMessage(statusCtx, workspace.ID, runtime.Key)
		if statusErr != nil {
			status = InitialMessageStatus{}
		}
		return initialMessageStatusRow(status), guardErr
	}
	if err == nil {
		return initialMessageStatusRow(messageStatus), nil
	}
	backendErr, ok := errors.AsType[*Error](err)
	if !ok || backendErr == nil || !backendErr.Ambiguous {
		return initialMessageStatusRow(messageStatus), err
	}
	recoveredStatus, recoveryErr := s.recoverInitialMessageStatus(
		ctx, workspace.ID, runtime.Key, backendErr,
	)
	if recoveryErr != nil {
		return initialMessageStatusRow(messageStatus), recoveryErr
	}
	return initialMessageStatusRow(recoveredStatus), nil
}

// isInputModeNotReady reports the one delivery error that is safe to retry on
// the same runtime: the agent has not enabled its input mode yet, so nothing
// was written.
func isInputModeNotReady(err error) bool {
	backendErr, ok := errors.AsType[*Error](err)
	if !ok || backendErr == nil {
		return false
	}
	return backendErr.Code == ErrorCodeInitialMessageInputModeNotReady &&
		backendErr.Retryable && !backendErr.Ambiguous
}

func initialMessageStatusRow(messageStatus InitialMessageStatus) agentInitialMessageRow {
	row := agentInitialMessageRow{
		State: messageStatus.State, MessageBytes: messageStatus.MessageBytes,
	}
	if messageStatus.DeliveredAt != nil {
		row.DeliveredAt = formatMCPTime(*messageStatus.DeliveredAt)
	}
	return row
}

func (s *Server) recoverInitialMessageStatus(
	ctx context.Context,
	workspaceID string,
	runtimeSessionKey string,
	original *Error,
) (InitialMessageStatus, error) {
	timeout := messageStatusRecoveryTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && remaining < timeout {
			timeout = remaining
		}
	}
	recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	for {
		recovered, err := s.backend.GetInitialMessage(recoveryCtx, workspaceID, runtimeSessionKey)
		if err != nil {
			return InitialMessageStatus{}, original
		}
		if recovered.State == "delivered" {
			return recovered, nil
		}
		if recovered.State != "pending" {
			return InitialMessageStatus{}, initialMessageRecoveryError(original, recovered.State)
		}
		if err := s.agentHandoffPoller().Wait(recoveryCtx); err != nil {
			return InitialMessageStatus{}, initialMessageRecoveryError(original, recovered.State)
		}
	}
}

func initialMessageRecoveryError(original *Error, state string) *Error {
	recovered := *original
	recovered.Details = maps.Clone(original.Details)
	if recovered.Details == nil {
		recovered.Details = make(map[string]any)
	}
	recovered.Details["initial_message_state"] = state
	return &recovered
}

func handoffFailure(
	ctx context.Context,
	cause error,
	state spawnWorkspaceWithAgentOutput,
	lastCompletedStage string,
	failedStage string,
) *Error {
	result := &Error{
		Kind: "agent_handoff_failed", Message: cause.Error(), Retryable: false,
		Details: map[string]any{},
	}
	backendErr, ok := errors.AsType[*Error](cause)
	if ok {
		result.Kind = backendErr.Kind
		result.Code = backendErr.Code
		result.Message = backendErr.Message
		result.Ambiguous = backendErr.Ambiguous
		maps.Copy(result.Details, backendErr.Details)
	}
	if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		result.Kind = "agent_handoff_timeout"
		result.Message = "agent handoff timed out"
	} else if backendErr == nil && errors.Is(cause, context.DeadlineExceeded) {
		result.Kind = "agent_handoff_timeout"
		result.Message = "agent handoff timed out"
	}
	if failedStage != "" {
		result.Details["failed_stage"] = failedStage
	}
	if lastCompletedStage != "" {
		result.Details["last_completed_stage"] = lastCompletedStage
	}
	if state.Workspace.ID != "" {
		result.Details["workspace_id"] = state.Workspace.ID
		result.Details["workspace_status"] = state.Workspace.Status
		result.Details["workspace_reused"] = state.Workspace.Reused
	}
	if state.Runtime.SessionKey != "" {
		result.Details["runtime_session_key"] = state.Runtime.SessionKey
		result.Details["target_key"] = state.Runtime.TargetKey
	}
	if state.CodingSession != nil {
		result.Details["agent"] = state.CodingSession.Agent
		result.Details["session_id"] = state.CodingSession.SessionID
	}
	if state.InitialMessage != nil {
		result.Details["initial_message_state"] = state.InitialMessage.State
	}
	return result
}
