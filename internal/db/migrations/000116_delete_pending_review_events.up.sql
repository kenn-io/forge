-- Gitea and Forgejo list review requests and unsent drafts with submitted
-- reviews, and earlier versions stored all of them as reviews. Sync only adds
-- reviews, so it never removes these rows.
DELETE FROM forge_mr_events
WHERE event_type = 'review'
  AND summary IN ('REQUEST_REVIEW', 'PENDING')
  AND merge_request_id IN (
      SELECT mr.id
      FROM forge_merge_requests mr
      JOIN forge_repos r ON r.id = mr.repo_id
      WHERE r.platform IN ('gitea', 'forgejo')
  );
