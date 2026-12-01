package github

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"go.kenn.io/forge/internal/platformdb"
)

type drainTimeoutsKey struct{}

type drainTimeout struct {
	repo  RepoRef
	first atomic.Pointer[error]
}

func withDrainTimeouts(ctx context.Context) (context.Context, *map[string]*drainTimeout) {
	timeouts := make(map[string]*drainTimeout)
	return context.WithValue(ctx, drainTimeoutsKey{}, &timeouts), &timeouts
}

func withDrainRepoTimeout(ctx context.Context, repo RepoRef) context.Context {
	timeouts, ok := ctx.Value(drainTimeoutsKey{}).(*map[string]*drainTimeout)
	if !ok {
		return ctx
	}
	key := repoFailKey(repo)
	entry := (*timeouts)[key]
	if entry == nil {
		entry = &drainTimeout{repo: repo}
		(*timeouts)[key] = entry
	}
	return context.WithValue(ctx, repoResponseTimeoutKey{}, &entry.first)
}

func (s *Syncer) recordDrainTimeouts(ctx context.Context, timeouts *map[string]*drainTimeout, state *runState, repos []RepoRef) {
	for key, entry := range *timeouts {
		timeout := entry.first.Load()
		if timeout == nil {
			continue
		}
		err := *timeout
		repo := entry.repo
		s.recordRepoSync(repo, err)
		s.recordRunError(state, repo, err, err.Error())
		for i, candidate := range repos {
			if repoFailKey(candidate) == key {
				state.results[i].Error = err.Error()
			}
		}
		if tracked, ok := s.trackedRepoByIdentity(repoPlatform(repo), repo.Owner, repo.Name, repoHost(repo)); ok {
			repo = tracked
		}
		stored, dbErr := s.db.GetRepoByIdentity(ctx, platformdb.DBRepoIdentity(platformRepoRef(repo)))
		if dbErr == nil && stored != nil {
			dbErr = s.db.UpdateRepoSyncCompleted(ctx, stored.Row().ID, time.Now().UTC(), err.Error())
		}
		if dbErr != nil {
			slog.Error("record drain timeout", "repo", repo.Owner+"/"+repo.Name, "err", dbErr)
		}
	}
}
