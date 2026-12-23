package gitlab

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	gitlab "gitlab.com/gitlab-org/api/client-go/v3"
	"go.kenn.io/forge/platform"
)

func (c *Client) PublishDiffReviewDraft(
	ctx context.Context,
	ref platform.RepoRef,
	number int,
	input platform.PublishDiffReviewDraftInput,
) (*platform.PublishedDiffReview, error) {
	pid, err := projectLookupArg(ref)
	if err != nil {
		return nil, err
	}
	positions, err := c.reviewedPositions(ctx, pid, int64(number), input.Comments)
	if err != nil {
		return nil, err
	}
	createdDraftIDs := make([]int64, 0, len(input.Comments))
	publishedCommentIDs := make([]int64, 0, len(input.Comments))
	submittedAt := time.Now().UTC()
	for i, comment := range input.Comments {
		draftID, err := c.createPlacedDraftNote(ctx, pid, int64(number), comment, positions[i])
		if err != nil {
			if cleanupErr := c.deleteDraftNotes(ctx, pid, int64(number), createdDraftIDs); cleanupErr != nil {
				return nil, fmt.Errorf("%w; cleanup failed: %w", err, cleanupErr)
			}
			return nil, err
		}
		createdDraftIDs = append(createdDraftIDs, draftID)
	}
	publishedAnyDraft := false
	publishOpts := []gitlab.RequestOptionFunc{gitlab.WithContext(ctx)}
	if !c.disableRetries {
		// GitLab consumes the draft note when publishing it, so retrying a 5xx
		// after a lost reply can turn a published note into a 404.
		publishOpts = append(publishOpts, gitlab.WithRequestRetry(retryNonIdempotentGitLabRequest))
	}
	for i, draftID := range createdDraftIDs {
		if _, err := c.api.DraftNotes.PublishDraftNote(pid, int64(number), draftID, publishOpts...); err != nil {
			if publishedAnyDraft {
				mappedErr := c.mapGitLabError("publish_draft_note", err)
				if cleanupErr := c.deleteDraftNotes(ctx, pid, int64(number), createdDraftIDs[i:]); cleanupErr != nil {
					mappedErr = fmt.Errorf("%w; cleanup failed: %w", mappedErr, cleanupErr)
				}
				return &platform.PublishedDiffReview{SubmittedAt: submittedAt}, &platform.DiffReviewPublishPartialError{
					Err:                 mappedErr,
					PublishedCommentIDs: publishedCommentIDs,
				}
			}
			if cleanupErr := c.deleteDraftNotes(ctx, pid, int64(number), createdDraftIDs); cleanupErr != nil {
				return nil, fmt.Errorf("%w; cleanup failed: %w", c.mapGitLabError("publish_draft_note", err), cleanupErr)
			}
			return nil, c.mapGitLabError("publish_draft_note", err)
		}
		publishedAnyDraft = true
		if i < len(input.Comments) && input.Comments[i].ID > 0 {
			publishedCommentIDs = append(publishedCommentIDs, input.Comments[i].ID)
		}
	}
	publishedAny := publishedAnyDraft
	if input.Action == platform.ReviewActionApprove {
		sha := reviewHeadSHA(input)
		if sha == "" {
			return gitlabPublishFailure(submittedAt, publishedAny, publishedCommentIDs, errors.New("approve_merge_request: missing review head sha"))
		}
		_, _, err := c.api.MergeRequestApprovals.ApproveMergeRequest(
			pid,
			int64(number),
			&gitlab.ApproveMergeRequestOptions{SHA: nonEmptyStringPtr(sha)},
			gitlab.WithContext(ctx),
		)
		if err != nil {
			return gitlabPublishFailure(submittedAt, publishedAny, publishedCommentIDs, mapGitLabMutationError(c.host, "approve_merge_request", sha, err))
		}
		publishedAny = true
	}
	if body := input.Body; strings.TrimSpace(body) != "" {
		if _, _, err := c.api.Notes.CreateMergeRequestNote(
			pid,
			int64(number),
			&gitlab.CreateMergeRequestNoteOptions{Body: &body},
			gitlab.WithContext(ctx),
		); err != nil {
			return gitlabPublishFailure(submittedAt, publishedAny, publishedCommentIDs, c.mapGitLabError("create_merge_request_note", err))
		}
	}
	return &platform.PublishedDiffReview{SubmittedAt: submittedAt}, nil
}

