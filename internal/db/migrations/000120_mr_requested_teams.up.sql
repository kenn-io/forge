ALTER TABLE forge_merge_requests ADD COLUMN requested_teams_json TEXT NOT NULL DEFAULT '';
DELETE FROM forge_http_etags WHERE platform = 'github' AND resource_type LIKE 'list%:pulls?%';
