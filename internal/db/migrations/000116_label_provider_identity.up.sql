-- A provider ID identifies a label. Names were unique in a repository, but
-- providers let two labels share a name, and a deleted label can still be on
-- items after another label took its name. Names stay unique only for labels
-- that Forge knows by name alone.
--
-- Dropping a referenced table deletes its child rows. Move both assignment
-- tables to the new label table first, so nothing refers to the old one.
ALTER TABLE forge_labels RENAME TO forge_labels_old;
ALTER TABLE forge_issue_labels RENAME TO forge_issue_labels_old;
ALTER TABLE forge_merge_request_labels RENAME TO forge_merge_request_labels_old;

CREATE TABLE forge_labels (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    repo_id              INTEGER NOT NULL REFERENCES forge_repos(id) ON DELETE CASCADE,
    platform_id          INTEGER,
    platform_external_id TEXT NOT NULL DEFAULT '',
    name                 TEXT NOT NULL,
    description          TEXT NOT NULL DEFAULT '',
    color                TEXT NOT NULL DEFAULT '',
    is_default           INTEGER NOT NULL DEFAULT 0,
    updated_at           DATETIME NOT NULL,
    catalog_present      INTEGER NOT NULL DEFAULT 0,
    catalog_seen_at      DATETIME,
    UNIQUE(repo_id, platform_id)
);

CREATE TABLE forge_issue_labels (
    issue_id INTEGER NOT NULL REFERENCES forge_issues(id) ON DELETE CASCADE,
    label_id INTEGER NOT NULL REFERENCES forge_labels(id) ON DELETE CASCADE,
    PRIMARY KEY (issue_id, label_id)
);

CREATE TABLE forge_merge_request_labels (
    merge_request_id INTEGER NOT NULL REFERENCES forge_merge_requests(id) ON DELETE CASCADE,
    label_id         INTEGER NOT NULL REFERENCES forge_labels(id) ON DELETE CASCADE,
    PRIMARY KEY (merge_request_id, label_id)
);

INSERT INTO forge_labels (
    id, repo_id, platform_id, platform_external_id, name, description, color,
    is_default, updated_at, catalog_present, catalog_seen_at
)
SELECT id, repo_id, platform_id, platform_external_id, name, description, color,
       is_default, updated_at, catalog_present, catalog_seen_at
FROM forge_labels_old;

INSERT INTO forge_issue_labels (issue_id, label_id)
SELECT issue_id, label_id FROM forge_issue_labels_old;

INSERT INTO forge_merge_request_labels (merge_request_id, label_id)
SELECT merge_request_id, label_id FROM forge_merge_request_labels_old;

-- Keep the ID counter, so the ID of a deleted label is not used again.
DELETE FROM sqlite_sequence WHERE name = 'forge_labels';
INSERT INTO sqlite_sequence (name, seq)
SELECT 'forge_labels', seq FROM sqlite_sequence WHERE name = 'forge_labels_old';

DROP TABLE forge_issue_labels_old;
DROP TABLE forge_merge_request_labels_old;
DROP TABLE forge_labels_old;

CREATE UNIQUE INDEX idx_labels_repo_name_without_provider_id
    ON forge_labels(repo_id, name)
    WHERE platform_id IS NULL AND platform_external_id = '';
CREATE UNIQUE INDEX idx_labels_repo_platform_external_id
    ON forge_labels(repo_id, platform_external_id)
    WHERE platform_external_id <> '';
CREATE INDEX idx_labels_repo_platform_id
    ON forge_labels(repo_id, platform_id)
    WHERE platform_id IS NOT NULL;
CREATE INDEX idx_labels_repo_name
    ON forge_labels(repo_id, name);
CREATE INDEX idx_labels_repo_catalog_name
    ON forge_labels(repo_id, catalog_present, name);
CREATE INDEX idx_issue_labels_label_id
    ON forge_issue_labels(label_id);
CREATE INDEX idx_merge_request_labels_label_id
    ON forge_merge_request_labels(label_id);
