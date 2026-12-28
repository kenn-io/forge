package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/shurcooL/githubv4"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

var errMergeBypassUnsupported = errors.New("GitHub merge rules are not readable on this host")

// Merge rules record how branch protection and repository rules treat the
// merge credential's merge of an open pull request. The empty value is
// unknown: not read, or the read failed.
const (
	MergeRulesClear             = "clear"
	MergeRulesBlocked           = "blocked"
	MergeRulesBlockedBypassable = "blocked_bypassable"
)

// gqlPullRequestMergeRulesQuery reads the viewer's merge state and whether it
// may merge over the rules that block it. GitHub computes both for the
// credential that asks: a ruleset can exempt that credential, or let it
// bypass, while blocking another.
type gqlPullRequestMergeRulesQuery struct {
	Repository struct {
		PullRequest *struct {
			MergeStateStatus      string
			ViewerCanMergeAsAdmin bool
		} `graphql:"pullRequest(number: $number)"`
	} `graphql:"repository(owner: $owner, name: $name)"`
}

// FetchPullRequestMergeRules reads how the rules treat the fetcher's
// credential merging a pull request, "" when GitHub has not computed the
// merge state or reports no such pull request. Hosts whose schema lacks the
// fields return errMergeBypassUnsupported without another request once
// rejected.
func (g *GraphQLFetcher) FetchPullRequestMergeRules(
	ctx context.Context, owner, name string, number int,
) (string, error) {
	status, canBypass, err := g.FetchPullRequestMergeState(ctx, owner, name, number)
	if err != nil {
		return "", err
	}
	return mergeRulesFor(status, canBypass), nil
}

// FetchPullRequestMergeState reads the fetcher's credential's merge state
// status for a pull request and whether it may merge over the rules, "" when
// GitHub reports no such pull request. Hosts whose schema lacks the fields
// return errMergeBypassUnsupported without another request once rejected.
func (g *GraphQLFetcher) FetchPullRequestMergeState(
	ctx context.Context, owner, name string, number int,
) (status string, canBypass bool, err error) {
	if g.mergeBypassRejected.Load() {
		return "", false, errMergeBypassUnsupported
	}
	ctx = tokenauth.WithGitHubOwner(ctx, owner)
	var q gqlPullRequestMergeRulesQuery
	if err := g.client.Query(ctx, &q, map[string]any{
		"owner":  githubv4.String(owner),
		"name":   githubv4.String(name),
		"number": githubv4.Int(number),
	}); err != nil {
		if isSchemaRejectionOf(err, "viewercanmergeasadmin") || isSchemaRejectionOf(err, "mergestatestatus") {
			slog.Warn("GraphQL rejected the merge rules fields, disabling merge rules reads for host",
				"host", g.host, "err", err,
			)
			g.mergeBypassRejected.Store(true)
			return "", false, errMergeBypassUnsupported
		}
		return "", false, fmt.Errorf(
			"fetch merge rules for %s/%s#%d: %w", owner, name, number, err,
		)
	}
	pr := q.Repository.PullRequest
	if pr == nil {
		return "", false, nil
	}
	return pr.MergeStateStatus, pr.ViewerCanMergeAsAdmin, nil
}

// mergeRulesFor maps the asking credential's merge state and bypass
// permission to merge rules, "" while GitHub has not computed the state.
func mergeRulesFor(mergeStateStatus string, canBypass bool) string {
	switch {
	case mergeStateStatus == "" || mergeStateStatus == "UNKNOWN":
		return ""
	case mergeStateStatus != "BLOCKED":
		return MergeRulesClear
	case canBypass:
		return MergeRulesBlockedBypassable
	default:
		return MergeRulesBlocked
	}
}

// openPullRequestMergeRulesPageSize keeps each page well inside GitHub's
// GraphQL timeout: GitHub computes mergeStateStatus per pull request, and a
// page of 100 can take several seconds.
const openPullRequestMergeRulesPageSize = 50

type gqlPullRequestMergeRules struct {
	Number                int
	MergeStateStatus      string
	ViewerCanMergeAsAdmin bool
}

