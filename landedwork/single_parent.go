package landedwork

import (
	"context"
	"errors"
	"slices"
)

func sourceShape(ctx context.Context, v *objectView, c Candidate) (string, bool, Gap) {
	g := Gap{CandidateID: c.ID, ObjectID: c.SourceHead}
	if c.Source[len(c.Source)-1] != c.SourceHead {
		g.Reason = "source_head_mismatch"
		return "", false, g
	}
	before := ""
	linear := true
	var orderGap Gap
	seen := make(map[string]bool, len(c.Source))
	for i, id := range c.Source {
		g.ObjectID = id
		if id == "" || seen[id] {
			g.Reason = "source_invalid"
			return "", false, g
		}
		seen[id] = true
		parents, err := v.parents(ctx, id)
		if err != nil {
			g.Reason = graphReason(err)
			return "", false, g
		}
		if len(parents) == 0 {
			g.Reason = "topology_unproven"
			return "", false, g
		}
		linear = linear && len(parents) == 1
		if i == 0 {
			before = parents[0]
		} else if parents[0] != c.Source[i-1] {
			orderGap = Gap{CandidateID: c.ID, ObjectID: id, Reason: "source_order_unproven"}
		}
	}
	if !linear {
		return "", false, Gap{}
	}
	if orderGap.Reason != "" {
		return "", false, orderGap
	}
	if _, err := v.parents(ctx, before); err != nil {
		g.ObjectID, g.Reason = before, graphReason(err)
		return "", false, g
	}
	return before, true, Gap{}
}

func sourceBoundary(ctx context.Context, v *objectView, c Candidate) (string, Gap) {
	before, linear, g := sourceShape(ctx, v, c)
	if g.Reason == "" && !linear {
		g = Gap{CandidateID: c.ID, ObjectID: c.SourceHead, Reason: "topology_unproven"}
	}
	return before, g
}

func proveSquash(ctx context.Context, v *objectView, p *Interval, c Candidate, before string, declared map[string]string) (Landing, Gap) {
	sourceBefore, _, g := sourceShape(ctx, v, c)
	if g.Reason != "" {
		return Landing{}, g
	}
	if _, err := v.parents(ctx, before); err != nil {
		return Landing{}, Gap{CandidateID: c.ID, ObjectID: before, Reason: graphReason(err)}
	}
	matched, g := squashCorrespondence(ctx, v, c, sourceBefore, before, declared)
	if sourceBefore == "" && listingUnproven(matched, g) {
		if contentSquash(ctx, v, c, before, g.Reason == "", declared) {
			return squashLanding(c, before), Gap{}
		}
		if v.meter.failed {
			return Landing{}, Gap{CandidateID: c.ID, ObjectID: c.Terminal, Reason: "input_budget_exhausted"}
		}
	}
	if g.Reason != "" {
		return Landing{}, g
	}
	if !matched {
		for _, part := range listedParts(ctx, v, p, c, sourceBefore, before, declared) {
			matched, g := squashCorrespondence(ctx, v, part.Candidate, part.sourceBefore, before, declared)
			if g.Reason != "" {
				break
			}
			if matched {
				return squashLanding(part.Candidate, before), Gap{}
			}
		}
		return Landing{}, Gap{CandidateID: c.ID, ObjectID: c.Terminal, Reason: "source_correspondence_unproven"}
	}
	return squashLanding(c, before), Gap{}
}

// sourcePart is part of a candidate's listed source, with the commit before it.
type sourcePart struct {
	Candidate
	sourceBefore string
}

