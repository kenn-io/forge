package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type IssueChildSnapshot struct {
	IssueID          int64
	ExpectedRevision int64
	Comments         []IssueEvent
	OtherEvents      []IssueEvent
	DerivedFields    *IssueDerivedFields
}

type MergeRequestChildSnapshot struct {
	MergeRequestID         int64
	ExpectedRevision       int64
	ProviderUpdatedAt      *time.Time
	Comments               []MREvent
	CommentsComplete       bool
	Reviews                []MREvent
	InlineComments         []MREvent
	ReviewThreads          []MRReviewThread
	InlineCommentsComplete bool
	OtherEvents            []MREvent
	DerivedFields          *MRDerivedFields
	// EventMetadataUpdates rewrites metadata_json on already-stored events
	// (keyed by dedupe key) inside the same revision-guarded transaction as
	// the rest of the snapshot. Derived state such as commit liveness rides
	// here so a round that loses the revision CAS writes nothing at all.
	EventMetadataUpdates map[string]string
}

type CommentMetadataUpdate struct {
	PlatformID   int64
	MetadataJSON string
}

func domainParentSnapshotCurrentTx(
	ctx context.Context,
	tx *sql.Tx,
	table string,
	id int64,
	expectedRevision int64,
) (bool, error) {
	var revision int64
	err := tx.QueryRowContext(ctx, fmt.Sprintf(
		`SELECT snapshot_revision FROM %s WHERE id = ?`, table,
	), id).Scan(&revision)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read parent snapshot revision: %w", err)
	}
	return revision == expectedRevision, nil
}

