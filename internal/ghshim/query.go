// Package ghshim implements the deliberately narrow gh JSON compatibility contract.
package ghshim

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

// Query contains only combinations whose semantics match gh. Unknown flags and
// fields must delegate the entire original invocation, never a partial result.
type Query struct {
	Command string   `json:"command"`
	Host    string   `json:"host"`
	Owner   string   `json:"owner"`
	Repo    string   `json:"repo"`
	Number  int      `json:"number"`
	State   string   `json:"state"`
	Head    string   `json:"head"`
	Base    string   `json:"base"`
	Limit   int      `json:"limit"`
	Fields  []string `json:"fields"`
}

const (
	// Fields lists every gh pr --json field Forge can encode with exact gh schema parity.
	Fields = "additions,baseRefName,baseRefOid,body,changedFiles,closed,closedAt,createdAt,deletions,fullDatabaseId,headRefName,headRefOid,id,isCrossRepository,isDraft,labels,mergeCommit,mergedAt,number,state,title,updatedAt,url"
	// IssueFields lists every gh issue --json field Forge can encode with exact gh schema parity.
	IssueFields = "body,closed,closedAt,createdAt,id,labels,number,state,title,updatedAt,url"
)

var (
	allowedPRFields    = strings.Split(Fields, ",")
	allowedIssueFields = strings.Split(IssueFields, ",")
)

// ghCommit mirrors cli/cli's api.Commit JSON layout.
type ghCommit struct {
	OID string `json:"oid"`
}

// ghLabel mirrors cli/cli's api.IssueLabel JSON layout and field declaration order.
type ghLabel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Color       string `json:"color"`
}

