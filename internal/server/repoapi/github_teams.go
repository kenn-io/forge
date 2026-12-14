package repoapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
	"golang.org/x/sync/errgroup"
)

const (
	// GitHubTeamCacheTTL bounds how long cached GitHub org teams and team
	// member rosters are reused before refreshing from GitHub.
	GitHubTeamCacheTTL     = 15 * time.Minute
	githubTeamFetchTimeout = 30 * time.Second
)

type airplaneModeUncachedError struct {
	mention string
}

func (e *airplaneModeUncachedError) Error() string {
	return fmt.Sprintf("no saved members for %s while airplane mode is on", e.mention)
}

type githubTeamInput struct {
	PlatformHost string `query:"platform_host" required:"true"`
	Org          string `query:"org" required:"true"`
}
type githubTeamReposInput struct {
	PlatformHost string `query:"platform_host" required:"true"`
	Org          string `query:"org" required:"true"`
	Slug         string `path:"slug"`
}
type githubTeamMembersInput struct {
	PlatformHost string `query:"platform_host" doc:"Optional GitHub host. When omitted, resolves across every configured GitHub host containing the organization."`
	Org          string `query:"org" required:"true"`
	Slug         string `path:"slug"`
}
type githubOrgMembersInput struct {
	PlatformHost string `query:"platform_host" doc:"Optional GitHub host. When omitted, resolves across every configured GitHub host containing the organization."`
	Org          string `query:"org" required:"true"`
}
type githubTeam struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}
type githubTeamRepo struct {
	PlatformRepoID int64  `json:"platform_repo_id"`
	RepoPath       string `json:"repo_path"`
}
type githubTeamMember struct {
	PlatformHost string `json:"platform_host"`
	Login        string `json:"login"`
}
type githubTeamMembersResponse struct {
	Members    []githubTeamMember `json:"members" nullable:"false"`
	Incomplete bool               `json:"incomplete,omitempty"`
	Error      string             `json:"error,omitempty"`
}
type (
	githubTeamsOutput       struct{ Body []githubTeam }
	githubTeamReposOutput   struct{ Body []githubTeamRepo }
	githubTeamMembersOutput struct{ Body githubTeamMembersResponse }
)

func (s *Handlers) teamReader(input githubTeamInput) (ghclient.TeamReader, []config.Repo, error) {
	host := input.PlatformHost
	s.CfgMu.Lock()
	var repos []config.Repo
	if *s.Cfg != nil {
		repos = append(repos, (*s.Cfg).Repos...)
	}
	s.CfgMu.Unlock()
	found := false
	for _, r := range repos {
		if strings.EqualFold(r.PlatformOrDefault(), "github") && strings.EqualFold(r.PlatformHostOrDefault(), host) && strings.EqualFold(r.Owner, input.Org) {
			found = true
			break
		}
	}
	if !found {
		return nil, nil, httpapi.Validation("query.org", "organization and host must match a configured GitHub repository")
	}
	client, err := (*s.Syncer).DirectClientForHost(host)
	if err != nil {
		return nil, nil, httpapi.ProviderCallProblem(err, "github", host)
	}
	reader, ok := client.(ghclient.TeamReader)
	if !ok {
		return nil, nil, httpapi.NewProblem(http.StatusConflict, httpapi.CodeUnsupportedCapability, "Unsupported provider capability", map[string]any{"capability": "github-teams", "provider": "github", "platformHost": host})
	}
	return reader, repos, nil
}

