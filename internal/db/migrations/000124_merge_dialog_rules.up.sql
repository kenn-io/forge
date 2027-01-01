ALTER TABLE forge_repos ADD COLUMN fast_forward_merge INTEGER NOT NULL DEFAULT 0;
ALTER TABLE forge_merge_requests ADD COLUMN squash_on_merge INTEGER NOT NULL DEFAULT 0;

CREATE TABLE forge_branch_merge_rules (
    repo_id             INTEGER NOT NULL REFERENCES forge_repos(id) ON DELETE CASCADE,
    branch              TEXT NOT NULL,
    forbid_merge_commit INTEGER NOT NULL DEFAULT 0,
    forbid_squash_merge INTEGER NOT NULL DEFAULT 0,
    forbid_rebase_merge INTEGER NOT NULL DEFAULT 0,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (repo_id, branch)
);
