package db

import (
	"context"
	"database/sql"
	"errors"
)

// WorkspaceRexShell identifies a workspace's Rex session and one generation
// of its base shell. With an empty block, a request key identifies an
// unconfirmed create. An empty key means Rex refused it and a fresh attempt
// is safe.
type WorkspaceRexShell struct {
	// Endpoint is the Rex server the workspace was created on, as unix://PATH.
	Endpoint string
	// SessionLabel is the name the session was created with.
	SessionLabel                   string
	RequestKey, SessionID, BlockID string
}

// MayHaveSession includes a create whose response was lost before its IDs were saved.
func (s WorkspaceRexShell) MayHaveSession() bool { return s.SessionID != "" || s.RequestKey != "" }

func (d *DB) WorkspaceRexShell(ctx context.Context, id string) (*WorkspaceRexShell, error) {
	var s WorkspaceRexShell
	err := d.roQueryRowContext(ctx, `SELECT endpoint, session_label, request_key, session_id, block_id FROM forge_workspace_rex_shells WHERE workspace_id = ?`, id).Scan(&s.Endpoint, &s.SessionLabel, &s.RequestKey, &s.SessionID, &s.BlockID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &s, err
}

func (d *DB) ReserveRexShell(ctx context.Context, id, endpoint, sessionLabel string) (*WorkspaceRexShell, error) {
	var shell WorkspaceRexShell
	err := d.rwQueryRowContext(ctx, `
      INSERT INTO forge_workspace_rex_shells (workspace_id,endpoint,session_label) VALUES (?,?,?)
      ON CONFLICT(workspace_id) DO UPDATE SET workspace_id=excluded.workspace_id
      RETURNING endpoint,session_label,request_key,session_id,block_id`, id, endpoint, sessionLabel).Scan(&shell.Endpoint, &shell.SessionLabel, &shell.RequestKey, &shell.SessionID, &shell.BlockID)
	if err != nil {
		return nil, err
	}
	return &shell, nil
}

func (d *DB) SaveRexShell(ctx context.Context, id string, s WorkspaceRexShell) error {
	var saved string
	return d.rwQueryRowContext(ctx, `UPDATE forge_workspace_rex_shells SET session_id=?, block_id=? WHERE workspace_id=? AND request_key=? RETURNING workspace_id`, s.SessionID, s.BlockID, id, s.RequestKey).Scan(&saved)
}

// RenewRexShell keeps the endpoint and starts a new create request. When the
// original session still exists, its other windows remain in that session.
func (d *DB) RenewRexShell(ctx context.Context, id string, s *WorkspaceRexShell) error {
	return d.rwQueryRowContext(ctx, `
  UPDATE forge_workspace_rex_shells SET request_key=lower(hex(randomblob(16))),
    session_id=?, block_id=''
  WHERE workspace_id=? AND request_key=? RETURNING request_key,block_id`,
		s.SessionID, id, s.RequestKey).Scan(&s.RequestKey, &s.BlockID)
}

// ClearRexCreateRequest retains the endpoint and any owned session after a
// definitive refusal. There is no block to reconcile on the next attempt.
func (d *DB) ClearRexCreateRequest(ctx context.Context, id, key string) error {
	_, err := d.rwExecContext(ctx, `UPDATE forge_workspace_rex_shells SET request_key=''
      WHERE workspace_id=? AND request_key=? AND block_id=''`, id, key)
	return err
}
