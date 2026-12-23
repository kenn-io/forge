package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// DeferredMerge is a persisted "merge after CI" request owned by Forge's own
// background merge worker so it survives daemon restarts.
type DeferredMerge struct {
	RepoID            int64
	Number            int
	ID                string
	CommitTitle       string
	CommitMessage     string
	Method            string
	ExpectedHeadSHA   string
	DeleteWorkspaceID string
	WorkspaceHostKey  string
	BypassRules       bool
	HeadSHA           string
	BaseBranch        string
	BaseSHA           string
	TargetNoCI        bool
	PendingKeysJSON   string
	BelowJSON         string
	QueuedAt          time.Time
	ExpiresAt         time.Time
}

// SaveDeferredMerge persists a deferred merge worker request, replacing any
// earlier entry for the same pull request.
func (d *DB) SaveDeferredMerge(ctx context.Context, dm DeferredMerge) error {
	pendingKeysJSON := dm.PendingKeysJSON
	if pendingKeysJSON == "" {
		pendingKeysJSON = "[]"
	}
	belowJSON := dm.BelowJSON
	if belowJSON == "" {
		belowJSON = "[]"
	}
	if _, err := d.rwExecContext(ctx, `
		INSERT INTO forge_deferred_merges (
			repo_id, number, id,
			commit_title, commit_message, method, expected_head_sha,
			delete_workspace_id, workspace_host_key, bypass_rules,
			head_sha, base_branch, base_sha, target_no_ci,
			pending_keys_json, below_json,
			queued_at, expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(repo_id, number) DO UPDATE SET
			id                  = excluded.id,
			failure_message     = NULL,
			commit_title        = excluded.commit_title,
			commit_message      = excluded.commit_message,
			method              = excluded.method,
			expected_head_sha   = excluded.expected_head_sha,
			delete_workspace_id = excluded.delete_workspace_id,
			workspace_host_key  = excluded.workspace_host_key,
			bypass_rules        = excluded.bypass_rules,
			head_sha            = excluded.head_sha,
			base_branch         = excluded.base_branch,
			base_sha            = excluded.base_sha,
			target_no_ci        = excluded.target_no_ci,
			pending_keys_json   = excluded.pending_keys_json,
			below_json          = excluded.below_json,
			queued_at           = excluded.queued_at,
			expires_at          = excluded.expires_at`,
		dm.RepoID, dm.Number, dm.ID,
		dm.CommitTitle, dm.CommitMessage, dm.Method, dm.ExpectedHeadSHA,
		dm.DeleteWorkspaceID, dm.WorkspaceHostKey, dm.BypassRules,
		dm.HeadSHA, dm.BaseBranch, dm.BaseSHA, dm.TargetNoCI,
		pendingKeysJSON, belowJSON,
		dm.QueuedAt.UTC(), dm.ExpiresAt.UTC(),
	); err != nil {
		return fmt.Errorf("save deferred merge: %w", err)
	}
	return nil
}

type DeferredMergeFailure struct {
	HeadSHA string `json:"head_sha"`
	Message string `json:"message"`
}

// FailDeferredMerge retires the worker and records its reason in one write.
// A retry replaces the token, so a late failure cannot retire the new worker.
func (d *DB) FailDeferredMerge(ctx context.Context, repoID int64, number int, id, message string) error {
	if _, err := d.rwExecContext(ctx, `
		UPDATE forge_deferred_merges SET failure_message = ?
		WHERE repo_id = ? AND number = ? AND id = ?`, message, repoID, number, id); err != nil {
		return fmt.Errorf("record deferred merge failure: %w", err)
	}
	return nil
}

func (d *DB) GetDeferredMergeFailure(ctx context.Context, repoID int64, number int) (*DeferredMergeFailure, error) {
	var failure DeferredMergeFailure
	err := d.roQueryRowContext(ctx, `
		SELECT head_sha, failure_message FROM forge_deferred_merges
		WHERE repo_id = ? AND number = ? AND failure_message IS NOT NULL`, repoID, number).Scan(&failure.HeadSHA, &failure.Message)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get deferred merge failure: %w", err)
	}
	return &failure, nil
}

