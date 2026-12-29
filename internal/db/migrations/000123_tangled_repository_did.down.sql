ALTER TABLE forge_issues DROP COLUMN detail_revision;
ALTER TABLE forge_merge_requests DROP COLUMN detail_revision;

DROP INDEX idx_repos_tangled_repository_did;

ALTER TABLE forge_repos DROP COLUMN tangled_repository_did;
