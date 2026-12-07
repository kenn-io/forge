DROP TABLE IF EXISTS forge_deferred_merges;
ALTER TABLE forge_merge_requests DROP COLUMN auto_merge_enabled_by;