func teamProblem(err error, host string) error {
	if offlineErr, ok := errors.AsType[*airplaneModeUncachedError](err); ok {
		return httpapi.Conflict(
			httpapi.CodeConflict,
			fmt.Sprintf("Forge has no saved members for %s while airplane mode is on. Turn off airplane mode in Sync settings, then try again.", offlineErr.mention),
			nil,
		)
	}
	if missing, ok := errors.AsType[*ghclient.MissingRouteError](err); ok {
		if strings.EqualFold(missing.Host, "github.com") && strings.TrimSpace(missing.Owner) != "" {
			return httpapi.BadRequest(httpapi.CodeBadRequest, "Team lookup needs a GitHub user credential for this organization. Add a token for this organization in Settings > Accounts, restart Forge, then try again. Repository-only tokens are not used.", nil)
		}
		return httpapi.BadRequest(httpapi.CodeBadRequest, "Team lookup needs a GitHub user credential for this organization. In config.toml, add a [[github_owner_tokens]] entry with this organization as owner, its GitHub hostname as host, and token_env or token_file. Restart Forge, then try again. Repository-only tokens are not used.", nil)
	}
	if errors.Is(err, ghclient.ErrMissingWriteIdentity) {
		const detail = "Forge uses your GitHub user credential to look up teams. Configure a personal token or run gh auth login, then restart Forge and try again."
		if config.AccountConnectable("github", host) {
			return httpapi.BadRequest(httpapi.CodeMissingCredential, detail, map[string]any{"provider": "github", "platformHost": host})
		}
		return httpapi.BadRequest(httpapi.CodeBadRequest, detail, nil)
	}
	if errors.Is(err, platform.ErrPermissionDenied) || errors.Is(err, platform.ErrNotFound) || platformgithub.StatusCode(err) == http.StatusNotFound {
		const hint = "GitHub could not access the organization or team. Check that the owner is an organization rather than a personal account, that the organization and team exist and are available to your credential, and that the credential has classic read:org scope or fine-grained organization Members read permission"
		if pe, ok := errors.AsType[*platform.Error](err); ok {
			mapped := *pe
			mapped.Err = fmt.Errorf("%s: %w", hint, err)
			return httpapi.ProviderCallProblem(&mapped, "github", host)
		}
		return httpapi.ProviderCallProblem(&platform.Error{Code: platform.ErrCodeNotFound, Provider: platform.KindGitHub, PlatformHost: host, Err: fmt.Errorf("%s: %w", hint, err)}, "github", host)
	}
	return httpapi.ProviderCallProblem(err, "github", host)
}

func normalizeTeamInput(host, org string) (string, string) {
	return strings.ToLower(strings.TrimSpace(host)), strings.TrimSpace(org)
}

func (s *Handlers) ListGitHubTeams(ctx context.Context, input *githubTeamInput) (*githubTeamsOutput, error) {
	input.PlatformHost, input.Org = normalizeTeamInput(input.PlatformHost, input.Org)
	reader, _, err := s.teamReader(*input)
	if err != nil {
		return nil, err
	}
	teams, err := reader.ListOrgTeams(ctx, input.Org)
	if err != nil {
		return nil, teamProblem(err, input.PlatformHost)
	}
	seen := make(map[string]struct{}, len(teams))
	out := &githubTeamsOutput{Body: make([]githubTeam, 0, len(teams))}
	for _, team := range teams {
		if team == nil {
			continue
		}
		slug := strings.TrimSpace(team.GetSlug())
		if slug == "" {
			continue
		}
		if _, dup := seen[slug]; dup {
			continue
		}
		seen[slug] = struct{}{}
		out.Body = append(out.Body, githubTeam{Slug: slug, Name: strings.TrimSpace(team.GetName())})
	}
	slices.SortFunc(out.Body, func(a, b githubTeam) int {
		aLabel := a.Name
		if aLabel == "" {
			aLabel = a.Slug
		}
		bLabel := b.Name
		if bLabel == "" {
			bLabel = b.Slug
		}
		if c := cmp.Compare(strings.ToLower(aLabel), strings.ToLower(bLabel)); c != 0 {
			return c
		}
		return cmp.Compare(a.Slug, b.Slug)
	})
	if s.Db != nil {
		cached := make([]db.GitHubOrgTeam, 0, len(out.Body))
		for _, team := range out.Body {
			cached = append(cached, db.GitHubOrgTeam{Slug: team.Slug, Name: team.Name})
		}
		if err := s.Db.ReplaceGitHubOrgTeams(ctx, input.PlatformHost, input.Org, cached, s.teamNow()); err != nil {
			slog.Debug("cache github org teams failed", "host", input.PlatformHost, "org", input.Org, "err", err)
		}
	}
	return out, nil
}

