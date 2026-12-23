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
		result, err := s.fetchGitHubCIStatus(ctx, repo, number, ciRulesBranch(stored), headSHA)
		if err != nil {
			return nil, err
		}
		if result.Warning != "" {
			return []string{result.Warning}, nil
		}
		if !result.Updated {
			return nil, nil
		}
		return nil, s.db.UpdateMRCIStatusForHead(
			ctx, repoID, number, headSHA,
			result.Status, result.ChecksJSON, ciHasPending(result.ChecksJSON),
			&result.RequestedAt, stored,
		)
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
		&requestedAt, nil,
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

// refreshCIStatus fetches combined status and check runs for a PR's head SHA.
// Called on every sync cycle for open PRs, since check runs change independently
// of the PR's updated_at field. Takes headSHA and number directly so it can be
// invoked from the 304 code path, where the caller holds DB rows rather than
// a *gh.PullRequest.
func (s *Syncer) refreshCIStatus(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	number int,
	headSHA string,
) error {
	stored, err := s.db.GetMergeRequestByRepoIDAndNumber(ctx, repoID, number)
	if err != nil {
		return fmt.Errorf("get MR #%d: %w", number, err)
	}
	result, err := s.fetchGitHubCIStatus(ctx, repo, number, ciRulesBranch(stored), headSHA)
	if err != nil {
		return err
	}
	if !result.Updated {
		return nil
	}
	return s.db.UpdateMRCIStatusForHead(
		ctx, repoID, number, headSHA,
		result.Status, result.ChecksJSON, ciHasPending(result.ChecksJSON),
		&result.RequestedAt, stored,
	)
}

// refreshCIStatusSnapshot is the detail-sync variant of refreshCIStatus for mr,
// the parent stored at expectedRevision. It reports false, so the detail stays
// due, when another parent snapshot won while CI was in flight or when the read
// failed while the base branch's rules are outstanding.
func (s *Syncer) refreshCIStatusSnapshot(
	ctx context.Context,
	repo RepoRef,
	mrID int64,
	expectedRevision int64,
	mr *db.MergeRequest,
) (bool, error) {
	result, err := s.fetchGitHubCIStatus(ctx, repo, mr.Number, ciRulesBranch(mr), mr.PlatformHeadSHA)
	if err != nil {
		return false, err
	}
	return s.commitCIStatusSnapshot(ctx, mrID, expectedRevision, mr, result)
}

func (s *Syncer) commitCIStatusSnapshot(
	ctx context.Context,
	mrID int64,
	expectedRevision int64,
	mr *db.MergeRequest,
	result ciStatusFetchResult,
) (bool, error) {
	if !result.Updated {
		if !ciRulesUnread(mr) {
			return true, nil
		}
		if !result.Refused {
			return false, nil
		}
		// This credential may not read the checks, so stop waiting for the rules.
		// The observation time ends the wait even if the stored checks are pending.
		return s.db.UpdateMergeRequestCISnapshot(
			ctx, mrID, expectedRevision, ciStatusOfStoredChecks(mr.CIChecksJSON), mr.CIChecksJSON,
			&result.RequestedAt,
		)
	}
	applied, err := s.db.UpdateMergeRequestCISnapshot(
		ctx, mrID, expectedRevision, result.Status, result.ChecksJSON,
		&result.RequestedAt,
	)
	if errors.Is(err, db.ErrRepositoryIdentityChanged) {
		return false, nil
	}
	return applied, err
}

// ciRefreshCalls is what one GitHub CI read costs: check runs, combined status,
// workflow runs, branch rules, and branch protection.
const ciRefreshCalls = 5

const ciRefreshWarning = "Could not refresh CI checks; showing last known status."

