CREATE INDEX idx_mr_comment_provider_lookup
    ON forge_mr_events (merge_request_id, platform_id)
    WHERE event_type = 'issue_comment' AND platform_id IS NOT NULL;
