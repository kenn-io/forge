package github

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/telemetry"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

// RefreshMRCIStatusOnProvider fetches only CI checks for a PR's head SHA and
// persists the derived CI fields. It intentionally skips the heavier PR detail
// sync path (timeline, diff, review, and body refreshes).
func (s *Syncer) RefreshMRCIStatusOnProvider(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	number int,
	headSHA string,
) ([]string, error) {
	if headSHA == "" {
		return nil, nil
	}
	if repoPlatform(repo) == platform.KindGitHub {
		stored, err := s.db.GetMergeRequestByRepoIDAndNumber(ctx, repoID, number)
		if err != nil {
			return nil, fmt.Errorf("get MR #%d: %w", number, err)
		}
		if stored == nil {
			stored = &db.MergeRequest{RepoID: repoID, Number: number}
		}
		stored.PlatformHeadSHA = headSHA
		read, err := s.fetchGitHubCIStatus(ctx, repo, number, ciRulesBranch(stored), headSHA)
		if err != nil {
			return nil, err
		}
		if _, err := s.storeGitHubCI(ctx, stored, 0, read); err != nil {
			return nil, err
		}
		if read.Warning != "" {
			return []string{read.Warning}, nil
		}
		return nil, nil
	}

	ciReader, err := s.ciReaderFor(repo)
	if err != nil {
		if errors.Is(err, platform.ErrUnsupportedCapability) {
			return nil, nil
		}
		return nil, fmt.Errorf("resolve CI reader for %s/%s: %w", repo.Owner, repo.Name, err)
	}
	requestedAt := s.nowUTC()
	checks, err := listMergeRequestCIChecks(ctx, ciReader, repo, number, headSHA)
	if err != nil {
		if errors.Is(err, platform.ErrUnsupportedCapability) {
			return nil, nil
		}
		logSyncFailure(ctx, slog.LevelWarn, "list CI checks failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		return []string{ciRefreshWarning}, nil
	}
	dbChecks := platformdb.DBCIChecks(checks)
	if dbChecks == nil {
		dbChecks = []db.CICheck{}
	}
	ciJSON, _ := json.Marshal(dbChecks)
	ciStatus := deriveCIStatusFromChecks(dbChecks)
	if err := s.db.UpdateMRCIStatusForHead(
		ctx, repoID, number, headSHA,
		ciStatus, string(ciJSON), ciHasPending(string(ciJSON)),
		&requestedAt,
	); err != nil {
		return nil, fmt.Errorf("update CI status for MR #%d: %w", number, err)
	}
	return nil, nil
}

// listMergeRequestCIChecks asks for the merge request's own CI where the
// provider can report it, and for the head commit's CI otherwise.
func listMergeRequestCIChecks(
	ctx context.Context, reader platform.CIReader, repo RepoRef, number int, headSHA string,
) ([]platform.CICheck, error) {
	if mrReader, ok := reader.(platform.MergeRequestCIReader); ok {
		return mrReader.ListMergeRequestCIChecks(ctx, platformRepoRef(repo), number, headSHA)
	}
	return reader.ListCIChecks(ctx, platformRepoRef(repo), headSHA)
}

// RefreshMRCIStatusForRepository refreshes CI only while repo still owns its
// captured route. Delayed background work uses this entry point so route reuse
// cannot write a replacement repository's provider response under repoID.
func (s *Syncer) RefreshMRCIStatusForRepository(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	number int,
	headSHA string,
) ([]string, error) {
	return s.RefreshMRCIStatusOnProvider(ctx, repo, repoID, number, headSHA)
}

// refreshCIStatusSnapshot reads and stores the CI of mr, the parent stored at
// expectedRevision. It reports false, so the detail stays due, when another
// parent snapshot won while CI was in flight or when the base branch's rules are
// still outstanding.
func (s *Syncer) refreshCIStatusSnapshot(
	ctx context.Context,
	repo RepoRef,
	expectedRevision int64,
	mr *db.MergeRequest,
) (bool, error) {
	if mr.PlatformHeadSHA == "" {
		return true, nil
	}
	read, err := s.fetchGitHubCIStatus(ctx, repo, mr.Number, ciRulesBranch(mr), mr.PlatformHeadSHA)
	if err != nil {
		return false, err
	}
	settled, err := s.storeGitHubCI(ctx, mr, expectedRevision, read)
	if errors.Is(err, db.ErrRepositoryIdentityChanged) {
		return false, nil
	}
	return settled != nil, err
}

// storeGitHubCI applies read to the row stored now for mr, the pull request it
// was made for. It returns the row, or nil when nothing settled: the pull request
// has since changed head, base, or state, another snapshot replaced revision
// (unless that is 0), or the branch's rules are still outstanding.
func (s *Syncer) storeGitHubCI(
	ctx context.Context, mr *db.MergeRequest, revision int64, read ciRead,
) (*db.MergeRequest, error) {
	var settled *db.MergeRequest
	err := s.db.UpdateMergeRequestCI(ctx, mr.RepoID, mr.Number, func(row *db.MergeRequest) bool {
		if row.PlatformHeadSHA != mr.PlatformHeadSHA || ciRulesBranch(row) != ciRulesBranch(mr) ||
			(revision != 0 && row.SnapshotRevision != revision) {
			return false
		}
		write := read.applyTo(row)
		if !ciRulesUnread(row) {
			settled = row
		}
		return write
	})
	if err != nil {
		return nil, fmt.Errorf("store CI of MR #%d: %w", mr.Number, err)
	}
	return settled, nil
}

// ciRefreshCalls is what one GitHub CI read costs: check runs, combined status,
// workflow runs, branch rules, and branch protection.
const ciRefreshCalls = 5

const ciRefreshWarning = "Could not refresh CI checks; showing last known status."

// ciRead is what one read says about the CI of a head commit.
type ciRead struct {
	// Checks are the checks the provider reported, or nil when it reported none
	// because the request failed. After a full read they also hold the entries the
	// branch's rules add.
	Checks []db.CICheck
	// Full reports that the read applied the branch's rules. Status is then the
	// overall status.
	Full   bool
	Status string
	// Warning is set when a request failed.
	Warning string
	// Refused reports that the credential may not read the commit's checks.
	Refused bool
	// RequestedAt is when the check-runs request was sent.
	RequestedAt time.Time
}

// applyTo combines the read with row, the stored pull request it is for, and
// reports whether row changed. Requirements that a partial read cannot see stay
// from the stored checks. While the branch's rules are unread only a full read
// can make CI pass, but a reported failure counts at once. A failed read leaves
// CI that is already settled alone.
func (r ciRead) applyTo(row *db.MergeRequest) bool {
	unread := ciRulesUnread(row)
	if r.Warning != "" && !unread {
		return false
	}
	checks, status := r.Checks, r.Status
	if !r.Full {
		stored := decodeCIChecks(row.CIChecksJSON)
		if checks == nil {
			checks = stored
		} else {
			checks = carryBlockingChecks(stored, checks, unread)
		}
		status = deriveCIStatusFromChecks(checks)
	}
	row.CIChecksJSON = ""
	if len(checks) > 0 {
		encoded, _ := json.Marshal(checks)
		row.CIChecksJSON = string(encoded)
	}
	row.CIStatus, row.CIObservedAt = status, &r.RequestedAt
	row.CIHadPending = row.CIHadPending || ciHasPending(row.CIChecksJSON)
	// A credential that may not read checks never learns the rules, so it stops
	// waiting for them.
	if unread && !r.Full && !r.Refused {
		holdCIForUnreadRules(row)
	}
	return true
}

// ciRulesBranch is the branch whose rules a CI read applies. Only an open PR
// has one: today's rules say nothing about what a closed or merged PR needed.
func ciRulesBranch(mr *db.MergeRequest) string {
	if mr == nil || mr.State != db.MergeRequestStateOpen {
		return ""
	}
	return mr.BaseBranch
}

// ciRulesUnread reports a GitHub pull request that changed base or reopened and
// whose CI no read has observed since. Its status is pending, or failure when a
// stored check failed, because the base branch's rules are outstanding, so only a
// CI read may replace it.
func ciRulesUnread(mr *db.MergeRequest) bool {
	return mr.State == db.MergeRequestStateOpen && mr.CIStatus != "" && mr.CIObservedAt == nil
}

// holdCIForUnreadRules marks the rules of mr's base branch as unread. A check
// that failed on this head stays failed under any rules.
func holdCIForUnreadRules(mr *db.MergeRequest) {
	mr.CIStatus, mr.CIObservedAt = "pending", nil
	if deriveCIStatusFromChecks(decodeCIChecks(mr.CIChecksJSON)) == "failure" {
		mr.CIStatus = "failure"
	}
}

func decodeCIChecks(checksJSON string) []db.CICheck {
	var checks []db.CICheck
	if err := json.Unmarshal([]byte(checksJSON), &checks); err != nil {
		return nil
	}
	return checks
}

func (s *Syncer) fetchGitHubCIStatus(
	ctx context.Context,
	repo RepoRef,
	number int,
	baseBranch, headSHA string,
) (ciRead, error) {
	// Fetch both sources. A failed request gives a partial read, which never
	// replaces settled CI.
	client, err := s.clientFor(repo)
	if err != nil {
		return ciRead{}, fmt.Errorf("resolve client for %s/%s: %w", repo.Owner, repo.Name, err)
	}
	requestedAt := s.nowUTC()
	checkRuns, err := client.ListCheckRunsForRef(ctx, repo.Owner, repo.Name, headSHA)
	if err != nil {
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
		logSyncFailure(ctx, slog.LevelWarn, "list check runs failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		return ciRead{Warning: ciRefreshWarning, Refused: platformgithub.IsAccessRefusal(err), RequestedAt: requestedAt}, nil
	}

	combined, err := client.GetCombinedStatus(ctx, repo.Owner, repo.Name, headSHA)
	if err != nil {
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
		logSyncFailure(ctx, slog.LevelWarn, "get combined status failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		read := ciRead{Warning: ciRefreshWarning, Refused: platformgithub.IsAccessRefusal(err), RequestedAt: requestedAt}
		if !read.Refused {
			read.Checks = dbCIChecks(platformgithub.NormalizeCIChecks(platform.RepoRef{}, checkRuns, nil, nil))
		}
		return read, nil
	}

	// The reported checks are complete even when a request below fails.
	warning := ""
	var required platformgithub.RequiredChecks
	if baseBranch != "" {
		required, err = client.GetRequiredChecks(ctx, repo.Owner, repo.Name, baseBranch)
		if err != nil {
			s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
			logSyncFailure(ctx, slog.LevelWarn, "get required checks failed", err,
				"repo", repo.Owner+"/"+repo.Name,
				"number", number,
			)
			warning = ciRefreshWarning
		}
	}

	workflowRuns, err := client.ListAllWorkflowRunsForHeadSHA(ctx, repo.Owner, repo.Name, headSHA)
	switch {
	case platformgithub.IsAccessRefusal(err):
		// A refused list says nothing about which required workflows ran.
		required.WorkflowPaths = nil
	case err != nil:
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
		logSyncFailure(ctx, slog.LevelWarn, "list workflow runs for CI failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		warning = ciRefreshWarning
	}

	checkRuns = platformgithub.WithoutReplacedRuns(checkRuns, workflowRuns)
	checks := platformgithub.NormalizeCIChecks(platform.RepoRef{}, checkRuns, combined, workflowRuns)
	if warning != "" {
		return ciRead{Checks: dbCIChecks(checks), Warning: warning, RequestedAt: requestedAt}, nil
	}
	s.observeSync(ctx, repo, telemetry.SyncSourceChecks, nil)
	checks = platformgithub.WithBlockingChecks(checks, checkRuns, required, workflowRuns)
	return ciRead{
		Checks:      dbCIChecks(checks),
		Full:        true,
		Status:      platformgithub.DeriveOverallCIStatus(checks, combined),
		RequestedAt: requestedAt,
	}, nil
}

// carryBlockingChecks keeps what only the REST read knows across a GraphQL
// rollup write for the same head: the rollup has no entry for a check that
// never reported or a run that created no check, and no required flag. A
// rollup entry of the same name replaces the placeholder of a required context.
// A failed run and a required workflow stay until a REST read clears them,
// because an entry's name says nothing about which workflow it belongs to. With
// keepFailures, a failed check that the rollup does not list stays too.
func carryBlockingChecks(stored, rollup []db.CICheck, keepFailures bool) []db.CICheck {
	required := make(map[string]bool, len(stored))
	for _, check := range stored {
		if !awaitsWorkflow(check) {
			required[check.Name] = check.Required
		}
	}
	reported := make(map[string]bool, len(rollup))
	for i := range rollup {
		reported[rollup[i].Name] = true
		rollup[i].Required = required[rollup[i].Name]
	}
	for _, check := range stored {
		blocking := check.Origin == platform.CICheckOriginRequiredRule ||
			(keepFailures && deriveCIStatusFromChecks([]db.CICheck{check}) == "failure")
		if awaitsWorkflow(check) || (blocking && !reported[check.Name]) {
			rollup = append(rollup, check)
		}
	}
	slices.SortStableFunc(rollup, db.CICheck.Compare)
	return rollup
}

// awaitsWorkflow reports a stored entry that only a run of its workflow
// resolves. A required workflow's entry names GitHub Actions as its app; a
// required context's entry has none, because any app may report it.
func awaitsWorkflow(check db.CICheck) bool {
	return check.Origin == platform.CICheckOriginWorkflowRun ||
		(check.Origin == platform.CICheckOriginRequiredRule && check.App != "")
}

// ciHasWorkflowRunEntry reports a stored failed run that created no check. A
// rerun on the same head changes neither the parent nor the pending state, so
// only a CI read can clear the entry.
func ciHasWorkflowRunEntry(ciChecksJSON string) bool {
	if ciChecksJSON == "" {
		return false
	}
	var checks []db.CICheck
	if err := json.Unmarshal([]byte(ciChecksJSON), &checks); err != nil {
		return false
	}
	return slices.ContainsFunc(checks, func(check db.CICheck) bool {
		return check.Origin == platform.CICheckOriginWorkflowRun
	})
}

// refreshWorkflowApproval fetches action_required workflow runs at the
// given head SHA and persists the result on the merge request row.
//
// The persisted snapshot is keyed by head SHA for reads and guarded by the
// local parent revision so same-head workflow changes cannot race a newer
// equal-timestamp parent snapshot.
//
// Failures (no client, network errors, closed PR) are intentionally
// silent: this is a refresh, not a precondition. The previous
// persisted state stays in place rather than being clobbered.
func (s *Syncer) refreshWorkflowApproval(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	number int,
	headSHA string,
	ghPR *gh.PullRequest,
	normalized *db.MergeRequest,
) (bool, int) {
	if headSHA == "" {
		return true, 0
	}
	state := ""
	switch {
	case ghPR != nil:
		state = ghPR.GetState()
	case normalized != nil:
		state = string(normalized.State)
	}
	if state != "open" {
		return true, 0
	}

	client, err := s.clientFor(repo)
	if err != nil {
		return true, 0
	}
	headRepoFullName := ""
	headRef := ""
	if ghPR != nil && ghPR.GetHead() != nil {
		headRepoFullName = ghPR.GetHead().GetRepo().GetFullName()
		headRef = ghPR.GetHead().GetRef()
	}
	// GraphQL bulk fetch populates clone URL but not full name on the
	// head repo struct, so fall back to parsing the persisted clone
	// URL. Without this, fork PRs synced via bulk would lose the head
	// repo identity needed to match fork-triggered workflow runs whose
	// pull_requests array is empty.
	if headRepoFullName == "" && normalized != nil {
		headRepoFullName = platformgithub.ParseHeadRepoFullName(normalized.HeadRepoCloneURL)
	}
	if headRef == "" && normalized != nil {
		headRef = normalized.HeadBranch
	}

	runs, err := client.ListWorkflowRunsForHeadSHA(ctx, repo.Owner, repo.Name, headSHA)
	if err != nil {
		logSyncFailure(ctx, slog.LevelWarn, "list workflow runs for approval refresh failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		return true, 1
	}
	approval := WorkflowApprovalStateFromRuns(
		FilterWorkflowRunsAwaitingApproval(runs, PRSource{
			Number:           number,
			HeadSHA:          headSHA,
			HeadRepoFullName: headRepoFullName,
			HeadRef:          headRef,
		}),
	)
	if err := s.db.UpdateMRWorkflowApproval(
		ctx, repoID, number, time.Now().UTC(), headSHA,
		approval.Required, approval.Count,
	); err != nil {
		slog.Warn("persist workflow approval state failed",
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
			"err", err,
		)
	}
	return true, 1
}

// ciHasPending parses the CI checks JSON and returns true if any
// check has a status other than "completed".
func ciHasPending(ciChecksJSON string) bool {
	if ciChecksJSON == "" {
		return false
	}
	var checks []db.CICheck
	if err := json.Unmarshal([]byte(ciChecksJSON), &checks); err != nil {
		return false
	}
	for _, c := range checks {
		if c.Status != "completed" {
			return true
		}
	}
	return false
}

// ciHasReportedPending is ciHasPending without the entries Forge adds for
// required checks that have reported nothing: only a check that is queued
// or running can still finish without the pull request changing.
func ciHasReportedPending(ciChecksJSON string) bool {
	if ciChecksJSON == "" {
		return false
	}
	var checks []db.CICheck
	if err := json.Unmarshal([]byte(ciChecksJSON), &checks); err != nil {
		return false
	}
	return slices.ContainsFunc(checks, func(check db.CICheck) bool {
		return check.Status != "completed" &&
			check.Origin != platform.CICheckOriginRequiredRule
	})
}

func (s *Syncer) canSpendWorkflowApprovalRefresh(repo RepoRef) bool {
	budget, ok := s.BudgetForRepo(repo)
	return !ok || budget == nil || budget.CanSpend(1)
}
