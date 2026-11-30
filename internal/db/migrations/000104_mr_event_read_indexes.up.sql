CREATE INDEX idx_mr_comment_provider_lookup
    ON forge_mr_events (merge_request_id, platform_id)
    WHERE event_type = 'issue_comment' AND platform_id IS NOT NULL;

CREATE INDEX idx_mr_events_type_created
    ON forge_mr_events (merge_request_id, event_type, created_at DESC);

CREATE INDEX idx_mr_comment_hidden
    ON forge_mr_events (merge_request_id, platform_id)
    WHERE event_type = 'issue_comment' AND platform_id IS NOT NULL
      AND json_valid(metadata_json) AND json_extract(metadata_json, '$.provider_hidden') = 1;
