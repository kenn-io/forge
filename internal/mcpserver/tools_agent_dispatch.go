package mcpserver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"
	"uuid"

	"go.kenn.io/forge/internal/db"
)

// DispatchStore belongs to the execution node, including on a federated backend.
type DispatchStore interface {
	ReserveAgentDispatch(context.Context, db.AgentDispatch) (bool, error)
	GetAgentDispatch(context.Context, string) (db.AgentDispatch, error)
	SaveAgentDispatch(context.Context, db.AgentDispatch) error
}

func validateDispatchID(id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed == uuid.Nil() || parsed.String() != id {
		return FieldError("dispatch_id", "dispatch_id must be a canonical, nonzero UUID")
	}
	return nil
}

// A receipt needs the resolved provider key, not the mutable routes or
// alternate repository input shapes that the spawn tool accepts.
type dispatchSource struct {
	Type     string               `json:"type"`
	Provider string               `json:"provider,omitempty"`
	Host     string               `json:"platform_host,omitempty"`
	RepoID   int64                `json:"platform_repo_id,omitempty"`
	RepoUUID string               `json:"bitbucket_repository_uuid,omitempty"`
	ItemType string               `json:"item_type,omitempty"`
	Number   int                  `json:"number,omitempty"`
	Branch   string               `json:"branch,omitempty"`
	Kata     *kataWorkspaceSource `json:"kata,omitempty"`
}

func dispatchSourceFrom(source *workspaceSourceInput) dispatchSource {
	key := dispatchSource{Type: source.Type, Kata: source.Kata}
	if item := source.Item; item != nil {
		key.Provider, key.Host = item.Provider, item.PlatformHost
		key.RepoID, key.RepoUUID = item.PlatformRepoID, item.BitbucketRepositoryUUID
		key.ItemType, key.Number = item.Type, item.Number
	}
	if adhoc := source.AdHoc; adhoc != nil {
		key.Provider, key.Host = adhoc.Repo.Provider, adhoc.Repo.PlatformHost
		key.RepoID, key.RepoUUID = adhoc.Repo.PlatformRepoID, adhoc.Repo.BitbucketRepositoryUUID
		key.Branch = adhoc.Branch
	}
	return key
}

// An omitted target or branch binds to the request for a default, not the later choice.
func dispatchHash(in spawnWorkspaceWithAgentInput) ([32]byte, error) {
	request := struct {
		Version         int
		Source          dispatchSource
		Target, Message string
	}{Version: 1, Source: dispatchSourceFrom(in.Source), Target: in.AgentTarget, Message: in.InitialMessage}
	data, err := json.Marshal(request)
	return sha256.Sum256(data), err
}

type dispatchRecorder struct {
	store  DispatchStore
	row    db.AgentDispatch
	target string
}

// The handoff output contains only identifiers and statuses. Never persist
// the request, backend error message, or free-form error details.
type dispatchEvidence struct {
	Version int                           `json:"version"`
	Target  string                        `json:"agent_target"`
	Output  spawnWorkspaceWithAgentOutput `json:"output"`
	Failure *dispatchFailure              `json:"failure,omitempty"`
}

type dispatchFailure struct {
	Kind      string `json:"kind"`
	Code      string `json:"code,omitempty"`
	Stage     string `json:"failed_stage"`
	Retryable bool   `json:"retryable"`
	Ambiguous bool   `json:"ambiguous"`
}

func (s *Server) startDispatch(ctx context.Context, in spawnWorkspaceWithAgentInput, out *spawnWorkspaceWithAgentOutput) (*dispatchRecorder, error) {
	hash, err := dispatchHash(in)
	if err != nil {
		return nil, err
	}
	recorder := &dispatchRecorder{store: s.backend.DispatchStore(), row: db.AgentDispatch{ID: in.DispatchID, RequestHash: hash}}
	row, err := recorder.store.GetAgentDispatch(ctx, in.DispatchID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return recorder, nil
	case err != nil:
		return nil, dispatchUnavailable(*out)
	default:
		return nil, recorder.replay(ctx, row, out)
	}
}

func (r *dispatchRecorder) reserve(ctx context.Context, target string, out *spawnWorkspaceWithAgentOutput) error {
	r.target = target
	reserved := *out
	reserved.Stage = "reserved"
	data, err := json.Marshal(dispatchEvidence{Version: 1, Target: target, Output: reserved})
	if err != nil {
		return dispatchUnavailable(*out)
	}
	r.row.Evidence = data
	won, err := r.store.ReserveAgentDispatch(ctx, r.row)
	if err != nil {
		return dispatchUnavailable(*out)
	}
	if won {
		*out = reserved
		return nil
	}
	// Another listener won between the initial read and target validation.
	row, err := r.store.GetAgentDispatch(ctx, r.row.ID)
	if err != nil {
		return dispatchUnavailable(*out)
	}
	return r.replay(ctx, row, out)
}