func (s *Handlers) ListGitHubTeamRepositories(ctx context.Context, input *githubTeamReposInput) (*githubTeamReposOutput, error) {
	input.PlatformHost, input.Org = normalizeTeamInput(input.PlatformHost, input.Org)
	slug := strings.TrimSpace(input.Slug)
	if slug == "" || slug == "." || slug == ".." || url.PathEscape(slug) != slug {
		return nil, httpapi.Validation("path.slug", "slug must be a single valid path segment")
	}
	reader, configured, err := s.teamReader(githubTeamInput{PlatformHost: input.PlatformHost, Org: input.Org})
	if err != nil {
		return nil, err
	}
	teams, err := reader.ListTeamRepositories(ctx, input.Org, slug)
	if err != nil {
		return nil, teamProblem(err, input.PlatformHost)
	}
	repos, err := s.Db.ListRepos(ctx)
	if err != nil {
		return nil, httpapi.Internal("list repos failed")
	}
	repos = s.FilterConfiguredRepos(repos)
	repos, err = s.FilterHiddenRepos(ctx, repos)
	if err != nil {
		return nil, httpapi.Internal(err.Error())
	}
	configuredKeys := make(map[platform.RepositoryKey]struct{})
	tracked := (*s.Syncer).TrackedRepos()
	for _, cfg := range configured {
		if !strings.EqualFold(cfg.PlatformOrDefault(), "github") || !strings.EqualFold(cfg.PlatformHostOrDefault(), input.PlatformHost) {
			continue
		}
		for _, ref := range ghclient.FallbackConfiguredRepoRefs(tracked, cfg) {
			if !ref.Key.IsZero() {
				configuredKeys[ref.Key] = struct{}{}
			}
		}
	}
	allowed := make(map[int64]struct{})
	for _, repo := range repos {
		if httpapi.ProviderKind(repo) != platform.KindGitHub || !strings.EqualFold(httpapi.ProviderHost(repo), input.PlatformHost) {
			continue
		}
		if _, ok := configuredKeys[repo.Key]; ok {
			if id, ok := repo.Key.ID(); ok {
				allowed[id] = struct{}{}
			}
		}
	}
	out := &githubTeamReposOutput{Body: make([]githubTeamRepo, 0)}
	for _, repo := range teams {
		if repo != nil {
			if _, ok := allowed[repo.GetID()]; ok {
				delete(allowed, repo.GetID())
				out.Body = append(out.Body, githubTeamRepo{PlatformRepoID: repo.GetID(), RepoPath: repo.GetFullName()})
			}
		}
	}
	return out, nil
}

type configuredGitHubOrg struct {
	host  string
	owner string
}

func (s *Handlers) teamNow() time.Time {
	if s.Now != nil && *s.Now != nil {
		return (*s.Now)().UTC()
	}
	return time.Now().UTC()
}

func (s *Handlers) configuredGitHubOrgs(org, hostFilter string) ([]configuredGitHubOrg, bool, bool) {
	if s.Cfg == nil || s.CfgMu == nil {
		return nil, false, false
	}
	s.CfgMu.Lock()
	var repos []config.Repo
	airplaneMode := false
	hasCfg := *s.Cfg != nil
	if hasCfg {
		repos = append(repos, (*s.Cfg).Repos...)
		airplaneMode = (*s.Cfg).AirplaneMode
	}
	s.CfgMu.Unlock()
	if !hasCfg {
		return nil, false, false
	}

	seen := make(map[[2]string]struct{})
	out := make([]configuredGitHubOrg, 0, 1)
	for _, r := range repos {
		if !strings.EqualFold(r.PlatformOrDefault(), "github") {
			continue
		}
		if org != "" && !strings.EqualFold(r.Owner, org) {
			continue
		}
		host := strings.ToLower(strings.TrimSpace(r.PlatformHostOrDefault()))
		if hostFilter != "" && host != hostFilter {
			continue
		}
		key := [2]string{host, strings.ToLower(strings.TrimSpace(r.Owner))}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, configuredGitHubOrg{host: host, owner: r.Owner})
	}
	return out, airplaneMode, true
}

// PruneUnconfiguredGitHubTeamCache drops cached GitHub team and organization
// membership rows whose (platform_host, org) no longer has any configured
// GitHub repository.
func (s *Handlers) PruneUnconfiguredGitHubTeamCache(ctx context.Context) {
	if s.Db == nil {
		return
	}
	s.teamCacheMu.Lock()
	defer s.teamCacheMu.Unlock()
	orgs, _, hasCfg := s.configuredGitHubOrgs("", "")
	if !hasCfg {
		return
	}
	scopes := make([]db.GitHubOrgScope, 0, len(orgs))
	for _, target := range orgs {
		scopes = append(scopes, db.GitHubOrgScope{
			PlatformHost: target.host,
			Org:          target.owner,
		})
	}
	if err := s.Db.PruneGitHubTeamCache(ctx, scopes); err != nil {
		slog.Debug("prune unconfigured github team cache failed", "err", err)
	}
}

