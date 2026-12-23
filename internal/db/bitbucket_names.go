package db

import (
	"context"
	"encoding/json/v2"
)

func saveBitbucketNames(ctx context.Context, tx mergeRequestSnapshotExecutor, names map[string]string) error {
	for id, name := range names {
		if _, err := tx.ExecContext(ctx, `INSERT INTO forge_bitbucket_names(uuid,name) VALUES (?,?)
   ON CONFLICT(uuid) DO UPDATE SET name=excluded.name WHERE name != excluded.name`, id, name); err != nil {
			return err
		}
	}
	return nil
}

// ResolveBitbucketNames replaces UUIDs only on copies prepared for display.
func (d *DB) ResolveBitbucketNames(ctx context.Context, fields ...*string) error {
	ids := make([]string, len(fields))
	for i, field := range fields {
		ids[i] = *field
	}
	names, err := d.BitbucketDisplayNames(ctx, ids)
	if err != nil {
		return err
	}
	for _, field := range fields {
		if name, ok := names[*field]; ok {
			*field = name
		}
	}
	return nil
}

func (d *DB) BitbucketDisplayNames(ctx context.Context, accounts []string) (map[string]string, error) {
	if len(accounts) == 0 {
		return nil, nil
	}
	ids, err := json.Marshal(accounts)
	if err != nil {
		return nil, err
	}
	rows, err := d.ro.QueryContext(ctx, `SELECT uuid,name FROM forge_bitbucket_names WHERE uuid IN (SELECT value FROM json_each(?))`, string(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[string]string)
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, rows.Err()
}

const cloudRepo = "r.platform = 'bitbucket' AND r.platform_host = 'bitbucket.org'"

func displayAccount(repo, field string) string {
	return "CASE WHEN " + repo + ".platform = 'bitbucket' AND " + repo + ".platform_host = 'bitbucket.org' THEN COALESCE((SELECT name FROM forge_bitbucket_names WHERE uuid = " + field + "), " + field + ") ELSE " + field + " END"
}

const (
	nameLike        = ` LIKE forge_casefold(?) ESCAPE '\'`
	storedNameMatch = "forge_casefold(n.name)" + nameLike
)

func displayAccountMatch(repo, field string) string {
	return "forge_casefold(" + displayAccount(repo, field) + ")" + nameLike
}

const issueAssigneeMatch = "(" + cloudRepo + ` AND EXISTS (
 SELECT 1 FROM json_each(i.assignees_json) a JOIN forge_bitbucket_names n ON n.uuid=a.value WHERE ` + storedNameMatch + `
))`

const activityAssigneeMatch = `(unified.platform='bitbucket' AND unified.platform_host='bitbucket.org' AND unified.item_type='issue'
 AND EXISTS (SELECT 1 FROM forge_issues i, json_each(i.assignees_json) a JOIN forge_bitbucket_names n ON n.uuid=a.value
 WHERE i.repo_id=unified.repo_id AND i.number=unified.item_number AND ` + storedNameMatch + `))`