type ciStatusFetchResult struct {
	Status     string
	ChecksJSON string
	Updated    bool
	Warning    string
	// Refused reports that the credential may not read the commit's checks.
	Refused bool
	// RequestedAt is when the check-runs request was sent.
	RequestedAt time.Time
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

// ciStatusOfStoredChecks is the CI status the stored checks give on their own.
func ciStatusOfStoredChecks(checksJSON string) string {
	var checks []db.CICheck
	if err := json.Unmarshal([]byte(checksJSON), &checks); err != nil {
		return ""
	}
	return deriveCIStatusFromChecks(checks)
}

func (s *Syncer) fetchGitHubCIStatus(
	ctx context.Context,
	repo RepoRef,
	number int,
	baseBranch, headSHA string,
) (ciStatusFetchResult, error) {
	if headSHA == "" {
		return ciStatusFetchResult{}, nil
	}

	// Ask for every source at once. On failure, skip the DB write to preserve
	// existing data rather than wiping it with empty values.
	client, err := s.clientFor(repo)
	if err != nil {
		return ciStatusFetchResult{}, fmt.Errorf("resolve client for %s/%s: %w", repo.Owner, repo.Name, err)
	}
	var (
		checkRuns    []*gh.CheckRun
		combined     *gh.CombinedStatus
		required     platformgithub.RequiredChecks
		workflowRuns []*gh.WorkflowRun

		checkRunsErr, combinedErr, requiredErr, workflowRunsErr error
	)
	requestedAt := s.nowUTC()
	platformgithub.ReadTogether(ctx, func(ctx context.Context) {
		checkRuns, checkRunsErr = client.ListCheckRunsForRef(ctx, repo.Owner, repo.Name, headSHA)
	}, func(ctx context.Context) {
		combined, combinedErr = client.GetCombinedStatus(ctx, repo.Owner, repo.Name, headSHA)
	}, func(ctx context.Context) {
		if baseBranch != "" {
			required, requiredErr = client.GetRequiredChecks(ctx, repo.Owner, repo.Name, baseBranch)
		}
	}, func(ctx context.Context) {
		workflowRuns, workflowRunsErr = client.ListAllWorkflowRunsForHeadSHA(ctx, repo.Owner, repo.Name, headSHA)
	})
	if err := checkRunsErr; err != nil {
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
		logSyncFailure(ctx, slog.LevelWarn, "list check runs failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		return ciStatusFetchResult{Warning: ciRefreshWarning, Refused: platformgithub.IsAccessRefusal(err), RequestedAt: requestedAt}, nil
	}

	if err := combinedErr; err != nil {
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
		logSyncFailure(ctx, slog.LevelWarn, "get combined status failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		return ciStatusFetchResult{Warning: ciRefreshWarning, Refused: platformgithub.IsAccessRefusal(err), RequestedAt: requestedAt}, nil
	}

	if err := requiredErr; err != nil {
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
		logSyncFailure(ctx, slog.LevelWarn, "get required checks failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		return ciStatusFetchResult{Warning: ciRefreshWarning}, nil
	}

	switch err := workflowRunsErr; {
	case platformgithub.IsAccessRefusal(err):
		// A refused list says nothing about which required workflows ran.
		required.WorkflowPaths = nil
	case err != nil:
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
		logSyncFailure(ctx, slog.LevelWarn, "list workflow runs for CI failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		return ciStatusFetchResult{Warning: ciRefreshWarning}, nil
	}

	s.observeSync(ctx, repo, telemetry.SyncSourceChecks, nil)
	checkRuns = platformgithub.WithoutReplacedRuns(checkRuns, workflowRuns)
	checks := platformgithub.WithBlockingChecks(
		platformgithub.NormalizeCIChecks(platform.RepoRef{}, checkRuns, combined, workflowRuns),
		checkRuns, required, workflowRuns,
	)
	checksJSON := ""
	if len(checks) > 0 {
		encoded, err := json.Marshal(dbCIChecks(checks))
		if err != nil {
			return ciStatusFetchResult{}, fmt.Errorf("encode CI checks for MR #%d: %w", number, err)
		}
		checksJSON = string(encoded)
	}
	return ciStatusFetchResult{
		Status:      platformgithub.DeriveOverallCIStatus(checks, combined),
		ChecksJSON:  checksJSON,
		Updated:     true,
		RequestedAt: requestedAt,
	}, nil
}

// carryBlockingChecks keeps what only the REST read knows across a GraphQL
// rollup write for the same head: the rollup has no entry for a check that
// never reported or a run that created no check, and no required flag. A
// rollup entry of the same name replaces the placeholder of a required context.
// A failed run and a required workflow stay until a REST read clears them,
// because an entry's name says nothing about which workflow it belongs to.
func carryBlockingChecks(storedJSON string, rollup []db.CICheck) ([]db.CICheck, error) {
	if storedJSON == "" {
		return rollup, nil
	}
	var stored []db.CICheck
	if err := json.Unmarshal([]byte(storedJSON), &stored); err != nil {
		return nil, fmt.Errorf("decode stored CI checks: %w", err)
	}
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
		if awaitsWorkflow(check) ||
			(check.Origin == platform.CICheckOriginRequiredRule && !reported[check.Name]) {
			rollup = append(rollup, check)
		}
	}
	slices.SortStableFunc(rollup, db.CICheck.Compare)
	return rollup, nil
}

// storeFailuresWhileRulesUnread adds the failed checks of a rollup to the stored
// checks of mr, whose rules could not be read. A failure holds under any rules, so
// it must show at once. The rules stay unread. A read that has applied them in the
// meantime wins.
func (s *Syncer) storeFailuresWhileRulesUnread(
	ctx context.Context, mrID, revision int64, mr *db.MergeRequest, rollup []db.CICheck,
) error {
	// failed reports a check whose name failed in the rollup. Jobs of several
	// workflows can share a name, so they are replaced together.
	failed := func(check db.CICheck) bool {
		return slices.ContainsFunc(rollup, func(other db.CICheck) bool {
			return other.Name == check.Name &&
				(other.App == check.App || check.Origin == platform.CICheckOriginRequiredRule) &&
				deriveCIStatusFromChecks([]db.CICheck{other}) == "failure"
		})
	}
	if !slices.ContainsFunc(rollup, failed) {
		return nil
	}
	var checks []db.CICheck
	if mr.CIChecksJSON != "" {
		if err := json.Unmarshal([]byte(mr.CIChecksJSON), &checks); err != nil {
			return fmt.Errorf("decode stored CI checks for MR #%d: %w", mr.Number, err)
		}
	}
	checks = slices.DeleteFunc(checks, func(check db.CICheck) bool {
		return !awaitsWorkflow(check) && failed(check)
	})
	for _, check := range rollup {
		if failed(check) {
			checks = append(checks, check)
		}
	}
	slices.SortStableFunc(checks, db.CICheck.Compare)
	encoded, err := json.Marshal(checks)
	if err != nil {
		return fmt.Errorf("encode CI checks for MR #%d: %w", mr.Number, err)
	}
	if _, err := s.db.UpdateMergeRequestCISnapshot(ctx, mrID, revision, "failure", string(encoded), nil); err != nil {
		return fmt.Errorf("store failed CI checks for MR #%d: %w", mr.Number, err)
	}
	return nil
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
	store, calls := s.readWorkflowApproval(ctx, repo, repoID, number, headSHA, ghPR, normalized)
	store()
	return true, calls
}

// readWorkflowApproval returns the write for what it read, so a caller that
// reads beside other requests can store the answer only once the parent it
// describes is known to be current.
func (s *Syncer) readWorkflowApproval(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	number int,
	headSHA string,
	ghPR *gh.PullRequest,
	normalized *db.MergeRequest,
) (func(), int) {
	skip := func() {}
	if headSHA == "" {
		return skip, 0
	}
	state := ""
	switch {
	case ghPR != nil:
		state = ghPR.GetState()
	case normalized != nil:
		state = string(normalized.State)
	}
	if state != "open" {
		return skip, 0
	}

	client, err := s.clientFor(repo)
	if err != nil {
		return skip, 0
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
		return skip, 1
	}
	checkedAt := time.Now().UTC()
	approval := WorkflowApprovalStateFromRuns(
		FilterWorkflowRunsAwaitingApproval(runs, PRSource{
			Number:           number,
			HeadSHA:          headSHA,
			HeadRepoFullName: headRepoFullName,
			HeadRef:          headRef,
		}),
	)
	return func() {
		if err := s.db.UpdateMRWorkflowApproval(
			ctx, repoID, number, checkedAt, headSHA,
			approval.Required, approval.Count,
		); err != nil {
			slog.Warn("persist workflow approval state failed",
				"repo", repo.Owner+"/"+repo.Name,
				"number", number,
				"err", err,
			)
		}
	}, 1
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
