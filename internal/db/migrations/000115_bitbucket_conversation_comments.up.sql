-- Bitbucket Cloud conversation comments were stored as 'comment'. Sync now
-- writes 'issue_comment' like every other provider, but closed items are not
-- fetched again, so their stored rows would keep the old name.
UPDATE forge_mr_events SET event_type = 'issue_comment'
WHERE event_type = 'comment'
  AND repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket');

UPDATE forge_issue_events SET event_type = 'issue_comment'
WHERE event_type = 'comment'
  AND repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket');

-- Detail sync counted only 'issue_comment' rows, so it stored zero for these items.
UPDATE forge_merge_requests AS p
SET comment_count = (SELECT COUNT(*) FROM forge_mr_events e
    WHERE e.merge_request_id = p.id AND e.event_type = 'issue_comment')
WHERE p.repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket')
  AND EXISTS (SELECT 1 FROM forge_mr_events e
    WHERE e.merge_request_id = p.id AND e.event_type = 'issue_comment');

UPDATE forge_issues AS i
SET comment_count = (SELECT COUNT(*) FROM forge_issue_events e
    WHERE e.issue_id = i.id AND e.event_type = 'issue_comment')
WHERE i.repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket')
  AND EXISTS (SELECT 1 FROM forge_issue_events e
    WHERE e.issue_id = i.id AND e.event_type = 'issue_comment');

-- Worklists report the growth of that count as new comments. Recount what
-- existed when each item was written, or every old comment would look new.
UPDATE forge_worklist_items AS wi
SET snap_comment_count = (SELECT COUNT(*) FROM forge_mr_events e
    JOIN forge_merge_requests p ON p.id = e.merge_request_id
    WHERE p.repo_id = wi.repo_id AND p.number = wi.item_number
      AND e.event_type = 'issue_comment' AND e.created_at <= wi.written_at)
WHERE wi.item_type = 'pr'
  AND wi.repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket')
  AND EXISTS (SELECT 1 FROM forge_mr_events e
    JOIN forge_merge_requests p ON p.id = e.merge_request_id
    WHERE p.repo_id = wi.repo_id AND p.number = wi.item_number
      AND e.event_type = 'issue_comment');

UPDATE forge_worklist_items AS wi
SET snap_comment_count = (SELECT COUNT(*) FROM forge_issue_events e
    JOIN forge_issues i ON i.id = e.issue_id
    WHERE i.repo_id = wi.repo_id AND i.number = wi.item_number
      AND e.event_type = 'issue_comment' AND e.created_at <= wi.written_at)
WHERE wi.item_type = 'issue'
  AND wi.repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket')
  AND EXISTS (SELECT 1 FROM forge_issue_events e
    JOIN forge_issues i ON i.id = e.issue_id
    WHERE i.repo_id = wi.repo_id AND i.number = wi.item_number
      AND e.event_type = 'issue_comment');