func (d *DB) CommitIssueChildSnapshot(
	ctx context.Context,
	snapshot IssueChildSnapshot,
) (bool, error) {
	applied := false
	err := d.Tx(ctx, func(tx *sql.Tx) error {
		current, err := domainParentSnapshotCurrentTx(
			ctx, tx, "forge_issues", snapshot.IssueID, snapshot.ExpectedRevision,
		)
		if err != nil || !current {
			return err
		}
		var lastActivityAt *time.Time
		if snapshot.DerivedFields != nil {
			lastActivityAt = &snapshot.DerivedFields.LastActivityAt
		}
		if err := replaceIssueCommentEventsTx(
			ctx, tx, snapshot.IssueID, snapshot.Comments, lastActivityAt,
		); err != nil {
			return err
		}
		if hasAuthoritativeIssueStateCloseEvent(snapshot.OtherEvents) {
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM forge_issue_events
				WHERE issue_id = ? AND event_type = 'closed' AND dedupe_key LIKE 'closed:%'
			`, snapshot.IssueID); err != nil {
				return err
			}
		} else {
			for _, event := range snapshot.OtherEvents {
				if event.EventType != "closed" || strings.HasPrefix(event.DedupeKey, "closed:") {
					continue
				}
				syntheticKey := "closed:" + event.CreatedAt.UTC().Format(time.RFC3339Nano)
				if _, err := tx.ExecContext(ctx, `
					DELETE FROM forge_issue_events
					WHERE issue_id = ? AND event_type = 'closed' AND dedupe_key = ?
				`, snapshot.IssueID, syntheticKey); err != nil {
					return err
				}
			}
		}
		if err := upsertIssueEventsTx(ctx, tx, snapshot.OtherEvents); err != nil {
			return err
		}
		applied = true
		return nil
	})
	return applied, err
}

func hasAuthoritativeIssueStateCloseEvent(events []IssueEvent) bool {
	for _, event := range events {
		if event.EventType == "closed" && strings.Contains(event.DedupeKey, ":state_event:") {
			return true
		}
	}
	return false
}

func (d *DB) CommitMergeRequestChildSnapshot(
	ctx context.Context,
	snapshot MergeRequestChildSnapshot,
) (bool, error) {
	applied := false
	err := d.Tx(ctx, func(tx *sql.Tx) error {
		current, err := domainParentSnapshotCurrentTx(
			ctx, tx, "forge_merge_requests", snapshot.MergeRequestID, snapshot.ExpectedRevision,
		)
		if err != nil || !current {
			return err
		}
		if snapshot.ProviderUpdatedAt != nil {
			result, err := tx.ExecContext(ctx, `
				UPDATE forge_merge_requests
				SET updated_at = ?, last_activity_at = ?,
				    snapshot_revision = snapshot_revision + 1
				WHERE id = ? AND snapshot_revision = ?`,
				snapshot.ProviderUpdatedAt, snapshot.ProviderUpdatedAt,
				snapshot.MergeRequestID, snapshot.ExpectedRevision,
			)
			if err != nil {
				return fmt.Errorf("update provider merge-request activity: %w", err)
			}
			rows, err := result.RowsAffected()
			if err != nil {
				return fmt.Errorf("read provider merge-request activity result: %w", err)
			}
			if rows == 0 {
				return nil
			}
		}
		if snapshot.CommentsComplete {
			if err := replaceMRCommentEventsTx(
				ctx, tx, snapshot.MergeRequestID, snapshot.Comments,
			); err != nil {
				return err
			}
		} else if err := upsertMREventsTx(ctx, tx, snapshot.Comments); err != nil {
			return err
		}
		if err := upsertMRReviewsTx(ctx, tx, snapshot.Reviews); err != nil {
			return err
		}
		if snapshot.InlineCommentsComplete {
			threadIDs := make([]string, 0, len(snapshot.ReviewThreads))
			for _, thread := range snapshot.ReviewThreads {
				threadID := thread.ProviderThreadID
				if threadID == "" {
					threadID = thread.ProviderCommentID
				}
				threadIDs = append(threadIDs, threadID)
			}
			commentKeys := make([]string, 0, len(snapshot.InlineComments))
			for _, event := range snapshot.InlineComments {
				commentKeys = append(commentKeys, event.DedupeKey)
			}
			if err := deleteMissingMRReviewThreadsTx(
				ctx, tx, snapshot.MergeRequestID, threadIDs, commentKeys,
			); err != nil {
				return err
			}
			if err := upsertMRReviewThreadsTx(
				ctx, tx, snapshot.MergeRequestID, snapshot.ReviewThreads,
			); err != nil {
				return err
			}
			if err := upsertMREventsTx(ctx, tx, snapshot.InlineComments); err != nil {
				return err
			}
		}
		if snapshot.DerivedFields != nil {
			if _, err := tx.ExecContext(ctx, `
				UPDATE forge_merge_requests
				SET review_decision = ?, review_decision_observed_at = ?
				WHERE id = ?`,
				snapshot.DerivedFields.ReviewDecision,
				canonicalUTCTimePtr(snapshot.DerivedFields.ReviewDecisionObservedAt),
				snapshot.MergeRequestID,
			); err != nil {
				return fmt.Errorf("update mr review activity: %w", err)
			}
		}
		if err := upsertMREventsTx(ctx, tx, snapshot.OtherEvents); err != nil {
			return err
		}
		if err := updateMREventMetadataTx(
			ctx, tx, snapshot.MergeRequestID, snapshot.EventMetadataUpdates,
		); err != nil {
			return err
		}
		applied = true
		return nil
	})
	return applied, err
}

func (d *DB) UpdateMergeRequestCommentMetadataSnapshot(
	ctx context.Context,
	mergeRequestID int64,
	expectedRevision int64,
	updates []CommentMetadataUpdate,
) (bool, error) {
	return d.updateCommentMetadataSnapshot(
		ctx, "forge_merge_requests", "forge_mr_events", "merge_request_id",
		mergeRequestID, expectedRevision, updates,
	)
}

func (d *DB) UpdateIssueCommentMetadataSnapshot(
	ctx context.Context,
	issueID int64,
	expectedRevision int64,
	updates []CommentMetadataUpdate,
) (bool, error) {
	return d.updateCommentMetadataSnapshot(
		ctx, "forge_issues", "forge_issue_events", "issue_id",
		issueID, expectedRevision, updates,
	)
}

func (d *DB) updateCommentMetadataSnapshot(
	ctx context.Context,
	parentTable string,
	eventTable string,
	parentColumn string,
	parentID int64,
	expectedRevision int64,
	updates []CommentMetadataUpdate,
) (bool, error) {
	applied := false
	err := d.Tx(ctx, func(tx *sql.Tx) error {
		current, err := domainParentSnapshotCurrentTx(
			ctx, tx, parentTable, parentID, expectedRevision,
		)
		if err != nil || !current {
			return err
		}
		value := `CASE WHEN json_valid(metadata_json) AND json_type(metadata_json,'$.actor_account_type')='text'
                THEN json_patch(json_object('actor_account_type', json_extract(metadata_json,'$.actor_account_type')), CASE WHEN json_valid(?1) THEN ?1 ELSE '{}' END)
                ELSE ?1 END`
		query := fmt.Sprintf(`
			UPDATE %s SET metadata_json = %s
			WHERE %s = ?2 AND event_type = 'issue_comment' AND platform_id = ?3
			  AND metadata_json IS NOT %s`, eventTable, value, parentColumn, value)

		for _, update := range updates {
			if _, err := tx.ExecContext(
				ctx, query, update.MetadataJSON, parentID, update.PlatformID,
			); err != nil {
				return fmt.Errorf("update comment metadata for platform id %d: %w", update.PlatformID, err)
			}
		}
		applied = true
		return nil
	})
	return applied, err
}

func (d *DB) updateApplied(
	ctx context.Context,
	action string,
	query string,
	args ...any,
) (bool, error) {
	result, err := d.execContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("%s: %w", action, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read %s result: %w", action, err)
	}
	return changed > 0, nil
}

// CIState is the CI stored for a merge request's head.
type CIState struct {
	Status, ChecksJSON string
	// HadPending makes the detail refresh return to checks that were running.
	HadPending bool
	// ObservedAt is when Forge asked for the checks, and RulesObservedAt when it
	// asked for the full read that last applied the base branch's rules to them.
	ObservedAt, RulesObservedAt *time.Time
}

// SettleCI turns the CI stored now into the CI to store.
type SettleCI func(stored CIState) (CIState, error)

// UpdateMergeRequestCISnapshot stores what settle makes of the stored CI, under
// the parent snapshot revision guard, and returns the CI stored afterwards.
func (d *DB) UpdateMergeRequestCISnapshot(
	ctx context.Context, mergeRequestID, expectedRevision int64, settle SettleCI,
) (CIState, bool, error) {
	return d.settleCI(ctx, settle, `id = ? AND snapshot_revision = ?`, mergeRequestID, expectedRevision)
}

func (d *DB) settleCI(
	ctx context.Context, settle SettleCI, where string, args ...any,
) (state CIState, applied bool, err error) {
	err = d.Tx(ctx, func(tx *sql.Tx) error {
		var id int64
		var stored CIState
		err := tx.QueryRowContext(ctx, `
			SELECT id, ci_status, ci_checks_json, ci_had_pending, ci_observed_at, ci_rules_observed_at
			FROM forge_merge_requests WHERE `+where, args...,
		).Scan(&id, &stored.Status, &stored.ChecksJSON, &stored.HadPending, &stored.ObservedAt, &stored.RulesObservedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read stored CI: %w", err)
		}
		if state, err = settle(stored); err != nil {
			return err
		}
		applied = true
		if state == stored {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE forge_merge_requests
			SET ci_status = ?, ci_checks_json = ?, ci_had_pending = ?, ci_observed_at = ?, ci_rules_observed_at = ?
			WHERE id = ?`,
			state.Status, state.ChecksJSON, state.HadPending,
			canonicalUTCTimePtr(state.ObservedAt), canonicalUTCTimePtr(state.RulesObservedAt), id,
		); err != nil {
			return fmt.Errorf("store CI: %w", err)
		}
		return nil
	})
	if err != nil {
		return CIState{}, false, fmt.Errorf("update merge request CI: %w", err)
	}
	return state, applied, nil
}

