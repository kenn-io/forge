package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// BranchMergeRules records merge methods forbidden by a branch's rules
// (for example GitHub ruleset allowed_merge_methods or required_linear_history).
type BranchMergeRules struct {
	ForbidMergeCommit bool
	ForbidSquashMerge bool
	ForbidRebaseMerge bool
}

// DisallowedMethods returns the canonical merge method names forbidden by
// these branch rules, in deterministic order, or nil when none are forbidden.
func (r BranchMergeRules) DisallowedMethods() []string {
	var out []string
	if r.ForbidMergeCommit {
		out = append(out, "merge")
	}
	if r.ForbidSquashMerge {
		out = append(out, "squash")
	}
	if r.ForbidRebaseMerge {
		out = append(out, "rebase")
	}
	return out
}

// UpsertBranchMergeRules saves the observed merge-method restrictions for a
// repository's base branch.
func (d *DB) UpsertBranchMergeRules(
	ctx context.Context, repoID int64, branch string, rules BranchMergeRules,
) error {
	if branch == "" {
		return nil
	}
	_, err := d.rwExecContext(ctx, `
		INSERT INTO forge_branch_merge_rules
		    (repo_id, branch, forbid_merge_commit, forbid_squash_merge, forbid_rebase_merge, updated_at)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(repo_id, branch) DO UPDATE SET
		    forbid_merge_commit = excluded.forbid_merge_commit,
		    forbid_squash_merge = excluded.forbid_squash_merge,
		    forbid_rebase_merge = excluded.forbid_rebase_merge,
		    updated_at          = CURRENT_TIMESTAMP`,
		repoID, branch,
		rules.ForbidMergeCommit, rules.ForbidSquashMerge, rules.ForbidRebaseMerge,
	)
	if err != nil {
		return fmt.Errorf("upsert branch merge rules: %w", err)
	}
	return nil
}

// UpsertBranchRulesetMergeRules saves ruleset-sourced merge restrictions when
// classic branch protection was refused: squash and rebase flags are
// authoritative (only rulesets can forbid them), while forbid_merge_commit is
// only ever raised so a previously observed classic linear-history rule is not
// erased.
func (d *DB) UpsertBranchRulesetMergeRules(
	ctx context.Context, repoID int64, branch string, rules BranchMergeRules,
) error {
	if branch == "" {
		return nil
	}
	_, err := d.rwExecContext(ctx, `
		INSERT INTO forge_branch_merge_rules
		    (repo_id, branch, forbid_merge_commit, forbid_squash_merge, forbid_rebase_merge, updated_at)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(repo_id, branch) DO UPDATE SET
		    forbid_merge_commit = MAX(forbid_merge_commit, excluded.forbid_merge_commit),
		    forbid_squash_merge = excluded.forbid_squash_merge,
		    forbid_rebase_merge = excluded.forbid_rebase_merge,
		    updated_at          = CURRENT_TIMESTAMP`,
		repoID, branch,
		rules.ForbidMergeCommit, rules.ForbidSquashMerge, rules.ForbidRebaseMerge,
	)
	if err != nil {
		return fmt.Errorf("upsert branch ruleset merge rules: %w", err)
	}
	return nil
}

// RecordBranchLinearHistory marks merge commits forbidden on a branch without
// clearing previously observed ruleset restrictions (used when classic branch
// protection was readable but rulesets were refused).
func (d *DB) RecordBranchLinearHistory(
	ctx context.Context, repoID int64, branch string,
) error {
	if branch == "" {
		return nil
	}
	_, err := d.rwExecContext(ctx, `
		INSERT INTO forge_branch_merge_rules
		    (repo_id, branch, forbid_merge_commit, forbid_squash_merge, forbid_rebase_merge, updated_at)
		VALUES (?, ?, 1, 0, 0, CURRENT_TIMESTAMP)
		ON CONFLICT(repo_id, branch) DO UPDATE SET
		    forbid_merge_commit = 1,
		    updated_at          = CURRENT_TIMESTAMP`,
		repoID, branch,
	)
	if err != nil {
		return fmt.Errorf("record branch linear history: %w", err)
	}
	return nil
}

// GetBranchMergeRules returns stored merge-method restrictions for a
// repository's base branch, or the zero value when none have been observed.
func (d *DB) GetBranchMergeRules(
	ctx context.Context, repoID int64, branch string,
) (BranchMergeRules, error) {
	if branch == "" {
		return BranchMergeRules{}, nil
	}
	var rules BranchMergeRules
	err := d.roQueryRowContext(ctx, `
		SELECT forbid_merge_commit, forbid_squash_merge, forbid_rebase_merge
		FROM forge_branch_merge_rules
		WHERE repo_id = ? AND branch = ?`,
		repoID, branch,
	).Scan(&rules.ForbidMergeCommit, &rules.ForbidSquashMerge, &rules.ForbidRebaseMerge)
	if errors.Is(err, sql.ErrNoRows) {
		return BranchMergeRules{}, nil
	}
	if err != nil {
		return BranchMergeRules{}, fmt.Errorf("get branch merge rules: %w", err)
	}
	return rules, nil
}
