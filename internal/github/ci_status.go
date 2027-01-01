package github

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.kenn.io/forge/internal/cistate"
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
		branch := ciRulesBranch(stored)
		result, err := s.fetchGitHubCIStatus(ctx, repo, number, branch, headSHA)
		if err != nil {
			return nil, err
		}
		if result.Warning != "" {
			return []string{result.Warning}, nil
		}
		s.persistBranchMergeRules(ctx, repoID, branch, result.BranchMergeRules)
		if !result.Updated {
			return nil, nil
		}
		return nil, s.db.UpdateMRCIStatusForHead(ctx, repoID, number, headSHA, stored, s.applyCI(result.read()))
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
	ciJSON, err := json.Marshal(dbChecks)
	if err != nil {
		return nil, fmt.Errorf("encode CI checks for MR #%d: %w", number, err)
	}
	read := cistate.Read{Status: cistate.Status(dbChecks), ChecksJSON: string(ciJSON), At: requestedAt, Full: true}
	if err := s.db.UpdateMRCIStatusForHead(ctx, repoID, number, headSHA, nil, s.applyCI(read)); err != nil {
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
	branch := ciRulesBranch(stored)
	result, err := s.fetchGitHubCIStatus(ctx, repo, number, branch, headSHA)
	if err != nil {
		return err
	}
	s.persistBranchMergeRules(ctx, repoID, branch, result.BranchMergeRules)
	if !result.Updated {
		return nil
	}
	return s.db.UpdateMRCIStatusForHead(ctx, repoID, number, headSHA, stored, s.applyCI(result.read()))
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
	branch := ciRulesBranch(mr)
	result, err := s.fetchGitHubCIStatus(ctx, repo, mr.Number, branch, mr.PlatformHeadSHA)
	if err != nil {
		return false, err
	}
	s.persistBranchMergeRules(ctx, mr.RepoID, branch, result.BranchMergeRules)
	settle := s.applyCI(result.read())
	if !result.Updated {
		if !cistate.RulesUnread(mr) {
			return true, nil
		}
		if !result.Refused {
			return false, nil
		}
		// This credential may not read the checks, so stop waiting for the rules.
		// The observation time ends the wait even if the stored checks are pending.
		settle = func(stored db.CIState) (db.CIState, error) {
			if stored.ObservedAt == nil {
				stored.Status, stored.ObservedAt = cistate.StatusOf(stored.ChecksJSON), &result.RequestedAt
			}
			return stored, nil
		}
	}
	_, applied, err := s.db.UpdateMergeRequestCISnapshot(ctx, mrID, expectedRevision, settle)
	if errors.Is(err, db.ErrRepositoryIdentityChanged) {
		return false, nil
	}
	return applied, err
}

// applyCI stores read unless the stored CI is newer (see cistate.Apply).
func (s *Syncer) applyCI(read cistate.Read) db.SettleCI {
	return func(stored db.CIState) (db.CIState, error) { return cistate.Apply(stored, read, s.nowUTC()) }
}

// refreshCIHadPending makes the pending flag follow the stored checks. The upsert
// keeps the flag across heads, but a new head has none of the old one's checks.
func (s *Syncer) refreshCIHadPending(ctx context.Context, mrID, revision int64) (bool, error) {
	_, applied, err := s.db.UpdateMergeRequestCISnapshot(ctx, mrID, revision, func(stored db.CIState) (db.CIState, error) {
		stored.HadPending = cistate.HasPending(stored.ChecksJSON)
		return stored, nil
	})
	return applied, err
}

// ciRefreshCalls is what one GitHub CI read costs: check runs, combined status,
// workflow runs, branch rules, and branch protection.
const ciRefreshCalls = 5

const ciRefreshWarning = "Could not refresh CI checks; showing last known status."

type branchMergeRulesObservation struct {
	rules              db.BranchMergeRules
	rulesetsComplete   bool
	protectionComplete bool
}

type ciStatusFetchResult struct {
	Status     string
	ChecksJSON string
	Updated    bool
	Warning    string
	// Refused reports that the credential may not read the commit's checks.
	Refused bool
	// RequestedAt is when the check-runs request was sent.
	RequestedAt time.Time
	// BranchMergeRules is set when GitHub branch rules were read for the PR's base branch.
	BranchMergeRules *branchMergeRulesObservation
}

