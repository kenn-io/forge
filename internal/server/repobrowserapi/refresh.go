package repobrowserapi

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"go.kenn.io/forge/internal/config"
)

const (
	defaultRepoBrowserRefreshInterval = 5 * time.Minute
	repoBrowserSeedRepoTimeout        = 15 * time.Second
)

func (h *Handler) RunRefreshLoop(ctx context.Context) {
	if h.clones == nil {
		return
	}
	interval := h.refreshEvery
	if interval <= 0 {
		interval = defaultRepoBrowserRefreshInterval
	}
	h.runRefreshPass(ctx)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.runRefreshPass(ctx)
		}
	}
}

func refreshIntervalForConfig(cfg *config.Config) time.Duration {
	if cfg == nil {
		return defaultRepoBrowserRefreshInterval
	}
	if interval := cfg.SyncDuration(); interval > 0 {
		return interval
	}
	return defaultRepoBrowserRefreshInterval
}

func (h *Handler) SeedRefreshRepos(ctx context.Context) {
	if h.clones == nil || h.resolver == nil {
		return
	}
	repos, err := h.resolver.List(ctx)
	if err != nil {
		slog.Warn("failed to seed repo browser refresh repos", "err", err)
		return
	}
	for _, repo := range repos {
		if ctx.Err() != nil {
			return
		}
		if h.descriptors != nil && repo.Key.IsZero() {
			continue
		}
		if strings.TrimSpace(repo.CloneURL) == "" {
			continue
		}
		repoRef := h.repoBrowserRepoRef(repo)
		repoCtx, cancel := context.WithTimeout(ctx, repoBrowserSeedRepoTimeout)
		registered, err := h.clones.RegisterExistingRepoBrowserClone(repoCtx, repoRef)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("failed to seed repo browser refresh repo",
				"provider", repo.Platform,
				"host", repo.PlatformHost,
				"repo", repo.RepoPath,
				"err", err)
			continue
		}
		if registered {
			slog.Debug("seeded repo browser refresh repo",
				"provider", repo.Platform,
				"host", repo.PlatformHost,
				"repo", repo.RepoPath)
		}
	}
}

func (h *Handler) runRefreshPass(ctx context.Context) {
	if h.clones == nil || h.automaticRefreshEnabled != nil && !h.automaticRefreshEnabled() {
		return
	}
	slog.Debug("refreshing repo browser clones")
	h.clones.RefreshRepoBrowserClones(ctx)
}
