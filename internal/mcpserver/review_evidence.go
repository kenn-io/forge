package mcpserver

import (
	"maps"
	"slices"
	"strings"

	"go.kenn.io/forge/internal/gitclone"
)

type contextReviewEvidence struct {
	ReadSupported bool           `json:"read_supported"`
	Incomplete    bool           `json:"incomplete"`
	Threads       []ReviewThread `json:"threads"`
}

type ReviewThread struct {
	ID          string `json:"id"`
	DiffHeadSHA string `json:"diff_head_sha"`
	Resolved    bool   `json:"resolved"`
	Revision    string `json:"revision"`
}

func reviewEvidence(detail PullDetail) *contextReviewEvidence {
	head := detail.Pull.HeadSHA
	out := &contextReviewEvidence{
		ReadSupported: detail.ReadReviewThreads,
		Incomplete:    !detail.ReadReviewThreads || !detail.DetailLoaded || detail.DetailFetchedAt == "",
		Threads:       []ReviewThread{},
	}
	byID := make(map[string]*ReviewThread)
	for _, event := range detail.Events {
		if event.EventType != "review_comment" {
			continue
		}
		thread := event.ReviewThread
		if thread == nil || thread.ID == "" {
			out.Incomplete = true
			continue
		}
		if prior, seen := byID[thread.ID]; seen && (prior == nil || *prior != *thread) {
			// Keep the ID marked so a later reply cannot restore a conflicting thread.
			byID[thread.ID] = nil
			out.Incomplete = true
			continue
		}
		byID[thread.ID] = thread
	}
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		if byID[id] == nil {
			continue
		}
		thread := *byID[id]
		thread.Revision = reviewRevision(head, thread.DiffHeadSHA)
		if thread.Revision == "unknown" {
			out.Incomplete = true
		}
		out.Threads = append(out.Threads, thread)
	}
	// A PR detail refresh may skip or fail the thread read and still advance
	// detail_fetched_at. With no observations, coverage is unknown.
	if len(out.Threads) == 0 {
		out.Incomplete = true
	}
	return out
}

func reviewHeadKnown(sha string) bool {
	return gitclone.IsFullHexSHA(sha) && strings.Trim(sha, "0") != ""
}

func reviewRevision(head, diff string) string {
	if len(head) != len(diff) || !reviewHeadKnown(head) || !reviewHeadKnown(diff) {
		return "unknown"
	}
	if strings.EqualFold(head, diff) {
		return "current"
	}
	return "stale"
}
