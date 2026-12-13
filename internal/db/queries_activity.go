package db

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// activityPullAttributeClause keeps rows whose pull request matches every selected PR filter.
// Issue, repository, and other non-PR rows always pass. A pull request that has not synced
// cannot be shown to match, so only a selection made purely of exclusions keeps it.
func activityPullAttributeClause(
	attributes []string, hideDrafts, hideMergeQueued, onlyMergeQueued bool, held, workspaces []RepoItemNumber, args *[]any,
) string {
	selected := slices.Clone(attributes)
	// A required choice wins over the saved hide choice in the same section.
	if hideDrafts && !slices.Contains(selected, "draft") {
		selected = append(selected, "not_draft")
	}
	if onlyMergeQueued {
		selected = append(selected, "merge_queued")
	} else if hideMergeQueued {
		selected = append(selected, "not_merge_queued")
	}
	cond := filterSectionsCondition(pullAttributeSections(selected, held, workspaces, args)...)
	if cond == "" {
		return ""
	}
	matched := "(repo_id, item_number) IN (SELECT p.repo_id, p.number FROM forge_merge_requests p WHERE " + cond + ")"
	onlyExclusions := !slices.ContainsFunc(selected, func(attribute string) bool {
		return !slices.Contains([]string{"not_draft", "not_approved", "no_merge_conflicts", "not_merge_queued", "no_workspace", "not_fork"}, attribute)
	})
	if onlyExclusions {
		matched += " OR (repo_id, item_number) NOT IN (SELECT p.repo_id, p.number FROM forge_merge_requests p)"
	}
	return "(item_type != 'pr' OR " + matched + ")"
}

// prActivityAtExpr is a pull request's provider-event recency: opening, the
// newest ledger event the feed can render, reopen, merge, or close, whichever
// is latest. Parent summaries layer visible notification recency on top.
// Provider updated_at is not activity: GitHub bumps it for mergeability
// recomputation after base pushes, head-branch deletion after merge, and other
// invisible bookkeeping, which surfaced phantom recency in the feed. The
// correlated lookup walks (merge_request_id, created_at DESC) and stops at the
// first rendered event.
func prActivityAtExpr(pr string) string {
	return fmt.Sprintf(
		"MAX(%[1]s.created_at, COALESCE((SELECT e.created_at FROM forge_mr_events e "+
			"WHERE e.merge_request_id = %[1]s.id "+
			"AND e.event_type IN ('issue_comment', 'review', 'commit', 'force_push', 'reopened') "+
			"ORDER BY e.created_at DESC LIMIT 1), %[1]s.created_at), "+
			"COALESCE(%[1]s.merged_at, %[1]s.created_at), COALESCE(%[1]s.closed_at, %[1]s.created_at))",
		pr)
}

// issueActivityAtExpr is an issue's provider-event recency: opening, the newest
// rendered ledger event, reopen, or close, whichever is latest. Parent
// summaries layer visible notification recency on top.
func issueActivityAtExpr(issue string) string {
	return fmt.Sprintf(
		"MAX(%[1]s.created_at, COALESCE((SELECT e.created_at FROM forge_issue_events e "+
			"WHERE e.issue_id = %[1]s.id AND e.event_type IN ('issue_comment', 'reopened') "+
			"ORDER BY e.created_at DESC LIMIT 1), %[1]s.created_at), "+
			"COALESCE(%[1]s.closed_at, %[1]s.created_at))",
		issue)
}

// activityWindowCondition seeks a raise-only superset; callers retain exact recency.
func activityWindowCondition(alias string, since time.Time, args *[]any) string {
	*args = append(*args, since.UTC())
	return alias + ".activity_signal_at >= ?"
}

func activitySubjectFrom(table, alias, index string, windowed bool) string {
	if windowed {
		return "forge_repos r CROSS JOIN " + table + " " + alias + " INDEXED BY " + index +
			" ON " + alias + ".repo_id = r.id AND r.lifecycle_state = 'active'"
	}
	return table + " " + alias + " JOIN forge_repos r ON " + alias + ".repo_id = r.id AND r.lifecycle_state = 'active'"
}

// activityNotificationAtExpr returns the newest visible notification for one
// parent. The canonical repo ID survives renames; legacy null IDs fall back to
// the current normalized route.
func activityNotificationAtExpr(parent, itemType string) string {
	return fmt.Sprintf(
		"COALESCE((SELECT MAX(n.source_updated_at) FROM forge_notification_items n "+
			"JOIN forge_repos nr ON nr.id = %[1]s.repo_id "+
			"WHERE n.item_type = '%[2]s' AND n.item_number = %[1]s.number "+
			"AND n.reason != 'author' AND (n.repo_id = nr.id OR (n.repo_id IS NULL "+
			"AND n.platform = nr.platform AND n.platform_host = nr.platform_host "+
			"AND n.repo_owner = nr.owner_key AND n.repo_name = nr.name_key))), %[1]s.created_at)",
		parent, itemType,
	)
}

func prActivitySubjectAtExpr(pr string, excludeNotificationRecency bool) string {
	if excludeNotificationRecency {
		return prActivityAtExpr(pr)
	}
	return fmt.Sprintf("MAX(%s, %s)", prActivityAtExpr(pr), activityNotificationAtExpr(pr, "pr"))
}

func issueActivitySubjectAtExpr(issue string, excludeNotificationRecency bool) string {
	if excludeNotificationRecency {
		return issueActivityAtExpr(issue)
	}
	return fmt.Sprintf("MAX(%s, %s)", issueActivityAtExpr(issue), activityNotificationAtExpr(issue, "issue"))
}

// prEventLedgerRevisionExpr and issueEventLedgerRevisionExpr identify every
// child row a thread-events request can render. The parent mutation revision
// advances for inserts, edits, and deletes, including older backfills that do
// not change activity_at. Migration-owned triggers advance the same revision
// for visible notification mutations, avoiding a correlated notification scan
// for every projected parent.
func prEventLedgerRevisionExpr(pr string) string {
	return fmt.Sprintf("printf('pre:%%d', %s.activity_event_revision)", pr)
}

func issueEventLedgerRevisionExpr(issue string) string {
	return fmt.Sprintf("printf('ise:%%d', %s.activity_event_revision)", issue)
}

// ListActivity returns a unified, reverse-chronological feed of
// activity across all repos. It merges new PRs, new issues, PR
// events, issue events, default-branch commits/force-pushes, and
// notification threads into a single stream with cursor-based keyset
// pagination.
func (d *DB) ListActivity(
	ctx context.Context, opts ListActivityOpts,
) ([]ActivityItem, error) {
	return listActivityWithQueryer(ctx, d.roStmts, opts)
}

