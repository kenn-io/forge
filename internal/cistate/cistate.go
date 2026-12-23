// Package cistate combines the answers Forge gets about the CI of one commit.
//
// A full read lists the checks and applies the base branch's rules. A rollup, as
// GitHub's bulk query returns it, lists only checks. Reads overlap, so each
// answer is combined with what is stored at that moment, by when it was asked for.
package cistate

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

// Read is one answer about the CI of a commit.
type Read struct {
	// Status is the overall result of a full read. A rollup's follows from its checks.
	Status     string
	ChecksJSON string
	// At is when the first request for the answer was sent.
	At time.Time
	// Full reports that the answer includes what the base branch requires.
	Full bool
}

// Apply returns the CI to store once read has arrived. now is the current time.
//
// An answer never replaces one that was asked for later. A full read that a later
// rollup overtook still adds what no rollup shows: the required checks, and the
// runs that failed without one. The rollup's results stay.
func Apply(stored db.CIState, read Read, now time.Time) (db.CIState, error) {
	next := stored
	overtaken := askedLater(stored.ObservedAt, read.At, now)
	switch {
	case overtaken && !read.Full, askedLater(stored.RulesObservedAt, read.At, now):
		return stored, nil
	case read.Full && !overtaken:
		next.Status, next.ChecksJSON = read.Status, read.ChecksJSON
		next.ObservedAt, next.RulesObservedAt = &read.At, &read.At
	default:
		full, rollup := stored.ChecksJSON, read.ChecksJSON
		if read.Full {
			full, rollup = read.ChecksJSON, stored.ChecksJSON
			next.RulesObservedAt = &read.At
		} else {
			next.ObservedAt = &read.At
		}
		checks, err := carryBlocking(full, rollup)
		if err != nil {
			return db.CIState{}, err
		}
		if next.ChecksJSON, err = encode(checks); err != nil {
			return db.CIState{}, err
		}
		next.Status = Status(checks)
	}
	next.HadPending = stored.HadPending || HasPending(next.ChecksJSON)
	return next, nil
}

// askedLater reports that stored was asked for after at. A stored time in the
// future comes from before the clock was set back and says nothing.
func askedLater(stored *time.Time, at, now time.Time) bool {
	return stored != nil && stored.After(at) && !stored.After(now)
}

// carryBlocking keeps what only the full read knows in a rollup of the same head:
// the rollup has no entry for a check that never reported or a run that created
// no check, and no required flag. A rollup entry of the same name replaces the
// placeholder of a required context. A required check that had not passed and that
// the rollup does not list becomes that placeholder, so that CI cannot pass
// without it. A failed run and a required workflow stay until a full read clears
// them, because an entry's name says nothing about which workflow it belongs to.
func carryBlocking(fullJSON, rollupJSON string) ([]db.CICheck, error) {
	full, err := decode(fullJSON)
	if err != nil {
		return nil, err
	}
	rollup, err := decode(rollupJSON)
	if err != nil {
		return nil, err
	}
	// A stored rollup also holds the entries of the full read before it.
	rollup = slices.DeleteFunc(rollup, func(check db.CICheck) bool {
		return check.Origin == platform.CICheckOriginRequiredRule || check.Origin == platform.CICheckOriginWorkflowRun
	})
	required := make(map[string]bool, len(full))
	for _, check := range full {
		if !awaitsWorkflow(check) {
			required[check.Name] = check.Required
		}
	}
	reported := make(map[string]bool, len(rollup))
	for i := range rollup {
		reported[rollup[i].Name] = true
		rollup[i].Required = required[rollup[i].Name]
	}
	for _, check := range full {
		switch {
		case awaitsWorkflow(check):
			rollup = append(rollup, check)
		case check.Required && !reported[check.Name] && Status([]db.CICheck{check}) != "success":
			reported[check.Name] = true
			rollup = append(rollup, db.CICheck{
				Name: check.Name, Status: platform.CICheckStatusExpected,
				Required: true, Origin: platform.CICheckOriginRequiredRule,
			})
		}
	}
	slices.SortStableFunc(rollup, db.CICheck.Compare)
	return rollup, nil
}