func gitlabPublishFailure(
	submittedAt time.Time,
	publishedAny bool,
	publishedCommentIDs []int64,
	err error,
) (*platform.PublishedDiffReview, error) {
	if publishedAny {
		return &platform.PublishedDiffReview{SubmittedAt: submittedAt}, &platform.DiffReviewPublishPartialError{
			Err:                 err,
			PublishedCommentIDs: publishedCommentIDs,
		}
	}
	return nil, err
}

func (c *Client) deleteDraftNotes(ctx context.Context, pid any, number int64, draftIDs []int64) error {
	errs := make([]error, 0)
	for _, draftID := range draftIDs {
		if _, err := c.api.DraftNotes.DeleteDraftNote(pid, number, draftID, gitlab.WithContext(ctx)); err != nil {
			errs = append(errs, c.mapGitLabError("delete_draft_note", err))
		}
	}
	return errors.Join(errs...)
}

func (c *Client) ListMergeRequestReviewThreads(
	ctx context.Context,
	ref platform.RepoRef,
	number int,
) ([]platform.MergeRequestReviewThread, error) {
	pid, normalizedRef, err := c.projectScopedArg(ctx, ref)
	if err != nil {
		return nil, err
	}
	parentURL := gitLabMergeRequestURL(normalizedRef, number)
	return collectGitLabPages(ctx, func(ctx context.Context, page int64) ([]platform.MergeRequestReviewThread, int64, error) {
		discussions, nextPage, err := c.listMergeRequestDiscussionsPage(
			ctx, pid, normalizedRef, number, page,
		)
		if err != nil {
			return nil, 0, err
		}
		var out []platform.MergeRequestReviewThread
		for _, discussion := range discussions {
			out = append(out, gitlabReviewThreads(parentURL, discussion)...)
		}
		return out, nextPage, nil
	})
}

func (c *Client) ResolveDiffReviewThread(
	ctx context.Context,
	ref platform.RepoRef,
	number int,
	providerThreadID string,
) error {
	return c.ResolveThread(ctx, ref, number, providerThreadID, true)
}

func (c *Client) UnresolveDiffReviewThread(
	ctx context.Context,
	ref platform.RepoRef,
	number int,
	providerThreadID string,
) error {
	return c.ResolveThread(ctx, ref, number, providerThreadID, false)
}

