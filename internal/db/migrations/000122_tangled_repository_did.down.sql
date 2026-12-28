DROP INDEX idx_repos_tangled_repository_did;

ALTER TABLE forge_repos DROP COLUMN tangled_repository_did;