func Parse(args []string) (Query, string, bool) {
	q := Query{State: "open", Limit: 30}
	if len(args) < 2 {
		return q, "", false
	}
	switch args[0] {
	case "pr":
		switch args[1] {
		case "list", "ls":
			q.Command = "list"
		case "view":
			q.Command = "view"
		default:
			return q, "", false
		}
	case "issue":
		if args[1] != "view" {
			return q, "", false
		}
		q.Command = "issue_view"
	default:
		return q, "", false
	}

	flags := pflag.NewFlagSet("gh", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var repo string
	flags.StringVarP(&repo, "repo", "R", "", "")
	flags.StringSliceVar(&q.Fields, "json", nil, "")
	if q.Command == "list" {
		flags.StringVarP(&q.State, "state", "s", "open", "")
		flags.StringVarP(&q.Head, "head", "H", "", "")
		flags.StringVarP(&q.Base, "base", "B", "", "")
		flags.IntVarP(&q.Limit, "limit", "L", 30, "")
	}
	if flags.Parse(args[2:]) != nil {
		return q, repo, false
	}
	if q.Command == "view" || q.Command == "issue_view" {
		if flags.NArg() != 1 {
			return q, repo, false
		}
		number, ok := parsePositiveNumber(flags.Arg(0))
		if !ok {
			return q, repo, false
		}
		q.Number = number
	} else if flags.NArg() != 0 {
		return q, repo, false
	}
	return q, repo, q.Valid()
}

func (q Query) Valid() bool {
	var allowed []string
	switch q.Command {
	case "list":
		if q.Number != 0 {
			return false
		}
		allowed = allowedPRFields
	case "view":
		if q.Number <= 0 || q.Head != "" || q.Base != "" {
			return false
		}
		allowed = allowedPRFields
	case "issue_view":
		if q.Number <= 0 || q.Head != "" || q.Base != "" {
			return false
		}
		allowed = allowedIssueFields
	default:
		return false
	}
	if q.Limit < 1 || q.Limit > 1000 || !slices.Contains([]string{"open", "closed", "merged", "all"}, q.State) {
		return false
	}
	if len(q.Fields) == 0 {
		return false
	}
	for _, field := range q.Fields {
		if !slices.Contains(allowed, field) {
			return false
		}
	}
	return true
}

// Encode mirrors cli/cli's api.PullRequest.ExportData and jsonExporter.Write:
// sorted top-level keys, declaration-ordered nested structs, literal HTML
// characters, null optional values, UTC RFC3339 timestamps, and one newline.
func Encode(q Query, repo db.Repo, pulls []db.MergeRequest) ([]byte, error) {
	if q.Command != "list" && q.Command != "view" {
		return nil, errors.New("unsupported pull request command")
	}
	rows := make([]map[string]any, 0, len(pulls))
	for _, pr := range pulls {
		row := make(map[string]any, len(q.Fields))
		for _, field := range q.Fields {
			val, ok := pullFieldValue(repo, pr, field)
			if !ok {
				return nil, errors.New("requested field is not stored")
			}
			row[field] = val
		}
		rows = append(rows, row)
	}
	var value any = rows
	if q.Command == "view" {
		if len(rows) != 1 {
			return nil, io.EOF
		}
		value = rows[0]
	}
	return marshalGHJSON(value)
}

// EncodeIssue mirrors cli/cli's api.Issue.ExportData and jsonExporter.Write.
func EncodeIssue(q Query, issue db.Issue) ([]byte, error) {
	if q.Command != "issue_view" {
		return nil, errors.New("unsupported issue command")
	}
	row := make(map[string]any, len(q.Fields))
	for _, field := range q.Fields {
		val, ok := issueFieldValue(issue, field)
		if !ok {
			return nil, errors.New("requested field is not stored")
		}
		row[field] = val
	}
	return marshalGHJSON(row)
}

func marshalGHJSON(value any) ([]byte, error) {
	data, err := json.Marshal(
		value,
		json.Deterministic(true),
		jsontext.EscapeForJS(true),
		jsontext.AllowInvalidUTF8(true),
	)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func pullFieldValue(repo db.Repo, pr db.MergeRequest, field string) (any, bool) {
	state, stateOK := pullState(pr)
	switch field {
	case "number":
		if pr.Number <= 0 {
			return nil, false
		}
		return pr.Number, true
	case "title":
		if strings.TrimSpace(pr.Title) == "" {
			return nil, false
		}
		return pr.Title, true
	case "body":
		return pr.Body, true
	case "state":
		if !stateOK {
			return nil, false
		}
		return strings.ToUpper(string(state)), true
	case "closed":
		if !stateOK {
			return nil, false
		}
		return state != db.MergeRequestStateOpen, true
	case "url":
		if pr.URL == "" {
			return nil, false
		}
		return pr.URL, true
	case "id":
		if pr.PlatformExternalID == "" {
			return nil, false
		}
		return pr.PlatformExternalID, true
	case "fullDatabaseId":
		if pr.PlatformID <= 0 {
			return nil, false
		}
		return strconv.FormatInt(pr.PlatformID, 10), true
	case "isDraft":
		return pr.IsDraft, true
	case "isCrossRepository":
		if pr.HeadRepoIdentityStale || repo.Owner == "" || repo.Name == "" {
			return nil, false
		}
		switch platform.ClassifyHeadRepo(repo.Platform, repo.PlatformHost, repo.Owner, repo.Name, pr.HeadRepoCloneURL) {
		case platform.HeadRepoKindSameRepo:
			return false, true
		case platform.HeadRepoKindFork:
			return true, true
		default:
			return nil, false
		}
	case "headRefName":
		if pr.HeadBranch == "" {
			return nil, false
		}
		return pr.HeadBranch, true
	case "headRefOid":
		if pr.PlatformHeadSHA == "" {
			return nil, false
		}
		return pr.PlatformHeadSHA, true
	case "baseRefName":
		if pr.BaseBranch == "" {
			return nil, false
		}
		return pr.BaseBranch, true
	case "baseRefOid":
		if pr.PlatformBaseSHA == "" {
			return nil, false
		}
		return pr.PlatformBaseSHA, true
	case "additions":
		if !diffStatsKnown(pr) {
			return nil, false
		}
		return pr.Additions, true
	case "deletions":
		if !diffStatsKnown(pr) {
			return nil, false
		}
		return pr.Deletions, true
	case "changedFiles":
		if pr.FilesChanged == nil || *pr.FilesChanged < 0 {
			return nil, false
		}
		return *pr.FilesChanged, true
	case "mergeCommit":
		if !stateOK {
			return nil, false
		}
		if state != db.MergeRequestStateMerged {
			return (*ghCommit)(nil), true
		}
		if pr.MergeCommitSHA == "" {
			return nil, false
		}
		return &ghCommit{OID: pr.MergeCommitSHA}, true
	case "labels":
		return encodeLabels(pr.Labels)
	case "createdAt":
		if pr.CreatedAt.IsZero() {
			return nil, false
		}
		return pr.CreatedAt.UTC(), true
	case "updatedAt":
		if pr.UpdatedAt.IsZero() {
			return nil, false
		}
		return pr.UpdatedAt.UTC(), true
	case "closedAt":
		if !stateOK {
			return nil, false
		}
		if state == db.MergeRequestStateOpen {
			if pr.ClosedAt != nil {
				return nil, false
			}
			return (*time.Time)(nil), true
		}
		if pr.ClosedAt == nil || pr.ClosedAt.IsZero() {
			return nil, false
		}
		return utcTimePtr(pr.ClosedAt), true
	case "mergedAt":
		if !stateOK {
			return nil, false
		}
		if state == db.MergeRequestStateMerged {
			if pr.MergedAt == nil || pr.MergedAt.IsZero() {
				return nil, false
			}
			return utcTimePtr(pr.MergedAt), true
		}
		return (*time.Time)(nil), true
	default:
		return nil, false
	}
}

func issueFieldValue(issue db.Issue, field string) (any, bool) {
	state, stateOK := issueState(issue)
	switch field {
	case "number":
		if issue.Number <= 0 {
			return nil, false
		}
		return issue.Number, true
	case "title":
		if strings.TrimSpace(issue.Title) == "" {
			return nil, false
		}
		return issue.Title, true
	case "body":
		return issue.Body, true
	case "state":
		if !stateOK {
			return nil, false
		}
		return state, true
	case "closed":
		if !stateOK {
			return nil, false
		}
		return state != "OPEN", true
	case "url":
		if issue.URL == "" {
			return nil, false
		}
		return issue.URL, true
	case "id":
		if issue.PlatformExternalID == "" {
			return nil, false
		}
		return issue.PlatformExternalID, true
	case "labels":
		return encodeLabels(issue.Labels)
	case "createdAt":
		if issue.CreatedAt.IsZero() {
			return nil, false
		}
		return issue.CreatedAt.UTC(), true
	case "updatedAt":
		if issue.UpdatedAt.IsZero() {
			return nil, false
		}
		return issue.UpdatedAt.UTC(), true
	case "closedAt":
		if !stateOK {
			return nil, false
		}
		if state == "OPEN" {
			if issue.ClosedAt != nil {
				return nil, false
			}
			return (*time.Time)(nil), true
		}
		if issue.ClosedAt == nil || issue.ClosedAt.IsZero() {
			return nil, false
		}
		return utcTimePtr(issue.ClosedAt), true
	default:
		return nil, false
	}
}

func encodeLabels(labels []db.Label) ([]ghLabel, bool) {
	out := make([]ghLabel, 0, len(labels))
	for _, label := range labels {
		if label.PlatformExternalID == "" || label.Name == "" {
			return nil, false
		}
		out = append(out, ghLabel{
			ID:          label.PlatformExternalID,
			Name:        label.Name,
			Description: label.Description,
			Color:       label.Color,
		})
	}
	return out, true
}

func diffStatsKnown(pr db.MergeRequest) bool {
	if pr.Additions < 0 || pr.Deletions < 0 {
		return false
	}
	return pr.FilesChanged != nil || pr.Additions > 0 || pr.Deletions > 0
}

func utcTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	utc := t.UTC()
	return &utc
}

func parsePositiveNumber(raw string) (int, bool) {
	if raw == "" || raw[0] < '1' || raw[0] > '9' {
		return 0, false
	}
	for i := 1; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(raw)
	return n, err == nil && n > 0
}

// pullState treats a stored merge time as merged, as the rest of Forge does:
// rows normalized without the provider's merged flag keep a closed state.
func pullState(pr db.MergeRequest) (db.MergeRequestState, bool) {
	if pr.MergedAt != nil && !pr.MergedAt.IsZero() {
		return db.MergeRequestStateMerged, true
	}
	switch pr.State {
	case db.MergeRequestStateOpen, db.MergeRequestStateClosed, db.MergeRequestStateMerged:
		return pr.State, true
	default:
		return "", false
	}
}

func issueState(issue db.Issue) (string, bool) {
	switch strings.ToLower(issue.State) {
	case "open":
		return "OPEN", true
	case "closed":
		return "CLOSED", true
	default:
		return "", false
	}
}
