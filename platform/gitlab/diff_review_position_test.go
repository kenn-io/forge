package gitlab

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

type draftPosition struct {
	BaseSHA  string `json:"base_sha"`
	StartSHA string `json:"start_sha"`
	HeadSHA  string `json:"head_sha"`
	OldPath  string `json:"old_path"`
	NewPath  string `json:"new_path"`
	OldLine  int    `json:"old_line"`
	NewLine  int    `json:"new_line"`
}

// gitlabDraftServer places drafts the way GitLab does: a position resolves only
// when it names a line of the diff exactly, with both line numbers for an
// unchanged line. A draft that does not resolve is still created, with a null
// line_code. Publishing it reports success but saves no comment. GitLab
// can still place a wrong start_sha; here it does not resolve, so a test notices.
// The head is the only commit on "base". Older GitLab releases refuse a commit_id
// unless the position's base and start are both that commit's parent.
type gitlabDraftServer struct {
	versions  string
	lines     []draftPosition
	pending   map[string]draftPosition
	resolved  map[string]bool
	published []draftPosition
	created   int
}

func (s *gitlabDraftServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const mergeRequest = "/api/v4/projects/42/merge_requests/7"
	draftID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, mergeRequest+"/draft_notes/"), "/publish")
	_, isDraft := s.pending[draftID]
	switch {
	case r.Method == http.MethodGet && r.URL.Path == mergeRequest+"/versions":
		writeJSON(w, s.versions)
	case r.Method == http.MethodPost && r.URL.Path == mergeRequest+"/draft_notes":
		var body struct {
			CommitID string        `json:"commit_id"`
			Position draftPosition `json:"position"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.CommitID != "" && (body.Position.BaseSHA != "base" || body.Position.StartSHA != "base") {
			http.Error(w, `{"message": {"commit_id": ["does not match the diff refs"]}}`, http.StatusBadRequest)
			return
		}
		s.created++
		id := strconv.Itoa(54 + s.created)
		s.pending[id] = body.Position
		for _, line := range s.lines {
			if line == body.Position {
				s.resolved[id] = true
				writeJSON(w, fmt.Sprintf(`{"id": %s, "line_code": "abc_%d_%d"}`, id, line.OldLine, line.NewLine))
				return
			}
		}
		writeJSON(w, fmt.Sprintf(`{"id": %s, "line_code": null}`, id))
	case isDraft && r.Method == http.MethodPut:
		if s.resolved[draftID] {
			s.published = append(s.published, s.pending[draftID])
		}
		delete(s.pending, draftID)
		w.WriteHeader(http.StatusNoContent)
	case isDraft && r.Method == http.MethodDelete:
		delete(s.pending, draftID)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func TestGitLabPublishDiffReviewDraftPlacesCommentOnReviewedLine(t *testing.T) {
	const (
		sameTarget = `[{"head_commit_sha":"head","base_commit_sha":"base","start_commit_sha":"base"}]`
		// The target branch moved on from the merge base before the last push.
		targetAdvanced = `[{"head_commit_sha":"head","base_commit_sha":"base","start_commit_sha":"target"}]`
		pushedSince    = `[
			{"head_commit_sha":"newer-head","base_commit_sha":"newer-base","start_commit_sha":"newer-target"},
			{"head_commit_sha":"head","base_commit_sha":"base","start_commit_sha":"target"},
			{"head_commit_sha":"older-head","base_commit_sha":"base","start_commit_sha":"older-target"}
		]`
		retargeted = `[
			{"head_commit_sha":"head","base_commit_sha":"base","start_commit_sha":"target"},
			{"head_commit_sha":"head","base_commit_sha":"older-base","start_commit_sha":"older-target"}
		]`
	)
	eight, nine := 8, 9
	added := platform.DiffReviewLineRange{Path: "a.go", Side: "right", Line: 9, NewLine: &nine, LineType: "add"}
	removed := platform.DiffReviewLineRange{Path: "a.go", Side: "left", Line: 8, OldLine: &eight, LineType: "delete"}
	unchanged := platform.DiffReviewLineRange{
		Path: "a.go", Side: "right", Line: 9, OldLine: &eight, NewLine: &nine, LineType: "context",
	}
	unchangedFromLeft := unchanged
	unchangedFromLeft.Side, unchangedFromLeft.Line = "left", 8
	renamed := unchanged
	renamed.OldPath, renamed.Path = "old.go", "new.go"

	at := func(startSHA string, oldLine, newLine int) draftPosition {
		return draftPosition{
			BaseSHA: "base", StartSHA: startSHA, HeadSHA: "head",
			OldPath: "a.go", NewPath: "a.go", OldLine: oldLine, NewLine: newLine,
		}
	}
	renamedLine := at("base", 8, 9)
	renamedLine.OldPath, renamedLine.NewPath = "old.go", "new.go"

	tests := []struct {
		name      string
		versions  string
		lineRange platform.DiffReviewLineRange
		line      draftPosition
	}{
		{"added line", sameTarget, added, at("base", 0, 9)},
		{"removed line", sameTarget, removed, at("base", 8, 0)},
		{"unchanged line", sameTarget, unchanged, at("base", 8, 9)},
		{"unchanged line picked on the left", sameTarget, unchangedFromLeft, at("base", 8, 9)},
		{"unchanged line in a renamed file", sameTarget, renamed, renamedLine},
		{"target branch advanced", targetAdvanced, added, at("target", 0, 9)},
		{"commits pushed after the review", pushedSince, added, at("target", 0, 9)},
		{"removed line with commits pushed after the review", pushedSince, removed, at("target", 8, 0)},
		{"added line after the base moved under the same head", retargeted, added, at("target", 0, 9)},
		{"unchanged line after the base moved under the same head", retargeted, unchanged, at("target", 8, 9)},
		{"whitespace-only change reviewed as unchanged", sameTarget, unchanged, at("base", 0, 9)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &gitlabDraftServer{
				versions: tt.versions, lines: []draftPosition{tt.line},
				pending: map[string]draftPosition{}, resolved: map[string]bool{},
			}
			server := httptest.NewServer(fake)
			defer server.Close()
			lineRange := tt.lineRange
			lineRange.DiffHeadSHA, lineRange.DiffBaseSHA, lineRange.MergeBaseSHA = "head", "base", "base"

			_, err := newTestClient(t, server.URL).PublishDiffReviewDraft(
				t.Context(), projectRef(), 7, platform.PublishDiffReviewDraftInput{
					Action:   platform.ReviewActionComment,
					Comments: []platform.LocalDiffReviewDraftComment{{ID: 1, Body: "note", Range: lineRange}},
				},
			)

			require.NoError(t, err)
			assert.Equal(t, []draftPosition{tt.line}, fake.published)
			assert.Empty(t, fake.pending)
		})
	}
}

func TestGitLabPublishDiffReviewDraftRefusesUnknownTarget(t *testing.T) {
	eight, nine := 8, 9
	added := platform.DiffReviewLineRange{Path: "a.go", Side: "right", Line: 9, NewLine: &nine, LineType: "add"}
	removed := platform.DiffReviewLineRange{Path: "a.go", Side: "left", Line: 8, OldLine: &eight, LineType: "delete"}
	unchanged := platform.DiffReviewLineRange{
		Path: "a.go", Side: "right", Line: 9, OldLine: &eight, NewLine: &nine, LineType: "context",
	}
	// Line 9 is an added line, so a comment on it before the refused one shows
	// that one bad target stops the whole review before anything is visible.
	placed := draftPosition{
		BaseSHA: "base", StartSHA: "target", HeadSHA: "head", OldPath: "a.go", NewPath: "a.go", NewLine: 9,
	}
	const reviewed = `[{"head_commit_sha":"head","base_commit_sha":"base","start_commit_sha":"target"}]`
	unchangedElsewhere := unchanged
	unchangedElsewhere.Path = "b.go"

	tests := []struct {
		name      string
		versions  string
		lineRange platform.DiffReviewLineRange
		code      platform.PlatformErrorCode
	}{
		{
			"reviewed head has no version",
			`[{"head_commit_sha":"newer-head","base_commit_sha":"base","start_commit_sha":"target"}]`,
			added, platform.ErrCodeStaleState,
		},
		{
			"reviewed base has no version",
			`[{"head_commit_sha":"head","base_commit_sha":"other-base","start_commit_sha":"target"}]`,
			added, platform.ErrCodeStaleState,
		},
		{
			"removed line when the base moved under the same head",
			`[
				{"head_commit_sha":"head","base_commit_sha":"base","start_commit_sha":"target"},
				{"head_commit_sha":"head","base_commit_sha":"older-base","start_commit_sha":"older-target"}
			]`,
			removed, platform.ErrCodeConflict,
		},
		{"removed line is not in the diff", reviewed, removed, platform.ErrCodeConflict},
		{"unchanged line is not in the diff", reviewed, unchangedElsewhere, platform.ErrCodeConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &gitlabDraftServer{
				versions: tt.versions, lines: []draftPosition{placed},
				pending: map[string]draftPosition{}, resolved: map[string]bool{},
			}
			server := httptest.NewServer(fake)
			defer server.Close()
			comments := []platform.LocalDiffReviewDraftComment{
				{ID: 1, Body: "first", Range: added}, {ID: 2, Body: "second", Range: tt.lineRange},
			}
			for i := range comments {
				comments[i].Range.DiffHeadSHA = "head"
				comments[i].Range.DiffBaseSHA = "base"
				comments[i].Range.MergeBaseSHA = "base"
			}

			result, err := newTestClient(t, server.URL).PublishDiffReviewDraft(
				t.Context(), projectRef(), 7, platform.PublishDiffReviewDraftInput{
					Action: platform.ReviewActionComment, Comments: comments,
				},
			)

			var platformErr *platform.Error
			require.ErrorAs(t, err, &platformErr)
			assert.Equal(t, tt.code, platformErr.Code)
			assert.Nil(t, result)
			assert.Empty(t, fake.published)
			assert.Empty(t, fake.pending, "no draft may stay behind on GitLab")
		})
	}
}