// activityEventsFrom builds the filtered event union shared by feed and subject reads.
func activityEventsFrom(opts ListActivityOpts) (string, []any) {
	var whereClauses []string
	var args []any

	if opts.Repo != "" {
		if cond := activityRepoFilterCondition(opts.RepoFilters, &args); cond != "" {
			whereClauses = append(whereClauses, cond)
		} else {
			host, pathKey := repoFilterHostAndPathKey(opts.Repo)
			if pathKey != "" {
				if host != "" {
					whereClauses = append(whereClauses, "platform_host = ?")
					args = append(args, host)
				}
				whereClauses = append(whereClauses, "repo_path_key = ?")
				args = append(args, pathKey)
			}
		}
	}
	if opts.AllowedRepoIDs != nil {
		cond := repoIDCondition("repo_id", opts.AllowedRepoIDs, &args)
		whereClauses = append(whereClauses, cond)
	}

	if len(opts.Types) > 0 {
		placeholders := make([]string, len(opts.Types))
		for i, t := range opts.Types {
			placeholders[i] = "?"
			args = append(args, t)
		}
		whereClauses = append(whereClauses,
			"activity_type IN ("+strings.Join(placeholders, ",")+")")
	}

	if len(opts.ItemTypes) > 0 {
		itemTypeClauses := make([]string, 0, len(opts.ItemTypes))
		for _, itemType := range opts.ItemTypes {
			if itemType == "repo" {
				itemTypeClauses = append(itemTypeClauses, "item_type = ''")
				continue
			}
			itemTypeClauses = append(itemTypeClauses, "item_type = ?")
			args = append(args, itemType)
		}
		whereClauses = append(whereClauses,
			"("+strings.Join(itemTypeClauses, " OR ")+")")
	}

	searchQuery := ParseSearchQuery(opts.Search)
	searchText := SearchQuery{Include: searchQuery.Include, Exclude: searchQuery.Exclude}
	searchIdentityCondition := ""
	searchNamedColumn, searchEmptyColumn := "", ""
	searchPRColumn, searchBranchColumn := "", ""
	searchArgsPerTerm := 13
	if !searchText.Empty() {
		searchIdentityCondition = " OR LOWER(search_commit_author) LIKE ?"
		searchNamedColumn, searchEmptyColumn = ", '' AS search_commit_author", ", ''"
		searchPRColumn = ", CASE WHEN r.platform = 'github' AND e.event_type = 'commit' THEN " +
			activityPRCommitIdentitySQL() + " ELSE '' END"
		searchBranchColumn = ", CASE WHEN r.platform = 'github' THEN " + activityBranchCommitIdentitySQL("bc.repo_id", "bc.commit_sha", "CASE WHEN bc.author_name != '' THEN NULLIF(ce.author, '') END", "''") + " ELSE '' END"
		searchArgsPerTerm++
	}
	if cond, condArgs := searchText.sqlCondition(
		"(item_type IN ('pr', 'issue') AND LOWER('#' || item_number || ' ' || item_title) LIKE ?) OR "+
			"LOWER(item_title) LIKE ? OR LOWER(body_preview) LIKE ? OR LOWER(branch_name) LIKE ? OR "+
			"LOWER(commit_sha) LIKE ? OR LOWER(before_sha) LIKE ? OR LOWER(after_sha) LIKE ? OR "+
			"LOWER(author) LIKE ? OR LOWER(item_author) LIKE ? OR "+
			"LOWER(author_name) LIKE ? OR LOWER(author_email) LIKE ? OR "+
			"LOWER(committer_name) LIKE ? OR LOWER(committer_email) LIKE ?"+searchIdentityCondition,
		searchArgsPerTerm, lowerLikePattern,
	); cond != "" {
		whereClauses = append(whereClauses, cond)
		args = append(args, condArgs...)
	}
	if teamCond, teamArgs := searchQuery.teamAuthorCondition("unified.platform", "unified.platform_host", "unified.item_author"); teamCond != "" {
		whereClauses = append(whereClauses, teamCond)
		args = append(args, teamArgs...)
	}

	if opts.Author != "" {
		whereClauses = append(whereClauses, "LOWER(item_author) = LOWER(?)")
		args = append(args, opts.Author)
	}
	if opts.OnlyClosedMerged {
		whereClauses = append(whereClauses,
			"((source = 'ntf' AND subject_state IN ('closed', 'merged')) OR "+
				"(source != 'ntf' AND item_state IN ('closed', 'merged')))")
	} else if opts.HideClosedMerged {
		whereClauses = append(whereClauses,
			"((source = 'ntf' AND (subject_state = '' OR subject_state NOT IN ('closed', 'merged'))) OR "+
				"(source != 'ntf' AND item_state NOT IN ('closed', 'merged')))")
	}
	if opts.OnlyBots {
		whereClauses = append(whereClauses, "NOT "+activityNotBotCondition("author"))
	} else if opts.HideBots {
		whereClauses = append(whereClauses, activityNotBotCondition("author"))
	}
	if cond := activityPullAttributeClause(
		opts.PullAttributes, opts.HideDrafts, opts.HideMergeQueued, opts.OnlyMergeQueued, opts.DeferredMergeItems, opts.WorkspaceItems, &args,
	); cond != "" {
		whereClauses = append(whereClauses, cond)
	}
	whereClauses = append(whereClauses, opts.clauses(&args)...)
	if opts.HideDefaultBranch {
		whereClauses = append(whereClauses,
			"activity_type NOT IN ('default_branch_commit', 'default_branch_force_push')")
	}
	if opts.ParentRepoID != 0 {
		whereClauses = append(whereClauses, "repo_id = ?")
		args = append(args, opts.ParentRepoID)
	}
	if opts.ParentItemType != "" {
		whereClauses = append(whereClauses, "item_type = ?")
		args = append(args, opts.ParentItemType)
	}
	if opts.ParentItemNumber != 0 {
		whereClauses = append(whereClauses, "item_number = ?")
		args = append(args, opts.ParentItemNumber)
	}
	if opts.DirectProjectionOnly {
		directConditions := []string{"parent_id IS NULL"}
		// Events whose parent the bot filter hides from the projection stay visible on their own.
		if opts.OnlyBots {
			directConditions = append(directConditions, activityNotBotCondition("item_author"))
		} else if opts.HideBots {
			directConditions = append(directConditions,
				"NOT "+activityNotBotCondition("item_author"))
		}
		whereClauses = append(whereClauses,
			"("+strings.Join(directConditions, " OR ")+")")
	}
	if opts.Unassigned {
		whereClauses = append(whereClauses, activityUnassignedCondition())
	}
	if opts.Assigned {
		whereClauses = append(whereClauses, notCondition(activityUnassignedCondition()))
	}
	if opts.ViewerLogins != nil {
		involvement := activityInvolvementCondition(opts.ViewerLogins, &args)
		if opts.ViewerUninvolved {
			involvement = notCondition(involvement)
		}
		whereClauses = append(whereClauses, involvement)
	}

	// Time window filter.
	if opts.Since != nil {
		whereClauses = append(whereClauses, "created_at >= ?")
		args = append(args, opts.Since.UTC())
	}
	if opts.createdBefore != nil {
		whereClauses = append(whereClauses, "created_at < ?")
		args = append(args, *opts.createdBefore)
	}

	if opts.BeforeTime != nil {
		whereClauses = append(whereClauses,
			"(created_at < ? OR (created_at = ? AND "+
				"(source < ? OR (source = ? AND source_id < ?))))")
		args = append(args,
			*opts.BeforeTime, *opts.BeforeTime,
			opts.BeforeSource, opts.BeforeSource,
			opts.BeforeSourceID)
	}

	if opts.AfterTime != nil {
		whereClauses = append(whereClauses,
			"(created_at > ? OR (created_at = ? AND "+
				"(source > ? OR (source = ? AND source_id > ?))))")
		args = append(args,
			*opts.AfterTime, *opts.AfterTime,
			opts.AfterSource, opts.AfterSource,
			opts.AfterSourceID)
	}
	if opts.AtOrBeforeTime != nil {
		whereClauses = append(whereClauses,
			"(created_at < ? OR (created_at = ? AND "+
				"(source < ? OR (source = ? AND source_id <= ?))))")
		args = append(args,
			*opts.AtOrBeforeTime, *opts.AtOrBeforeTime,
			opts.AtOrBeforeSource, opts.AtOrBeforeSource,
			opts.AtOrBeforeSourceID)
	}

	where := ""
	if len(whereClauses) > 0 {
		where = "WHERE " + strings.Join(whereClauses, " AND ")
	}

	// Notifications join the union as their own source, filtered to
	// PR/issue-anchored, non-author rows. Excluding the whole branch here
	// (only when no config is loaded) rather than after the query keeps the
	// LIMIT window from being spent on rows the caller will not serve.
	// Title, URL, author, and state come from the linked PR or issue when it
	// is synced: the persisted notification keeps the route and title from
	// sync time, which go stale after a repository rename or title edit.
	notificationUnion := ""
	var notificationArgs []any
	if !opts.ExcludeNotifications {
		notificationScope := ""
		if opts.NotificationRepoFilters != nil {
			notificationScope = activityNotificationRepoFilterCondition(
				opts.NotificationRepoFilters, &notificationArgs,
			)
		}
		if notificationScope != "" {
			notificationScope = " AND " + notificationScope
		}
		notificationUnion = `
			UNION ALL
			SELECT 'notification', 'ntf', n.id, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       n.item_type, COALESCE(n.item_number, 0),
			       COALESCE(NULLIF(mr.title, ''), NULLIF(iss.title, ''), n.subject_title),
			       COALESCE(NULLIF(mr.url, ''), NULLIF(iss.url, ''), n.web_url),
			       CASE WHEN n.unread = 1 THEN 'unread' ELSE 'read' END,
			       COALESCE(NULLIF(mr.author, ''), NULLIF(iss.author, ''), n.item_author),
			       COALESCE(NULLIF(mr.author, ''), NULLIF(iss.author, ''), n.item_author),
			       n.source_updated_at,
			       COALESCE(mr.id, iss.id),
			       substr(n.reason, 1, 200),
			       '', '', '', '',
			       '', '',
			       '', '',
			       NULL, NULL,
			       COALESCE(NULLIF(mr.url, ''), NULLIF(iss.url, ''), n.web_url),
			       COALESCE(mr.state, iss.state, '')` + searchEmptyColumn + `
			FROM forge_notification_items n
			JOIN forge_repos r
			       ON r.lifecycle_state = 'active'
			      AND (
			          n.repo_id = r.id
			          OR (n.repo_id IS NULL
			              AND r.platform = n.platform
			              AND r.platform_host = n.platform_host
			              AND r.owner_key = n.repo_owner
			              AND r.name_key = n.repo_name)
			      )
			LEFT JOIN forge_merge_requests mr
			       ON n.item_type = 'pr' AND mr.repo_id = r.id AND mr.number = n.item_number
			LEFT JOIN forge_issues iss
			       ON n.item_type = 'issue' AND iss.repo_id = r.id AND iss.number = n.item_number
			WHERE n.item_type IN ('pr', 'issue') AND n.item_number IS NOT NULL
			      AND n.reason != 'author'
			      AND NOT EXISTS (
			          SELECT 1 FROM forge_archive_items ai
			          WHERE ai.repo_id = r.id
			            AND ai.item_type = CASE n.item_type
			                WHEN 'pr' THEN 'merge_request' ELSE 'issue' END
			            AND ai.item_number = n.item_number
			            AND ai.lifecycle_state = 'removed_upstream'
			      )` + notificationScope
	}

	// Seek events before parents for windowed feeds; let SQLite order unwindowed and thread reads.
	parentJoin := "CROSS JOIN"
	if opts.Since == nil || opts.ParentItemNumber != 0 {
		parentJoin = "JOIN"
	}
	fromSQL := fmt.Sprintf(`
		FROM (
			SELECT 'new_pr' AS activity_type,
			       'pr' AS source, p.id AS source_id,
			       r.id AS repo_id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.repo_path,
			       r.owner AS repo_owner, r.name AS repo_name, r.repo_path_key,
			       'pr' AS item_type, p.number AS item_number,
			       p.title AS item_title,
			       p.url AS item_url, p.state AS item_state,
			       p.author, p.author AS item_author, p.created_at,
			       p.id AS parent_id,
			       '' AS body_preview,
			       '' AS branch_name, '' AS commit_sha, '' AS before_sha, '' AS after_sha,
			       '' AS author_name, '' AS author_email,
			       '' AS committer_name, '' AS committer_email,
			       NULL AS authored_at, NULL AS committed_at,
			       '' AS activity_url,
			       '' AS subject_state%[4]s
			FROM forge_merge_requests p
			JOIN forge_repos r ON p.repo_id = r.id AND r.lifecycle_state = 'active'
			WHERE NOT EXISTS (
			    SELECT 1 FROM forge_archive_items ai
			    WHERE ai.repo_id = p.repo_id
			      AND ai.item_type = 'merge_request'
			      AND ai.item_number = p.number
			      AND ai.lifecycle_state = 'removed_upstream'
			)
			UNION ALL
			SELECT 'new_issue', 'issue', i.id, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       'issue', i.number, i.title,
			       i.url, i.state,
			       i.author, i.author, i.created_at,
			       i.id,
			       '',
			       '', '', '', '',
			       '', '',
			       '', '',
			       NULL, NULL,
			       '',
			       ''%[5]s
			FROM forge_issues i
			JOIN forge_repos r ON i.repo_id = r.id AND r.lifecycle_state = 'active'
			WHERE NOT EXISTS (
			    SELECT 1 FROM forge_archive_items ai
			    WHERE ai.repo_id = i.repo_id
			      AND ai.item_type = 'issue'
			      AND ai.item_number = i.number
			      AND ai.lifecycle_state = 'removed_upstream'
			)
			UNION ALL
			SELECT CASE e.event_type
			           WHEN 'issue_comment' THEN 'comment'
			           ELSE e.event_type
			       END,
			       'pre', e.id,
			       r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       'pr', p.number, p.title,
			       p.url, p.state,
			       e.author, p.author, e.created_at,
			       p.id,
			       substr(COALESCE(e.body, ''), 1, 200),
			       '', '', '', '',
			       '', '',
			       '', '',
			       NULL, NULL,
			       '',
			       ''%[6]s
			FROM forge_mr_events e
			JOIN forge_repos r ON e.repo_id = r.id AND r.lifecycle_state = 'active'
			%[8]s forge_merge_requests p ON e.merge_request_id = p.id AND p.repo_id = e.repo_id
			WHERE e.event_type IN (
				'issue_comment', 'review', 'commit', 'force_push')
			  AND NOT EXISTS (
			      SELECT 1 FROM forge_archive_items ai
			      WHERE ai.repo_id = p.repo_id
			        AND ai.item_type = 'merge_request'
			        AND ai.item_number = p.number
			        AND ai.lifecycle_state = 'removed_upstream'
			  )
			UNION ALL
			SELECT 'comment', 'ise', e.id, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       'issue', i.number, i.title,
			       i.url, i.state,
			       e.author, i.author, e.created_at,
			       i.id,
			       substr(COALESCE(e.body, ''), 1, 200),
			       '', '', '', '',
			       '', '',
			       '', '',
			       NULL, NULL,
			       '',
			       ''%[5]s
			FROM forge_issue_events e
			JOIN forge_repos r ON e.repo_id = r.id AND r.lifecycle_state = 'active'
			%[8]s forge_issues i ON e.issue_id = i.id AND i.repo_id = e.repo_id
			WHERE e.event_type = 'issue_comment'
			  AND NOT EXISTS (
			      SELECT 1 FROM forge_archive_items ai
			      WHERE ai.repo_id = i.repo_id
			        AND ai.item_type = 'issue'
			        AND ai.item_number = i.number
			        AND ai.lifecycle_state = 'removed_upstream'
			  )
			UNION ALL
			SELECT 'default_branch_commit', 'bc', bc.id, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       '', 0, '',
			       '', '',
			       substr(bc.author_name, 1, %[1]d), '', bc.committed_at,
			       NULL,
			       substr(bc.subject, 1, 200),
			       bc.branch_name, bc.commit_sha, '', '',
			       substr(bc.author_name, 1, %[1]d),
			       substr(bc.author_email, 1, %[1]d),
			       substr(bc.committer_name, 1, %[1]d),
			       substr(bc.committer_email, 1, %[1]d),
			       bc.authored_at, bc.committed_at,
			       '',
			       ''%[7]s
			FROM forge_branch_commits bc
			JOIN forge_repos r ON bc.repo_id = r.id AND r.lifecycle_state = 'active'
			UNION ALL
			SELECT 'default_branch_force_push', 'bfp', bfp.id, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       '', 0, '',
			       '', '',
			       '', '', bfp.detected_at,
			       NULL,
			       bfp.before_sha || ' -> ' || bfp.after_sha,
			       bfp.branch_name, '', bfp.before_sha, bfp.after_sha,
			       '', '',
			       '', '',
			       NULL, NULL,
			       '',
			       ''%[5]s
			FROM forge_branch_force_pushes bfp
			JOIN forge_repos r ON bfp.repo_id = r.id AND r.lifecycle_state = 'active'
			%[3]s
		) unified
		%[2]s`,
		branchCommitIdentityMaxBytes, where, notificationUnion,
		searchNamedColumn, searchEmptyColumn, searchPRColumn, searchBranchColumn, parentJoin)

	queryArgs := make([]any, 0, len(notificationArgs)+len(args))
	queryArgs = append(queryArgs, notificationArgs...)
	queryArgs = append(queryArgs, args...)
	return fromSQL, queryArgs
}

