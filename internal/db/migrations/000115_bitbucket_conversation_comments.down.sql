-- Restores the old event name. Deleting duplicate copies is one-way; the kept
-- row holds the same comment. The recounted totals stay: the earlier zeros
-- were wrong, and the next detail sync derives the count again.
UPDATE forge_mr_events SET event_type = 'comment'
WHERE event_type = 'issue_comment'
  AND repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket');

UPDATE forge_issue_events SET event_type = 'comment'
WHERE event_type = 'issue_comment'
  AND repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket');