// storeIfConfiguredGitHubOrg serializes cache writes against config-reload
// pruning so an in-flight refresh cannot recreate rows for a removed org.
func (s *Handlers) storeIfConfiguredGitHubOrg(host, owner string, write func() error) error {
	s.teamCacheMu.RLock()
	defer s.teamCacheMu.RUnlock()
	orgs, _, hasCfg := s.configuredGitHubOrgs(owner, host)
	if hasCfg && len(orgs) == 0 {
		return nil
	}
	return write()
}

func (s *Handlers) doTeamSync(ctx context.Context, key string, fn func(context.Context) error) error {
	ch := s.teamSyncGroup.DoChan(key, func() (any, error) {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubTeamFetchTimeout)
		defer cancel()
		return nil, fn(fetchCtx)
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case res := <-ch:
		return res.Err
	}
}

func isGitHubNotFound(err error) bool {
	return errors.Is(err, platform.ErrNotFound) || platformgithub.StatusCode(err) == http.StatusNotFound
}

func (s *Handlers) syncWithGitHubTeamReader(
	ctx context.Context,
	key, host, owner string,
	loadSyncedAt func(context.Context) (*time.Time, bool, error),
	fetch func(context.Context, ghclient.TeamReader, time.Time) (func() error, error),
	cacheEmpty func(context.Context, time.Time) error,
	staleLogMsg string,
	logAttrs ...any,
) error {
	return s.doTeamSync(ctx, key, func(fetchCtx context.Context) error {
		syncedAt, exists, err := loadSyncedAt(fetchCtx)
		if err != nil || !exists {
			return err
		}
		now := s.teamNow()
		if syncedAt != nil && now.Sub(*syncedAt) < GitHubTeamCacheTTL {
			return nil
		}
		client, err := (*s.Syncer).DirectClientForHost(host)
		if err != nil {
			if syncedAt != nil {
				return nil
			}
			return err
		}
		reader, ok := client.(ghclient.TeamReader)
		if !ok {
			if syncedAt != nil {
				return nil
			}
			return platform.UnsupportedCapability(platform.KindGitHub, host, "github-teams")
		}
		store, err := fetch(fetchCtx, reader, now)
		if err == nil {
			return s.storeIfConfiguredGitHubOrg(host, owner, store)
		}
		if isGitHubNotFound(err) {
			if cacheErr := s.storeIfConfiguredGitHubOrg(host, owner, func() error {
				return cacheEmpty(fetchCtx, now)
			}); cacheErr != nil {
				slog.Debug("cache empty github team data failed", append(logAttrs, "err", cacheErr)...)
			}
			return err
		}
		if syncedAt != nil {
			slog.Warn(staleLogMsg, append(logAttrs, "err", err)...)
			return nil
		}
		return err
	})
}

func (s *Handlers) ensureOrgTeamsCached(ctx context.Context, host, owner string, airplaneMode bool) error {
	now := s.teamNow()
	syncedAt, err := s.Db.GetGitHubOrgTeamsSyncTime(ctx, host, owner)
	if err != nil {
		return err
	}
	if airplaneMode && syncedAt == nil {
		return &airplaneModeUncachedError{mention: "@" + owner}
	}
	if airplaneMode || (syncedAt != nil && now.Sub(*syncedAt) < GitHubTeamCacheTTL) {
		return nil
	}
	return s.syncWithGitHubTeamReader(
		ctx,
		"org:"+host+"/"+strings.ToLower(owner),
		host,
		owner,
		func(fetchCtx context.Context) (*time.Time, bool, error) {
			t, err := s.Db.GetGitHubOrgTeamsSyncTime(fetchCtx, host, owner)
			return t, true, err
		},
		func(fetchCtx context.Context, reader ghclient.TeamReader, now time.Time) (func() error, error) {
			teams, err := reader.ListOrgTeams(fetchCtx, owner)
			if err != nil {
				return nil, err
			}
			rows := make([]db.GitHubOrgTeam, 0, len(teams))
			for _, team := range teams {
				if team == nil {
					continue
				}
				slug := strings.TrimSpace(team.GetSlug())
				if slug == "" {
					continue
				}
				rows = append(rows, db.GitHubOrgTeam{Slug: slug, Name: strings.TrimSpace(team.GetName())})
			}
			return func() error {
				return s.Db.ReplaceGitHubOrgTeams(fetchCtx, host, owner, rows, now)
			}, nil
		},
		func(fetchCtx context.Context, now time.Time) error {
			// Cache an empty team catalog for personal accounts or invisible orgs so
			// repeated typing does not reissue 404 requests until the TTL expires.
			return s.Db.ReplaceGitHubOrgTeams(fetchCtx, host, owner, nil, now)
		},
		"refresh github org teams failed, keeping cached catalog",
		"host", host, "org", owner,
	)
}

