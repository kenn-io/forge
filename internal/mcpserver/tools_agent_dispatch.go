package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json/v2"
	"errors"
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

// agentDispatchReceipt is stored and returned as is. It is historical evidence,
// even when it says running. Never add the prompt or an error message, which
// can quote it.
type agentDispatchReceipt struct {
	Version   int    `json:"version"`
	Outcome   string `json:"outcome"`
	UpdatedAt string `json:"updated_at"`
	spawnWorkspaceWithAgentOutput
	Failure *dispatchFailure `json:"failure,omitempty"`
}

type dispatchFailure struct {
	Kind      string `json:"kind"`
	Code      string `json:"code,omitempty"`
	Stage     string `json:"failed_stage"`
	Ambiguous bool   `json:"ambiguous"`
}

// dispatchRecorder checkpoints a keyed handoff. A nil recorder is an unkeyed
// handoff and records nothing.
type dispatchRecorder struct {
	store DispatchStore
	row   db.AgentDispatch
}

func validateDispatchID(id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed == uuid.Nil() || parsed.String() != id {
		return FieldError("dispatch_id", "dispatch_id must be a lowercase, nonzero UUID")
	}
	return nil
}

// dispatchHash leaves out the repository route, which can change while the
// resolved ID does not. An omitted target or branch binds to the request for a
// default, not the later choice.
func dispatchHash(in spawnWorkspaceWithAgentInput) ([]byte, error) {
	source := *in.Source
	if source.Item != nil {
		item := *source.Item
		item.Owner, item.Name = "", ""
		source.Item = &item
	}
	if source.AdHoc != nil {
		adhoc := *source.AdHoc
		adhoc.Repo.RepoPath, adhoc.Repo.Owner, adhoc.Repo.Name = "", "", ""
		source.AdHoc = &adhoc
	}
	data, err := json.Marshal([]any{source, in.AgentTarget, in.InitialMessage})
	sum := sha256.Sum256(data)
	return sum[:], err
}

// dispatchSourceError keeps a retry whose repository route is gone from reading
// as a safe failure when its ID already has a record.
func (s *Server) dispatchSourceError(ctx context.Context, id string, cause error) error {
	_, _, err := readDispatch(ctx, s.backend.DispatchStore(), id)
	if errors.Is(err, sql.ErrNoRows) {
		return cause
	}
	if err != nil {
		return err
	}
	return handoffFailure(ctx, &Error{Kind: "agent_handoff_failed", Code: "dispatchSourceUnresolved", Message: "source no longer resolves, but this dispatch_id has a record: look it up", Ambiguous: true}, spawnWorkspaceWithAgentOutput{DispatchID: id}, "", "")
}

// startDispatch replays a known ID before anything else, so a retry works even
// when its agent target is gone.
func (s *Server) startDispatch(ctx context.Context, in spawnWorkspaceWithAgentInput, out *spawnWorkspaceWithAgentOutput) (*dispatchRecorder, error) {
	hash, err := dispatchHash(in)
	if err != nil {
		return nil, err
	}
	r := &dispatchRecorder{store: s.backend.DispatchStore(), row: db.AgentDispatch{ID: out.DispatchID, RequestHash: hash}}
	if err := r.replay(ctx, out); !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return r, nil
}

func (r *dispatchRecorder) reserve(ctx context.Context, out *spawnWorkspaceWithAgentOutput) error {
	if r == nil {
		return nil
	}
	out.Stage = "reserved"
	if err := r.encode(*out, nil); err != nil {
		return err
	}
	won, err := r.store.ReserveAgentDispatch(ctx, r.row)
	if err != nil {
		return dispatchUnavailable(ctx, spawnWorkspaceWithAgentOutput{DispatchID: r.row.ID})
	}
	if !won {
		return r.replay(ctx, out)
	}
	return nil
}

