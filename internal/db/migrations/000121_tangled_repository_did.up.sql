-- Tangled repositories have no integer ID or UUID. Their stable key is the
-- repository's AT Protocol DID. Every other provider leaves this column empty.
ALTER TABLE forge_repos ADD COLUMN tangled_repository_did TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX idx_repos_tangled_repository_did
    ON forge_repos(platform, platform_host, tangled_repository_did)
    WHERE tangled_repository_did <> '';