func (s *Handlers) ensureTeamMembersCached(ctx context.Context, host, owner, slug string, airplaneMode bool) ([]string, error) {
	orgErr := s.ensureOrgTeamsCached(ctx, host, owner, airplaneMode)
	team, err := s.Db.GetGitHubOrgTeam(ctx, host, owner, slug)
	if err != nil {
		return nil, err
	}
	if team == nil {
		// Slug is not in the org's team index (e.g. mid-typing "@org/pa"); skip
		// ListTeamMembers and return any org-level lookup error for direct callers.
		if _, ok := errors.AsType[*airplaneModeUncachedError](orgErr); ok {
			return nil, &airplaneModeUncachedError{mention: "@" + owner + "/" + slug}
		}
		return nil, orgErr
	}
	now := s.teamNow()
	if airplaneMode && team.MembersSyncedAt == nil {
		return nil, &airplaneModeUncachedError{mention: "@" + owner + "/" + slug}
	}
	if airplaneMode || (team.MembersSyncedAt != nil && now.Sub(*team.MembersSyncedAt) < GitHubTeamCacheTTL) {
		return s.Db.ListGitHubTeamMembers(ctx, host, owner, slug)
	}
	syncErr := s.syncWithGitHubTeamReader(
		ctx,
		"members:"+host+"/"+strings.ToLower(owner)+"/"+strings.ToLower(slug),
		host,
		owner,
		func(fetchCtx context.Context) (*time.Time, bool, error) {
			t, err := s.Db.GetGitHubOrgTeam(fetchCtx, host, owner, slug)
			if err != nil || t == nil {
				return nil, false, err
			}
			return t.MembersSyncedAt, true, nil
		},
		func(fetchCtx context.Context, reader ghclient.TeamReader, now time.Time) (func() error, error) {
			users, err := reader.ListTeamMembers(fetchCtx, owner, slug)
			if err != nil {
				return nil, err
			}
			logins := githubUserLogins(users)
			return func() error {
				return s.Db.ReplaceGitHubTeamMembers(fetchCtx, host, owner, slug, logins, now)
			}, nil
		},
		func(fetchCtx context.Context, now time.Time) error {
			return s.Db.ReplaceGitHubTeamMembers(fetchCtx, host, owner, slug, nil, now)
		},
		"refresh github team members failed, keeping cached roster",
		"host", host, "org", owner, "slug", slug,
	)
	members, readErr := s.Db.ListGitHubTeamMembers(ctx, host, owner, slug)
	if readErr != nil {
		return nil, readErr
	}
	if syncErr != nil && len(members) == 0 {
		return nil, syncErr
	}
	return members, nil
}

