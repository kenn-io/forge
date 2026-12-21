package pullapi

import (
	"strings"

	"go.kenn.io/forge/internal/db"
)

func computeStackHealth(members []db.StackMemberWithPR) string {
	if len(members) == 0 {
		return "in_progress"
	}

	hasMerged := false
	allGreen := true
	hasBlocker := false
	lowestOpenIdx := -1

	for i, m := range members {
		if m.State == "merged" {
			hasMerged = true
			continue
		}
		if lowestOpenIdx == -1 {
			lowestOpenIdx = i
		}

		// Drafts cannot be merged, so they never count as green.
		isGreen := stackMemberReady(m)
		if !isGreen {
			allGreen = false
		}

		if stackMemberBlocksDownstream(m) {
			// A PR only counts as "blocked" when it actually blocks something
			// downstream — i.e. has at least one non-merged descendant. A
			// failing tip with nothing below it is not blocking anything.
			for j := i + 1; j < len(members); j++ {
				if members[j].State != "merged" {
					hasBlocker = true
					break
				}
			}
		}
	}

	switch {
	case hasBlocker:
		return "blocked"
	case hasMerged:
		return "partial_merge"
	case allGreen:
		return "all_green"
	case lowestOpenIdx >= 0:
		m := members[lowestOpenIdx]
		if stackMemberReady(m) {
			return "base_ready"
		}
	}
	return "in_progress"
}

// stackMemberReady reports whether m could merge once the PRs below it have.
// A PR closed without merging is never ready, whatever its last checks said,
// and stays in the stack as an unmerged member below the PRs that build on it.
// Review decisions are stored in lowercase by GitHub sync and in uppercase by
// Bitbucket sync, so compare them without case.
func stackMemberReady(m db.StackMemberWithPR) bool {
	return m.State == "open" &&
		!m.IsDraft &&
		m.CIStatus == "success" &&
		strings.EqualFold(m.ReviewDecision, "approved") &&
		m.MergeableState != "dirty"
}

func computeBlockedBy(members []db.StackMemberWithPR) map[int]int {
	return computeBlockedByPredicate(members, stackMemberBlocksDownstream)
}

func computeConflictBlockedBy(members []db.StackMemberWithPR) map[int]int {
	return computeBlockedByPredicate(members, func(m db.StackMemberWithPR) bool {
		return m.MergeableState == "dirty"
	})
}

func computeBlockedByPredicate(
	members []db.StackMemberWithPR,
	blocks func(db.StackMemberWithPR) bool,
) map[int]int {
	blockedBy := make(map[int]int)
	var rootBlocker int
	for _, m := range members {
		if m.State == "merged" {
			continue
		}
		if blocks(m) && rootBlocker == 0 {
			rootBlocker = m.Number
		} else if rootBlocker != 0 && m.Number != rootBlocker {
			blockedBy[m.Number] = rootBlocker
		}
	}
	return blockedBy
}

func stackMemberBlocksDownstream(m db.StackMemberWithPR) bool {
	return m.CIStatus == "failure" ||
		strings.EqualFold(m.ReviewDecision, "changes_requested") ||
		m.MergeableState == "dirty"
}

func effectiveStackMemberMergeableState(m db.StackMemberWithPR, blockedBy map[int]int) string {
	if m.MergeableState == "dirty" {
		return "dirty"
	}
	if _, ok := blockedBy[m.Number]; ok && m.State == "open" {
		return "dirty"
	}
	return m.MergeableState
}

func toStackMemberResponses(members []db.StackMemberWithPR) []stackMemberResponse {
	blocked := computeBlockedBy(members)
	conflictBlocked := computeConflictBlockedBy(members)
	out := make([]stackMemberResponse, len(members))
	for i, m := range members {
		out[i] = stackMemberResponse{
			Number:         m.Number,
			Title:          m.Title,
			State:          m.State,
			CIStatus:       m.CIStatus,
			ReviewDecision: m.ReviewDecision,
			MergeableState: effectiveStackMemberMergeableState(m, conflictBlocked),
			Position:       m.Position,
			IsDraft:        m.IsDraft,
			BaseBranch:     m.BaseBranch,
			ReviewedHeadSHA: verifiedReviewedHeadSHA(&db.MergeRequest{
				State:           db.MergeRequestState(m.State),
				PlatformHeadSHA: m.PlatformHeadSHA, PlatformBaseSHA: m.PlatformBaseSHA,
				DiffHeadSHA: m.DiffHeadSHA, DiffBaseSHA: m.DiffBaseSHA,
			}),
		}
		if b, ok := blocked[m.Number]; ok {
			out[i].BlockedBy = &b
		}
	}
	return out
}