func activityEventsQuery(opts ListActivityOpts) (string, []any) {
	from, args := activityEventsFrom(opts)
	return from + " ORDER BY created_at DESC, source DESC, source_id DESC LIMIT ?", append(args, activityLimit(opts.Limit))
}

// activityEventCursorWithQueryer returns the cursor of the newest event the
// feed would list for opts, or "" when there is none. It selects only the sort
// key, so SQLite skips the event bodies and display columns a full row needs.
func activityEventCursorWithQueryer(
	ctx context.Context, queryer queryer, opts ListActivityOpts,
) (string, error) {
	opts.Limit = 1
	cursors, err := readNewestActivity(ctx, queryer, opts, queryActivityEventCursorWithQueryer)
	if err != nil || len(cursors) == 0 {
		return "", err
	}
	return cursors[0], nil
}

func queryActivityEventCursorWithQueryer(
	ctx context.Context, queryer queryer, opts ListActivityOpts,
) ([]string, error) {
	fromSQL, args := activityEventsQuery(opts)
	rows, err := queryer.QueryContext(ctx, "SELECT created_at, source, source_id "+fromSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("activity event cursor: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("activity event cursor rows: %w", err)
		}
		return nil, nil
	}
	var createdAtStr, source string
	var sourceID int64
	if err := rows.Scan(&createdAtStr, &source, &sourceID); err != nil {
		return nil, fmt.Errorf("scan activity event cursor: %w", err)
	}
	createdAt, err := parseDBTime(createdAtStr)
	if err != nil {
		return nil, fmt.Errorf("parse activity event cursor created_at %q: %w", createdAtStr, err)
	}
	return []string{EncodeCursor(createdAt, source, sourceID)}, nil
}