func (s *Handlers) ensureOrgMembersCached(ctx context.Context, host, owner string, airplaneMode bool) ([]string, error) {
	now := s.teamNow()
	syncedAt, err := s.Db.GetGitHubOrgMembersSyncTime(ctx, host, owner)
	if err != nil {
		return nil, err
	}
	if airplaneMode && syncedAt == nil {
		return nil, &airplaneModeUncachedError{mention: "@" + owner}
	}
	if airplaneMode || (syncedAt != nil && now.Sub(*syncedAt) < GitHubTeamCacheTTL) {
		return s.Db.ListGitHubOrgMembers(ctx, host, owner)
	}
	syncErr := s.syncWithGitHubTeamReader(
		ctx,
		"org-members:"+host+"/"+strings.ToLower(owner),
		host,
		owner,
		func(fetchCtx context.Context) (*time.Time, bool, error) {
			t, err := s.Db.GetGitHubOrgMembersSyncTime(fetchCtx, host, owner)
			return t, true, err
		},
		func(fetchCtx context.Context, reader ghclient.TeamReader, now time.Time) (func() error, error) {
			users, err := reader.ListOrgMembers(fetchCtx, owner)
			if err != nil {
				return nil, err
			}
			logins := githubUserLogins(users)
			return func() error {
				return s.Db.ReplaceGitHubOrgMembers(fetchCtx, host, owner, logins, now)
			}, nil
		},
		func(fetchCtx context.Context, now time.Time) error {
			return s.Db.ReplaceGitHubOrgMembers(fetchCtx, host, owner, nil, now)
		},
		"refresh github org members failed, keeping cached roster",
		"host", host, "org", owner,
	)
	members, readErr := s.Db.ListGitHubOrgMembers(ctx, host, owner)
	if readErr != nil {
		return nil, readErr
	}
	if syncErr != nil && len(members) == 0 {
		return nil, syncErr
	}
	return members, nil
}

func githubUserLogins(users []*gh.User) []string {
	logins := make([]string, 0, len(users))
	for _, u := range users {
		if u != nil && u.GetLogin() != "" {
			logins = append(logins, u.GetLogin())
		}
	}
	return logins
}

// EnsureSearchTeamsCached resolves any GitHub @org/team and @org mentions in
// search against configured GitHub organizations concurrently, populating the
// local SQLite cache before list SQL queries execute. Excluded mentions fail on
// any unresolved host error so excluded authors never leak; included mentions
// fail when no configured host resolves, or when a bare @org lookup has an
// unresolved host error with zero members across healthy hosts so SQL never
// falls back to matching literal author names on an incomplete org lookup.
func (s *Handlers) EnsureSearchTeamsCached(ctx context.Context, search string) error {
	parsed := db.ParseSearchQuery(search)
	teams := parsed.Teams()
	if len(teams) == 0 || s.Db == nil || s.Syncer == nil || *s.Syncer == nil {
		return nil
	}
	type teamOutcome struct {
		team       db.SearchTeam
		excluded   bool
		orgs       []configuredGitHubOrg
		airplane   bool
		mu         sync.Mutex
		resolved   int
		hasMembers bool
		firstErr   error
	}
	outcomes := make([]*teamOutcome, 0, len(teams))
	for _, team := range teams {
		orgs, airplaneMode, _ := s.configuredGitHubOrgs(team.Org, "")
		outcomes = append(outcomes, &teamOutcome{
			team:     team,
			excluded: slices.Contains(parsed.ExcludeTeams, team),
			orgs:     orgs,
			airplane: airplaneMode,
		})
	}
	const maxConcurrentLookups = 4
	var g errgroup.Group
	g.SetLimit(maxConcurrentLookups)
	for _, outcome := range outcomes {
		for _, target := range outcome.orgs {
			g.Go(func() error {
				var (
					members []string
					err     error
				)
				if outcome.team.Slug == "" {
					members, err = s.ensureOrgMembersCached(ctx, target.host, target.owner, outcome.airplane)
				} else {
					members, err = s.ensureTeamMembersCached(ctx, target.host, target.owner, outcome.team.Slug, outcome.airplane)
				}
				if err != nil && !isGitHubNotFound(err) {
					if outcome.excluded {
						return teamProblem(err, target.host)
					}
					outcome.mu.Lock()
					if outcome.firstErr == nil {
						outcome.firstErr = teamProblem(err, target.host)
					}
					outcome.mu.Unlock()
					return nil
				}
				outcome.mu.Lock()
				outcome.resolved++
				if len(members) > 0 {
					outcome.hasMembers = true
				}
				outcome.mu.Unlock()
				return nil
			})
		}
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for _, outcome := range outcomes {
		if outcome.firstErr == nil {
			continue
		}
		if outcome.resolved == 0 || (outcome.team.Slug == "" && !outcome.hasMembers) {
			return outcome.firstErr
		}
	}
	return nil
}

func (s *Handlers) collectGitHubMembers(
	host, unavailableMsg string,
	orgs []configuredGitHubOrg,
	resolve func(host, owner string) ([]string, error),
) (*githubTeamMembersOutput, error) {
	if host != "" {
		if len(orgs) == 0 {
			return nil, httpapi.Validation("query.org", "organization and host must match a configured GitHub repository")
		}
		if s.Db == nil || s.Syncer == nil || *s.Syncer == nil {
			return nil, httpapi.Internal(unavailableMsg)
		}
		members, err := resolve(orgs[0].host, orgs[0].owner)
		if err != nil {
			return nil, teamProblem(err, orgs[0].host)
		}
		rows := make([]githubTeamMember, 0, len(members))
		for _, login := range members {
			rows = append(rows, githubTeamMember{PlatformHost: orgs[0].host, Login: login})
		}
		return &githubTeamMembersOutput{Body: githubTeamMembersResponse{Members: rows}}, nil
	}

	rows := make([]githubTeamMember, 0)
	if len(orgs) == 0 {
		return &githubTeamMembersOutput{Body: githubTeamMembersResponse{Members: rows}}, nil
	}
	if s.Db == nil || s.Syncer == nil || *s.Syncer == nil {
		return nil, httpapi.Internal(unavailableMsg)
	}
	var (
		resolvedHosts int
		firstErr      error
		firstHost     string
		failedDetails []string
	)
	for _, target := range orgs {
		members, err := resolve(target.host, target.owner)
		if err != nil {
			if isGitHubNotFound(err) {
				resolvedHosts++
				continue
			}
			if firstErr == nil {
				firstErr = err
				firstHost = target.host
			}
			failedDetails = append(failedDetails, fmt.Sprintf("%s: %s", target.host, teamProblemDetail(err, target.host)))
			continue
		}
		resolvedHosts++
		for _, login := range members {
			rows = append(rows, githubTeamMember{PlatformHost: target.host, Login: login})
		}
	}
	if resolvedHosts == 0 && firstErr != nil {
		return nil, teamProblem(firstErr, firstHost)
	}
	slices.SortFunc(rows, func(a, b githubTeamMember) int {
		if c := cmp.Compare(a.PlatformHost, b.PlatformHost); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login))
	})
	resp := githubTeamMembersResponse{Members: rows}
	if len(failedDetails) > 0 {
		resp.Incomplete = true
		resp.Error = strings.Join(failedDetails, "; ")
	}
	return &githubTeamMembersOutput{Body: resp}, nil
}