func (s *Syncer) persistBranchMergeRules(
	ctx context.Context, repoID int64, branch string, obs *branchMergeRulesObservation,
) {
	if obs == nil || branch == "" {
		return
	}
	switch {
	case obs.rulesetsComplete && obs.protectionComplete:
		if err := s.db.UpsertBranchMergeRules(ctx, repoID, branch, obs.rules); err != nil {
			slog.Warn("persist branch merge rules failed",
				"repo_id", repoID,
				"branch", branch,
				"err", err,
			)
		}
	case obs.rulesetsComplete:
		if err := s.db.UpsertBranchRulesetMergeRules(ctx, repoID, branch, obs.rules); err != nil {
			slog.Warn("persist branch ruleset merge rules failed",
				"repo_id", repoID,
				"branch", branch,
				"err", err,
			)
		}
	case obs.rules.ForbidMergeCommit:
		if err := s.db.RecordBranchLinearHistory(ctx, repoID, branch); err != nil {
			slog.Warn("record branch linear history failed",
				"repo_id", repoID,
				"branch", branch,
				"err", err,
			)
		}
	}
}

func (r ciStatusFetchResult) read() cistate.Read {
	return cistate.Read{Status: r.Status, ChecksJSON: r.ChecksJSON, At: r.RequestedAt, Full: true}
}

// ciRulesBranch is the branch whose rules a CI read applies. Only an open PR
// has one: today's rules say nothing about what a closed or merged PR needed.
func ciRulesBranch(mr *db.MergeRequest) string {
	if mr == nil || mr.State != db.MergeRequestStateOpen {
		return ""
	}
	return mr.BaseBranch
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

	// Fetch both sources. On failure, skip the DB write to preserve
	// existing data rather than wiping it with empty values.
	client, err := s.clientFor(repo)
	if err != nil {
		return ciStatusFetchResult{}, fmt.Errorf("resolve client for %s/%s: %w", repo.Owner, repo.Name, err)
	}
	requestedAt := s.nowUTC()
	checkRuns, err := client.ListCheckRunsForRef(ctx, repo.Owner, repo.Name, headSHA)
	if err != nil {
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
		logSyncFailure(ctx, slog.LevelWarn, "list check runs failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		return ciStatusFetchResult{Warning: ciRefreshWarning, Refused: platformgithub.IsAccessRefusal(err), RequestedAt: requestedAt}, nil
	}

	combined, err := client.GetCombinedStatus(ctx, repo.Owner, repo.Name, headSHA)
	if err != nil {
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
		logSyncFailure(ctx, slog.LevelWarn, "get combined status failed", err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		return ciStatusFetchResult{Warning: ciRefreshWarning, Refused: platformgithub.IsAccessRefusal(err), RequestedAt: requestedAt}, nil
	}

	var required platformgithub.RequiredChecks
	var branchMergeRules *branchMergeRulesObservation
	if baseBranch != "" {
		required, err = client.GetRequiredChecks(ctx, repo.Owner, repo.Name, baseBranch)
		if err != nil {
			s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
			logSyncFailure(ctx, slog.LevelWarn, "get required checks failed", err,
				"repo", repo.Owner+"/"+repo.Name,
				"number", number,
			)
			return ciStatusFetchResult{Warning: ciRefreshWarning}, nil
		}
		if required.RulesetsComplete || required.ForbidMergeCommit {
			branchMergeRules = &branchMergeRulesObservation{
				rules: db.BranchMergeRules{
					ForbidMergeCommit: required.ForbidMergeCommit,
					ForbidSquashMerge: required.ForbidSquashMerge,
					ForbidRebaseMerge: required.ForbidRebaseMerge,
				},
				rulesetsComplete:   required.RulesetsComplete,
				protectionComplete: required.ProtectionComplete,
			}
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
		Status:           platformgithub.DeriveOverallCIStatus(checks, combined),
		ChecksJSON:       checksJSON,
		Updated:          true,
		RequestedAt:      requestedAt,
		BranchMergeRules: branchMergeRules,
	}, nil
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

func (s *Syncer) canSpendWorkflowApprovalRefresh(repo RepoRef) bool {
	budget, ok := s.BudgetForRepo(repo)
	return !ok || budget == nil || budget.CanSpend(1)
}