// listedParts returns, longest first, the parts of a linear listed source that
// a mismatched landing may have landed instead. GitHub lists commits from the
// base it recorded for the change. When that base is older than the branch's
// real base, the list starts with commits the target already holds, and they
// belong to the changes that landed them: either history before this interval
// or another change's declared terminal. A commit of this interval that no
// other change declared can be this change's own landing, as in a
// fast-forward, so it stays in every part. A push that races the merge can
// leave the reported head ahead of the commit GitHub merged, so the newest
// source commits never landed. Parts that keep the commits the target holds
// come first, so a change whose earlier commits landed unchanged in an earlier
// interval still meets the rewritten-range checks instead of proving by its
// last commits alone. Callers prove each part exactly as they prove a full
// source, and stop at the first part that is unreadable or ambiguous instead
// of trying a shorter one.
func listedParts(ctx context.Context, v *objectView, p *Interval, c Candidate, sourceBefore, before string, declared map[string]string) []sourcePart {
	if sourceBefore == "" {
		return nil
	}
	start := 0
	for ; start < len(c.Source)-1; start++ {
		id := c.Source[start]
		if owner, ok := declared[id]; slices.Contains(p.spine, id) && (!ok || owner == c.ID) {
			break
		}
		present, err := v.ancestor(ctx, id, before)
		if err != nil {
			return nil
		}
		if !present {
			break
		}
	}
	var parts []sourcePart
	for _, from := range slices.Compact([]int{0, start}) {
		for end := len(c.Source); end > start; end-- {
			if from == 0 && end == len(c.Source) {
				continue // The full source already mismatched.
			}
			part := sourcePart{Candidate: c, sourceBefore: sourceBefore}
			part.Source = slices.Clone(c.Source[from:end])
			part.SourceHead = c.Source[end-1]
			if from > 0 {
				part.sourceBefore = c.Source[from-1]
			}
			parts = append(parts, part)
		}
	}
	return parts
}

// False with no gap is a conclusive mismatch. Unreadable or ambiguous edits are
// not evidence against this alternative and must prevent choosing another one.
func squashCorrespondence(ctx context.Context, v *objectView, c Candidate, sourceBefore, before string, declared map[string]string) (bool, Gap) {
	g := Gap{CandidateID: c.ID}
	linear := sourceBefore != ""
	if !linear {
		// Nonlinear sources must contain every source-side commit, including
		// merged side branches. Target ancestors may be listed as context.
		_, err := sourceCorrespondence(ctx, v, c, before)
		if errors.Is(err, errCorrespondence) {
			return false, Gap{CandidateID: c.ID, ObjectID: c.SourceHead, Reason: "source_incomplete"}
		}
		if err != nil {
			return false, Gap{CandidateID: c.ID, ObjectID: c.SourceHead, Reason: editReason(err)}
		}
		matched, empty, err := v.exactMerge(ctx, "", before, c.SourceHead, c.Terminal)
		if err != nil {
			return false, Gap{CandidateID: c.ID, ObjectID: c.Terminal, Reason: editReason(err)}
		}
		if empty && !matched {
			return false, Gap{CandidateID: c.ID, ObjectID: c.Terminal, Reason: "empty_tree_edits"}
		}
		if !matched {
			return false, Gap{}
		}
		// A tree match alone can consume only part of the source edits when
		// the target already contains some of them. Compare the full net edits
		// since the shared branch-update boundary before the weaker witness.
		sourceBefore, err = v.mergeBase(ctx, before, c.SourceHead)
		if err != nil {
			return false, Gap{CandidateID: c.ID, ObjectID: c.SourceHead, Reason: editReason(err)}
		}
	}
	_, err := v.compareTreeEdits(ctx, sourceBefore, c.SourceHead, before, c.Terminal)
	if errors.Is(err, errCorrespondence) {
		return witnessedSquash(ctx, v, c, sourceBefore, before, linear, declared)
	}
	if errors.Is(err, editProofError("empty_tree_edits")) {
		// Without the witness, an empty terminal could be the last commit of a
		// rewritten range, so it stays unproven rather than a mismatch.
		if matched, g := witnessedSquash(ctx, v, c, sourceBefore, before, linear, declared); matched || g.Reason != "" {
			return matched, g
		}
	}
	if err != nil {
		g.ObjectID, g.Reason = c.Terminal, editReason(err)
		return false, g
	}
	return true, Gap{}
}

