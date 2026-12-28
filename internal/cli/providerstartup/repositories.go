package providerstartup

import (
	"context"
	"log/slog"
	"path"
	"strings"
	"time"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/platform"
	"golang.org/x/sync/errgroup"
)

func ConfigureCloneTransportPolicy(clones *gitclone.Manager, cfg *config.Config) {
	if clones == nil || cfg == nil {
		return
	}
	for _, configured := range cfg.Platforms {
		if configured.AllowInsecure {
			clones.SetAllowInsecureHTTP(
				configured.Type, configured.Host, true,
			)
		}
	}
}

// ResolveStartupRepos restores the configured catalog without contacting a provider.
// Live discovery runs after the ready handler is installed.
func ResolveStartupRepos(
	ctx context.Context,
	cfg *config.Config,
	database *db.DB,
	githubRouters map[string]*ghclient.HostRouter,
) []ghclient.RepoRef {
	set := ghclient.NewExpandedRepoSet()
	for _, raw := range cfg.Repos {
		var repos []ghclient.RepoRef
		if raw.HasNameGlob() {
			repos = fallbackGlobFromDB(ctx, database, raw)
		} else {
			repos = fallbackExactFromDB(ctx, database, raw)
		}
		ghclient.RegisterConfiguredRepoCredentialAliases(githubRouters, raw, repos)
		for _, repo := range repos {
			if repo.Key.IsZero() {
				continue
			}
			set.Add(repo, false)
		}
	}
	return set.Refs()
}

// repositoryReads bounds the repository reads in flight.
const repositoryReads = 8

func ResolveRepos(
	ctx context.Context,
	cfg *config.Config,
	registry *platform.Registry,
	database *db.DB,
	githubRouters map[string]*ghclient.HostRouter,
	pauseUntil *time.Time,
) []ghclient.RepoRef {
	// Sync starts only after every repository resolves, so overlap the reads.
	resolved := make([][]ghclient.RepoRef, len(cfg.Repos))
	resolveErrs := make([]error, len(cfg.Repos))
	if !cfg.AirplaneMode {
		var reads errgroup.Group
		reads.SetLimit(repositoryReads)
		for i, raw := range cfg.Repos {
			resolveCtx := ctx
			if raw.PlatformOrDefault() == string(platform.KindGitHub) &&
				cfg.ResolveGitHubArchiveTokenSource(raw).Key.Host != "" {
				// A repository with no ordinary PAT may still be discoverable
				// through its dedicated archive App on a fresh startup.
				resolveCtx = ghclient.WithArchiveSyncBudget(ctx)
			}
			reads.Go(func() error {
				_, resolved[i], resolveErrs[i] = ghclient.ResolveConfiguredRepoWithRegistry(resolveCtx, registry, raw)
				return nil
			})
		}
		_ = reads.Wait()
	}

	set := ghclient.NewExpandedRepoSet()
	for i, raw := range cfg.Repos {
		pinnedKey := raw.RepositoryKey()
		expanded, err := resolved[i], resolveErrs[i]
		if cfg.AirplaneMode || err != nil {
			if err != nil {
				ghclient.EarlierBackgroundPause(pauseUntil, err)
				slog.Warn("resolve configured repo", "err", err)
			}
			if raw.HasNameGlob() {
				expanded = fallbackGlobFromDB(
					ctx, database, raw,
				)
			} else {
				expanded = fallbackExactFromDB(ctx, database, raw)
				if len(expanded) == 0 {
					if pinnedKey.IsZero() {
						expanded = ghclient.FallbackConfiguredRepoRefs(nil, raw)
					}
				} else {
					// The catalog recovered a stable identity on a renamed
					// route; without the alias, repo-scoped credentials for
					// the configured route would fall through to owner or
					// host credentials.
					ghclient.RegisterConfiguredRepoCredentialAliases(
						githubRouters, raw, expanded,
					)
				}
			}
		} else {
			ghclient.RegisterConfiguredRepoCredentialAliases(
				githubRouters, raw, expanded,
			)
		}
		for _, repo := range expanded {
			set.Add(repo, err == nil && !cfg.AirplaneMode)
		}
	}
	return set.Refs()
}

