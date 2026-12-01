CREATE INDEX idx_forge_notification_items_summary ON forge_notification_items(repo_id, platform, platform_host, repo_owner, repo_name, reason, unread, done_at);