func (r *dispatchRecorder) fail(ctx context.Context, out spawnWorkspaceWithAgentOutput, cause error, stage string) error {
	failure := handoffFailure(ctx, cause, out, out.Stage, stage)
	if r == nil {
		return failure
	}
	// Cancellation during a mutation is not proof the backend never acted.
	switch stage {
	case "workspace_created", "runtime_launched", "message_delivered":
		if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
			failure.Ambiguous = true
		}
	}
	recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), messageStatusRecoveryTimeout)
	defer cancel()
	if err := r.save(recovery, out, &dispatchFailure{
		Kind: failure.Kind, Code: failure.Code, Stage: stage,
		Retryable: failure.Retryable, Ambiguous: failure.Ambiguous,
	}); err != nil {
		return err
	}
	return failure
}

func (r *dispatchRecorder) save(ctx context.Context, out spawnWorkspaceWithAgentOutput, failure *dispatchFailure) error {
	if r == nil {
		return nil
	}
	evidence := dispatchEvidence{Version: 1, Target: r.target, Output: out, Failure: failure}
	data, err := json.Marshal(evidence)
	if err != nil {
		return dispatchUnavailable(out)
	}
	r.row.Evidence = data
	if err := r.store.SaveAgentDispatch(ctx, r.row); err != nil {
		return dispatchUnavailable(out)
	}
	return nil
}

func dispatchUnavailable(out spawnWorkspaceWithAgentOutput) *Error {
	result := &Error{Kind: "unavailable", Code: "dispatchUnavailable", Message: "cannot confirm local dispatch receipt", Ambiguous: true, Details: map[string]any{}}
	addHandoffDetails(result, out, out.Stage, "")
	return result
}

func validDispatchSource(source *workspaceSourceInput) bool {
	if source == nil || source.normalize() != nil {
		return false
	}
	if item := source.Item; item != nil {
		identity, err := item.normalize("source.item.")
		return err == nil && item.PlatformHost != "" && !identity.RepoKey.IsZero()
	}
	if adhoc := source.AdHoc; adhoc != nil {
		repo, err := adhoc.Repo.normalize("source.adhoc.repo.")
		return err == nil && adhoc.Repo.PlatformHost != "" && !repo.Key.IsZero()
	}
	// normalize has checked the complete Kata identity.
	return source.Kata != nil
}

func (e dispatchEvidence) validProgress() bool {
	out := e.Output
	next := map[string]string{
		"reserved": "workspace_created", "workspace_created": "workspace_ready",
		"workspace_ready": "runtime_launched", "runtime_launched": "message_delivered",
		"message_delivered": "coding_session_observed", "coding_session_observed": "",
	}
	expected, known := next[out.Stage]
	if !known || out.Replayed {
		return false
	}
	if f := e.Failure; f != nil && (expected == "" || f.Kind == "" || f.Stage != expected) {
		return false
	}
	if (out.Workspace.ID != "") != (out.Stage != "reserved") {
		return false
	}
	if out.Stage == "reserved" || out.Stage == "workspace_created" || out.Stage == "workspace_ready" {
		return out.Runtime.SessionKey == "" && out.CodingSession == nil && out.InitialMessage == nil
	}
	if out.Workspace.Status != "ready" || out.Runtime.SessionKey == "" || out.Runtime.TargetKey != e.Target || out.Runtime.Status == "" {
		return false
	}
	if out.Stage == "runtime_launched" {
		return out.CodingSession == nil
	}
	if out.InitialMessage == nil || out.InitialMessage.State != "delivered" {
		return false
	}
	if out.Stage == "message_delivered" {
		return out.CodingSession == nil
	}
	session := out.CodingSession
	if session == nil || strings.TrimSpace(session.Agent) == "" || strings.TrimSpace(session.SessionID) == "" || session.State == "" ||
		session.RuntimeSessionKey != out.Runtime.SessionKey || session.TargetKey != e.Target {
		return false
	}
	_, createdErr := time.Parse(time.RFC3339, out.Runtime.CreatedAt)
	_, updatedErr := time.Parse(time.RFC3339, session.UpdatedAt)
	return createdErr == nil && updatedErr == nil
}