func teamProblemDetail(err error, host string) string {
	mapped := teamProblem(err, host)
	if pe, ok := errors.AsType[*httpapi.ProblemError](mapped); ok && pe.Detail != "" {
		return pe.Detail
	}
	return mapped.Error()
}

// ListGitHubOrgMembers returns the cached/refreshed member logins of a GitHub
// organization for client-side list filters (Workspaces, Worklists).
func (s *Handlers) ListGitHubOrgMembers(ctx context.Context, input *githubOrgMembersInput) (*githubTeamMembersOutput, error) {
	host, org := normalizeTeamInput(input.PlatformHost, input.Org)
	if org == "" {
		return nil, httpapi.Validation("query.org", "org is required")
	}
	orgs, airplaneMode, _ := s.configuredGitHubOrgs(org, host)
	return s.collectGitHubMembers(host, "GitHub organization lookup unavailable", orgs, func(targetHost, owner string) ([]string, error) {
		return s.ensureOrgMembersCached(ctx, targetHost, owner, airplaneMode)
	})
}

// ListGitHubTeamMembers returns the cached/refreshed member logins of a GitHub
// team for client-side list filters (Workspaces, Worklists).
func (s *Handlers) ListGitHubTeamMembers(ctx context.Context, input *githubTeamMembersInput) (*githubTeamMembersOutput, error) {
	host, org := normalizeTeamInput(input.PlatformHost, input.Org)
	slug := strings.TrimSpace(input.Slug)
	if org == "" {
		return nil, httpapi.Validation("query.org", "org is required")
	}
	if slug == "" || slug == "." || slug == ".." || url.PathEscape(slug) != slug {
		return nil, httpapi.Validation("path.slug", "slug must be a single valid path segment")
	}
	orgs, airplaneMode, _ := s.configuredGitHubOrgs(org, host)
	return s.collectGitHubMembers(host, "GitHub team lookup unavailable", orgs, func(targetHost, owner string) ([]string, error) {
		return s.ensureTeamMembersCached(ctx, targetHost, owner, slug, airplaneMode)
	})
}