func listActivityWithQueryer(
	ctx context.Context, queryer queryer, opts ListActivityOpts,
) ([]ActivityItem, error) {
	return readNewestActivity(ctx, queryer, opts, queryActivityWithQueryer)
}

func activityLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	return limit
}

func readNewestActivity[T any](ctx context.Context, q queryer, opts ListActivityOpts, read func(context.Context, queryer, ListActivityOpts) ([]T, error)) ([]T, error) {
	hi := time.Now().UTC()
	if opts.BeforeTime != nil {
		hi = *opts.BeforeTime
	}
	if opts.AtOrBeforeTime != nil && (opts.BeforeTime == nil || opts.AtOrBeforeTime.Before(hi)) {
		hi = *opts.AtOrBeforeTime
	}
	cut := hi.Add(-24 * time.Hour)
	if opts.ParentItemNumber != 0 || (opts.Since != nil && !opts.Since.Before(cut)) || (opts.AfterTime != nil && !opts.AfterTime.Before(cut)) {
		return read(ctx, q, opts)
	}
	recent := opts
	recent.Since = &cut
	items, err := read(ctx, q, recent)
	if err != nil || len(items) >= activityLimit(opts.Limit) {
		return items, err
	}
	opts.createdBefore = &cut
	opts.Limit = activityLimit(opts.Limit) - len(items)
	older, err := read(ctx, q, opts)
	if err != nil {
		return nil, err
	}
	return append(items, older...), nil
}

