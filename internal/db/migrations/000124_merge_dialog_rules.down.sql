DROP TABLE IF EXISTS forge_branch_merge_rules;
ALTER TABLE forge_merge_requests DROP COLUMN squash_on_merge;
ALTER TABLE forge_repos DROP COLUMN fast_forward_merge;