// reviewedPositions returns each comment's position in the diff version GitLab
// recorded for the reviewed head and base. It writes nothing, so a comment whose
// target is unknown stops the review before GitLab has any part of it.
func (c *Client) reviewedPositions(
	ctx context.Context,
	pid any,
	number int64,
	comments []platform.LocalDiffReviewDraftComment,
) ([]*gitlab.PositionOptions, error) {
	positions := make([]*gitlab.PositionOptions, 0, len(comments))
	if len(comments) == 0 {
		return positions, nil
	}
	versions, err := collectGitLabPages(ctx, func(ctx context.Context, page int64) ([]*gitlab.MergeRequestDiffVersion, int64, error) {
		versions, resp, err := c.api.MergeRequests.GetMergeRequestDiffVersions(
			pid, number,
			&gitlab.GetMergeRequestDiffVersionsOptions{Page: page, PerPage: defaultPageSize},
			gitlab.WithContext(ctx),
		)
		if err != nil {
			return nil, 0, c.mapGitLabError("list_merge_request_diff_versions", err)
		}
		return versions, nextGitLabPage(resp), nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", platform.ErrDiffReviewNotStarted, err)
	}
	for _, comment := range comments {
		version, err := c.reviewedDiffVersion(versions, comment.Range)
		if err != nil {
			return nil, err
		}
		positions = append(positions, gitlabPositionOptions(comment.Range, version))
	}
	return positions, nil
}

// reviewedDiffVersion picks the newest version with the reviewed head and base.
// GitLab lists versions newest first.
func (c *Client) reviewedDiffVersion(
	versions []*gitlab.MergeRequestDiffVersion,
	lineRange platform.DiffReviewLineRange,
) (*gitlab.MergeRequestDiffVersion, error) {
	headSHA := firstNonEmpty(lineRange.DiffHeadSHA, lineRange.CommitSHA)
	var reviewed *gitlab.MergeRequestDiffVersion
	baseSHAs := map[string]struct{}{}
	for _, version := range versions {
		if version.HeadCommitSHA != headSHA {
			continue
		}
		baseSHAs[version.BaseCommitSHA] = struct{}{}
		if reviewed == nil && (lineRange.DiffBaseSHA == "" || version.BaseCommitSHA == lineRange.DiffBaseSHA) {
			reviewed = version
		}
	}
	if reviewed == nil {
		return nil, c.draftPositionError(platform.ErrCodeStaleState, lineRange, "GitLab has no diff version for the reviewed commits")
	}
	// Drafts record the head they were written against but not the base, and a
	// removed line is only identified by its number in the base.
	if len(baseSHAs) > 1 && lineRange.Side == "left" && lineRange.LineType != "context" {
		return nil, c.draftPositionError(platform.ErrCodeConflict, lineRange,
			"the merge base changed without a new push, so the reviewed removed line is unknown")
	}
	return reviewed, nil
}

// createPlacedDraftNote creates a pending draft and checks that GitLab found its
// line. GitLab accepts a position that matches no line of the diff, and many
// releases then report publishing it as a success without saving a comment.
func (c *Client) createPlacedDraftNote(
	ctx context.Context,
	pid any,
	number int64,
	comment platform.LocalDiffReviewDraftComment,
	position *gitlab.PositionOptions,
) (int64, error) {
	// No commit_id: it makes the draft a comment on that commit's own diff, and
	// older GitLab releases refuse it unless base and start are both the
	// commit's parent.
	draftNote, _, err := c.api.DraftNotes.CreateDraftNote(
		pid,
		number,
		&gitlab.CreateDraftNoteOptions{
			Note:     new(comment.Body),
			Position: position,
		},
		gitlab.WithContext(ctx),
	)
	if err != nil {
		return 0, c.mapGitLabError("create_draft_note", err)
	}
	if draftNote.LineCode != "" {
		return draftNote.ID, nil
	}
	unplaced := c.draftPositionError(platform.ErrCodeConflict, comment.Range, "GitLab cannot find the reviewed line in the diff")
	if err := c.deleteDraftNotes(ctx, pid, number, []int64{draftNote.ID}); err != nil {
		return 0, fmt.Errorf("%w; cleanup failed: %w", unplaced, err)
	}
	if position.OldLine != nil && position.NewLine != nil {
		// With whitespace changes hidden, a re-indented line is reviewed as
		// unchanged, but GitLab has it as an added line. The head commit still
		// identifies it by its new number.
		added := *position
		added.OldLine = nil
		return c.createPlacedDraftNote(ctx, pid, number, comment, &added)
	}
	return 0, unplaced
}

func (c *Client) draftPositionError(
	code platform.PlatformErrorCode,
	lineRange platform.DiffReviewLineRange,
	reason string,
) error {
	return &platform.Error{
		Code:         code,
		Provider:     platform.KindGitLab,
		PlatformHost: c.host,
		Capability:   "create_draft_note",
		Err:          fmt.Errorf("%s:%d: %s", lineRange.Path, lineRange.Line, reason),
	}
}

func gitlabPositionOptions(
	lineRange platform.DiffReviewLineRange,
	version *gitlab.MergeRequestDiffVersion,
) *gitlab.PositionOptions {
	positionType := "text"
	next := &gitlab.PositionOptions{
		PositionType: &positionType,
		HeadSHA:      nonEmptyStringPtr(version.HeadCommitSHA),
		BaseSHA:      nonEmptyStringPtr(version.BaseCommitSHA),
		StartSHA:     nonEmptyStringPtr(version.StartCommitSHA),
		NewPath:      new(lineRange.Path),
		OldPath:      new(firstNonEmpty(lineRange.OldPath, lineRange.Path)),
	}
	// GitLab wants one number for an added or removed line and both for an
	// unchanged line.
	unchanged := lineRange.LineType == "context"
	if lineRange.Side == "left" {
		next.OldLine = new(int64(lineRange.Line))
		if unchanged && lineRange.NewLine != nil {
			next.NewLine = new(int64(*lineRange.NewLine))
		}
	} else {
		next.NewLine = new(int64(lineRange.Line))
		if unchanged && lineRange.OldLine != nil {
			next.OldLine = new(int64(*lineRange.OldLine))
		}
	}
	if lineRange.StartLine != nil && lineRange.StartSide != "" {
		next.LineRange = &gitlab.LineRangeOptions{
			Start: gitlabLinePosition(lineRange.StartSide, *lineRange.StartLine),
			End:   gitlabLinePosition(lineRange.Side, lineRange.Line),
		}
	}
	return next
}

func gitlabLinePosition(side string, line int) *gitlab.LinePositionOptions {
	positionType := "new"
	next := &gitlab.LinePositionOptions{Type: &positionType}
	if side == "left" {
		positionType = "old"
		next.OldLine = new(int64(line))
	} else {
		next.NewLine = new(int64(line))
	}
	return next
}

func gitlabReviewThreads(parentURL string, discussion *gitlab.Discussion) []platform.MergeRequestReviewThread {
	root := gitlabReviewThreadRoot(discussion)
	if root == nil {
		return nil
	}
	return []platform.MergeRequestReviewThread{gitlabReviewThread(parentURL, discussion.ID, root)}
}

// gitlabReviewThreadRoot returns the note that anchors a discussion in the diff,
// or nil when there is none. GitLab copies its position onto every reply, so a
// position alone does not make a note the root.
func gitlabReviewThreadRoot(discussion *gitlab.Discussion) *gitlab.Note {
	if discussion == nil {
		return nil
	}
	for _, note := range discussion.Notes {
		if note != nil && !note.System && note.Position != nil {
			return note
		}
	}
	return nil
}

func gitlabReviewThread(parentURL string, discussionID string, note *gitlab.Note) platform.MergeRequestReviewThread {
	lineRange := gitlabReviewLineRange(note.Position)
	resolvedAt := (*time.Time)(nil)
	if note.Resolved && note.UpdatedAt != nil {
		updated := note.UpdatedAt.UTC()
		resolvedAt = &updated
	}
	createdAt := time.Time{}
	if note.CreatedAt != nil {
		createdAt = note.CreatedAt.UTC()
	}
	updatedAt := createdAt
	if note.UpdatedAt != nil {
		updatedAt = note.UpdatedAt.UTC()
	}
	return platform.MergeRequestReviewThread{
		ProviderThreadID:  discussionID,
		ProviderCommentID: strconv.FormatInt(note.ID, 10),
		Body:              note.Body,
		AuthorLogin:       note.Author.Username,
		DirectURL:         noteDirectURL(parentURL, note.ID),
		Range:             lineRange,
		Resolved:          note.Resolved,
		CreatedAt:         createdAt,
		UpdatedAt:         updatedAt,
		ResolvedAt:        resolvedAt,
	}
}

func gitlabReviewLineRange(position *gitlab.NotePosition) platform.DiffReviewLineRange {
	lineRange := platform.DiffReviewLineRange{
		Path:         firstNonEmpty(position.NewPath, position.OldPath),
		OldPath:      position.OldPath,
		Side:         "right",
		Line:         int(position.NewLine),
		LineType:     "add",
		DiffHeadSHA:  position.HeadSHA,
		DiffBaseSHA:  position.BaseSHA,
		MergeBaseSHA: position.StartSHA,
		CommitSHA:    position.HeadSHA,
	}
	if position.OldLine > 0 && position.NewLine > 0 {
		lineRange.LineType = "context"
		oldLine := int(position.OldLine)
		newLine := int(position.NewLine)
		lineRange.OldLine = &oldLine
		lineRange.NewLine = &newLine
	} else if position.OldLine > 0 && position.NewLine == 0 {
		lineRange.Side = "left"
		lineRange.Line = int(position.OldLine)
		lineRange.LineType = "delete"
		oldLine := int(position.OldLine)
		lineRange.OldLine = &oldLine
	} else if position.NewLine > 0 {
		newLine := int(position.NewLine)
		lineRange.NewLine = &newLine
	}
	if position.LineRange != nil && position.LineRange.StartRange != nil {
		start := position.LineRange.StartRange
		startSide := "right"
		startLine := int(start.NewLine)
		if start.Type == "old" {
			startSide = "left"
			startLine = int(start.OldLine)
		}
		if startLine > 0 {
			lineRange.StartSide = startSide
			lineRange.StartLine = &startLine
		}
	}
	return lineRange
}

func reviewHeadSHA(input platform.PublishDiffReviewDraftInput) string {
	if input.HeadSHA != "" {
		return input.HeadSHA
	}
	for _, comment := range input.Comments {
		if comment.Range.DiffHeadSHA != "" {
			return comment.Range.DiffHeadSHA
		}
		if comment.Range.CommitSHA != "" {
			return comment.Range.CommitSHA
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func nonEmptyStringPtr(values ...string) *string {
	value := firstNonEmpty(values...)
	if value == "" {
		return nil
	}
	return &value
}
