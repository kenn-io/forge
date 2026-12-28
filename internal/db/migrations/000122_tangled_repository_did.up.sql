-- Tangled repositories have no integer ID or UUID. Their stable key is the
-- repository's AT Protocol DID. Every other provider leaves this column empty.
ALTER TABLE forge_repos ADD COLUMN tangled_repository_did TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX idx_repos_tangled_repository_did
    ON forge_repos(platform, platform_host, tangled_repository_did)
    WHERE tangled_repository_did <> '';

-- The snapshot_revision that the last complete detail read covered, or 0 before
-- one. A lower value than snapshot_revision means the item has changed since.
ALTER TABLE forge_merge_requests ADD COLUMN detail_revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE forge_issues ADD COLUMN detail_revision INTEGER NOT NULL DEFAULT 0;