// UpdateMergeRequestReviewDecisionSnapshot writes the review decision under the
// parent snapshot revision guard. observedAt is the time Forge asked the
// provider for the decision.
func (d *DB) UpdateMergeRequestReviewDecisionSnapshot(
	ctx context.Context,
	mergeRequestID int64,
	expectedRevision int64,
	decision string,
	observedAt *time.Time,
) (bool, error) {
	return d.updateApplied(ctx, "update merge-request review decision", `
		UPDATE forge_merge_requests
		SET review_decision = ?, review_decision_observed_at = ?
		WHERE id = ? AND snapshot_revision = ?`,
		decision, canonicalUTCTimePtr(observedAt), mergeRequestID, expectedRevision)
}

// UpdateMergeRequestReviewersSnapshot writes the requested reviewers under the
// parent snapshot revision guard.
func (d *DB) UpdateMergeRequestReviewersSnapshot(
	ctx context.Context,
	mergeRequestID int64,
	expectedRevision int64,
	reviewers []string,
) (bool, error) {
	return d.updateApplied(ctx, "update merge-request reviewers", `
		UPDATE forge_merge_requests
		SET reviewers_json = ?
		WHERE id = ? AND snapshot_revision = ?`,
		marshalUserNamesJSON(reviewers), mergeRequestID, expectedRevision)
}

