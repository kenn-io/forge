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
	return d.workspaceMatches(ctx, []string{"owner", "branch", "tracked"}, `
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
		SELECT id, status, external_worktree, owner, branch AND NOT owner, tracked
		FROM matches WHERE owner OR branch OR tracked ORDER BY id`,
		key.RepoID, key.ItemType, key.ItemNumber, WorkspaceItemTypePullRequest)
}

// workspaceCatalogSubjects projects only visible owners and associated PRs.
// A tracking link alone never confers Kata inheritance. Use the persisted
// repository ID even when another repository has taken over the old route.
const workspaceCatalogSubjects = `
	WITH subjects AS (
		SELECT id, repo_id, item_type, item_number, 1 AS owner
		FROM forge_workspaces WHERE item_type IN ('issue','pull_request')
		UNION ALL
		SELECT id, repo_id, 'pull_request', associated_pr_number, 0
		FROM forge_workspaces WHERE associated_pr_number IS NOT NULL
	), visible AS (
		SELECT s.*, COALESCE(p.platform_external_id, i.platform_external_id) AS external_id
		FROM subjects s
		JOIN forge_repos r ON r.id = s.repo_id AND r.lifecycle_state = 'active'
		LEFT JOIN forge_merge_requests p
			ON s.item_type = 'pull_request' AND p.repo_id = s.repo_id AND p.number = s.item_number
		LEFT JOIN forge_issues i
			ON s.item_type = 'issue' AND i.repo_id = s.repo_id AND i.number = s.item_number
		WHERE (p.id IS NOT NULL OR i.id IS NOT NULL OR (s.owner AND EXISTS (
			SELECT 1 FROM forge_workspace_launch_specs launch
			WHERE launch.workspace_id = s.id AND json_extract(launch.spec_json, '$.source_visible') = 1
		)))
		  AND NOT EXISTS (
			SELECT 1 FROM forge_archive_items a
			WHERE a.repo_id = s.repo_id AND a.item_number = s.item_number
			  AND a.item_type = CASE s.item_type WHEN 'issue' THEN 'issue' ELSE 'merge_request' END
			  AND a.lifecycle_state = 'removed_upstream'
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM forge_workspace_targets t
			WHERE t.workspace_id = s.id AND t.repo_id = s.repo_id
			  AND t.item_type = s.item_type AND t.item_number = s.item_number AND t.hidden
		  )
	)`

// WorkspacesForBranch reports recorded checkouts separately from requests.
// Setup can leave its requested name after failure. Adopted branches have an
// empty ownership marker. A PR head ref can belong to a fork, so it never
// substitutes for a missing local branch.
func (d *DB) WorkspacesForBranch(ctx context.Context, repoID int64, branch string) ([]WorkspaceMatch, error) {
	return d.workspaceMatches(ctx, []string{"checkout", "requested"}, workspaceCatalogSubjects+`,
		candidates AS (
			SELECT w.id, w.status, w.external_worktree, w.item_type, w.git_head_ref,
			  w.workspace_branch, w.workspace_branch IN
				('', '__kenn_forge_unknown__', '__kenn_forge_recovery_pending__..state') AS marker
			FROM forge_workspaces w
			WHERE w.repo_id = ?1
			  AND (w.item_type NOT IN ('issue','pull_request')
			    OR EXISTS (SELECT 1 FROM visible v WHERE v.id = w.id AND v.owner))
		)
		SELECT id, status, external_worktree,
			NOT marker AND status NOT IN ('creating','error'),
			marker OR status IN ('creating','error')
		FROM candidates
		WHERE ?2 NOT IN ('', '__kenn_forge_unknown__', '__kenn_forge_recovery_pending__..state')
		  AND (workspace_branch = ?2 OR (marker AND item_type <> 'pull_request' AND git_head_ref = ?2))
		ORDER BY id`, repoID, branch)
}

// WorkspacesForKata follows the daemon's issue UID across project moves.
// Compare provider links by external ID so reusing a number cannot transfer one.
func (d *DB) WorkspacesForKata(ctx context.Context, daemonID, issueUID string) ([]WorkspaceMatch, error) {
	return d.workspaceMatches(ctx, []string{"owner", "tracked", "inherited"}, workspaceCatalogSubjects+`,
		links AS (
			SELECT subject_kind, workspace_id, repo_id, provider_item_external_id
			FROM kata_issue_links WHERE daemon_id = ?1 AND issue_uid = ?2
		), matches AS (
			SELECT w.id,w.status,w.external_worktree,
				w.item_type = 'kata_task'
				  AND json_extract(NULLIF(w.kata_metadata,''), '$.daemon_id') IS ?1
				  AND json_extract(NULLIF(w.kata_metadata,''), '$.issue_uid') IS ?2 AS owner,
				EXISTS (SELECT 1 FROM links l WHERE l.subject_kind = 'workspace' AND l.workspace_id = w.id) AS tracked,
				EXISTS (
					SELECT 1 FROM visible v JOIN links l
					  ON l.subject_kind = v.item_type AND l.repo_id = v.repo_id
					  AND l.provider_item_external_id = trim(v.external_id)
					WHERE v.id = w.id AND trim(v.external_id) <> ''
				) AS inherited
			FROM forge_workspaces w
		)
		SELECT id,status,external_worktree,owner,tracked,inherited
		FROM matches WHERE owner OR tracked OR inherited ORDER BY id`, daemonID, issueUID)
}

// Each query returns one row per workspace and one flag per role in display order.
func (d *DB) workspaceMatches(ctx context.Context, roles []string, query string, args ...any) ([]WorkspaceMatch, error) {
	rows, err := d.roQueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("look up workspaces: %w", err)
	}
	defer rows.Close()
	matches := make([]WorkspaceMatch, 0)
	var match WorkspaceMatch
	flags := make([]bool, len(roles))
	dest := []any{&match.WorkspaceID, &match.Status, &match.ExternalWorktree}
	for i := range flags {
		dest = append(dest, &flags[i])
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan workspace match: %w", err)
		}
		match.Roles = nil
		for i, enabled := range flags {
			if enabled {
				match.Roles = append(match.Roles, roles[i])
			}
		}
		matches = append(matches, match)
	}
	return matches, rows.Err()
}
