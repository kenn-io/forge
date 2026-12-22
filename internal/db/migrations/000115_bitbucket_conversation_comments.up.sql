-- Bitbucket Cloud conversation comments were stored as 'comment'. Sync now
-- writes 'issue_comment' like every other provider, but closed items are not
-- fetched again, so their stored rows would keep the old name.

-- Drop a 'comment' row when the item holds the same provider comment under
-- another comment type. An inline reply sent from Forge was stored both as 'comment' and
-- as 'review_comment', and renaming it would list it as a conversation comment.
-- This also keeps the rename clear of the unique (item, type, provider ID) index.
DELETE FROM forge_mr_events AS copy
WHERE copy.event_type = 'comment' AND copy.platform_external_id <> ''
  AND copy.repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket')
  AND EXISTS (SELECT 1 FROM forge_mr_events e
    WHERE e.merge_request_id = copy.merge_request_id
      AND e.platform_external_id = copy.platform_external_id
      AND e.event_type IN ('issue_comment', 'review_comment'));

DELETE FROM forge_issue_events AS copy
WHERE copy.event_type = 'comment' AND copy.platform_external_id <> ''
  AND copy.repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket')
  AND EXISTS (SELECT 1 FROM forge_issue_events e
    WHERE e.issue_id = copy.issue_id
      AND e.platform_external_id = copy.platform_external_id
      AND e.event_type = 'issue_comment');

-- An inline reply sent from Forge and not synced since has no second copy. Its
-- stored review thread identifies it, so give it the form sync writes.
UPDATE OR IGNORE forge_mr_events AS reply
SET event_type = 'review_comment', platform_id = NULL,
    dedupe_key = 'review_comment:' || reply.platform_external_id
WHERE reply.event_type = 'comment' AND reply.platform_external_id <> ''
  AND reply.repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket')
  AND EXISTS (SELECT 1 FROM forge_mr_review_threads t
    WHERE t.merge_request_id = reply.merge_request_id
      AND t.provider_thread_id = reply.thread_id);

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
-- snap_last_activity_at is provider time, like the comment times; written_at is
-- Forge's own clock and only stands in when the provider time is missing.
UPDATE forge_worklist_items AS wi
SET snap_comment_count = (SELECT COUNT(*) FROM forge_mr_events e
    JOIN forge_merge_requests p ON p.id = e.merge_request_id
    WHERE p.repo_id = wi.repo_id AND p.number = wi.item_number
      AND e.event_type = 'issue_comment' AND e.created_at <= COALESCE(wi.snap_last_activity_at, wi.written_at))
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
      AND e.event_type = 'issue_comment' AND e.created_at <= COALESCE(wi.snap_last_activity_at, wi.written_at))
WHERE wi.item_type = 'issue'
  AND wi.repo_id IN (SELECT id FROM forge_repos WHERE platform = 'bitbucket')
  AND EXISTS (SELECT 1 FROM forge_issue_events e
    JOIN forge_issues i ON i.id = e.issue_id
    WHERE i.repo_id = wi.repo_id AND i.number = wi.item_number
      AND e.event_type = 'issue_comment');