// AddFailures adds the failed checks of a rollup to stored, whose rules are
// outstanding and could not be read. A failure holds under any rules, so it must
// show at once. The rules stay unread. A read that has applied them in the
// meantime wins.
func AddFailures(stored db.CIState, rollupJSON string) (db.CIState, error) {
	rollup, err := decode(rollupJSON)
	if err != nil {
		return db.CIState{}, err
	}
	// failed reports a check whose name failed in the rollup. Jobs of several
	// workflows can share a name, so they are replaced together.
	failed := func(check db.CICheck) bool {
		return slices.ContainsFunc(rollup, func(other db.CICheck) bool {
			return other.Name == check.Name &&
				(other.App == check.App || check.Origin == platform.CICheckOriginRequiredRule) &&
				Status([]db.CICheck{other}) == "failure"
		})
	}
	if stored.ObservedAt != nil || !slices.ContainsFunc(rollup, failed) {
		return stored, nil
	}
	checks, err := decode(stored.ChecksJSON)
	if err != nil {
		return db.CIState{}, err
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
	stored.Status = "failure"
	stored.ChecksJSON, err = encode(checks)
	return stored, err
}

// RulesUnread reports a GitHub pull request that changed base or reopened and
// whose CI no read has observed since. Its status is pending, or failure when a
// stored check failed, because the base branch's rules are outstanding, so only a
// full read may replace it.
func RulesUnread(mr *db.MergeRequest) bool {
	return mr.State == db.MergeRequestStateOpen && mr.CIStatus != "" && mr.CIObservedAt == nil
}

// Unread reports an open pull request whose checks no read has observed on its
// current head, base, and open state. Views offer to merge it after CI, so it
// must stay due until a read settles it.
func Unread(mr *db.MergeRequest) bool {
	return mr.State == db.MergeRequestStateOpen && mr.PlatformHeadSHA != "" && mr.CIObservedAt == nil
}

// Status is the overall result of checks: a failure first, then anything that has
// not finished. It is empty without checks.
func Status(checks []db.CICheck) string {
	if len(checks) == 0 {
		return ""
	}
	status := "success"
	for _, check := range checks {
		switch {
		case check.Status != "completed":
			status = "pending"
		case !slices.Contains([]string{"success", "neutral", "skipped", ""}, check.Conclusion):
			return "failure"
		}
	}
	return status
}

// StatusOf is the Status of stored checks. It is empty for checks that cannot be read.
func StatusOf(checksJSON string) string {
	checks, _ := decode(checksJSON)
	return Status(checks)
}

// HasPending reports a stored check that has not completed.
func HasPending(checksJSON string) bool {
	return anyCheck(checksJSON, func(check db.CICheck) bool { return check.Status != "completed" })
}

// HasReportedPending is HasPending without the entries Forge adds for required
// checks that have reported nothing: only a check that is queued or running can
// still finish without the pull request changing.
func HasReportedPending(checksJSON string) bool {
	return anyCheck(checksJSON, func(check db.CICheck) bool {
		return check.Status != "completed" && check.Origin != platform.CICheckOriginRequiredRule
	})
}

// HasWorkflowRun reports a stored failed run that created no check. A rerun on
// the same head changes neither the parent nor the pending state, so only a full
// read can clear the entry.
func HasWorkflowRun(checksJSON string) bool {
	return anyCheck(checksJSON, func(check db.CICheck) bool {
		return check.Origin == platform.CICheckOriginWorkflowRun
	})
}

// awaitsWorkflow reports a stored entry that only a run of its workflow
// resolves. A required workflow's entry names GitHub Actions as its app; a
// required context's entry has none, because any app may report it.
func awaitsWorkflow(check db.CICheck) bool {
	return check.Origin == platform.CICheckOriginWorkflowRun ||
		(check.Origin == platform.CICheckOriginRequiredRule && check.App != "")
}

func anyCheck(checksJSON string, match func(db.CICheck) bool) bool {
	checks, err := decode(checksJSON)
	return err == nil && slices.ContainsFunc(checks, match)
}

func decode(checksJSON string) ([]db.CICheck, error) {
	if checksJSON == "" {
		return nil, nil
	}
	var checks []db.CICheck
	if err := json.Unmarshal([]byte(checksJSON), &checks); err != nil {
		return nil, fmt.Errorf("decode CI checks: %w", err)
	}
	return checks, nil
}

func encode(checks []db.CICheck) (string, error) {
	if checks == nil {
		return "[]", nil
	}
	encoded, err := json.Marshal(checks)
	if err != nil {
		return "", fmt.Errorf("encode CI checks: %w", err)
	}
	return string(encoded), nil
}