// ListDeferredMerges returns active workers ordered by queue time.
func (d *DB) ListDeferredMerges(ctx context.Context) ([]DeferredMerge, error) {
	rows, err := d.roQueryContext(ctx, `
		SELECT repo_id, number, id,
		       commit_title, commit_message, method, expected_head_sha,
		       delete_workspace_id, workspace_host_key, bypass_rules,
		       head_sha, base_branch, base_sha, target_no_ci,
		       pending_keys_json, below_json,
		       queued_at, expires_at
		FROM forge_deferred_merges WHERE failure_message IS NULL
		ORDER BY queued_at, repo_id, number`)
	if err != nil {
		return nil, fmt.Errorf("list deferred merges: %w", err)
	}
	defer rows.Close()
	var items []DeferredMerge
	for rows.Next() {
		var dm DeferredMerge
		if err := rows.Scan(
			&dm.RepoID, &dm.Number, &dm.ID,
			&dm.CommitTitle, &dm.CommitMessage, &dm.Method, &dm.ExpectedHeadSHA,
			&dm.DeleteWorkspaceID, &dm.WorkspaceHostKey, &dm.BypassRules,
			&dm.HeadSHA, &dm.BaseBranch, &dm.BaseSHA, &dm.TargetNoCI,
			&dm.PendingKeysJSON, &dm.BelowJSON,
			&dm.QueuedAt, &dm.ExpiresAt,
		); err != nil {
			return nil, fmt.Errorf("scan deferred merge: %w", err)
		}
		dm.QueuedAt = dm.QueuedAt.UTC()
		dm.ExpiresAt = dm.ExpiresAt.UTC()
		items = append(items, dm)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list deferred merges: %w", err)
	}
	return items, nil
}

// CountDeferredMerges returns the number of active deferred merge requests.
func (d *DB) CountDeferredMerges(ctx context.Context) (int, error) {
	var count int
	if err := d.roQueryRowContext(ctx, `SELECT COUNT(*) FROM forge_deferred_merges WHERE failure_message IS NULL`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count deferred merges: %w", err)
	}
	return count, nil
}

// DeleteDeferredMerge deletes a pending deferred merge only when its token
// still matches, so a stale worker never removes a newer deferral for the same
// pull request.
func (d *DB) DeleteDeferredMerge(ctx context.Context, repoID int64, number int, id string) error {
	if _, err := d.rwExecContext(ctx, `
		DELETE FROM forge_deferred_merges
		WHERE repo_id = ? AND number = ? AND id = ? AND failure_message IS NULL`,
		repoID, number, id,
	); err != nil {
		return fmt.Errorf("delete deferred merge: %w", err)
	}
	return nil
}

// DeleteDeferredMergeByItem removes any persisted deferred merge for a pull
// request regardless of token, used by callers holding the pull request's merge
// lock (such as dequeue).
func (d *DB) DeleteDeferredMergeByItem(ctx context.Context, repoID int64, number int) error {
	if _, err := d.rwExecContext(ctx, `
		DELETE FROM forge_deferred_merges
		WHERE repo_id = ? AND number = ?`,
		repoID, number,
	); err != nil {
		return fmt.Errorf("delete deferred merge by item: %w", err)
	}
	return nil
}

// CancelPendingDeferredMerge preserves a failure recorded before a stale cancellation arrived.
func (d *DB) CancelPendingDeferredMerge(ctx context.Context, repoID int64, number int) error {
	if _, err := d.rwExecContext(ctx, `
		DELETE FROM forge_deferred_merges
		WHERE repo_id = ? AND number = ? AND failure_message IS NULL`,
		repoID, number,
	); err != nil {
		return fmt.Errorf("cancel pending deferred merge: %w", err)
	}
	return nil
}