func (d *DB) UpdateDiffSHAsSnapshot(
	ctx context.Context,
	mergeRequestID int64,
	expectedRevision int64,
	expectedHeadSHA string,
	expectedBaseSHA string,
	diffHeadSHA string,
	diffBaseSHA string,
	mergeBaseSHA string,
) (bool, error) {
	return d.updateApplied(ctx, "update merge-request diff", `
		UPDATE forge_merge_requests
		SET diff_head_sha = ?, diff_base_sha = ?, merge_base_sha = ?
		WHERE id = ? AND snapshot_revision = ? AND platform_head_sha = ? AND platform_base_sha = ?`,
		diffHeadSHA, diffBaseSHA, mergeBaseSHA,
		mergeRequestID, expectedRevision, expectedHeadSHA, expectedBaseSHA)
}

func (d *DB) ClearMRDetailFetchedSnapshot(
	ctx context.Context,
	mergeRequestID int64,
	expectedRevision int64,
) (bool, error) {
	return d.updateApplied(ctx, "clear merge-request detail", `
		UPDATE forge_merge_requests
		SET detail_fetched_at = NULL
		WHERE id = ? AND snapshot_revision = ?`, mergeRequestID, expectedRevision)
}

func (d *DB) ClearIssueDetailFetchedSnapshot(
	ctx context.Context,
	issueID int64,
	expectedRevision int64,
) (bool, error) {
	return d.updateApplied(ctx, "clear issue detail", `
		UPDATE forge_issues
		SET detail_fetched_at = NULL
		WHERE id = ? AND snapshot_revision = ?`, issueID, expectedRevision)
}

// MarkMergeRequestDetailFetchedSnapshot stamps the detail-fetched marker
// under the parent revision guard. Rounds with no dataset commit of their own
// (unchanged/not-modified refreshes) pass their derived event-metadata
// updates here so the updates land inside the same revision-guarded
// transaction as the marker — or not at all.
func (d *DB) MarkMergeRequestDetailFetchedSnapshot(
	ctx context.Context,
	mergeRequestID int64,
	expectedRevision int64,
	ciHadPending bool,
	eventMetadataUpdates map[string]string,
) (bool, error) {
	const markQuery = `
		UPDATE forge_merge_requests
		SET detail_fetched_at = datetime('now'), ci_had_pending = ?
		WHERE id = ? AND snapshot_revision = ?`
	if len(eventMetadataUpdates) == 0 {
		return d.updateApplied(ctx, "mark merge-request detail fetched",
			markQuery, ciHadPending, mergeRequestID, expectedRevision)
	}
	applied := false
	err := d.Tx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(
			ctx, markQuery, ciHadPending, mergeRequestID, expectedRevision,
		)
		if err != nil {
			return fmt.Errorf("mark merge-request detail fetched: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("read mark merge-request detail fetched result: %w", err)
		}
		if changed == 0 {
			return nil
		}
		if err := updateMREventMetadataTx(
			ctx, tx, mergeRequestID, eventMetadataUpdates,
		); err != nil {
			return err
		}
		applied = true
		return nil
	})
	return applied, err
}

func (d *DB) MarkIssueDetailFetchedSnapshot(
	ctx context.Context,
	issueID int64,
	expectedRevision int64,
) (bool, error) {
	return d.updateApplied(ctx, "mark issue detail fetched", `
		UPDATE forge_issues
		SET detail_fetched_at = datetime('now')
		WHERE id = ? AND snapshot_revision = ?`, issueID, expectedRevision)
}

func (d *DB) MarkExistingIssueDetailFetchedSnapshot(ctx context.Context, issueID, expectedRevision int64) (bool, error) {
	return d.updateApplied(ctx, "mark existing issue detail fetched", `
		UPDATE forge_issues
		SET detail_fetched_at = datetime('now')
		WHERE id = ? AND snapshot_revision = ? AND detail_fetched_at IS NOT NULL`, issueID, expectedRevision)
}

// Older GitLab approvals used one key per reviewer, with no name when the
// lookup failed. Replace only those placeholders when GitLab supplies the actual approval notes.
func upsertMRReviewsTx(ctx context.Context, tx *sql.Tx, reviews []MREvent) error {
	for _, review := range reviews {
		if review.Summary != "approved" || !strings.HasPrefix(review.DedupeKey, "gitlab:") {
			continue
		}
		prefix, _, ok := strings.Cut(review.DedupeKey, ":system_note:")
		if !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM forge_mr_events
            WHERE merge_request_id = ? AND dedupe_key IN (?, ?)`, review.MergeRequestID, prefix+":approval:"+review.Author, prefix+":approval:"); err != nil {
			return fmt.Errorf("remove legacy GitLab approval: %w", err)
		}
	}
	return upsertMREventsTx(ctx, tx, reviews)
}