func queryActivityWithQueryer(
	ctx context.Context, queryer queryer, opts ListActivityOpts,
) ([]ActivityItem, error) {
	fromSQL, queryArgs := activityEventsQuery(opts)
	// Materialize the page before deriving parent recency and display identity
	// so those lookups run once per returned row rather than per candidate row.
	query := fmt.Sprintf(`
		WITH page AS MATERIALIZED (
		SELECT activity_type, source, source_id, repo_id, platform, platform_host,
		       platform_repo_id, bitbucket_repository_uuid, repo_path, repo_owner, repo_name,
		       item_type, item_number, item_title,
		       item_url, item_state, author, item_author,
		       created_at, parent_id, body_preview,
		       branch_name, commit_sha, before_sha, after_sha,
		       author_name, author_email, committer_name, committer_email,
		       authored_at, committed_at, activity_url,
		       subject_state
		%[1]s
		)
		SELECT activity_type, source, source_id, repo_id, platform, platform_host,
		       platform_repo_id, bitbucket_repository_uuid, repo_path, repo_owner, repo_name,
		       (SELECT r.is_private FROM forge_repos r WHERE r.id = page.repo_id),
		       item_type, item_number, item_title,
		       item_url, item_state, author, item_author,
		       created_at,
		       CASE item_type
		           WHEN 'pr' THEN (SELECT %[2]s FROM forge_merge_requests p WHERE p.id = page.parent_id)
		           WHEN 'issue' THEN (SELECT %[3]s FROM forge_issues i WHERE i.id = page.parent_id)
		       END AS item_last_activity_at,
		       body_preview,
		       branch_name, commit_sha, before_sha, after_sha,
		       author_name, author_email, committer_name, committer_email,
		       authored_at, committed_at, activity_url,
		       subject_state, CASE
		           WHEN page.source = 'pre' AND page.platform = 'github' AND page.activity_type = 'commit' THEN COALESCE((
		               SELECT %[4]s
		               FROM forge_mr_events e WHERE e.id = page.source_id
		           ), '')
		           WHEN page.source = 'bc' AND page.platform = 'github' THEN %[5]s ELSE '' END AS commit_author
		FROM page
		ORDER BY created_at DESC, source DESC, source_id DESC`,
		fromSQL, prActivityAtExpr("p"), issueActivityAtExpr("i"),
		activityPRCommitIdentitySQL(),
		activityBranchCommitIdentitySQL("page.repo_id", "page.commit_sha", "CASE WHEN page.author_name != '' THEN NULLIF(ce.author, '') END", "''"))

	rows, err := queryer.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("list activity: %w", err)
	}
	defer rows.Close()

	var items []ActivityItem
	for rows.Next() {
		var it ActivityItem
		var createdAtStr string
		var itemLastActivityAtStr sql.NullString
		var authoredAtStr sql.NullString
		var committedAtStr sql.NullString
		keyID, keyUUID := repositoryKeyColumns(&it.RepoKey)
		if err := rows.Scan(
			&it.ActivityType, &it.Source, &it.SourceID,
			&it.RepoID,
			&it.Platform, &it.PlatformHost, keyID, keyUUID, &it.RepoPath,
			&it.RepoOwner, &it.RepoName, &it.RepoPrivate,
			&it.ItemType, &it.ItemNumber, &it.ItemTitle,
			&it.ItemURL, &it.ItemState, &it.Author, &it.ItemAuthor,
			&createdAtStr, &itemLastActivityAtStr, &it.BodyPreview,
			&it.BranchName, &it.CommitSHA, &it.BeforeSHA, &it.AfterSHA,
			&it.AuthorName, &it.AuthorEmail,
			&it.CommitterName, &it.CommitterEmail,
			&authoredAtStr, &committedAtStr, &it.ActivityURL,
			&it.SubjectState, &it.CommitAuthor,
		); err != nil {
			return nil, fmt.Errorf("scan activity item: %w", err)
		}
		t, err := parseDBTime(createdAtStr)
		if err != nil {
			return nil, fmt.Errorf(
				"parse activity created_at %q: %w",
				createdAtStr, err)
		}
		it.CreatedAt = t
		if itemLastActivityAtStr.Valid && itemLastActivityAtStr.String != "" {
			itemLastActivityAt, err := parseDBTime(itemLastActivityAtStr.String)
			if err != nil {
				return nil, fmt.Errorf(
					"parse activity item_last_activity_at %q: %w",
					itemLastActivityAtStr.String, err)
			}
			it.ItemLastActivityAt = &itemLastActivityAt
		}
		if authoredAtStr.Valid && authoredAtStr.String != "" {
			authoredAt, err := parseDBTime(authoredAtStr.String)
			if err != nil {
				return nil, fmt.Errorf(
					"parse activity authored_at %q: %w",
					authoredAtStr.String, err)
			}
			it.AuthoredAt = &authoredAt
		}
		if committedAtStr.Valid && committedAtStr.String != "" {
			committedAt, err := parseDBTime(committedAtStr.String)
			if err != nil {
				return nil, fmt.Errorf(
					"parse activity committed_at %q: %w",
					committedAtStr.String, err)
			}
			it.CommittedAt = &committedAt
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// ListActivitySubjects returns a full parent snapshot ordered and filtered by
// ledger-derived pull-request and issue recency, including visible notification
// timestamps. Event filters and cursors do not participate because a hidden or
// behind-cursor event can still advance a parent's visible timestamp and position.
func (d *DB) ListActivitySubjects(
	ctx context.Context, opts ListActivitySubjectsOpts,
) ([]ActivitySubject, error) {
	return listActivitySubjectsWithQueryer(ctx, d.roStmts, opts)
}

// Rereads the whole window rather than joining two reads, which a sync between them could make disagree.
// Search measured slower when split.
func listActivitySubjectsWithQueryer(
	ctx context.Context, queryer queryer, opts ListActivitySubjectsOpts,
) ([]ActivitySubject, error) {
	hi := time.Now().UTC()
	if opts.Before != nil {
		before, err := parseDBTime(opts.Before.ActivityAt)
		if err != nil {
			return queryActivitySubjects(ctx, queryer, opts)
		}
		hi = before
	}
	cut := hi.Add(-24 * time.Hour)
	if opts.Search != "" || opts.Since == nil || !opts.Since.Before(cut) {
		return queryActivitySubjects(ctx, queryer, opts)
	}
	recent := opts
	recent.Since = &cut
	subjects, err := queryActivitySubjects(ctx, queryer, recent)
	if err != nil || len(subjects) >= activityLimit(opts.Limit) {
		return subjects, err
	}
	return queryActivitySubjects(ctx, queryer, opts)
}

func queryActivitySubjects(
	ctx context.Context, queryer queryer, opts ListActivitySubjectsOpts,
) ([]ActivitySubject, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}

	var whereClauses []string
	var args []any
	if opts.Repo != "" {
		if cond := activityRepoFilterCondition(opts.RepoFilters, &args); cond != "" {
			whereClauses = append(whereClauses, cond)
		} else {
			host, pathKey := repoFilterHostAndPathKey(opts.Repo)
			if pathKey != "" {
				if host != "" {
					whereClauses = append(whereClauses, "platform_host = ?")
					args = append(args, host)
				}
				whereClauses = append(whereClauses, "repo_path_key = ?")
				args = append(args, pathKey)
			}
		}
	}
	if opts.AllowedRepoIDs != nil {
		cond := repoIDCondition("repo_id", opts.AllowedRepoIDs, &args)
		whereClauses = append(whereClauses, cond)
	}
	if len(opts.ItemTypes) > 0 {
		itemTypeClauses := make([]string, 0, len(opts.ItemTypes))
		for _, itemType := range opts.ItemTypes {
			if itemType != "pr" && itemType != "issue" {
				continue
			}
			itemTypeClauses = append(itemTypeClauses, "item_type = ?")
			args = append(args, itemType)
		}
		if len(itemTypeClauses) == 0 {
			whereClauses = append(whereClauses, "0 = 1")
		} else {
			whereClauses = append(whereClauses, "("+strings.Join(itemTypeClauses, " OR ")+")")
		}
	}
	searchClauses, err := activitySubjectSearchClauses(opts, &args)
	if err != nil {
		return nil, err
	}
	whereClauses = append(whereClauses, searchClauses...)
	if opts.Author != "" {
		whereClauses = append(whereClauses, "LOWER(item_author) = LOWER(?)")
		args = append(args, opts.Author)
	}
	if opts.OnlyClosedMerged {
		whereClauses = append(whereClauses, "item_state IN ('closed', 'merged')")
	} else if opts.HideClosedMerged {
		whereClauses = append(whereClauses, "item_state NOT IN ('closed', 'merged')")
	}
	if opts.OnlyBots {
		whereClauses = append(whereClauses, "NOT "+activityNotBotCondition("item_author"))
	} else if opts.HideBots {
		whereClauses = append(whereClauses, activityNotBotCondition("item_author"))
	}
	if cond := activityPullAttributeClause(
		opts.PullAttributes, opts.HideDrafts, opts.HideMergeQueued, opts.OnlyMergeQueued, opts.DeferredMergeItems, opts.WorkspaceItems, &args,
	); cond != "" {
		whereClauses = append(whereClauses, cond)
	}
	whereClauses = append(whereClauses, opts.clauses(&args)...)
	if opts.Unassigned {
		whereClauses = append(whereClauses, activityUnassignedCondition())
	}
	if opts.Assigned {
		whereClauses = append(whereClauses, notCondition(activityUnassignedCondition()))
	}
	if opts.ViewerLogins != nil {
		involvement := activityInvolvementCondition(opts.ViewerLogins, &args)
		if opts.ViewerUninvolved {
			involvement = notCondition(involvement)
		}
		whereClauses = append(whereClauses, involvement)
	}
	where := ""
	if len(whereClauses) > 0 {
		where = "WHERE " + strings.Join(whereClauses, " AND ")
	}
	// Date conditions stay outside the LIMIT -1 subquery. SQLite copies inner
	// ones into the subquery arms, computing each parent's activity_at twice.
	var dateClauses []string
	if opts.Since != nil {
		dateClauses = append(dateClauses, "activity_at >= ?")
		args = append(args, opts.Since.UTC())
	}
	if opts.Before != nil {
		dateClauses = append(dateClauses, "(activity_at, repo_id, item_type, item_number) < (?, ?, ?, ?)")
		args = append(args, opts.Before.ActivityAt, opts.Before.RepoID, opts.Before.ItemType, opts.Before.ItemNumber)
	}
	dateWhere := ""
	if len(dateClauses) > 0 {
		dateWhere = "WHERE " + strings.Join(dateClauses, " AND ")
	}
	// Window prefilters precede the outer WHERE in the SQL, so their arguments
	// go first.
	prWindow, issueWindow := "", ""
	var windowArgs []any
	if opts.Since != nil {
		prWindow = activityWindowCondition("p", *opts.Since, &windowArgs) + " AND "
		issueWindow = activityWindowCondition("i", *opts.Since, &windowArgs) + " AND "
	}
	args = append(windowArgs, args...)
	query := `
		SELECT repo_id, platform, platform_host, platform_repo_id, bitbucket_repository_uuid, repo_path,
		       repo_owner, repo_name,
		       (SELECT pr.is_private FROM forge_repos pr WHERE pr.id = repo_id),
		       item_type, item_number, item_title, item_url, item_state,
		       item_author, activity_at, event_ledger_revision
		FROM (SELECT * FROM (
			SELECT r.id AS repo_id, r.platform, r.platform_host,
			       r.platform_repo_id, r.bitbucket_repository_uuid, r.repo_path,
			       r.owner AS repo_owner, r.name AS repo_name, r.repo_path_key,
			       'pr' AS item_type, p.number AS item_number, p.title AS item_title,
			       p.url AS item_url, p.state AS item_state, p.author AS item_author,
			       ` + prActivitySubjectAtExpr("p", opts.ExcludeNotificationRecency) + ` AS activity_at,
			       ` + prEventLedgerRevisionExpr("p") + ` AS event_ledger_revision
			FROM ` + activitySubjectFrom("forge_merge_requests", "p", "idx_mr_repo_signal", opts.Since != nil) + `
			WHERE ` + prWindow + `NOT EXISTS (
			    SELECT 1 FROM forge_archive_items ai
			    WHERE ai.repo_id = p.repo_id
			      AND ai.item_type = 'merge_request'
			      AND ai.item_number = p.number
			      AND ai.lifecycle_state = 'removed_upstream'
			)
			UNION ALL
			SELECT r.id, r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       'issue', i.number, i.title, i.url, i.state, i.author,
			       ` + issueActivitySubjectAtExpr("i", opts.ExcludeNotificationRecency) + `,
			       ` + issueEventLedgerRevisionExpr("i") + `
			FROM ` + activitySubjectFrom("forge_issues", "i", "idx_issues_repo_signal", opts.Since != nil) + `
			WHERE ` + issueWindow + `NOT EXISTS (
			    SELECT 1 FROM forge_archive_items ai
			    WHERE ai.repo_id = i.repo_id
			      AND ai.item_type = 'issue'
			      AND ai.item_number = i.number
			      AND ai.lifecycle_state = 'removed_upstream'
			)
		) unified
		` + where + `
		LIMIT -1) subjects
		` + dateWhere + `
		ORDER BY activity_at DESC, repo_id DESC, item_type DESC, item_number DESC
		LIMIT ?`
	args = append(args, limit)

	rows, err := queryer.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list activity subjects: %w", err)
	}
	defer rows.Close()

	var subjects []ActivitySubject
	for rows.Next() {
		var subject ActivitySubject
		var activityAt string
		keyID, keyUUID := repositoryKeyColumns(&subject.Subject.RepoKey)
		if err := rows.Scan(
			&subject.Subject.Key.RepoID,
			&subject.Subject.Platform,
			&subject.Subject.PlatformHost,
			keyID, keyUUID,
			&subject.Subject.RepoPath,
			&subject.Subject.RepoOwner,
			&subject.Subject.RepoName,
			&subject.Subject.RepoPrivate,
			&subject.Subject.Key.ItemType,
			&subject.Subject.Key.ItemNumber,
			&subject.Subject.Title,
			&subject.Subject.URL,
			&subject.Subject.State,
			&subject.Subject.Author,
			&activityAt,
			&subject.EventLedgerRevision,
		); err != nil {
			return nil, fmt.Errorf("scan activity subject: %w", err)
		}
		subject.activityAtRaw = activityAt
		subject.ActivityAt, err = parseDBTime(activityAt)
		if err != nil {
			return nil, fmt.Errorf("parse activity subject activity_at %q: %w", activityAt, err)
		}
		subjects = append(subjects, subject)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activity subjects rows: %w", err)
	}
	return subjects, nil
}

