-- Earlier versions read the state from a missing observation time.
UPDATE forge_merge_requests SET ci_observed_at = NULL WHERE ci_rules_unread = 1;
ALTER TABLE forge_merge_requests DROP COLUMN ci_rules_unread;
