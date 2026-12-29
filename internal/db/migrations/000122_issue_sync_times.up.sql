ALTER TABLE forge_repos ADD COLUMN issues_synced_through DATETIME;
ALTER TABLE forge_repos ADD COLUMN issues_full_read_at DATETIME;
DELETE FROM forge_http_etags WHERE platform = 'github' AND resource_type LIKE 'list%:issues?%';
