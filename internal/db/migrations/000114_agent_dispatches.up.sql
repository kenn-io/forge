-- A removed workspace must not make a dispatch ID available again.
CREATE TABLE forge_agent_dispatches (
    dispatch_id TEXT PRIMARY KEY NOT NULL,
    request_hash BLOB NOT NULL,
    evidence BLOB NOT NULL,
    updated_at TEXT NOT NULL
);
