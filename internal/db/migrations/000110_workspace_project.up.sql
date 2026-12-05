ALTER TABLE forge_workspaces ADD COLUMN project_id TEXT REFERENCES forge_projects(id) ON DELETE RESTRICT;

DROP INDEX idx_workspaces_legacy_provider_item_key;
CREATE UNIQUE INDEX idx_workspaces_legacy_provider_item_key
    ON forge_workspaces(platform, platform_host, repo_path_key, item_type, item_key)
    WHERE repo_id IS NULL AND project_id IS NULL;
CREATE UNIQUE INDEX idx_workspaces_project_item_key
    ON forge_workspaces(project_id, item_type, item_key)
    WHERE project_id IS NOT NULL;
