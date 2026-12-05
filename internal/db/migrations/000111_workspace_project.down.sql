DROP INDEX idx_workspaces_project_item_key;
DROP INDEX idx_workspaces_legacy_provider_item_key;

-- A downgrade is rejected if distinct projects have the same legacy workspace
-- identity. The older schema cannot represent those rows without changing them.
CREATE UNIQUE INDEX idx_workspaces_legacy_provider_item_key
    ON forge_workspaces(platform, platform_host, repo_path_key, item_type, item_key)
    WHERE repo_id IS NULL;
ALTER TABLE forge_workspaces DROP COLUMN project_id;
