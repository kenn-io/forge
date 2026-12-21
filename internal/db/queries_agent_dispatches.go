package db

import (
	"context"
	"errors"
	"time"
)

// AgentDispatch binds an execution-local ID to one immutable launch request.
// Evidence is a versioned, prompt-free snapshot maintained by the MCP handler.
type AgentDispatch struct {
	ID          string
	RequestHash [32]byte
	Evidence    []byte
	UpdatedAt   time.Time
}

// ReserveAgentDispatch grants launch authority only to the inserting call.
func (d *DB) ReserveAgentDispatch(ctx context.Context, row AgentDispatch) (bool, error) {
	result, err := d.rwExecContext(ctx, `
 INSERT INTO forge_agent_dispatches (dispatch_id,request_hash,evidence,updated_at)
 VALUES (?,?,?,?) ON CONFLICT(dispatch_id) DO NOTHING`,
		row.ID, row.RequestHash[:], row.Evidence, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (d *DB) SaveAgentDispatch(ctx context.Context, row AgentDispatch) error {
	result, err := d.rwExecContext(ctx, `
 UPDATE forge_agent_dispatches SET evidence=?, updated_at=?
 WHERE dispatch_id=? AND request_hash=?`,
		row.Evidence, time.Now().UTC().Format(time.RFC3339Nano), row.ID, row.RequestHash[:])
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("agent dispatch reservation missing or changed")
	}
	return nil
}

func (d *DB) GetAgentDispatch(ctx context.Context, id string) (AgentDispatch, error) {
	row := AgentDispatch{ID: id}
	var hash []byte
	var updated string
	err := d.roQueryRowContext(ctx, `
 SELECT request_hash,evidence,updated_at FROM forge_agent_dispatches WHERE dispatch_id=?`, id).
		Scan(&hash, &row.Evidence, &updated)
	if err != nil {
		return AgentDispatch{}, err
	}
	if len(hash) != len(row.RequestHash) {
		return AgentDispatch{}, errors.New("invalid agent dispatch hash")
	}
	row.RequestHash = [32]byte(hash)
	row.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	return row, err
}