// listingUnproven reports a squash of a nonlinear source that its listed
// commits did not prove: a conclusive mismatch, or a list missing commits the
// source graph holds. Unreadable or ambiguous evidence stays a gap.
func listingUnproven(matched bool, g Gap) bool {
	return !matched && (g.Reason == "" || g.Reason == "source_incomplete")
}

// contentSquash proves a squash by its files when the listed commits do not
// account for it. Providers can list too few commits for a source holding
// merges, as in a stack whose branches merge their parent branches, and a push
// after the merge moves the head past the commit that was squashed. The
// terminal must hold exactly the tree of a clean three-way merge of the head,
// or of a listed commit, onto the squash parent. The merge base is the
// provider's reported base, which for a stacked change is the previous
// change's head; without one, or when it is not available locally, it is the
// unique merge base of the squash parent and that commit. An empty terminal
// is never proved this way, and like a witnessed squash the terminal must not
// be the last commit of a longer rebase replaying source commits. A rebase can
// replay commits the list omits, so when listed is false the replay check
// also covers every commit of the source range.
func contentSquash(ctx context.Context, v *objectView, c Candidate, before string, listed bool, declared map[string]string) bool {
	base := c.SourceBase
	if base != "" {
		if _, err := v.parents(ctx, base); err != nil {
			if v.meter.failed {
				return false
			}
			base = ""
		}
	}
	// The source ends at its head, so the newest commits are tried first.
	heads := slices.Clone(c.Source)
	slices.Reverse(heads)
	for _, head := range heads {
		if err := v.meter.node(); err != nil {
			return false
		}
		mergeBase := base
		var err error
		if mergeBase == "" {
			mergeBase, err = v.mergeBase(ctx, before, head)
		}
		var matched, empty bool
		if err == nil {
			matched, empty, err = v.exactMerge(ctx, mergeBase, before, head, c.Terminal)
		}
		if _, ok := errors.AsType[editProofError](err); ok {
			continue
		}
		if err != nil {
			return false
		}
		if matched && !empty {
			return squashWithoutReplay(ctx, v, c, before, base, listed, declared)
		}
	}
	// A stack can incorporate another branch after the reported base.
	// The original base still bounds the replay check, including omitted commits.
	return !listed && base != "" && stackUpdateMatches(ctx, v, c, before) &&
		squashWithoutReplay(ctx, v, c, before, base, listed, declared)
}

func squashWithoutReplay(ctx context.Context, v *objectView, c Candidate, before, base string, listed bool, declared map[string]string) bool {
	replayed := c
	var err error
	if !listed {
		if replayed, err = withOmittedSource(ctx, v, c, before, base); err != nil {
			return false
		}
	}
	rebased, err := rebaseReplayPossible(ctx, v, replayed, before, false, declared)
	return err == nil && !rebased
}

// Merging the update into the target must leave its tree unchanged. This
// rules out skipping work that the child still owes. The remaining source
// edits must then reproduce the entire nonempty landing tree.
func stackUpdateMatches(ctx context.Context, v *objectView, c Candidate, before string) bool {
	for _, id := range c.Source {
		parents, err := v.parents(ctx, id)
		if err != nil {
			return false
		}
		if len(parents) != 2 || parents[0] != c.SourceBase || id == c.SourceHead {
			continue
		}
		ancestor, err := v.ancestor(ctx, id, c.SourceHead)
		if err != nil || !ancestor {
			return false
		}
		base, err := v.mergeBase(ctx, before, id)
		if err != nil {
			return false
		}
		included, _, err := v.exactMerge(ctx, base, before, id, before)
		if err != nil || !included {
			return false
		}
		match, empty, err := v.exactMerge(ctx, id, before, c.SourceHead, c.Terminal)
		return err == nil && match && !empty
	}
	return false
}