// activitySubjectSearchClauses restricts subjects to opts.Keys and to the
// search. Included terms match the subject's own fields or any of its events
// in the filtered event union; excluded terms reject the subject by its own
// fields so one unrelated comment cannot resurface an excluded item.
func activitySubjectSearchClauses(opts ListActivitySubjectsOpts, args *[]any) ([]string, error) {
	var clauses []string
	if opts.Keys != nil {
		cond, err := activitySubjectKeysCondition(opts.Keys, args)
		if err != nil {
			return nil, err
		}
		clauses = append(clauses, cond)
	}
	searchQuery := ParseSearchQuery(opts.Search)
	const subjectSearchTerm = "LOWER('#' || item_number || ' ' || item_title) LIKE ? OR " +
		"LOWER(item_title) LIKE ? OR LOWER(item_author) LIKE ?"
	if len(searchQuery.Include) > 0 {
		includeCond, includeArgs := SearchQuery{Include: searchQuery.Include}.sqlCondition(
			subjectSearchTerm, 3, lowerLikePattern)
		searchClauses := []string{includeCond}
		*args = append(*args, includeArgs...)
		if opts.SearchEventOpts != nil {
			from, eventArgs := activityEventsFrom(*opts.SearchEventOpts)
			searchClauses = append(searchClauses, "(repo_id, item_type, item_number) IN (SELECT repo_id, item_type, item_number "+from+")")
			*args = append(*args, eventArgs...)
		}
		clauses = append(clauses, "("+strings.Join(searchClauses, " OR ")+")")
	}
	if len(searchQuery.Exclude) > 0 {
		excludeCond, excludeArgs := SearchQuery{Exclude: searchQuery.Exclude}.sqlCondition(
			subjectSearchTerm, 3, lowerLikePattern)
		clauses = append(clauses, excludeCond)
		*args = append(*args, excludeArgs...)
	}
	if teamCond, teamArgs := searchQuery.teamAuthorCondition("unified.platform", "unified.platform_host", "unified.item_author"); teamCond != "" {
		clauses = append(clauses, teamCond)
		*args = append(*args, teamArgs...)
	}
	return clauses, nil
}

// activitySubjectKeysCondition matches the outer subject columns against keys.
func activitySubjectKeysCondition(keys []WorkspaceSubjectKey, args *[]any) (string, error) {
	payload, err := json.Marshal(keys)
	if err != nil {
		return "", fmt.Errorf("encode activity subject keys: %w", err)
	}
	*args = append(*args, string(payload))
	return "(repo_id, item_type, item_number) IN (" + workspaceSubjectKeysSQL + ")", nil
}

