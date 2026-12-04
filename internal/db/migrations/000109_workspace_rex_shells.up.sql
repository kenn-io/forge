CREATE TABLE forge_workspace_rex_shells (
    workspace_id TEXT PRIMARY KEY REFERENCES forge_workspaces(id) ON DELETE CASCADE,
    endpoint TEXT NOT NULL,
    session_label TEXT NOT NULL,
    request_key TEXT NOT NULL DEFAULT (lower(hex(randomblob(16)))),
    session_id TEXT NOT NULL DEFAULT '',
    block_id TEXT NOT NULL DEFAULT ''
);

ALTER TABLE forge_workspace_runtime_sessions ADD COLUMN rex_block_id TEXT NOT NULL DEFAULT '';
