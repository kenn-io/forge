package db

import (
	"strconv"
	"strings"
	"time"
)

// botAuthorCondition matches a pull request or issue author that is a bot account on its
// provider, as frontend/src/lib/utils/bot-author.ts decides: a -bot suffix anywhere, a [bot]
// suffix on GitHub, and a GitLab project or group access token user. SQLite has no REGEXP, so
// the GitLab pattern ^(project|group)_\d+_bot_[a-z0-9]+$ is matched in parts: the text between
// the prefix and the first "_bot_" must be digits, and the rest must be lowercase letters and
// digits. Like the browser it compares the lowercased login; SQLite lowers ASCII only.
func botAuthorCondition(authorExpr, providerExpr string) string {
	login := "lower(" + authorExpr + ")"
	gitlab := make([]string, 0, 2)
	for _, prefix := range []string{"project_", "group_"} {
		rest := "substr(" + login + ", " + strconv.Itoa(len(prefix)+1) + ")"
		at := "instr(" + rest + ", '_bot_')"
		gitlab = append(gitlab, "("+login+" GLOB '"+prefix+"[0-9]*_bot_?*'"+
			" AND substr("+rest+", 1, "+at+" - 1) NOT GLOB '*[^0-9]*'"+
			" AND substr("+rest+", "+at+" + 5) NOT GLOB '*[^a-z0-9]*')")
	}
	return "(" + login + " LIKE '%-bot'" +
		" OR (" + providerExpr + " = 'github' AND " + login + " LIKE '%[bot]')" +
		" OR (" + providerExpr + " = 'gitlab' AND (" + strings.Join(gitlab, " OR ") + ")))"
}

// loginKeySQL returns the text that identifies loginExpr's account. GitHub, GitLab, Forgejo, and
// Gitea never give two accounts names that differ only in case. Bitbucket Cloud logins are UUIDs,
// and Data Center can combine user directories, so those compare exactly. Only ASCII is lowered:
// logins are ASCII there, while commit events can store a git author name in any script.
// loginExpr appears twice in the result.
func loginKeySQL(loginExpr, platformExpr string) string {
	return "CASE WHEN " + platformExpr + " IN ('github', 'gitlab', 'forgejo', 'gitea') THEN LOWER(" + loginExpr + ") ELSE " + loginExpr + " END"
}

// labelConditions returns, for each name, a condition matching the pull request or issue whose
// id is idExpr when it carries a label of that name, ignoring case under full Unicode case
// folding, so the same label in different repositories is one choice.
func labelConditions(itemType, idExpr string, names []string, args *[]any) []string {
	table, column := "forge_merge_request_labels", "merge_request_id"
	if itemType == ItemTypeIssue {
		table, column = "forge_issue_labels", "issue_id"
	}
	conditions := make([]string, 0, len(names))
	for _, name := range names {
		conditions = append(conditions, `EXISTS (
			SELECT 1 FROM `+table+` il JOIN forge_labels l ON l.id = il.label_id
			WHERE il.`+column+` = `+idExpr+` AND `+casefoldSQLFunction+`(l.name) = `+casefoldSQLFunction+`(?)
		)`)
		*args = append(*args, name)
	}
	return conditions
}

// labelFilterConditions keeps the item whose id is idExpr when it carries every required label
// and none of the excluded ones.
func labelFilterConditions(itemType, idExpr string, required, excluded []string, args *[]any) []string {
	conditions := labelConditions(itemType, idExpr, required, args)
	for _, condition := range labelConditions(itemType, idExpr, excluded, args) {
		conditions = append(conditions, "NOT "+condition)
	}
	return conditions
}

// referencedByPRCondition matches an issue aliased alias that a pull request references.
func referencedByPRCondition(alias string) string {
	return `EXISTS (
			SELECT 1 FROM forge_issue_pr_references ref
			WHERE ref.issue_id = ` + alias + `.id
		)`
}

