package github

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"go.kenn.io/forge/internal/db"
)

type closedGroup struct {
	githubOwner
	fetcher *GraphQLFetcher
	through time.Time
	catchUp bool
}

type closedBatch struct {
	closedGroup
	since time.Time
	repos []orgCandidate
}

// loadClosedItems spends one archive turn on the newest available range.
func (s *Syncer) loadClosedItems(ctx context.Context) bool {
	now := s.nowUTC().Truncate(time.Second)
	oldest, refresh := now.AddDate(-1, 0, 0), now.Add(-issueFullReadInterval)
	due, err := s.db.DueClosedItems(ctx, oldest, refresh)
	if err != nil {
		slog.Warn("list repositories for closed items", "err", err)
		return false
	}
	if len(due) == 0 {
		return false
	}
	tracked := s.trackedByIdentity()
	ctx = WithArchiveSyncBudget(ctx)
	groups := make(map[closedGroup]*closedBatch)
	var batches []*closedBatch
	for _, row := range due {
		r, ok := tracked[row.Identity]
		if !ok || (!row.Synced && !r.Archived) || now.Before(s.closedRetry[row.ID]) {
			continue
		}
		delete(s.closedRetry, row.ID)
		fetcher := s.fetcherForContext(ctx, r)
		if fetcher == nil {
			continue
		}
		group := closedGroup{githubOwner: ownerOf(r), fetcher: fetcher, through: now}
		since := oldest
		if row.Through != nil && !row.Through.Before(oldest) {
			if !row.Through.After(refresh) {
				group.catchUp = true
				if overlap := row.Through.Add(-time.Hour); overlap.After(oldest) {
					since = overlap
				}
			} else {
				group.through = *row.Since
			}
		}
		b := groups[group]
		if b == nil || len(b.repos) == 50 {
			b = &closedBatch{closedGroup: group, since: since}
			batches = append(batches, b)
			groups[group] = b
		}
		if since.Before(b.since) {
			b.since = since
		}
		b.repos = append(b.repos, orgCandidate{r, db.Repo{ID: row.ID}})
	}
	slices.SortStableFunc(batches, func(a, b *closedBatch) int { return b.through.Compare(a.through) })
	for _, b := range batches {
		admission, err := s.admitArchiveQuota(ctx, b.repos[0].ref, false, 1)
		if err != nil || !admission.Allowed {
			continue
		}
		if err := s.searchClosedRange(admission.Context, b, oldest); err != nil {
			slog.Warn("load closed GitHub items", "owner", b.owner, "host", b.host, "err", err)
			if s.closedRetry == nil {
				s.closedRetry = make(map[int64]time.Time)
			}
			retry := s.nowUTC().Add(s.interval)
			for _, c := range b.repos {
				s.closedRetry[c.row.ID] = retry
			}
		}
		return true
	}
	return false
}

func (s *Syncer) searchClosedRange(ctx context.Context, b *closedBatch, oldest time.Time) error {
	since, through := b.since, b.through
	for {
		limit := 0
		if through.Sub(since) > 24*time.Hour {
			limit = 500
		}
		filter := "is:closed closed:" + since.Format(time.RFC3339) + ".." + through.Format(time.RFC3339)
		ids, err := s.searchItems(ctx, b.fetcher, b.repos, filter, limit, time.Time{})
		if count, ok := errors.AsType[errTooManyItems](err); ok {
			span := max(24*time.Hour, through.Sub(since)*time.Duration(limit)/time.Duration(count)).Truncate(time.Second)
			since = through.Add(-span)
			continue
		}
		if err != nil {
			return err
		}
		if ids == nil {
			return errors.New("GitHub search returned an unknown repository")
		}
		// Catch-up coverage only touches the stored range after the oldest slice.
		if b.catchUp && since.After(b.since) {
			through, since = since, b.since
			continue
		}
		routes := make(map[int64]string, len(b.repos))
		for _, c := range b.repos {
			routes[c.row.ID] = c.ref.Owner + "/" + c.ref.Name
		}
		return s.db.ExtendClosedItems(ctx, routes, oldest, since, b.through)
	}
}