// FetchOpenPullRequestMergeRules reads how the rules treat the fetcher's
// credential merging each open pull request of a repository, keyed by number.
// Pull requests whose merge state GitHub has not computed are left out. A
// failed page returns the pages read before it with the error.
func (g *GraphQLFetcher) FetchOpenPullRequestMergeRules(
	ctx context.Context, owner, name string,
) (map[int]string, error) {
	if g.mergeBypassRejected.Load() {
		return nil, errMergeBypassUnsupported
	}
	ctx = tokenauth.WithGitHubOwner(ctx, owner)
	prs, err := fetchGraphQLPullRequestPages[gqlPullRequestMergeRules](
		ctx, g.client, owner, name, openPullRequestMergeRulesPageSize, nil, nil, nil, true,
	)
	if err != nil && (isSchemaRejectionOf(err, "viewercanmergeasadmin") || isSchemaRejectionOf(err, "mergestatestatus")) {
		slog.Warn("GraphQL rejected the merge rules fields, disabling merge rules reads for host",
			"host", g.host, "err", err,
		)
		g.mergeBypassRejected.Store(true)
		return nil, errMergeBypassUnsupported
	}
	rules := make(map[int]string, len(prs))
	for _, pr := range prs {
		if r := mergeRulesFor(pr.node.MergeStateStatus, pr.node.ViewerCanMergeAsAdmin); r != "" {
			rules[pr.node.Number] = r
		}
	}
	if err != nil {
		return rules, fmt.Errorf("fetch open merge rules for %s/%s: %w", owner, name, err)
	}
	return rules, nil
}

// refreshMergeBypassAfterDetailSync records how the rules treat the merge
// credential's merge of a pull request, under the same conditions as the
// merge queue check that follows a detail sync. GitHub answers for the
// credential that asks, so the read uses the merge credential. Only a pull
// request the sync saw blocked is read; any other state, or a read that
// cannot run or fails, stores unknown so the view falls back to the synced
// state and never offers a bypass Forge has not seen GitHub allow. Pull
// request syncs never write this value, so they cannot flip it back.
func (s *Syncer) refreshMergeBypassAfterDetailSync(
	ctx context.Context, repo RepoRef, repoID int64, number int, syncErr *error,
) {
	ctx = withoutDegradedSyncTracking(ctx)
	if !detailSyncAdmitsFollowUpReads(ctx, repo, syncErr) {
		return
	}
	if repoID <= 0 || repoPlatform(repo) != platform.KindGitHub {
		return
	}
	mr, err := s.db.GetMergeRequestByRepoIDAndNumber(ctx, repoID, number)
	if err != nil || mr == nil {
		return
	}
	rules := ""
	if mr.State == db.MergeRequestStateOpen && mr.MergeableState == "blocked" {
		rules, _ = s.ReadMergeRules(ctx, repo, number)
	}
	if rules == mr.MergeRules {
		return
	}
	if err := s.db.UpdateMergeRequestMergeRules(ctx, repoID, number, rules); err != nil {
		slog.Error("store merge rules failed",
			"repo", repo.Owner+"/"+repo.Name, "number", number, "err", err)
		return
	}
	if s.onMergeBypassChanged != nil {
		s.onMergeBypassChanged(ctx, repoID, number)
	}
}

// refreshRepoMergeRules records, after a repository sync, the merge
// credential's rules for every open pull request the sync saw blocked. One
// paginated read covers the repository, so the merge button has the answer
// before anyone opens a pull request. A pull request whose merge state GitHub
// has not computed keeps its stored rules. A merge credential seen without
// merge permission cannot merge whatever the rules say, so it is not asked.
func (s *Syncer) refreshRepoMergeRules(ctx context.Context, repo RepoRef, repoID int64) {
	if repo.Archived || IsArchiveSyncBudgetContext(ctx) || repoPlatform(repo) != platform.KindGitHub {
		return
	}
	if row, err := s.db.GetRepoByID(ctx, repoID); err != nil || row == nil || !row.ViewerCanMerge {
		return
	}
	stored, err := s.db.ListBlockedOpenMergeRequestRules(ctx, repoID)
	if err != nil || len(stored) == 0 {
		return
	}
	fetcher, _ := s.mergeCredentialFetcher(ctx, repo)
	if fetcher == nil {
		return
	}
	read, err := fetcher.FetchOpenPullRequestMergeRules(ctx, repo.Owner, repo.Name)
	if err != nil && !errors.Is(err, errMergeBypassUnsupported) {
		logSyncFailure(ctx, slog.LevelWarn, "merge rules read failed", err,
			"repo", repo.Owner+"/"+repo.Name)
	}
	for number, rules := range read {
		if previous, blocked := stored[number]; !blocked || previous == rules {
			continue
		}
		if err := s.db.UpdateMergeRequestMergeRules(ctx, repoID, number, rules); err != nil {
			slog.Error("store merge rules failed",
				"repo", repo.Owner+"/"+repo.Name, "number", number, "err", err)
			continue
		}
		if s.onMergeBypassChanged != nil {
			s.onMergeBypassChanged(ctx, repoID, number)
		}
	}
}

