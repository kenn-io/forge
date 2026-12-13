package db

import (
	"context"
	"errors"
	"slices"
	"sync"
)

// ListCollapsedActivityProjection reads the hidden-event high-water mark, then
// the directly rendered rows and authoritative parents on separate read
// connections. The cursor comes first so the next poll picks up newer events.
// The reads share no snapshot: other changes that land between them can be
// missing, or leave standalone rows and threads disagreeing (for example, on
// whether a repository is private), until a full refresh.
func (d *DB) ListCollapsedActivityProjection(
	ctx context.Context,
	opts ListActivityProjectionOpts,
) (ActivityProjection, error) {
	eventCursor, err := activityEventCursorWithQueryer(ctx, d.roStmts, opts.ListActivityOpts)
	if err != nil {
		return ActivityProjection{}, err
	}

	var directRows []ActivityItem
	var directErr error
	var direct sync.WaitGroup
	direct.Go(func() {
		directOpts := opts.ListActivityOpts
		directOpts.DirectProjectionOnly = true
		directRows, directErr = listActivityWithQueryer(ctx, d.roStmts, directOpts)
	})

	subjectLimit := opts.SubjectLimit
	if subjectLimit <= 0 {
		subjectLimit = opts.Limit
	}
	subjects, err := listActivitySubjectsWithQueryer(ctx, d.roStmts, ActivitySubjectsOpts(opts.ListActivityOpts, opts.SubjectBefore, subjectLimit))
	direct.Wait()
	if err := errors.Join(directErr, err); err != nil {
		return ActivityProjection{}, err
	}
	return ActivityProjection{
		DirectRows:  directRows,
		Subjects:    subjects,
		EventCursor: eventCursor,
	}, nil
}

func activityTypesExcludeNotification(types []string) bool {
	return len(types) > 0 && !slices.Contains(types, "notification")
}

// ActivitySubjectsOpts builds the parent-level filters for one subjects read
// of newest-first subjects from before.
func ActivitySubjectsOpts(
	opts ListActivityOpts, before *ActivitySubjectCursor, limit int,
) ListActivitySubjectsOpts {
	searchOpts := opts
	searchOpts.AfterTime, searchOpts.BeforeTime, searchOpts.AtOrBeforeTime = nil, nil, nil
	return ListActivitySubjectsOpts{
		Repo:           opts.Repo,
		RepoFilters:    opts.RepoFilters,
		AllowedRepoIDs: opts.AllowedRepoIDs,
		ItemTypes:      opts.ItemTypes,
		ExcludeNotificationRecency: opts.ExcludeNotifications ||
			activityTypesExcludeNotification(opts.Types),
		Search:              opts.Search,
		SearchEventOpts:     &searchOpts,
		Author:              opts.Author,
		Unassigned:          opts.Unassigned,
		Assigned:            opts.Assigned,
		ViewerLogins:        opts.ViewerLogins,
		ViewerUninvolved:    opts.ViewerUninvolved,
		HideClosedMerged:    opts.HideClosedMerged,
		OnlyClosedMerged:    opts.OnlyClosedMerged,
		HideBots:            opts.HideBots,
		OnlyBots:            opts.OnlyBots,
		HideDrafts:          opts.HideDrafts,
		HideMergeQueued:     opts.HideMergeQueued,
		OnlyMergeQueued:     opts.OnlyMergeQueued,
		PullAttributes:      opts.PullAttributes,
		ActivityItemFilters: opts.ActivityItemFilters,
		DeferredMergeItems:  opts.DeferredMergeItems,
		WorkspaceItems:      opts.WorkspaceItems,
		Limit:               limit,
		Since:               opts.Since,
		Before:              before,
	}
}
