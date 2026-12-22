package db

import (
	"context"
	"fmt"
)

type WorkspaceMatch struct {
	WorkspaceID      string
	Status           string
	ExternalWorktree bool
	Roles            []string
}

// WorkspacesForItem returns one row per visible workspace. Explicit links
// can cross repositories, and a hidden link masks implicit roles as well.
func (d *DB) WorkspacesForItem(ctx context.Context, key WorkspaceSubjectKey) ([]WorkspaceMatch, error) {
	rows, err := d.roQueryContext(ctx, `
		WITH matches AS (
			SELECT w.id, w.status, w.external_worktree,
				w.repo_id IS ?1 AND w.item_type = ?2 AND w.item_number = ?3 AS owner,
				w.repo_id IS ?1 AND ?2 = ?4 AND w.associated_pr_number IS ?3 AS branch,
				t.id IS NOT NULL AS tracked
			FROM forge_workspaces w
			LEFT JOIN forge_workspace_targets t
				ON t.workspace_id = w.id AND t.repo_id = ?1 AND t.item_type = ?2 AND t.item_number = ?3
			WHERE COALESCE(t.hidden, 0) = 0
		)
		SELECT id, status, external_worktree, owner, branch, tracked
		FROM matches WHERE owner OR branch OR tracked ORDER BY id`,
		key.RepoID, key.ItemType, key.ItemNumber, WorkspaceItemTypePullRequest)
	if err != nil {
		return nil, fmt.Errorf("look up workspaces: %w", err)
	}
	defer rows.Close()
	matches := make([]WorkspaceMatch, 0)
	for rows.Next() {
		var match WorkspaceMatch
		var owner, branch, tracked bool
		if err := rows.Scan(&match.WorkspaceID, &match.Status, &match.ExternalWorktree, &owner, &branch, &tracked); err != nil {
			return nil, fmt.Errorf("scan workspace match: %w", err)
		}
		if owner {
			match.Roles = append(match.Roles, "owner")
		} else if branch {
			match.Roles = append(match.Roles, "branch")
		}
		if tracked {
			match.Roles = append(match.Roles, "tracked")
		}
		matches = append(matches, match)
	}
	return matches, rows.Err()
}
