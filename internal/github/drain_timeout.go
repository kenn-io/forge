package github

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"go.kenn.io/forge/internal/platformdb"
)

type drainTimeoutsKey struct{}

type drainTimeout struct {
	repo  RepoRef
	first atomic.Pointer[error]
}

func withDrainTimeouts(ctx context.Context) (context.Context, *sync.Map) {
	timeouts := &sync.Map{}
	return context.WithValue(ctx, drainTimeoutsKey{}, timeouts), timeouts
}

func withDrainRepoTimeout(ctx context.Context, repo RepoRef) context.Context {
	timeouts, ok := ctx.Value(drainTimeoutsKey{}).(*sync.Map)
	if !ok {
		return ctx
	}
	key := repoFailKey(repo)
	value, _ := timeouts.LoadOrStore(key, &drainTimeout{repo: repo})
	return context.WithValue(ctx, repoResponseTimeoutKey{}, &value.(*drainTimeout).first)
}

func (s *Syncer) recordDrainTimeouts(ctx context.Context, timeouts *sync.Map, state *runState, repos []RepoRef) {
	timeouts.Range(func(key, value any) bool {
		entry := value.(*drainTimeout)
		timeout := entry.first.Load()
		if timeout == nil {
			return true
		}
		err := *timeout
		repo := entry.repo
		s.recordRepoSync(repo, err)
		s.recordRunError(state, repo, err, err.Error())
		for i, candidate := range repos {
			if repoFailKey(candidate) == key.(string) {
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
		return true
	})
}
