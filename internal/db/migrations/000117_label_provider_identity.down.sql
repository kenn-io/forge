-- One-way for labels that share a name: the old table holds one label per name,
-- so each group keeps one row, preferably the one in the catalog, and the items
-- of the others move to it. Their provider IDs are lost until the next sync.
ALTER TABLE forge_labels RENAME TO forge_labels_old;
ALTER TABLE forge_issue_labels RENAME TO forge_issue_labels_old;
ALTER TABLE forge_merge_request_labels RENAME TO forge_merge_request_labels_old;

CREATE TABLE forge_labels (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    repo_id              INTEGER NOT NULL REFERENCES forge_repos(id) ON DELETE CASCADE,
    platform_id          INTEGER,
    name                 TEXT NOT NULL,
    description          TEXT NOT NULL DEFAULT '',
    color                TEXT NOT NULL DEFAULT '',
    is_default           INTEGER NOT NULL DEFAULT 0,
    updated_at           DATETIME NOT NULL,
    platform_external_id TEXT NOT NULL DEFAULT '',
    catalog_present      INTEGER NOT NULL DEFAULT 0,
    catalog_seen_at      DATETIME,
    UNIQUE(repo_id, name),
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

CREATE TABLE forge_label_keepers AS
SELECT id, first_value(id) OVER (
    PARTITION BY repo_id, name
    ORDER BY catalog_present DESC, catalog_seen_at DESC, id
) AS keeper_id
FROM forge_labels_old;

INSERT INTO forge_labels (
    id, repo_id, platform_id, name, description, color, is_default, updated_at,
    platform_external_id, catalog_present, catalog_seen_at
)
SELECT id, repo_id, platform_id, name, description, color, is_default, updated_at,
       platform_external_id, catalog_present, catalog_seen_at
FROM forge_labels_old
WHERE id IN (SELECT keeper_id FROM forge_label_keepers);

INSERT OR IGNORE INTO forge_issue_labels (issue_id, label_id)
SELECT il.issue_id, k.keeper_id
FROM forge_issue_labels_old il
JOIN forge_label_keepers k ON k.id = il.label_id;

INSERT OR IGNORE INTO forge_merge_request_labels (merge_request_id, label_id)
SELECT ml.merge_request_id, k.keeper_id
FROM forge_merge_request_labels_old ml
JOIN forge_label_keepers k ON k.id = ml.label_id;

DELETE FROM sqlite_sequence WHERE name = 'forge_labels';
INSERT INTO sqlite_sequence (name, seq)
SELECT 'forge_labels', seq FROM sqlite_sequence WHERE name = 'forge_labels_old';

DROP TABLE forge_label_keepers;
DROP TABLE forge_issue_labels_old;
DROP TABLE forge_merge_request_labels_old;
DROP TABLE forge_labels_old;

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
