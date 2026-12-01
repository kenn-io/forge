-- T3 Code threads whose Forge bridge link was broken, either because the
-- adopted Forge workspace was deleted or because the thread was settled in
-- T3 Code. Unlinking is permanent: unsettling a thread never renews the link.
CREATE TABLE forge_unlinked_t3code_threads (
    t3code_thread_id TEXT PRIMARY KEY,
    unlinked_at      DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- Transcript byte length captured when a T3 Code thread's link broke, so the
-- read-only chat history stays frozen even if the thread is later unsettled
-- and continues writing to the same transcript file.
ALTER TABLE forge_external_agent_sessions ADD COLUMN unlinked_transcript_bytes INTEGER;

CREATE INDEX forge_external_agent_sessions_t3code_thread_idx
    ON forge_external_agent_sessions (t3code_thread_id)
    WHERE t3code_thread_id != '';

CREATE INDEX forge_external_agent_sessions_workspace_id_idx
    ON forge_external_agent_sessions (workspace_id)
    WHERE workspace_id != '';

-- Backfill T3 Code threads whose adopted Forge workspace was deleted before
-- this migration so they cannot be re-adopted on a later session.
INSERT OR IGNORE INTO forge_unlinked_t3code_threads (t3code_thread_id)
SELECT DISTINCT t3code_thread_id
FROM forge_external_agent_sessions
WHERE t3code_thread_id != ''
  AND workspace_id != ''
  AND workspace_id NOT IN (SELECT id FROM forge_workspaces);
