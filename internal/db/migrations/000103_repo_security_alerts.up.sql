CREATE TABLE forge_repo_security_scans (
    repo_id           INTEGER NOT NULL REFERENCES forge_repos(id) ON DELETE CASCADE,
    scanner_id        TEXT NOT NULL,
    scanner_name      TEXT NOT NULL DEFAULT '',
    scanner_kind      TEXT NOT NULL DEFAULT 'dependency',
    scanner_source    TEXT NOT NULL DEFAULT 'provider',
    status            TEXT NOT NULL DEFAULT 'not_synced',
    status_reason     TEXT NOT NULL DEFAULT '',
    last_synced_at    DATETIME,
    last_attempted_at DATETIME NOT NULL,
    PRIMARY KEY (repo_id, scanner_id)
);

CREATE TABLE forge_repo_security_alerts (
    repo_id                  INTEGER NOT NULL REFERENCES forge_repos(id) ON DELETE CASCADE,
    scanner_id               TEXT NOT NULL,
    external_id              TEXT NOT NULL,
    kind                     TEXT NOT NULL DEFAULT 'dependency',
    state                    TEXT NOT NULL DEFAULT 'open',
    severity                 TEXT NOT NULL DEFAULT 'unknown',
    title                    TEXT NOT NULL DEFAULT '',
    cve_id                   TEXT NOT NULL DEFAULT '',
    advisory_id              TEXT NOT NULL DEFAULT '',
    identifiers_json         TEXT NOT NULL DEFAULT '[]',
    package_name             TEXT NOT NULL DEFAULT '',
    package_ecosystem        TEXT NOT NULL DEFAULT '',
    manifest_path            TEXT NOT NULL DEFAULT '',
    vulnerable_version_range TEXT NOT NULL DEFAULT '',
    patched_version          TEXT NOT NULL DEFAULT '',
    fix_available            INTEGER NOT NULL DEFAULT 0,
    web_url                  TEXT NOT NULL DEFAULT '',
    created_at               DATETIME,
    updated_at               DATETIME,
    PRIMARY KEY (repo_id, scanner_id, external_id)
);

CREATE INDEX idx_forge_repo_security_alerts_repo_state
    ON forge_repo_security_alerts (repo_id, state, severity);
