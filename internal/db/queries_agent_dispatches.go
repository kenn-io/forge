package db

import "context"

// AgentDispatch binds an execution-local ID to one immutable launch request.
// Receipt is a versioned, prompt-free record maintained by the MCP handler.
type AgentDispatch struct {
	ID          string
	RequestHash []byte
	Receipt     []byte
}

// ReserveAgentDispatch grants launch authority only to the inserting call.
func (d *DB) ReserveAgentDispatch(ctx context.Context, row AgentDispatch) (bool, error) {
	result, err := d.rwExecContext(ctx, `
 INSERT INTO forge_agent_dispatches (dispatch_id,request_hash,receipt)
 VALUES (?,?,?) ON CONFLICT(dispatch_id) DO NOTHING`,
		row.ID, row.RequestHash, row.Receipt)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (d *DB) SaveAgentDispatch(ctx context.Context, row AgentDispatch) error {
	_, err := d.rwExecContext(ctx,
		`UPDATE forge_agent_dispatches SET receipt=? WHERE dispatch_id=?`, row.Receipt, row.ID)
	return err
}

func (d *DB) GetAgentDispatch(ctx context.Context, id string) (AgentDispatch, error) {
	row := AgentDispatch{ID: id}
	err := d.roQueryRowContext(ctx,
		`SELECT request_hash,receipt FROM forge_agent_dispatches WHERE dispatch_id=?`, id).
		Scan(&row.RequestHash, &row.Receipt)
	return row, err
}