func decodeDispatch(row db.AgentDispatch) (dispatchEvidence, error) {
	var e dispatchEvidence
	if err := json.Unmarshal(row.Evidence, &e); err != nil || e.Version != 1 || e.Output.DispatchID != row.ID ||
		e.Target == "" || !validDispatchSource(e.Output.Source) || !e.validProgress() {
		return dispatchEvidence{}, dispatchUnavailable(spawnWorkspaceWithAgentOutput{DispatchID: row.ID})
	}
	return e, nil
}

func (r *dispatchRecorder) replay(ctx context.Context, row db.AgentDispatch, out *spawnWorkspaceWithAgentOutput) error {
	if row.RequestHash != r.row.RequestHash {
		return &Error{Kind: "conflict", Code: "dispatchConflict", Message: "dispatch_id already belongs to a different request"}
	}
	evidence, err := decodeDispatch(row)
	if err != nil {
		return err
	}
	*out = evidence.Output
	out.Replayed = true
	if f := evidence.Failure; f != nil {
		failure := &Error{Kind: f.Kind, Code: f.Code, Message: "recorded agent handoff failed", Retryable: f.Retryable, Ambiguous: f.Ambiguous, Details: map[string]any{}}
		addHandoffDetails(failure, *out, out.Stage, f.Stage)
		return failure
	}
	if out.Stage != "coding_session_observed" {
		return handoffFailure(ctx, &Error{Kind: "agent_handoff_failed", Code: "dispatchUnconfirmed", Message: "dispatch is in progress or was interrupted", Ambiguous: true}, *out, out.Stage, "")
	}
	return nil
}

// A receipt is historical evidence, even when the recorded status was running.
type agentDispatchReceipt struct {
	DispatchID     string                  `json:"dispatch_id"`
	UpdatedAt      string                  `json:"updated_at"`
	Outcome        string                  `json:"outcome"`
	Stage          string                  `json:"stage"`
	AgentTarget    string                  `json:"agent_target"`
	Source         dispatchSource          `json:"source"`
	Workspace      spawnedWorkspace        `json:"workspace"`
	Runtime        spawnedRuntime          `json:"runtime"`
	InitialMessage *agentInitialMessageRow `json:"initial_message,omitempty"`
	CodingSession  *dispatchSession        `json:"coding_session,omitempty"`
	Failure        *dispatchFailure        `json:"failure,omitempty"`
}

// The runtime and delivery status already appear in the receipt.
type dispatchSession struct {
	Agent     string `json:"agent"`
	SessionID string `json:"session_id"`
	State     string `json:"state"`
	UpdatedAt string `json:"updated_at"`
}

func (s *Server) lookupAgentDispatch(ctx context.Context, id string) (listWorkspaceAgentSessionsOutput, error) {
	if err := validateDispatchID(id); err != nil {
		return listWorkspaceAgentSessionsOutput{}, err
	}
	row, err := s.backend.DispatchStore().GetAgentDispatch(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return listWorkspaceAgentSessionsOutput{}, &Error{Kind: "not_found", Code: "dispatchNotFound", Message: "dispatch ID unknown on this node", Details: map[string]any{"dispatch_id": id}}
	}
	if err != nil {
		return listWorkspaceAgentSessionsOutput{}, dispatchUnavailable(spawnWorkspaceWithAgentOutput{DispatchID: id})
	}
	e, err := decodeDispatch(row)
	if err != nil {
		return listWorkspaceAgentSessionsOutput{}, err
	}
	out := e.Output
	var session *dispatchSession
	if coding := out.CodingSession; coding != nil {
		session = &dispatchSession{Agent: coding.Agent, SessionID: coding.SessionID, State: coding.State, UpdatedAt: coding.UpdatedAt}
	}
	outcome := "unconfirmed"
	if e.Failure != nil {
		outcome = "failed"
	} else if out.Stage == "coding_session_observed" {
		outcome = "complete"
	}
	return listWorkspaceAgentSessionsOutput{
		Runtimes: []workspaceAgentRuntimeRow{}, Sessions: []workspaceAgentSessionRow{}, LiveObserved: new(false),
		Dispatch: &agentDispatchReceipt{
			DispatchID: row.ID, UpdatedAt: formatMCPTime(row.UpdatedAt), Outcome: outcome, Stage: out.Stage,
			AgentTarget: e.Target, Source: dispatchSourceFrom(out.Source), Workspace: out.Workspace, Runtime: out.Runtime,
			InitialMessage: out.InitialMessage, CodingSession: session, Failure: e.Failure,
		},
	}, nil
}