// ActivityItemFilters narrow Activity by the pull request or issue a row belongs to. A row whose
// parent has not synced fails a requirement and passes an exclusion.
type ActivityItemFilters struct {
	// Labels keeps rows whose parent carries every named label, ignoring case.
	Labels []string
	// ExcludeLabels drops rows whose parent carries any named label, ignoring case.
	ExcludeLabels []string
	// HideBotAuthoredIssues drops issue activity on issues a bot opened.
	HideBotAuthoredIssues bool
	// Starred keeps only rows whose parent is starred.
	Starred bool
	// ReferencedByPR and NotReferencedByPR keep only issue activity on issues a pull request
	// does or does not reference; other activity passes.
	ReferencedByPR    bool
	NotReferencedByPR bool
	// HasWorkspace and NoWorkspace keep only issue activity on issues with or without their own
	// workspace, which WorkspaceIssues names; other activity passes. Pull request activity
	// follows the has_workspace and no_workspace pull request attributes instead.
	HasWorkspace    bool
	NoWorkspace     bool
	WorkspaceIssues []RepoItemNumber
}

// activityParents names the pull requests and issues that a filter tests. One test can parse all CI
// checks of a pull request, so testing the whole history made filtered feeds take seconds.
type activityParents struct {
	// since limits them to the ones that can have activity in a feed's time window.
	since *time.Time
	// subjects limits them to the rows of the subjects table expression.
	subjects bool
}

// pulls returns a FROM clause over the pull requests, aliased p, that ends where a condition follows.
func (a activityParents) pulls(args *[]any) string {
	return a.from("forge_merge_requests", "p", "idx_mr_repo_signal", args)
}

// issues returns the same over the issues, aliased i.
func (a activityParents) issues(args *[]any) string {
	return a.from("forge_issues", "i", "idx_issues_repo_signal", args)
}

func (a activityParents) from(table, alias, signalIndex string, args *[]any) string {
	switch {
	case a.since != nil:
		return activitySubjectFrom(table, alias, signalIndex, true, true) +
			" WHERE " + activityWindowCondition(alias, *a.since, args) + " AND "
	case a.subjects:
		return table + " " + alias + " WHERE (" + alias + ".repo_id, " + alias + ".number) IN " +
			"(SELECT s.repo_id, s.item_number FROM subjects s) AND "
	default:
		return table + " " + alias + " WHERE "
	}
}

// clauses returns the conditions over an activity row's repo_id, item_type, and item_number.
func (f ActivityItemFilters) clauses(parents activityParents, args *[]any) []string {
	var clauses []string
	labels := func(names []string, operator string) string {
		pr := parents.pulls(args) + "(" + strings.Join(labelConditions(ItemTypePR, "p.id", names, args), operator) + ")"
		issue := parents.issues(args) + "(" + strings.Join(labelConditions(ItemTypeIssue, "i.id", names, args), operator) + ")"
		return "((item_type = 'pr' AND (repo_id, item_number) IN (SELECT p.repo_id, p.number FROM " + pr + ")) OR " +
			activityIssueMatches(issue) + ")"
	}
	if len(f.Labels) > 0 {
		clauses = append(clauses, labels(f.Labels, " AND "))
	}
	if len(f.ExcludeLabels) > 0 {
		clauses = append(clauses, notCondition(labels(f.ExcludeLabels, " OR ")))
	}
	if f.Starred {
		clauses = append(clauses,
			"(item_type, repo_id, item_number) IN (SELECT s.item_type, s.repo_id, s.number FROM forge_starred_items s)")
	}
	if f.HideBotAuthoredIssues {
		clauses = append(clauses, notCondition(activityIssueMatches(
			parents.issues(args)+"EXISTS (SELECT 1 FROM forge_repos br WHERE br.id = i.repo_id AND "+botAuthorCondition("i.author", "br.platform")+")")))
	}
	if f.ReferencedByPR {
		clauses = append(clauses, "(item_type != 'issue' OR "+activityIssueMatches(parents.issues(args)+referencedByPRCondition("i"))+")")
	}
	if f.NotReferencedByPR {
		clauses = append(clauses, notCondition(activityIssueMatches(parents.issues(args)+referencedByPRCondition("i"))))
	}
	if f.HasWorkspace || f.NoWorkspace {
		items := f.WorkspaceIssues
		if items == nil {
			items = []RepoItemNumber{}
		}
		matches := activityIssueMatches(parents.issues(args) + repoItemCondition("i", items, args))
		if f.HasWorkspace {
			clauses = append(clauses, "(item_type != 'issue' OR "+matches+")")
		} else {
			clauses = append(clauses, notCondition(matches))
		}
	}
	return clauses
}

// activityIssueMatches matches issue rows whose issue the query selects, given as its FROM clause
// with the issue aliased i.
func activityIssueMatches(from string) string {
	return "(item_type = 'issue' AND (repo_id, item_number) IN (SELECT i.repo_id, i.number FROM " + from + "))"
}