func HostKey(platformName, host string) string {
	return strings.ToLower(platformName) + "\x00" + strings.ToLower(host)
}

func SplitHostKey(key string) (string, string) {
	platformName, host, ok := strings.Cut(key, "\x00")
	if !ok {
		return key, ""
	}
	return platformName, host
}

// fallbackExactFromDB recovers the stored identity for an exact config
// entry whose provider resolution failed at startup. Catalog route history
// follows a provider-side rename, so the fallback keeps the stable provider
// id — deduplicating against overlapping resolved entries — instead of
// synthesizing an identity-less ref under the stale configured route.
func fallbackExactFromDB(
	ctx context.Context,
	database *db.DB,
	raw config.Repo,
) []ghclient.RepoRef {
	if database == nil {
		return nil
	}
	repoPath := strings.TrimSpace(raw.RepoPath)
	if repoPath == "" {
		repoPath = raw.Owner + "/" + raw.Name
	}
	filter := db.RepositoryCatalogFilter{
		Platform:     raw.PlatformOrDefault(),
		PlatformHost: raw.PlatformHostOrDefault(),
		Lifecycle:    db.RepositoryLifecycleActive,
	}
	if pinned := raw.RepositoryKey(); !pinned.IsZero() {
		filter.RepoKey = pinned
	} else {
		filter.RepoPath = repoPath
	}
	entries, err := database.ListRepositoryCatalog(ctx, filter)
	if err != nil {
		slog.Warn("fallback exact from db", "err", err)
		return nil
	}
	// An ID filter matches one row, and a route has at most one active
	// occupant.
	if len(entries) != 1 {
		return nil
	}
	entry := &entries[0]
	return []ghclient.RepoRef{{
		Platform:           platform.Kind(raw.PlatformOrDefault()),
		Owner:              entry.Repository.Owner,
		Name:               entry.Repository.Name,
		PlatformHost:       entry.Repository.PlatformHost,
		RepoPath:           entry.Repository.RepoPath,
		Key:                entry.Repository.Key,
		WebURL:             entry.Repository.WebURL,
		CloneURL:           entry.Repository.CloneURL,
		DefaultBranch:      entry.Repository.DefaultBranch,
		ConfiguredRepoPath: repoPath,
	}}
}

// fallbackGlobFromDB returns repos from the database that match
// the glob config entry, preserving previously tracked matches
// when GitHub is unreachable at startup.
func fallbackGlobFromDB(
	ctx context.Context,
	database *db.DB,
	raw config.Repo,
) []ghclient.RepoRef {
	if database == nil {
		return nil
	}
	dbRepos, err := database.ListRepos(ctx)
	if err != nil {
		slog.Warn("fallback glob from db", "err", err)
		return nil
	}
	rawPlatform := platform.Kind(raw.PlatformOrDefault())
	host := raw.PlatformHostOrDefault()
	var matches []ghclient.RepoRef
	for _, r := range dbRepos {
		dbPlatform := platform.Kind(r.Platform)
		if dbPlatform == "" {
			dbPlatform = platform.KindGitHub
		}
		dbHost := r.PlatformHost
		if dbHost == "" {
			dbHost = platform.DefaultGitHubHost
		}
		if dbPlatform != rawPlatform ||
			!strings.EqualFold(dbHost, host) ||
			!ghclient.GlobOwnerMatches(rawPlatform, raw.Owner, r.Owner) {
			continue
		}
		matched, _ := path.Match(
			strings.ToLower(raw.Name),
			strings.ToLower(r.Name),
		)
		if matched {
			repo := ghclient.RepoRef{
				Platform:      rawPlatform,
				Owner:         r.Owner,
				Name:          r.Name,
				PlatformHost:  dbHost,
				RepoPath:      r.RepoPath,
				Key:           r.Key,
				WebURL:        r.WebURL,
				CloneURL:      r.CloneURL,
				DefaultBranch: r.DefaultBranch,
			}
			matches = append(matches, repo)
		}
	}
	if len(matches) > 0 {
		slog.Info(
			"using DB-persisted repos for offline glob",
			"pattern", raw.Owner+"/"+raw.Name,
			"count", len(matches),
		)
	}
	return matches
}
