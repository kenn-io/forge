package db

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/kit/textcut"
)

// activityPullAttributeClause keeps rows whose pull request matches every selected PR filter.
// Issue, repository, and other non-PR rows always pass. A pull request that has not synced
// cannot be shown to match, so only a selection made purely of exclusions keeps it.
func activityPullAttributeClause(
	attributes []string, hideDrafts, hideMergeQueued, onlyMergeQueued bool, held, workspaces []RepoItemNumber,
	parents activityParents, args *[]any,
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
	var condArgs []any
	cond := filterSectionsCondition(pullAttributeSections(selected, held, workspaces, &condArgs)...)
	if cond == "" {
		return ""
	}
	matched := "(repo_id, item_number) IN (SELECT p.repo_id, p.number FROM " + parents.pulls(args) + "(" + cond + "))"
	*args = append(*args, condArgs...)
	onlyExclusions := !slices.ContainsFunc(selected, func(attribute string) bool {
		return !slices.Contains([]string{"not_draft", "not_approved", "no_merge_conflicts", "not_merge_queued", "no_workspace", "not_fork"}, attribute)
	})
	if onlyExclusions {
		matched += " OR (repo_id, item_number) NOT IN (SELECT p.repo_id, p.number FROM " + parents.pulls(args) + "TRUE)"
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
			"AND e.event_type IN ('issue_comment', 'review_comment', 'review', 'commit', 'force_push', 'reopened') "+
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
	return alias + ".activity_signal_at >= substr(?, 1, 19)"
}

func activitySubjectFrom(table, alias, index string, windowed, useSignalIndex bool) string {
	if windowed && useSignalIndex {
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

// activityInstantSQL returns a stored UTC timestamp as the driver writes it,
// "2006-01-02 15:04:05.9 +0000 UTC", which sorts by time as text. A row can
// also hold RFC 3339 or SQLite's datetime() text (see dbTimeLayouts), which
// sorts apart from the same instant in the driver's text.
func activityInstantSQL(column string) string {
	return fmt.Sprintf("CASE WHEN substr(%[1]s, -1) = 'C' THEN %[1]s ELSE "+
		"substr(%[1]s, 1, 10) || ' ' || substr(%[1]s, 12, 8) || rtrim(substr(%[1]s, 20), '.0Z') || ' +0000 UTC' END", column)
}

// These bounds keep a seek on the raw created_at index. They admit every stored
// form of the instants on their side of the bound, plus some other rows from the
// same day, so callers also compare activityInstantSQL.
const (
	activityFromSQL  = "created_at >= substr(?, 1, 19)"
	activityUntilSQL = "created_at < substr(?, 1, 10) || 'U'"
)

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
	searchNamedColumn, searchEmptyColumn := "", ""
	searchPRColumn, searchBranchColumn := "", ""
	if !searchText.Empty() {
		searchNamedColumn, searchEmptyColumn = ", '' AS search_commit_author", ", ''"
		searchPRColumn = ", CASE WHEN r.platform = 'github' AND e.event_type = 'commit' THEN " +
			activityPRCommitIdentitySQL() + " ELSE '' END"
		searchBranchColumn = ", CASE WHEN r.platform = 'github' THEN " + activityBranchCommitIdentitySQL("bc.repo_id", "bc.commit_sha", "CASE WHEN bc.author_name != '' THEN NULLIF(ce.author, '') END", "''") + " ELSE '' END"
	}
	if cond, condArgs := searchText.sqlCondition(func(term string, contains textContains) string {
		itemMatch := contains("'#' || item_number || ' ' || item_title")
		if HasHashDigit(term) {
			itemMatch = "(" + itemMatch + " OR " + contains("repo_path || '#' || item_number") + ")"
		}
		return "(item_type IN ('pr', 'issue') AND " + itemMatch + ") OR " +
			contains("item_title", "body_preview", "branch_name", "commit_sha", "before_sha", "after_sha",
				"author", "item_author", "author_name", "author_email", "committer_name", "committer_email", "search_commit_author", displayAccount("unified", "unified.author"), displayAccount("unified", "unified.item_author")) + " OR " + activityAssigneeMatch(contains)
	}); cond != "" {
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
		opts.PullAttributes, opts.HideDrafts, opts.HideMergeQueued, opts.OnlyMergeQueued, opts.DeferredMergeItems, opts.WorkspaceItems,
		activityParents{since: opts.Since}, &args,
	); cond != "" {
		whereClauses = append(whereClauses, cond)
	}
	whereClauses = append(whereClauses, opts.clauses(activityParents{since: opts.Since}, &args)...)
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
		whereClauses = append(whereClauses, activityFromSQL, activityInstantSQL("created_at")+" >= ?")
		args = append(args, opts.Since.UTC(), opts.Since.UTC())
	}
	if opts.createdBefore != nil {
		whereClauses = append(whereClauses, activityUntilSQL, activityInstantSQL("created_at")+" < ?")
		args = append(args, opts.createdBefore.UTC(), opts.createdBefore.UTC())
	}

	if opts.BeforeTime != nil {
		whereClauses = append(whereClauses, activityCursorCondition(
			"<", "<", *opts.BeforeTime, opts.BeforeSource, opts.BeforeSourceID, &args))
	}
	if opts.AfterTime != nil {
		whereClauses = append(whereClauses, activityCursorCondition(
			">", ">", *opts.AfterTime, opts.AfterSource, opts.AfterSourceID, &args))
	}
	if opts.AtOrBeforeTime != nil {
		whereClauses = append(whereClauses, activityCursorCondition(
			"<", "<=", *opts.AtOrBeforeTime, opts.AtOrBeforeSource, opts.AtOrBeforeSourceID, &args))
	}

	where := ""
	if len(whereClauses) > 0 {
		where = "WHERE " + strings.Join(whereClauses, " AND ")
	}

	// Prune UNION ALL arms that outer filters statically exclude so SQLite
	// never scans or runs correlated subqueries on unreachable sources.
	includePR := (len(opts.ItemTypes) == 0 || slices.Contains(opts.ItemTypes, "pr")) &&
		(opts.ParentItemType == "" || opts.ParentItemType == "pr")
	includeIssue := (len(opts.ItemTypes) == 0 || slices.Contains(opts.ItemTypes, "issue")) &&
		(opts.ParentItemType == "" || opts.ParentItemType == "issue")
	includeDefaultBranch := !opts.HideDefaultBranch &&
		(len(opts.ItemTypes) == 0 || slices.Contains(opts.ItemTypes, "repo")) &&
		opts.ParentItemNumber == 0 && opts.ParentItemType == "" &&
		!opts.OnlyClosedMerged && opts.Author == "" && len(searchQuery.IncludeTeams) == 0
	// DirectProjectionOnly requires parent_id IS NULL unless bot filtering can
	// hide a row's parent while keeping the child row visible directly.
	allowParentedRows := !opts.DirectProjectionOnly || opts.HideBots || opts.OnlyBots
	typeAllowed := func(activityType string) bool {
		return len(opts.Types) == 0 || slices.Contains(opts.Types, activityType)
	}
	prEventTypes := activityPREventRawTypes(opts.Types)
	openOnly := opts.HideClosedMerged && !opts.OnlyClosedMerged

	var armArgs []any
	var arms []string

	if includePR && allowParentedRows && typeAllowed("new_pr") {
		openCond := ""
		if openOnly {
			openCond = "p.state IN ('open', 'locked') AND "
		}
		arms = append(arms, `
			SELECT 'new_pr', 'pr', p.id, 0, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       'pr', p.number, p.title, p.url, p.state,
			       p.author, p.author, p.created_at,
			       p.id,
			       '',
			       '', '', '', '',
			       '', '',
			       '', '',
			       NULL, NULL,
			       '',
			       ''`+searchEmptyColumn+`
			FROM forge_merge_requests p
			JOIN forge_repos r ON p.repo_id = r.id AND r.lifecycle_state = 'active'
			WHERE `+openCond+`NOT EXISTS (
			    SELECT 1 FROM forge_archive_items ai
			    WHERE ai.repo_id = p.repo_id
			      AND ai.item_type = 'merge_request'
			      AND ai.item_number = p.number
			      AND ai.lifecycle_state = 'removed_upstream'
			)`)
	}

	if includeIssue && allowParentedRows && typeAllowed("new_issue") {
		openCond := ""
		if openOnly {
			openCond = "i.state IN ('open', 'locked') AND "
		}
		arms = append(arms, `
			SELECT 'new_issue', 'issue', i.id, 0, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       'issue', i.number, i.title, i.url, i.state,
			       i.author, i.author, i.created_at,
			       i.id,
			       '',
			       '', '', '', '',
			       '', '',
			       '', '',
			       NULL, NULL,
			       '',
			       ''`+searchEmptyColumn+`
			FROM forge_issues i
			JOIN forge_repos r ON i.repo_id = r.id AND r.lifecycle_state = 'active'
			WHERE `+openCond+`NOT EXISTS (
			    SELECT 1 FROM forge_archive_items ai
			    WHERE ai.repo_id = i.repo_id
			      AND ai.item_type = 'issue'
			      AND ai.item_number = i.number
			      AND ai.lifecycle_state = 'removed_upstream'
			)`)
	}

	// Seek events before parents for windowed all-state feeds; when hiding
	// closed/merged rows, drive from the much smaller open-item set instead.
	parentJoin := "CROSS JOIN"
	if opts.Since == nil || opts.ParentItemNumber != 0 {
		parentJoin = "JOIN"
	}

	if includePR && allowParentedRows && len(prEventTypes) > 0 {
		var fromClause, preFilter string
		if openOnly && opts.ParentItemNumber == 0 {
			fromClause = `
			FROM forge_merge_requests p
			JOIN forge_repos r ON p.repo_id = r.id AND r.lifecycle_state = 'active'
			CROSS JOIN forge_mr_events e ON e.merge_request_id = p.id AND e.repo_id = p.repo_id`
			preFilter = "p.state IN ('open', 'locked') AND "
			if opts.Since != nil {
				preFilter += activityWindowCondition("p", *opts.Since, &armArgs) + " AND "
			}
		} else {
			fromClause = `
			FROM forge_mr_events e
			JOIN forge_repos r ON e.repo_id = r.id AND r.lifecycle_state = 'active'
			` + parentJoin + ` forge_merge_requests p ON e.merge_request_id = p.id AND p.repo_id = e.repo_id`
		}
		// Keep the full rendered event-type set here rather than narrowing to
		// e.event_type = 'commit', which tricks SQLite into scanning the
		// partial commit-SHA index (idx_mr_events_commit_summary) instead of
		// seeking by repo_id and created_at. Outer activity_type filters apply
		// the caller's exact type selection.
		arms = append(arms, `
			SELECT CASE e.event_type
			           WHEN 'issue_comment' THEN 'comment'
			           WHEN 'review_comment' THEN 'comment'
			           ELSE e.event_type
			       END,
			       'pre', e.id, 0, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       'pr', p.number, p.title, p.url, p.state,
			       e.author, p.author, e.created_at,
			       p.id,
			       COALESCE(e.body, ''),
			       '', '', '', '',
			       '', '',
			       '', '',
			       NULL, NULL,
			       '',
			       ''`+searchPRColumn+fromClause+`
			WHERE `+preFilter+`e.event_type IN ('issue_comment', 'review_comment', 'review', 'commit', 'force_push')
			  AND NOT EXISTS (
			      SELECT 1 FROM forge_archive_items ai
			      WHERE ai.repo_id = p.repo_id
			        AND ai.item_type = 'merge_request'
			        AND ai.item_number = p.number
			        AND ai.lifecycle_state = 'removed_upstream'
			  )`)
	}

	if includeIssue && allowParentedRows && typeAllowed("comment") {
		var fromClause, preFilter string
		if openOnly && opts.ParentItemNumber == 0 {
			fromClause = `
			FROM forge_issues i
			JOIN forge_repos r ON i.repo_id = r.id AND r.lifecycle_state = 'active'
			CROSS JOIN forge_issue_events e ON e.issue_id = i.id AND e.repo_id = i.repo_id`
			preFilter = "i.state IN ('open', 'locked') AND "
			if opts.Since != nil {
				preFilter += activityWindowCondition("i", *opts.Since, &armArgs) + " AND "
			}
		} else {
			fromClause = `
			FROM forge_issue_events e
			JOIN forge_repos r ON e.repo_id = r.id AND r.lifecycle_state = 'active'
			` + parentJoin + ` forge_issues i ON e.issue_id = i.id AND i.repo_id = e.repo_id`
		}
		arms = append(arms, `
			SELECT 'comment', 'ise', e.id, 0, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       'issue', i.number, i.title, i.url, i.state,
			       e.author, i.author, e.created_at,
			       i.id,
			       COALESCE(e.body, ''),
			       '', '', '', '',
			       '', '',
			       '', '',
			       NULL, NULL,
			       '',
			       ''`+searchEmptyColumn+fromClause+`
			WHERE `+preFilter+`e.event_type = 'issue_comment'
			  AND NOT EXISTS (
			      SELECT 1 FROM forge_archive_items ai
			      WHERE ai.repo_id = i.repo_id
			        AND ai.item_type = 'issue'
			        AND ai.item_number = i.number
			        AND ai.lifecycle_state = 'removed_upstream'
			  )`)
	}

	if includeDefaultBranch && typeAllowed("default_branch_commit") {
		arms = append(arms, fmt.Sprintf(`
			SELECT 'default_branch_commit', 'bc', bc.id, bc.observed_order, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.repo_path,
			       r.owner, r.name, r.repo_path_key,
			       '', 0, '',
			       '', '',
			       substr(bc.author_name, 1, %[1]d), '', bc.committed_at,
			       NULL,
			       substr(bc.subject, 1, 201),
			       bc.branch_name, bc.commit_sha, '', '',
			       substr(bc.author_name, 1, %[1]d),
			       substr(bc.author_email, 1, %[1]d),
			       substr(bc.committer_name, 1, %[1]d),
			       substr(bc.committer_email, 1, %[1]d),
			       bc.authored_at, bc.committed_at,
			       '',
			       ''%[2]s
			FROM forge_branch_commits bc
			JOIN forge_repos r ON bc.repo_id = r.id AND r.lifecycle_state = 'active'`,
			branchCommitIdentityMaxBytes, searchBranchColumn))
	}

	if includeDefaultBranch && typeAllowed("default_branch_force_push") {
		arms = append(arms, `
			SELECT 'default_branch_force_push', 'bfp', bfp.id, 0, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.repo_path,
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
			       ''`+searchEmptyColumn+`
			FROM forge_branch_force_pushes bfp
			JOIN forge_repos r ON bfp.repo_id = r.id AND r.lifecycle_state = 'active'`)
	}

	// Notifications join the union as their own source, filtered to
	// PR/issue-anchored, non-author rows. Excluding the whole branch here
	// (only when no config is loaded) rather than after the query keeps the
	// LIMIT window from being spent on rows the caller will not serve.
	// Title, URL, author, and state come from the linked PR or issue when it
	// is synced: the persisted notification keeps the route and title from
	// sync time, which go stale after a repository rename or title edit.
	if !opts.ExcludeNotifications && (includePR || includeIssue) && typeAllowed("notification") {
		notificationScope := ""
		if opts.NotificationRepoFilters != nil {
			notificationScope = activityNotificationRepoFilterCondition(
				opts.NotificationRepoFilters, &armArgs,
			)
		}
		if notificationScope != "" {
			notificationScope = " AND " + notificationScope
		}
		arms = append(arms, `
			SELECT 'notification', 'ntf', n.id, 0, r.id,
			       r.platform, r.platform_host, r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.repo_path,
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
			       COALESCE(mr.state, iss.state, '')`+searchEmptyColumn+`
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
			      )`+notificationScope)
	}

	var unionArms []string
	if len(arms) == 0 {
		// Keep canonical column names when every source arm is pruned by filters (e.g. types=none).
		unionArms = []string{`
			SELECT '' AS activity_type,
			       '' AS source, 0 AS source_id, 0 AS source_order,
			       0 AS repo_id,
			       '' AS platform, '' AS platform_host, 0 AS platform_repo_id, '' AS bitbucket_repository_uuid, '' AS tangled_repository_did, '' AS repo_path,
			       '' AS repo_owner, '' AS repo_name, '' AS repo_path_key,
			       '' AS item_type, 0 AS item_number,
			       '' AS item_title,
			       '' AS item_url, '' AS item_state,
			       '' AS author, '' AS item_author, '' AS created_at,
			       NULL AS parent_id,
			       '' AS body_preview,
			       '' AS branch_name, '' AS commit_sha, '' AS before_sha, '' AS after_sha,
			       '' AS author_name, '' AS author_email,
			       '' AS committer_name, '' AS committer_email,
			       NULL AS authored_at, NULL AS committed_at,
			       '' AS activity_url,
			       '' AS subject_state` + searchNamedColumn + `
			WHERE 0 = 1`}
	} else {
		// Alias the first active arm directly instead of prepending a dummy
		// SELECT so SQLite preserves column affinities and pushes indexable
		// predicates (like created_at >= ?) into each real arm.
		arms[0] = aliasActivitySelect(arms[0], !searchText.Empty())
		unionArms = arms
	}
	fromSQL := "\n\t\tFROM (\n" + strings.Join(unionArms, "\n\t\t\tUNION ALL\n") + "\n\t\t) unified\n\t\t" + where

	queryArgs := make([]any, 0, len(armArgs)+len(args))
	queryArgs = append(queryArgs, armArgs...)
	queryArgs = append(queryArgs, args...)
	return fromSQL, queryArgs
}

var activityEventColumnAliases = []string{
	"activity_type", "source", "source_id", "source_order", "repo_id",
	"platform", "platform_host", "platform_repo_id", "bitbucket_repository_uuid", "tangled_repository_did", "repo_path",
	"repo_owner", "repo_name", "repo_path_key",
	"item_type", "item_number", "item_title",
	"item_url", "item_state", "author", "item_author", "created_at",
	"parent_id", "body_preview",
	"branch_name", "commit_sha", "before_sha", "after_sha",
	"author_name", "author_email", "committer_name", "committer_email",
	"authored_at", "committed_at", "activity_url", "subject_state",
}

// aliasActivitySelect attaches canonical column aliases to the first active
// SELECT arm of the activity UNION ALL without altering column affinities.
func aliasActivitySelect(arm string, includeSearchCommitAuthor bool) string {
	selectIdx := strings.Index(arm, "SELECT ")
	if selectIdx < 0 {
		return arm
	}
	exprStart := selectIdx + len("SELECT ")
	fromIdx := -1
	depth := 0
	inQuote := false
	for i := exprStart; i < len(arm); i++ {
		switch arm[i] {
		case '\'':
			inQuote = !inQuote
		case '(':
			if !inQuote {
				depth++
			}
		case ')':
			if !inQuote {
				depth--
			}
		default:
			if !inQuote && depth == 0 && strings.HasPrefix(arm[i:], "\n\t\t\tFROM ") {
				fromIdx = i
			}
		}
		if fromIdx >= 0 {
			break
		}
	}
	if fromIdx < 0 {
		return arm
	}
	selectList := arm[exprStart:fromIdx]
	var exprs []string
	start := 0
	depth = 0
	inQuote = false
	for i := range len(selectList) {
		switch selectList[i] {
		case '\'':
			inQuote = !inQuote
		case '(':
			if !inQuote {
				depth++
			}
		case ')':
			if !inQuote {
				depth--
			}
		case ',':
			if !inQuote && depth == 0 {
				exprs = append(exprs, strings.TrimSpace(selectList[start:i]))
				start = i + 1
			}
		}
	}
	exprs = append(exprs, strings.TrimSpace(selectList[start:]))
	aliases := activityEventColumnAliases
	if includeSearchCommitAuthor {
		aliases = append(slices.Clone(aliases), "search_commit_author")
	}
	if len(exprs) != len(aliases) {
		panic(fmt.Sprintf("activity union arm column count %d != %d", len(exprs), len(aliases)))
	}
	aliased := make([]string, len(exprs))
	for i, expr := range exprs {
		aliased[i] = expr + " AS " + aliases[i]
	}
	return arm[:exprStart] + strings.Join(aliased, ", ") + arm[fromIdx:]
}

// activityEventOrder is the feed order. Tied branch commits sort by repository
// and branch, which indexing a branch again does not change, and then by the
// first-parent order that sync stored. source_order is zero for other sources.
var activityEventOrder = activityInstantSQL("created_at") + " DESC, source DESC, " +
	"CASE source WHEN 'bc' THEN repo_id END DESC, CASE source WHEN 'bc' THEN branch_name END DESC, " +
	"source_order DESC, source_id DESC"

// activityCursorCondition bounds rows by a cursor in activityEventOrder. idOp
// compares the row the cursor names. A branch commit's place is read from its row
// because indexing the branch again rewrites its order. When retention has deleted
// that row, every tied branch commit matches, so none is lost.
func activityCursorCondition(
	op, idOp string, at time.Time, source string, sourceID int64, args *[]any,
) string {
	bound := activityUntilSQL
	if op == ">" {
		bound = activityFromSQL
	}
	*args = append(*args, at.UTC(), at.UTC(), at.UTC(), source, source, sourceID)
	tied := "source_id " + idOp + " ?"
	if source == "bc" {
		*args = append(*args, sourceID)
		tied = "((repo_id, branch_name, source_order, source_id) " + idOp +
			" (SELECT repo_id, branch_name, observed_order, id FROM forge_branch_commits WHERE id = ?)" +
			" OR NOT EXISTS (SELECT 1 FROM forge_branch_commits WHERE id = ?))"
	}
	return fmt.Sprintf(
		"(%[3]s AND (%[4]s %[1]s ? OR (%[4]s = ? AND (source %[1]s ? OR (source = ? AND %[2]s)))))",
		op, tied, bound, activityInstantSQL("created_at"))
}

func activityEventsQuery(opts ListActivityOpts) (string, []any) {
	from, args := activityEventsFrom(opts)
	return from + " ORDER BY " + activityEventOrder + " LIMIT ?", append(args, activityLimit(opts.Limit))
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
		SELECT activity_type, source, source_id, source_order, repo_id, platform, platform_host,
		       platform_repo_id, bitbucket_repository_uuid, tangled_repository_did, repo_path, repo_owner, repo_name,
		       item_type, item_number, item_title,
		       item_url, item_state, author, item_author,
		       created_at, parent_id, substr(body_preview, 1, 201) AS body_preview,
		       branch_name, commit_sha, before_sha, after_sha,
		       author_name, author_email, committer_name, committer_email,
		       authored_at, committed_at, activity_url,
		       subject_state
		%[1]s
		)
		SELECT activity_type, source, source_id, repo_id, platform, platform_host,
		       platform_repo_id, bitbucket_repository_uuid, tangled_repository_did, repo_path, repo_owner, repo_name,
		       (SELECT r.is_private FROM forge_repos r WHERE r.id = page.repo_id),
		       COALESCE((SELECT r.web_url FROM forge_repos r WHERE r.id = page.repo_id), ''),
		       item_type, item_number, item_title,
		       item_url, item_state, `+displayAccount("page", "page.author")+`, `+displayAccount("page", "page.item_author")+`,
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
		ORDER BY %[6]s`,
		fromSQL, prActivityAtExpr("p"), issueActivityAtExpr("i"),
		activityPRCommitIdentitySQL(),
		activityBranchCommitIdentitySQL("page.repo_id", "page.commit_sha", "CASE WHEN page.author_name != '' THEN NULLIF(ce.author, '') END", "''"),
		activityEventOrder)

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
		keyID, keyUUID, keyDID := repositoryKeyColumns(&it.RepoKey)
		if err := rows.Scan(
			&it.ActivityType, &it.Source, &it.SourceID,
			&it.RepoID,
			&it.Platform, &it.PlatformHost, keyID, keyUUID, keyDID, &it.RepoPath,
			&it.RepoOwner, &it.RepoName, &it.RepoPrivate, &it.RepoWebURL,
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
		// The query reads one code point past the preview, so the cut sees it.
		it.BodyPreview = textcut.PrefixRunes(it.BodyPreview, 200)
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

	includePR := len(opts.ItemTypes) == 0 || slices.Contains(opts.ItemTypes, "pr")
	includeIssue := len(opts.ItemTypes) == 0 || slices.Contains(opts.ItemTypes, "issue")
	var prKeys, issueKeys []RepoItemNumber
	if opts.Keys != nil {
		for _, key := range opts.Keys {
			switch key.ItemType {
			case "pr":
				prKeys = append(prKeys, RepoItemNumber{RepoID: key.RepoID, Number: key.ItemNumber})
			case "issue":
				issueKeys = append(issueKeys, RepoItemNumber{RepoID: key.RepoID, Number: key.ItemNumber})
			}
		}
		if len(prKeys) == 0 {
			includePR = false
		}
		if len(issueKeys) == 0 {
			includeIssue = false
		}
	}
	if !includePR && !includeIssue {
		return nil, nil
	}

	var whereClauses []string
	var whereArgs []any
	if opts.Repo != "" {
		if cond := activityRepoFilterCondition(opts.RepoFilters, &whereArgs); cond != "" {
			whereClauses = append(whereClauses, cond)
		} else {
			host, pathKey := repoFilterHostAndPathKey(opts.Repo)
			if pathKey != "" {
				if host != "" {
					whereClauses = append(whereClauses, "platform_host = ?")
					whereArgs = append(whereArgs, host)
				}
				whereClauses = append(whereClauses, "repo_path_key = ?")
				whereArgs = append(whereArgs, pathKey)
			}
		}
	}
	if opts.AllowedRepoIDs != nil {
		cond := repoIDCondition("repo_id", opts.AllowedRepoIDs, &whereArgs)
		whereClauses = append(whereClauses, cond)
	}
	searchQuery := ParseSearchQuery(opts.Search)
	if len(searchQuery.Exclude) > 0 {
		excludeCond, excludeArgs := SearchQuery{Exclude: searchQuery.Exclude}.sqlCondition(func(term string, contains textContains) string {
			cond := contains("'#' || item_number || ' ' || item_title", "item_title", "item_author", displayAccount("unified", "unified.item_author"))
			if HasHashDigit(term) {
				cond += " OR " + contains("repo_path || '#' || item_number")
			}
			return cond + " OR " + activityAssigneeMatch(contains)
		})
		whereClauses = append(whereClauses, excludeCond)
		whereArgs = append(whereArgs, excludeArgs...)
	}
	if teamCond, teamArgs := searchQuery.teamAuthorCondition("unified.platform", "unified.platform_host", "unified.item_author"); teamCond != "" {
		whereClauses = append(whereClauses, teamCond)
		whereArgs = append(whereArgs, teamArgs...)
	}
	if opts.Author != "" {
		whereClauses = append(whereClauses, "LOWER(item_author) = LOWER(?)")
		whereArgs = append(whereArgs, opts.Author)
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
		opts.PullAttributes, opts.HideDrafts, opts.HideMergeQueued, opts.OnlyMergeQueued, opts.DeferredMergeItems, opts.WorkspaceItems,
		activityParents{since: opts.Since}, &whereArgs,
	); cond != "" {
		whereClauses = append(whereClauses, cond)
	}
	whereClauses = append(whereClauses, opts.clauses(activityParents{since: opts.Since}, &whereArgs)...)
	if opts.Unassigned {
		whereClauses = append(whereClauses, activityUnassignedCondition())
	}
	if opts.Assigned {
		whereClauses = append(whereClauses, notCondition(activityUnassignedCondition()))
	}
	if opts.ViewerLogins != nil {
		involvement := activityInvolvementCondition(opts.ViewerLogins, &whereArgs)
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
	var dateArgs []any
	if opts.Since != nil {
		dateClauses = append(dateClauses, "activity_at >= ?")
		dateArgs = append(dateArgs, opts.Since.UTC())
	}
	if opts.Before != nil {
		dateClauses = append(dateClauses, "(activity_at, repo_id, item_type, item_number) < (?, ?, ?, ?)")
		dateArgs = append(dateArgs, opts.Before.ActivityAt, opts.Before.RepoID, opts.Before.ItemType, opts.Before.ItemNumber)
	}
	dateWhere := ""
	if len(dateClauses) > 0 {
		dateWhere = "WHERE " + strings.Join(dateClauses, " AND ")
	}

	openOnly := opts.HideClosedMerged && !opts.OnlyClosedMerged
	useSignalIndex := opts.Keys == nil && !openOnly

	var armArgs []any
	var arms []string
	if includePR {
		var prConds []string
		if len(prKeys) > 0 {
			prConds = append(prConds, repoItemCondition("p", prKeys, &armArgs))
		}
		if openOnly {
			prConds = append(prConds, "p.state IN ('open', 'locked')")
		}
		if opts.Since != nil {
			prConds = append(prConds, activityWindowCondition("p", *opts.Since, &armArgs))
		}
		prConds = append(prConds, `NOT EXISTS (
			    SELECT 1 FROM forge_archive_items ai
			    WHERE ai.repo_id = p.repo_id
			      AND ai.item_type = 'merge_request'
			      AND ai.item_number = p.number
			      AND ai.lifecycle_state = 'removed_upstream'
			)`)
		if searchCond := activitySubjectArmSearchCondition("pr", "p", searchQuery, opts.SearchEventOpts, &armArgs); searchCond != "" {
			prConds = append(prConds, searchCond)
		}
		arms = append(arms, `
			SELECT r.id AS repo_id, r.platform, r.platform_host,
			       r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.repo_path,
			       r.owner AS repo_owner, r.name AS repo_name, r.repo_path_key,
			       'pr' AS item_type, p.number AS item_number, p.title AS item_title,
			       p.url AS item_url, p.state AS item_state, p.author AS item_author,
			       `+prActivitySubjectAtExpr("p", opts.ExcludeNotificationRecency)+` AS activity_at,
			       `+prEventLedgerRevisionExpr("p")+` AS event_ledger_revision
			FROM `+activitySubjectFrom("forge_merge_requests", "p", "idx_mr_repo_signal", opts.Since != nil, useSignalIndex)+`
			WHERE `+strings.Join(prConds, " AND "))
	}
	if includeIssue {
		var issueConds []string
		if len(issueKeys) > 0 {
			issueConds = append(issueConds, repoItemCondition("i", issueKeys, &armArgs))
		}
		if openOnly {
			issueConds = append(issueConds, "i.state IN ('open', 'locked')")
		}
		if opts.Since != nil {
			issueConds = append(issueConds, activityWindowCondition("i", *opts.Since, &armArgs))
		}
		issueConds = append(issueConds, `NOT EXISTS (
			    SELECT 1 FROM forge_archive_items ai
			    WHERE ai.repo_id = i.repo_id
			      AND ai.item_type = 'issue'
			      AND ai.item_number = i.number
			      AND ai.lifecycle_state = 'removed_upstream'
			)`)
		if searchCond := activitySubjectArmSearchCondition("issue", "i", searchQuery, opts.SearchEventOpts, &armArgs); searchCond != "" {
			issueConds = append(issueConds, searchCond)
		}
		arms = append(arms, `
			SELECT r.id AS repo_id, r.platform, r.platform_host,
			       r.platform_repo_id, r.bitbucket_repository_uuid, r.tangled_repository_did, r.repo_path,
			       r.owner AS repo_owner, r.name AS repo_name, r.repo_path_key,
			       'issue' AS item_type, i.number AS item_number, i.title AS item_title,
			       i.url AS item_url, i.state AS item_state, i.author AS item_author,
			       `+issueActivitySubjectAtExpr("i", opts.ExcludeNotificationRecency)+` AS activity_at,
			       `+issueEventLedgerRevisionExpr("i")+` AS event_ledger_revision
			FROM `+activitySubjectFrom("forge_issues", "i", "idx_issues_repo_signal", opts.Since != nil, useSignalIndex)+`
			WHERE `+strings.Join(issueConds, " AND "))
	}

	args := make([]any, 0, len(armArgs)+len(whereArgs)+len(dateArgs)+1)
	args = append(args, armArgs...)
	args = append(args, whereArgs...)
	args = append(args, dateArgs...)
	args = append(args, limit)
	query := `
		SELECT repo_id, platform, platform_host, platform_repo_id, bitbucket_repository_uuid, tangled_repository_did, repo_path,
		       repo_owner, repo_name,
		       (SELECT pr.is_private FROM forge_repos pr WHERE pr.id = repo_id),
		       item_type, item_number, item_title, item_url, item_state,
		       ` + displayAccount("subjects", "subjects.item_author") + `, activity_at, event_ledger_revision
		FROM (SELECT * FROM (` + strings.Join(arms, "\n\t\t\tUNION ALL") + `
		) unified
		` + where + `
		LIMIT -1) subjects
		` + dateWhere + `
		ORDER BY activity_at DESC, repo_id DESC, item_type DESC, item_number DESC
		LIMIT ?`

	rows, err := queryer.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list activity subjects: %w", err)
	}
	defer rows.Close()

	var subjects []ActivitySubject
	for rows.Next() {
		var subject ActivitySubject
		var activityAt string
		keyID, keyUUID, keyDID := repositoryKeyColumns(&subject.Subject.RepoKey)
		if err := rows.Scan(
			&subject.Subject.Key.RepoID,
			&subject.Subject.Platform,
			&subject.Subject.PlatformHost,
			keyID, keyUUID, keyDID,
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

// activityPREventRawTypes returns the forge_mr_events event_type values allowed
// by the caller's activity-type filter.
func activityPREventRawTypes(types []string) []string {
	all := []string{"issue_comment", "review_comment", "review", "commit", "force_push"}
	if len(types) == 0 {
		return all
	}
	out := make([]string, 0, len(all))
	if slices.Contains(types, "comment") {
		out = append(out, "issue_comment", "review_comment")
	}
	for _, raw := range []string{"review", "commit", "force_push"} {
		if slices.Contains(types, raw) {
			out = append(out, raw)
		}
	}
	return out
}

func sqlStringLiterals(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = "'" + v + "'"
	}
	return strings.Join(quoted, ", ")
}

// activitySubjectArmSearchCondition restricts one subject arm (PR or issue) to
// rows whose own fields or matching events satisfy searchQuery.Include. Keeping
// the event EXISTS inside each arm stops SQLite from running the full event
// union once per UNION ALL branch and scopes event lookups to filtered parents.
func activitySubjectArmSearchCondition(
	itemType, alias string, searchQuery SearchQuery, eventOpts *ListActivityOpts, args *[]any,
) string {
	if len(searchQuery.Include) == 0 {
		return ""
	}
	assigneeTerm := func(contains textContains) string {
		if itemType == "issue" {
			return " OR " + issueAssigneeMatch(contains)
		}
		return ""
	}
	subjectTerm := func(term string, contains textContains) string {
		cond := contains("'#' || "+alias+".number || ' ' || "+alias+".title", alias+".title", alias+".author", displayAccount("r", alias+".author"))
		if HasHashDigit(term) {
			cond += " OR " + contains("r.repo_path || '#' || "+alias+".number")
		}
		return cond + assigneeTerm(contains)
	}
	includeCond, includeArgs := SearchQuery{Include: searchQuery.Include}.sqlCondition(subjectTerm)
	branches := []string{includeCond}
	*args = append(*args, includeArgs...)
	if eventOpts == nil {
		return "(" + strings.Join(branches, " OR ") + ")"
	}

	eventSearch := SearchQuery{Include: searchQuery.Include, Exclude: searchQuery.Exclude}
	if itemType == "pr" {
		if prTypes := activityPREventRawTypes(eventOpts.Types); len(prTypes) > 0 {
			var evConds []string
			evConds = append(evConds, "e.merge_request_id = "+alias+".id", "e.repo_id = "+alias+".repo_id",
				"e.event_type IN ("+sqlStringLiterals(prTypes)+")")
			if eventOpts.Since != nil {
				evConds = append(evConds, "e.created_at >= ?")
				*args = append(*args, eventOpts.Since.UTC())
			}
			if eventOpts.OnlyBots {
				evConds = append(evConds, "NOT "+activityNotBotCondition("e.author"))
			} else if eventOpts.HideBots {
				evConds = append(evConds, activityNotBotCondition("e.author"))
			}
			if cond, condArgs := eventSearch.sqlCondition(func(term string, contains textContains) string {
				return subjectTerm(term, contains) + " OR " + contains("COALESCE(e.body, '')", "e.author", displayAccount("r", "e.author")) +
					" OR (r.platform = 'github' AND e.event_type = 'commit' AND " + contains(activityPRCommitIdentitySQL()) + ")"
			}); cond != "" {
				evConds = append(evConds, cond)
				*args = append(*args, condArgs...)
			}
			branches = append(branches, "EXISTS (SELECT 1 FROM forge_mr_events e WHERE "+strings.Join(evConds, " AND ")+")")
		}
	} else {
		if len(eventOpts.Types) == 0 || slices.Contains(eventOpts.Types, "comment") {
			var evConds []string
			evConds = append(evConds, "e.issue_id = "+alias+".id", "e.repo_id = "+alias+".repo_id",
				"e.event_type = 'issue_comment'")
			if eventOpts.Since != nil {
				evConds = append(evConds, "e.created_at >= ?")
				*args = append(*args, eventOpts.Since.UTC())
			}
			if eventOpts.OnlyBots {
				evConds = append(evConds, "NOT "+activityNotBotCondition("e.author"))
			} else if eventOpts.HideBots {
				evConds = append(evConds, activityNotBotCondition("e.author"))
			}
			if cond, condArgs := eventSearch.sqlCondition(func(term string, contains textContains) string {
				return subjectTerm(term, contains) + " OR " + contains("COALESCE(e.body, '')", "e.author", displayAccount("r", "e.author"))
			}); cond != "" {
				evConds = append(evConds, cond)
				*args = append(*args, condArgs...)
			}
			branches = append(branches, "EXISTS (SELECT 1 FROM forge_issue_events e WHERE "+strings.Join(evConds, " AND ")+")")
		}
	}

	if !eventOpts.ExcludeNotifications && (len(eventOpts.Types) == 0 || slices.Contains(eventOpts.Types, "notification")) {
		var ntfConds []string
		ntfConds = append(ntfConds,
			"n.item_type = '"+itemType+"'",
			"n.item_number = "+alias+".number",
			"n.reason != 'author'",
			"(n.repo_id = r.id OR (n.repo_id IS NULL AND r.platform = n.platform AND r.platform_host = n.platform_host AND r.owner_key = n.repo_owner AND r.name_key = n.repo_name))",
		)
		if eventOpts.Since != nil {
			ntfConds = append(ntfConds, "n.source_updated_at >= ?")
			*args = append(*args, eventOpts.Since.UTC())
		}
		if eventOpts.NotificationRepoFilters != nil {
			if scope := activityNotificationRepoFilterCondition(eventOpts.NotificationRepoFilters, args); scope != "" {
				ntfConds = append(ntfConds, scope)
			}
		}
		ntfAuthor := "COALESCE(NULLIF(" + alias + ".author, ''), n.item_author)"
		if eventOpts.OnlyBots {
			ntfConds = append(ntfConds, "NOT "+activityNotBotCondition(ntfAuthor))
		} else if eventOpts.HideBots {
			ntfConds = append(ntfConds, activityNotBotCondition(ntfAuthor))
		}
		ntfTitle := "COALESCE(NULLIF(" + alias + ".title, ''), n.subject_title)"
		if cond, condArgs := eventSearch.sqlCondition(func(term string, contains textContains) string {
			cond := contains("'#' || "+alias+".number || ' ' || "+ntfTitle, ntfTitle, "substr(n.reason, 1, 200)", ntfAuthor, displayAccount("r", ntfAuthor))
			if HasHashDigit(term) {
				cond += " OR " + contains("r.repo_path || '#' || "+alias+".number")
			}
			return cond + assigneeTerm(contains)
		}); cond != "" {
			ntfConds = append(ntfConds, cond)
			*args = append(*args, condArgs...)
		}
		branches = append(branches, "EXISTS (SELECT 1 FROM forge_notification_items n WHERE "+strings.Join(ntfConds, " AND ")+")")
	}

	return "(" + strings.Join(branches, " OR ") + ")"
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
			       p.author AS author, %[3]s AS created_at
			FROM `+activitySubjectFrom("forge_merge_requests", "p", "idx_mr_repo_signal", opts.Since != nil, true)+`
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
			FROM `+activitySubjectFrom("forge_issues", "i", "idx_issues_repo_signal", opts.Since != nil, true)+`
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
