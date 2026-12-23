DELETE FROM forge_deferred_merges WHERE failure_message IS NOT NULL;
ALTER TABLE forge_deferred_merges DROP COLUMN failure_message;
