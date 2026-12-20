-- Keep the verified provider key even if the catalog entry is purged.
CREATE TABLE forge_external_agent_registrations (
    id TEXT PRIMARY KEY NOT NULL,
    agent TEXT NOT NULL,
    session_id TEXT NOT NULL,
    platform TEXT NOT NULL,
    platform_host TEXT NOT NULL,
    platform_repo_id INTEGER NOT NULL,
    bitbucket_repository_uuid TEXT NOT NULL,
    registered_at DATETIME NOT NULL,
    UNIQUE (agent, session_id)
);

-- A retained hook from before this migration has no proof of origin.
ALTER TABLE forge_external_agent_sessions ADD COLUMN hook_repo_id INTEGER REFERENCES forge_repos(id) ON DELETE SET NULL;