// ReadMergeRules asks GitHub, as the merge credential, how the rules treat
// its merge of the pull request. It returns "" when the answer is
// unavailable, and readable false when this host can never answer: no
// GraphQL credential is configured or its schema lacks the fields.
func (s *Syncer) ReadMergeRules(ctx context.Context, repo RepoRef, number int) (rules string, readable bool) {
	status, canBypass, readable := s.readMergeState(ctx, repo, number)
	return mergeRulesFor(status, canBypass), readable
}

// ReadMergeStateStatus asks GitHub, as the merge credential, for its merge
// state status of the pull request, such as CLEAN or BEHIND. ReadMergeRules
// folds every status but BLOCKED into clear; a caller that must not merge
// over any requirement reads the status itself. It returns "" when the answer
// is unavailable, and readable false like ReadMergeRules.
func (s *Syncer) ReadMergeStateStatus(ctx context.Context, repo RepoRef, number int) (status string, readable bool) {
	status, _, readable = s.readMergeState(ctx, repo, number)
	return status, readable
}

func (s *Syncer) readMergeState(
	ctx context.Context, repo RepoRef, number int,
) (status string, canBypass, readable bool) {
	fetcher, configured := s.mergeCredentialFetcher(ctx, repo)
	if fetcher == nil {
		return "", false, configured
	}
	status, canBypass, err := fetcher.FetchPullRequestMergeState(ctx, repo.Owner, repo.Name, number)
	if errors.Is(err, errMergeBypassUnsupported) {
		return "", false, false
	}
	if err != nil {
		logSyncFailure(ctx, slog.LevelWarn, "merge rules read failed", err,
			"repo", repo.Owner+"/"+repo.Name, "number", number)
	}
	return status, canBypass, true
}

// mergeCredentialFetcher returns a GraphQL fetcher for the credential that
// merges: the route's separate write credential when it has one, otherwise
// the read credential, which then also merges. It returns nil when that
// credential's GraphQL quota does not allow a read, and configured false when
// there is no such credential; it never substitutes the read credential for
// a separate write credential.
func (s *Syncer) mergeCredentialFetcher(ctx context.Context, repo RepoRef) (_ *GraphQLFetcher, configured bool) {
	if router := s.hosts().routers[repoHost(repo)]; router != nil {
		if write, err := router.WriteFetcherForRepo(repo.Owner, repo.Name); err == nil && write != nil {
			return s.mergeQueueWriteFetcher(ctx, repo), true
		}
	}
	fetcher := s.fetcherForContext(ctx, repo)
	if fetcher == nil {
		return nil, false
	}
	if !s.graphQLReadAllowed(ctx, repo, fetcher) {
		return nil, true
	}
	return fetcher, true
}

// detailSyncAdmitsFollowUpReads reports whether a finished detail sync may
// run the per-pull-request reads that follow it. A sync that failed for
// anything but its diff, an archived repository, and archive budget work run
// none.
func detailSyncAdmitsFollowUpReads(ctx context.Context, repo RepoRef, syncErr *error) bool {
	if *syncErr != nil {
		if _, onlyDiffFailed := (*syncErr).(*DiffSyncError); !onlyDiffFailed { //nolint:errorlint // joined hard failures must not count as synced
			return false
		}
	}
	return !repo.Archived && !IsArchiveSyncBudgetContext(ctx)
}

// isSchemaRejectionOf reports whether err is GraphQL schema validation
// rejecting the named field (lowercased) rather than a transient failure.
func isSchemaRejectionOf(err error, field string) bool {
	message := strings.ToLower(err.Error())
	if !strings.Contains(message, field) {
		return false
	}
	for _, phrase := range []string{
		"doesn't exist on type",
		"does not exist on type",
		"cannot query field",
		"unknown field",
	} {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}
