CREATE TABLE forge_bitbucket_names (uuid TEXT PRIMARY KEY, name TEXT NOT NULL) WITHOUT ROWID;

INSERT OR REPLACE INTO forge_bitbucket_names(uuid, name)
SELECT p.author, p.author_display_name
FROM forge_merge_requests p JOIN forge_repos r ON r.id = p.repo_id
WHERE r.platform = 'bitbucket' AND r.platform_host = 'bitbucket.org'
  AND p.author != '' AND p.author_display_name != ''
ORDER BY p.updated_at;