// ListActivityAuthors returns the distinct, non-empty PR and issue authors
// available in an activity scope. Candidates mirror Activity recency: opening,
// rendered ledger events, merge, close, and notifications, so every parent the
// feed can show offers its author. Identity is case-insensitive; when casing
// differs, the most recently active subject's spelling wins. Results are
// ordered by most recent activity so the typeahead puts currently active
// authors first.
func (d *DB) ListActivityAuthors(
	ctx context.Context, opts ListActivityAuthorsOpts,
) ([]string, error) {
	return listActivityAuthorsWithQueryer(ctx, d.roStmts, opts)
}

func listActivityAuthorsWithQueryer(ctx context.Context, queryer queryer, opts ListActivityAuthorsOpts) ([]string, error) {
	var whereClauses []string
	var args []any

	if len(opts.RepoFilters) > 0 {
		if cond := activityRepoFilterCondition(opts.RepoFilters, &args); cond != "" {
			whereClauses = append(whereClauses, cond)
		}
	}
	if opts.AllowedRepoIDs != nil {
		cond := repoIDCondition("repo_id", opts.AllowedRepoIDs, &args)
		whereClauses = append(whereClauses, cond)
	}
	if opts.Since != nil {
		whereClauses = append(whereClauses, "created_at >= ?")
		args = append(args, opts.Since.UTC())
	}
	whereClauses = append(whereClauses, "TRIM(author) != ''")

	notificationUnion := ""
	var notificationArgs []any
	if !opts.ExcludeNotifications {
		notificationScope := ""
		if opts.NotificationRepoFilters != nil {
			notificationScope = activityNotificationRepoFilterCondition(
				opts.NotificationRepoFilters, &notificationArgs,
			)
		}
		if notificationScope != "" {
			notificationScope = " AND " + notificationScope
		}
		notificationUnion = `
			UNION ALL
			SELECT r.id, r.platform, r.platform_host, r.owner, r.name, r.repo_path_key,
			       COALESCE(NULLIF(mr.author, ''), NULLIF(iss.author, ''), n.item_author),
			       n.source_updated_at
			FROM forge_notification_items n
			JOIN forge_repos r
			       ON r.lifecycle_state = 'active'
			      AND (
			          n.repo_id = r.id
			          OR (n.repo_id IS NULL
			              AND r.platform = n.platform
			              AND r.platform_host = n.platform_host
			              AND r.owner_key = n.repo_owner
			              AND r.name_key = n.repo_name)
			      )
			LEFT JOIN forge_merge_requests mr
			       ON n.item_type = 'pr' AND mr.repo_id = r.id AND mr.number = n.item_number
			LEFT JOIN forge_issues iss
			       ON n.item_type = 'issue' AND iss.repo_id = r.id AND iss.number = n.item_number
			WHERE n.item_type IN ('pr', 'issue') AND n.item_number IS NOT NULL
			      AND n.reason != 'author'
			      AND NOT EXISTS (
			          SELECT 1 FROM forge_archive_items ai
			          WHERE ai.repo_id = r.id
			            AND ai.item_type = CASE n.item_type
			                WHEN 'pr' THEN 'merge_request' ELSE 'issue' END
			            AND ai.item_number = n.item_number
			            AND ai.lifecycle_state = 'removed_upstream'
			      )` + notificationScope
	}

	prWindow, issueWindow := "", ""
	var windowArgs []any
	if opts.Since != nil {
		prWindow = activityWindowCondition("p", *opts.Since, &windowArgs) + " AND "
		issueWindow = activityWindowCondition("i", *opts.Since, &windowArgs) + " AND "
	}

	// One candidate per parent is enough: only its latest activity can affect
	// author eligibility, ordering, or casing. Avoid ranking every ledger event.
	query := fmt.Sprintf(`
		WITH candidates AS (
			SELECT r.id AS repo_id, r.platform, r.platform_host, r.owner AS repo_owner,
			       r.name AS repo_name, r.repo_path_key,
			       p.author, %[3]s AS created_at
			FROM `+activitySubjectFrom("forge_merge_requests", "p", "idx_mr_repo_signal", opts.Since != nil)+`
			WHERE %[5]sNOT EXISTS (
			    SELECT 1 FROM forge_archive_items ai
			    WHERE ai.repo_id = p.repo_id
			      AND ai.item_type = 'merge_request'
			      AND ai.item_number = p.number
			      AND ai.lifecycle_state = 'removed_upstream'
			)
			UNION ALL
			SELECT r.id, r.platform, r.platform_host, r.owner, r.name, r.repo_path_key,
			       i.author, %[4]s
			FROM `+activitySubjectFrom("forge_issues", "i", "idx_issues_repo_signal", opts.Since != nil)+`
			WHERE %[6]sNOT EXISTS (
			    SELECT 1 FROM forge_archive_items ai
			    WHERE ai.repo_id = i.repo_id
			      AND ai.item_type = 'issue'
			      AND ai.item_number = i.number
			      AND ai.lifecycle_state = 'removed_upstream'
			)
			%[1]s
		), scoped AS (
			SELECT author, created_at
			FROM candidates
			WHERE %[2]s
		), ranked AS (
			SELECT author,
			       MAX(created_at) OVER (PARTITION BY LOWER(author)) AS last_seen,
			       ROW_NUMBER() OVER (
			           PARTITION BY LOWER(author)
			           ORDER BY created_at DESC, author COLLATE NOCASE, author
			       ) AS casing_rank
			FROM scoped
		)
		SELECT author
		FROM ranked
		WHERE casing_rank = 1
		ORDER BY last_seen DESC, LOWER(author), author`,
		notificationUnion,
		strings.Join(whereClauses, " AND "),
		prActivityAtExpr("p"),
		issueActivityAtExpr("i"),
		prWindow,
		issueWindow,
	)

	queryArgs := make([]any, 0, len(windowArgs)+len(notificationArgs)+len(args))
	queryArgs = append(queryArgs, windowArgs...)
	queryArgs = append(queryArgs, notificationArgs...)
	queryArgs = append(queryArgs, args...)
	rows, err := queryer.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("list activity authors: %w", err)
	}
	defer rows.Close()

	authors := make([]string, 0)
	for rows.Next() {
		var author string
		if err := rows.Scan(&author); err != nil {
			return nil, fmt.Errorf("scan activity author: %w", err)
		}
		authors = append(authors, author)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activity authors rows: %w", err)
	}
	return authors, nil
}

func activityRepoFilterCondition(filters []RepoFilter, args *[]any) string {
	var groups []string
	for _, filter := range filters {
		var clauses []string
		if filter.RepoPath != "" {
			pathKey := canonicalRepoPathKey(filter.RepoPath)
			if pathKey == "" {
				continue
			}
			if filter.Platform != "" {
				clauses = append(clauses, "platform = ?")
				*args = append(*args, strings.ToLower(strings.TrimSpace(filter.Platform)))
			}
			if filter.PlatformHost != "" {
				host, _, _ := canonicalRepoLookupIdentifier(filter.PlatformHost, "", "")
				clauses = append(clauses, "platform_host = ?")
				*args = append(*args, host)
			}
			clauses = append(clauses, "repo_path_key = ?")
			*args = append(*args, pathKey)
		} else if filter.RepoOwner != "" && filter.RepoName != "" {
			if filter.Platform != "" {
				clauses = append(clauses, "platform = ?")
				*args = append(*args, strings.ToLower(strings.TrimSpace(filter.Platform)))
			}
			if filter.PlatformHost != "" {
				host, _, _ := canonicalRepoLookupIdentifier(filter.PlatformHost, "", "")
				clauses = append(clauses, "platform_host = ?")
				*args = append(*args, host)
			}
			clauses = append(clauses, "repo_path_key = ?")
			*args = append(*args, canonicalRepoPathKey(filter.RepoOwner+"/"+filter.RepoName))
		}
		if len(clauses) > 0 {
			groups = append(groups, "("+strings.Join(clauses, " AND ")+")")
		}
	}
	if len(groups) == 0 {
		return ""
	}
	return "(" + strings.Join(groups, " OR ") + ")"
}