// withOmittedSource adds to the listed source the commits it omits from the
// source range: those the head reaches and neither the squash parent nor the
// reported base does. Only the omitted commits add replay checks, so a list
// missing nothing costs one revision walk.
func withOmittedSource(ctx context.Context, v *objectView, c Candidate, before, base string) (Candidate, error) {
	ids, err := v.introduced(ctx, c.SourceHead, before, base)
	if err != nil {
		return Candidate{}, err
	}
	listed := make(map[string]bool, len(c.Source))
	for _, id := range c.Source {
		listed[id] = true
	}
	c.Source = slices.Clone(c.Source)
	for _, id := range ids {
		if !listed[id] {
			c.Source = append(c.Source, id)
		}
	}
	return c, nil
}

func editReason(err error) string {
	if failure, ok := errors.AsType[editProofError](err); ok {
		return string(failure)
	}
	return graphReason(err)
}

func proveSingleParent(ctx context.Context, v *objectView, p *Interval, c Candidate, before string, declared map[string]string) (Landing, Gap) {
	sourceBefore, linear, g := sourceShape(ctx, v, c)
	if g.Reason != "" {
		return Landing{}, g
	}
	if _, err := v.parents(ctx, before); err != nil {
		return Landing{}, Gap{CandidateID: c.ID, ObjectID: before, Reason: graphReason(err)}
	}
	attempts := singleParentAttempts(ctx, v, p, c, sourceBefore, linear, before, declared)
	// A nonlinear source has no rewritten-range alternative, so the squash
	// attempt alone decides it.
	if squash := attempts[0]; !linear && listingUnproven(squash.state == attemptMatch, squash.gap) && contentSquash(ctx, v, c, before, squash.gap.Reason == "", declared) {
		attempts[0] = proofAttempt{state: attemptMatch, landing: squashLanding(c, before)}
	}
	if mismatched(attempts) {
		// Each part gets the same alternatives as the full source, so a rebase
		// of the part is never mistaken for a squash by its terminal alone.
		for _, part := range listedParts(ctx, v, p, c, sourceBefore, before, declared) {
			partAttempts := singleParentAttempts(ctx, v, p, part.Candidate, part.sourceBefore, true, before, declared)
			if !mismatched(partAttempts) {
				if slices.ContainsFunc(partAttempts, func(a proofAttempt) bool { return a.state == attemptInconclusive }) {
					break
				}
				return resolveAlternatives(c, partAttempts, v.meter.failed)
			}
		}
	}
	return resolveAlternatives(c, attempts, v.meter.failed)
}

func singleParentAttempts(ctx context.Context, v *objectView, p *Interval, c Candidate, sourceBefore string, linear bool, before string, declared map[string]string) []proofAttempt {
	matched, g := squashCorrespondence(ctx, v, c, sourceBefore, before, declared)
	squash := proofAttempt{state: attemptMismatch}
	if g.Reason != "" {
		squash = proofAttempt{gap: g}
	} else if matched {
		squash = proofAttempt{state: attemptMatch, landing: squashLanding(c, before)}
	}
	// A source graph containing merges cannot be the linear, one-to-one
	// source chain required by either rewritten-range alternative.
	ranges := [2]proofAttempt{{state: attemptMismatch}, {state: attemptMismatch}}
	if linear {
		ranges = rangeAlternatives(ctx, v, p, c, sourceBefore, before, declared)
	}
	return []proofAttempt{squash, ranges[0], ranges[1]}
}

func mismatched(attempts []proofAttempt) bool {
	return !slices.ContainsFunc(attempts, func(a proofAttempt) bool { return a.state != attemptMismatch })
}

func squashLanding(c Candidate, before string) Landing {
	return Landing{
		CandidateID: c.ID, Proofs: []string{"squash"}, Before: before, Terminal: c.Terminal,
		Spine: []string{c.Terminal}, Source: slices.Clone(c.Source), Introduced: []string{c.Terminal},
	}
}
