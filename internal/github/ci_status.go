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

// storeGitHubCI applies reads, in order, to the row stored now for mr, the pull
// request they were made for. It returns the row, or nil when a complete read is
// still needed or the reads no longer fit: the pull request has since changed
// head, base, or state, or another snapshot replaced revision (unless that is 0).
func (s *Syncer) storeGitHubCI(
	ctx context.Context, mr *db.MergeRequest, revision int64, reads ...ciRead,
) (*db.MergeRequest, error) {
	var settled *db.MergeRequest
	err := s.db.UpdateMergeRequestCI(ctx, mr.RepoID, mr.Number, func(row *db.MergeRequest) bool {
		if row.PlatformHeadSHA != mr.PlatformHeadSHA || ciRulesBranch(row) != ciRulesBranch(mr) ||
			(revision != 0 && row.SnapshotRevision != revision) {
			return false
		}
		applied := false
		for _, read := range reads {
			applied = read.applyTo(row, s.nowUTC()) || applied
		}
		if !row.CIRulesUnread {
			settled = row
		}
		return applied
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

// ciRead is what one read says about the CI of a head commit. It asks several
// sources, and combines with the stored CI by these rules:
//   - A read requested before the stored observation changes nothing, unless the
//     clock has gone back since.
//   - A read that misses an answer can only make CI worse. It adds the failed and
//     unfinished checks it saw, and removes none. If it adds any, only a read in
//     which every source answered settles CI again.
//   - A read in which every source answered replaces the stored checks. The bulk
//     rollup does so for reported checks while the branch's rules are known.
//   - A source that the credential may not read counts as answered, so nothing
//     waits for it. What is stored from an unseen source stays.
//
// Checks stored before commit statuses had an origin count as check runs until a
// read replaces them.
type ciRead struct {
	// Checks are what the sources that answered reported.
	Checks []db.CICheck
	// Status is the overall status when every source answered.
	Status string
	// Complete reports that no answer is missing. A bulk rollup is not complete,
	// because it does not ask for the branch's rules.
	Complete bool
	// Unseen are the sources this read says nothing about: the credential may not
	// read them, or a rollup does not contain them.
	Unseen []ciSource
	// Warning is set when a source failed or refused.
	Warning string
	// RequestedAt is when the first request was sent.
	RequestedAt time.Time
}

// ciSource is where a check comes from.
type ciSource int

const (
	ciCheckRuns ciSource = iota
	ciCommitStatuses
	ciWorkflowRuns
	ciRequiredContexts
)

func ciSourceOf(check db.CICheck) ciSource {
	switch {
	case awaitsWorkflow(check):
		return ciWorkflowRuns
	case check.Origin == platform.CICheckOriginRequiredRule:
		return ciRequiredContexts
	case check.Origin == platform.CICheckOriginCommitStatus:
		return ciCommitStatuses
	}
	return ciCheckRuns
}

// applyTo combines the read with row, the stored pull request it is for, and
// reports whether the read applied.
func (r ciRead) applyTo(row *db.MergeRequest, now time.Time) bool {
	if at := row.CIObservedAt; at != nil && r.RequestedAt.Before(*at) && !at.After(now) {
		return false
	}
	if !r.Complete && r.Warning != "" && len(r.Checks) == 0 {
		return false // the read saw nothing
	}
	row.CIObservedAt = &r.RequestedAt
	stored := decodeCIChecks(row.CIChecksJSON)
	checks, status, unread := r.Checks, r.Status, false
	switch {
	case !r.Complete && (row.CIRulesUnread || r.Warning != ""):
		var changed bool
		if checks, changed = worsenCIChecks(stored, r.Checks); !changed {
			return true
		}
		unread = row.State == db.MergeRequestStateOpen
		status = deriveCIStatusFromChecks(checks)
	case len(r.Unseen) > 0:
		checks = carryUnseenChecks(stored, r.Checks, r.Unseen)
		status = deriveCIStatusFromChecks(checks)
	}
	row.CIStatus, row.CIRulesUnread, row.CIChecksJSON = status, false, ""
	if len(checks) > 0 {
		encoded, _ := json.Marshal(checks)
		row.CIChecksJSON = string(encoded)
	}
	row.CIHadPending = row.CIHadPending || ciHasPending(row.CIChecksJSON)
	if unread {
		holdCIForUnreadRules(row)
	}
	return true
}

// worsenCIChecks adds the failed and unfinished checks in seen to stored, unless
// stored already holds the same check in a state as bad.
func worsenCIChecks(stored, seen []db.CICheck) (checks []db.CICheck, changed bool) {
	badness := func(check db.CICheck) int {
		return slices.Index([]string{"success", "pending", "failure"}, deriveCIStatusFromChecks([]db.CICheck{check}))
	}
	checks = slices.Clone(stored)
	for _, check := range seen {
		same := func(other db.CICheck) bool {
			return other.App == check.App && other.Name == check.Name && other.Origin == check.Origin
		}
		if badness(check) == 0 || slices.ContainsFunc(checks, func(other db.CICheck) bool {
			return same(other) && badness(other) >= badness(check)
		}) {
			continue
		}
		changed = true
		if i := slices.IndexFunc(checks, same); i >= 0 {
			check.Required = check.Required || checks[i].Required
			checks[i] = check
		} else {
			checks = append(checks, check)
		}
	}
	slices.SortStableFunc(checks, db.CICheck.Compare)
	return checks, changed
}

// ciRulesBranch is the branch whose rules a CI read applies. Only an open PR
// has one: today's rules say nothing about what a closed or merged PR needed.
func ciRulesBranch(mr *db.MergeRequest) string {
	if mr == nil || mr.State != db.MergeRequestStateOpen {
		return ""
	}
	return mr.BaseBranch
}

// holdCIForUnreadRules marks the rules of mr's base branch as unread, so CI
// cannot pass until a read applies them. A check that failed on this head stays
// failed under any rules.
func holdCIForUnreadRules(mr *db.MergeRequest) {
	mr.CIStatus, mr.CIRulesUnread = "pending", true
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
	client, err := s.clientFor(repo)
	if err != nil {
		return ciRead{}, fmt.Errorf("resolve client for %s/%s: %w", repo.Owner, repo.Name, err)
	}
	read := ciRead{Complete: true, RequestedAt: s.nowUTC()}
	unanswered := func(source ciSource, msg string, err error) {
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
		logSyncFailure(ctx, slog.LevelWarn, msg, err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		read.Warning = ciRefreshWarning
		if platformgithub.IsAccessRefusal(err) {
			read.Unseen = append(read.Unseen, source)
		} else {
			read.Complete = false
		}
	}

	checkRuns, err := client.ListCheckRunsForRef(ctx, repo.Owner, repo.Name, headSHA)
	if err != nil {
		unanswered(ciCheckRuns, "list check runs failed", err)
		if !read.Complete {
			return read, nil
		}
		checkRuns = nil
	}
	combined, err := client.GetCombinedStatus(ctx, repo.Owner, repo.Name, headSHA)
	if err != nil {
		unanswered(ciCommitStatuses, "get combined status failed", err)
		combined = nil
	}
	var required platformgithub.RequiredChecks
	if baseBranch != "" && read.Complete {
		required, err = client.GetRequiredChecks(ctx, repo.Owner, repo.Name, baseBranch)
		if err != nil {
			unanswered(ciRequiredContexts, "get required checks failed", err)
			required = platformgithub.RequiredChecks{}
		}
	}
	if len(read.Unseen) > 0 {
		// A context that is not listed may have reported to a refused source.
		required.Contexts = nil
		read.Unseen = append(read.Unseen, ciRequiredContexts)
	}
	workflowRuns, err := client.ListAllWorkflowRunsForHeadSHA(ctx, repo.Owner, repo.Name, headSHA)
	if err != nil {
		// Without the list nothing says which required workflows ran.
		required.WorkflowPaths = nil
		if platformgithub.IsAccessRefusal(err) {
			// Many credentials lack Actions access, so this is no warning.
			read.Unseen = append(read.Unseen, ciWorkflowRuns)
		} else {
			unanswered(ciWorkflowRuns, "list workflow runs for CI failed", err)
		}
	}
	if read.Warning == "" {
		s.observeSync(ctx, repo, telemetry.SyncSourceChecks, nil)
	}

	checkRuns = platformgithub.WithoutReplacedRuns(checkRuns, workflowRuns)
	checks := platformgithub.WithBlockingChecks(
		platformgithub.NormalizeCIChecks(platform.RepoRef{}, checkRuns, combined, workflowRuns),
		checkRuns, required, workflowRuns,
	)
	read.Checks = dbCIChecks(checks)
	read.Status = platformgithub.DeriveOverallCIStatus(checks, combined)
	return read, nil
}

// carryUnseenChecks keeps the stored checks of the sources that a read says
// nothing about. A GraphQL rollup has no entry for a check that never reported or
// a run that created no check, and no required flag. A reported entry of the same
// name replaces the placeholder of a required context. A failed run and a required
// workflow stay, because an entry's name says nothing about which workflow it
// belongs to.
func carryUnseenChecks(stored, reported []db.CICheck, unseen []ciSource) []db.CICheck {
	rulesUnseen := slices.Contains(unseen, ciRequiredContexts)
	required := make(map[string]bool, len(stored))
	for _, check := range stored {
		if !awaitsWorkflow(check) {
			required[check.Name] = check.Required
		}
	}
	names := make(map[string]bool, len(reported))
	for i := range reported {
		names[reported[i].Name] = true
		reported[i].Required = reported[i].Required || (rulesUnseen && required[reported[i].Name])
	}
	for _, check := range stored {
		source := ciSourceOf(check)
		if slices.Contains(unseen, source) && (source != ciRequiredContexts || !names[check.Name]) {
			reported = append(reported, check)
		}
	}
	slices.SortStableFunc(reported, db.CICheck.Compare)
	return reported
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
