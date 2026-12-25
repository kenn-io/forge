package db

import (
	"context"
	"encoding/json/v2"
	"fmt"
)

const workspaceSubjectKeysSQL = `SELECT CAST(json_extract(value, '$.repo_id') AS INTEGER),
	json_extract(value, '$.item_type'),
	CAST(json_extract(value, '$.item_number') AS INTEGER)
	FROM json_each(?)`

func (d *DB) ListWorkspaceSubjectMetadata(
	ctx context.Context,
	keys []WorkspaceSubjectKey,
) (map[WorkspaceSubjectKey]WorkspaceSubjectMetadata, error) {
	out := make(map[WorkspaceSubjectKey]WorkspaceSubjectMetadata)
	if len(keys) == 0 {
		return out, nil
	}
	unique := make([]WorkspaceSubjectKey, 0, len(keys))
	seen := make(map[WorkspaceSubjectKey]struct{}, len(keys))
	for _, key := range keys {
		if key.RepoID == 0 || key.ItemNumber <= 0 {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, key)
	}
	if len(unique) == 0 {
		return out, nil
	}
	requestedJSON, err := json.Marshal(unique)
	if err != nil {
		return nil, fmt.Errorf("encode workspace subject metadata request: %w", err)
	}
	// No held pull requests, so the condition binds no arguments.
	var noArgs []any
	query := `WITH requested(repo_id, item_type, item_number) AS (` + workspaceSubjectKeysSQL + `)
		SELECT q.repo_id, q.item_type, q.item_number,
		       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.owner, r.name, r.repo_path, r.is_private,
		       p.title, p.state, p.url, p.author, ` + displayAccount("r", "p.author") + `, p.is_draft,
		       ` + mergeQueuedCondition("p", nil, &noArgs) + `
		FROM requested q
		JOIN forge_repos r ON r.id = q.repo_id AND r.lifecycle_state = 'active'
		JOIN forge_merge_requests p
		  ON q.item_type = 'pull_request' AND p.repo_id = q.repo_id AND p.number = q.item_number
		WHERE NOT EXISTS (
			SELECT 1 FROM forge_archive_items ai
			WHERE ai.repo_id = p.repo_id
			  AND ai.item_type = 'merge_request'
			  AND ai.item_number = p.number
			  AND ai.lifecycle_state = 'removed_upstream'
		)
		UNION ALL
		SELECT q.repo_id, q.item_type, q.item_number,
		       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.owner, r.name, r.repo_path, r.is_private,
		       i.title, i.state, i.url, i.author, ` + displayAccount("r", "i.author") + `, 0, 0
		FROM requested q
		JOIN forge_repos r ON r.id = q.repo_id AND r.lifecycle_state = 'active'
		JOIN forge_issues i
		  ON q.item_type = 'issue' AND i.repo_id = q.repo_id AND i.number = q.item_number
		WHERE NOT EXISTS (
			SELECT 1 FROM forge_archive_items ai
			WHERE ai.repo_id = i.repo_id
			  AND ai.item_type = 'issue'
			  AND ai.item_number = i.number
			  AND ai.lifecycle_state = 'removed_upstream'
		)
		UNION ALL
		SELECT q.repo_id, q.item_type, q.item_number,
		       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.owner, r.name, r.repo_path, r.is_private,
		       '', '', '', '', '', 0, 0
		FROM requested q
		JOIN forge_repos r ON r.id = q.repo_id AND r.lifecycle_state = 'active'
		WHERE NOT EXISTS (
			SELECT 1 FROM forge_merge_requests p
			WHERE q.item_type = 'pull_request'
			  AND p.repo_id = q.repo_id AND p.number = q.item_number
		)
		  AND NOT EXISTS (
			SELECT 1 FROM forge_issues i
			WHERE q.item_type = 'issue'
			  AND i.repo_id = q.repo_id AND i.number = q.item_number
		)
		  AND EXISTS (
			SELECT 1
			FROM forge_workspaces w
			JOIN forge_workspace_launch_specs launch ON launch.workspace_id = w.id
			WHERE w.repo_id = q.repo_id
			  AND w.item_type = q.item_type
			  AND w.item_number = q.item_number
			  AND json_extract(launch.spec_json, '$.source_visible') = 1
		)`
	rows, err := d.roQueryContext(ctx, query, string(requestedJSON))
	if err != nil {
		return nil, fmt.Errorf("list workspace subject metadata: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item WorkspaceSubjectMetadata
		keyID, keyUUID, keyDID := repositoryKeyColumns(&item.RepoKey)
		if err := rows.Scan(
			&item.Key.RepoID, &item.Key.ItemType, &item.Key.ItemNumber,
			&item.Platform, &item.PlatformHost, keyID, keyUUID, keyDID, &item.RepoOwner, &item.RepoName,
			&item.RepoPath, &item.RepoPrivate, &item.Title, &item.State, &item.URL, &item.AuthorID, &item.Author, &item.IsDraft, &item.IsMergeQueued,
		); err != nil {
			return nil, fmt.Errorf("scan workspace subject metadata: %w", err)
		}
		out[item.Key] = item
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list workspace subject metadata rows: %w", err)
	}
	return out, nil
}