func (r *dispatchRecorder) replay(ctx context.Context, out *spawnWorkspaceWithAgentOutput) error {
	receipt, hash, err := readDispatch(ctx, r.store, r.row.ID)
	if err != nil {
		return err
	}
	if !bytes.Equal(hash, r.row.RequestHash) {
		return &Error{Kind: "conflict", Code: "dispatchConflict", Message: "dispatch_id already belongs to a different request"}
	}
	*out = receipt.spawnWorkspaceWithAgentOutput
	out.Replayed = true
	if f := receipt.Failure; f != nil {
		return handoffFailure(ctx, &Error{Kind: f.Kind, Code: f.Code, Message: "recorded agent handoff failed", Ambiguous: f.Ambiguous}, *out, out.Stage, f.Stage)
	}
	if receipt.Outcome != "complete" {
		return handoffFailure(ctx, &Error{Kind: "agent_handoff_failed", Code: "dispatchUnconfirmed", Message: "dispatch is in progress or was interrupted", Ambiguous: true}, *out, out.Stage, "")
	}
	return nil
}

func (r *dispatchRecorder) encode(out spawnWorkspaceWithAgentOutput, failure *dispatchFailure) error {
	receipt := agentDispatchReceipt{
		Version: 1, Outcome: "unconfirmed", UpdatedAt: formatMCPTime(time.Now()),
		spawnWorkspaceWithAgentOutput: out, Failure: failure,
	}
	if failure != nil {
		receipt.Outcome = "failed"
	} else if out.Stage == "coding_session_observed" {
		receipt.Outcome = "complete"
	}
	var err error
	r.row.Receipt, err = json.Marshal(receipt)
	return err
}

// save records progress even after the caller disconnects or times out, which
// is when the receipt matters.
func (r *dispatchRecorder) save(ctx context.Context, out spawnWorkspaceWithAgentOutput, failure *dispatchFailure) error {
	if r == nil {
		return nil
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), messageStatusRecoveryTimeout)
	defer cancel()
	err := r.encode(out, failure)
	if err == nil {
		err = r.store.SaveAgentDispatch(saveCtx, r.row)
	}
	if err != nil {
		return dispatchUnavailable(ctx, out)
	}
	return nil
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
	if err := r.save(ctx, out, &dispatchFailure{Kind: failure.Kind, Code: failure.Code, Stage: stage, Ambiguous: failure.Ambiguous}); err != nil {
		return err
	}
	return failure
}

func dispatchUnavailable(ctx context.Context, out spawnWorkspaceWithAgentOutput) error {
	return handoffFailure(ctx, &Error{Kind: "unavailable", Code: "dispatchUnavailable", Message: "cannot confirm local dispatch receipt", Ambiguous: true}, out, out.Stage, "")
}

// readDispatch returns sql.ErrNoRows for an ID this node never reserved.
func readDispatch(ctx context.Context, store DispatchStore, id string) (agentDispatchReceipt, []byte, error) {
	row, err := store.GetAgentDispatch(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return agentDispatchReceipt{}, nil, err
	}
	var receipt agentDispatchReceipt
	if err == nil {
		err = json.Unmarshal(row.Receipt, &receipt)
	}
	if err != nil || receipt.Version != 1 || receipt.DispatchID != id {
		return agentDispatchReceipt{}, nil, dispatchUnavailable(ctx, spawnWorkspaceWithAgentOutput{DispatchID: id})
	}
	return receipt, row.RequestHash, nil
}

func (s *Server) lookupAgentDispatch(ctx context.Context, id string) (listWorkspaceAgentSessionsOutput, error) {
	if err := validateDispatchID(id); err != nil {
		return listWorkspaceAgentSessionsOutput{}, err
	}
	receipt, _, err := readDispatch(ctx, s.backend.DispatchStore(), id)
	if errors.Is(err, sql.ErrNoRows) {
		// The spawn call may still be running and not have reserved its ID yet.
		err = &Error{Kind: "not_found", Code: "dispatchNotFound", Message: "no record on this node, which does not prove nothing launched: repeat the identical spawn call with the same dispatch_id on the node that got it", Ambiguous: true, Details: map[string]any{"dispatch_id": id}}
	}
	if err != nil {
		return listWorkspaceAgentSessionsOutput{}, err
	}
	return listWorkspaceAgentSessionsOutput{
		Dispatch: &receipt, Runtimes: []workspaceAgentRuntimeRow{}, Sessions: []workspaceAgentSessionRow{},
	}, nil
}
