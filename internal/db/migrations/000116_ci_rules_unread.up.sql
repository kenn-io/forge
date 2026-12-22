-- A missing ci_observed_at on an open GitHub pull request with CI meant that no
-- read had applied its base branch's rules yet. That state gets its own column,
-- so ci_observed_at can record every read.
ALTER TABLE forge_merge_requests ADD COLUMN ci_rules_unread INTEGER NOT NULL DEFAULT 0;

UPDATE forge_merge_requests SET ci_rules_unread = 1
WHERE state = 'open' AND ci_status <> '' AND ci_observed_at IS NULL
  AND repo_id IN (SELECT id FROM forge_repos WHERE platform = 'github');
