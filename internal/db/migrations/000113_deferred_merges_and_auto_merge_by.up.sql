-- Persist Forge's own deferred ("merge after CI") workers across restarts and
-- record which provider user enabled auto-merge on a pull request.
ALTER TABLE forge_merge_requests ADD COLUMN auto_merge_enabled_by TEXT NOT NULL DEFAULT '';

CREATE TABLE forge_deferred_merges (
    repo_id INTEGER NOT NULL REFERENCES forge_repos(id) ON DELETE CASCADE,
    number INTEGER NOT NULL,
    id TEXT NOT NULL,
    commit_title TEXT NOT NULL DEFAULT '',
    commit_message TEXT NOT NULL DEFAULT '',
    method TEXT NOT NULL DEFAULT '',
    expected_head_sha TEXT NOT NULL DEFAULT '',
    delete_workspace_id TEXT NOT NULL DEFAULT '',
    workspace_host_key TEXT NOT NULL DEFAULT '',
    bypass_rules INTEGER NOT NULL DEFAULT 0,
    head_sha TEXT NOT NULL DEFAULT '',
    base_branch TEXT NOT NULL DEFAULT '',
    base_sha TEXT NOT NULL DEFAULT '',
    target_no_ci INTEGER NOT NULL DEFAULT 0,
    pending_keys_json TEXT NOT NULL DEFAULT '[]',
    below_json TEXT NOT NULL DEFAULT '[]',
    queued_at DATETIME NOT NULL,
    expires_at DATETIME NOT NULL,
    PRIMARY KEY (repo_id, number)
);