// repoIDCondition binds the repository IDs as one JSON array so a large
// tracked set cannot exceed SQLite's bound-variable limit.
func repoIDCondition(column string, repoIDs []int64, args *[]any) string {
	if repoIDs == nil {
		return ""
	}
	ids := make([]byte, 0, len(repoIDs)*8+2)
	ids = append(ids, '[')
	for _, repoID := range repoIDs {
		if repoID <= 0 {
			continue
		}
		if len(ids) > 1 {
			ids = append(ids, ',')
		}
		ids = strconv.AppendInt(ids, repoID, 10)
	}
	if len(ids) == 1 {
		return "0 = 1"
	}
	*args = append(*args, string(append(ids, ']')))
	return column + " IN (SELECT value FROM json_each(?))"
}

func repoItemCondition(alias string, items []RepoItemNumber, args *[]any) string {
	if items == nil {
		return ""
	}
	if len(items) == 0 {
		return "0 = 1"
	}
	encoded := make([]byte, 0, len(items)*16+2)
	encoded = append(encoded, '[')
	for i, item := range items {
		if i > 0 {
			encoded = append(encoded, ',')
		}
		encoded = append(encoded, '[')
		encoded = strconv.AppendInt(encoded, item.RepoID, 10)
		encoded = append(encoded, ',')
		encoded = strconv.AppendInt(encoded, int64(item.Number), 10)
		encoded = append(encoded, ']')
	}
	*args = append(*args, string(append(encoded, ']')))
	return "(" + alias + ".repo_id, " + alias + ".number) IN (" +
		"SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each(?))"
}

// activityNotificationRepoFilterCondition scopes the notification union to
// the requested repositories. It matches on the joined canonical repository
// r, not the notification's cached route fields, so linked rows stay visible
// after a rename; unlinked legacy rows join r through those same cached
// fields, which keeps them equivalent.
func activityNotificationRepoFilterCondition(filters []NotificationRepoFilter, args *[]any) string {
	var groups []string
	for _, filter := range filters {
		platform := strings.ToLower(strings.TrimSpace(filter.Platform))
		host, owner, name := canonicalRepoIdentifier(
			filter.PlatformHost, filter.RepoOwner, filter.RepoName,
		)
		if platform == "" || owner == "" || name == "" {
			continue
		}
		groups = append(groups, "(r.platform = ? AND r.platform_host = ? AND r.owner_key = ? AND r.name_key = ?)")
		*args = append(*args, platform, host, owner, name)
	}
	if len(groups) == 0 {
		return "0 = 1"
	}
	return "(" + strings.Join(groups, " OR ") + ")"
}

// dbTimeLayouts lists timestamp encodings that may already exist in SQLite.
// Kenn Forge now writes UTC timestamps consistently, but older databases may
// still contain local-offset strings from earlier builds or SQLite-built
// values from migrations/defaults. The parser accepts both so read paths and
// startup repair can recover the original instant before normalizing to UTC.
var dbTimeLayouts = []string{
	"2006-01-02 15:04:05 +0000 UTC",
	"2006-01-02 15:04:05 -0700 -0700",
	"2006-01-02 15:04:05 -0700 MST",
	"2006-01-02T15:04:05Z",
	time.RFC3339,
	time.RFC3339Nano,
	"2006-01-02 15:04:05",
}

func parseDBTime(s string) (time.Time, error) {
	for _, layout := range dbTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized time format: %q", s)
}

// EncodeCursor encodes a sort position into an opaque cursor string.
func EncodeCursor(
	createdAt time.Time, source string, sourceID int64,
) string {
	raw := fmt.Sprintf("%d:%d:%s:%d",
		createdAt.Unix(), createdAt.Nanosecond(), source, sourceID)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// EncodeActivitySubjectCursor identifies the last subject in a page.
func EncodeActivitySubjectCursor(subject ActivitySubject) string {
	key := subject.Subject.Key
	raw := fmt.Sprintf("%s|%d|%s|%d", subject.activityAtRaw, key.RepoID, key.ItemType, key.ItemNumber)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func DecodeActivitySubjectCursor(cursor string) (ActivitySubjectCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return ActivitySubjectCursor{}, fmt.Errorf("decode subject cursor: %w", err)
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 4 {
		return ActivitySubjectCursor{}, errors.New("invalid subject cursor")
	}
	repoID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return ActivitySubjectCursor{}, fmt.Errorf("invalid subject cursor repo_id: %w", err)
	}
	number, err := strconv.Atoi(parts[3])
	if err != nil {
		return ActivitySubjectCursor{}, fmt.Errorf("invalid subject cursor item number: %w", err)
	}
	return ActivitySubjectCursor{ActivityAt: parts[0], RepoID: repoID, ItemType: parts[2], ItemNumber: number}, nil
}

// DecodeCursor parses an opaque cursor string into its components.
func DecodeCursor(cursor string) (
	time.Time, string, int64, error,
) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", 0,
			fmt.Errorf("decode cursor base64: %w", err)
	}
	parts := strings.SplitN(string(raw), ":", 4)
	if len(parts) != 4 {
		return time.Time{}, "", 0,
			fmt.Errorf("invalid cursor: expected 4 parts, got %d",
				len(parts))
	}
	seconds, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return time.Time{}, "", 0,
			fmt.Errorf("invalid cursor timestamp: %w", err)
	}
	nanoseconds, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || nanoseconds < 0 || nanoseconds >= int64(time.Second) {
		return time.Time{}, "", 0,
			errors.New("invalid cursor nanoseconds")
	}
	sourceID, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return time.Time{}, "", 0,
			fmt.Errorf("invalid cursor source_id: %w", err)
	}
	return time.Unix(seconds, nanoseconds).UTC(), parts[2], sourceID, nil
}

func lowerLikePattern(term string) string {
	return "%" + strings.ToLower(term) + "%"
}

// The cached author records original authorship even when the actor is a committer.
func activityCommitAuthorSQL(alias string) string {
	return "NULLIF(" + alias + ".commit_author, '')"
}

// activityPRCommitIdentitySQL is a pull request commit event's display
// identity: the cached commit author, or the event actor.
func activityPRCommitIdentitySQL() string {
	return "COALESCE(" + activityCommitAuthorSQL("e") + ", e.author)"
}

// Resolve only the candidate's exact repository and SHA through the commit index.
func activityBranchCommitIdentitySQL(repoID, sha, actor, fallback string) string {
	metadata := activityCommitAuthorSQL("ce")
	return fmt.Sprintf(`COALESCE((
	    SELECT COALESCE(%[1]s, %[4]s)
	    FROM forge_mr_events ce
	    JOIN forge_merge_requests p ON p.id = ce.merge_request_id
	    WHERE ce.event_type = 'commit' AND ce.summary = %[2]s
	      AND p.repo_id = %[3]s
	      AND (%[1]s IS NOT NULL OR %[4]s IS NOT NULL)
	    ORDER BY p.detail_fetched_at DESC, ce.id DESC LIMIT 1
	), %[5]s)`, metadata, sha, repoID, actor, fallback)
}
