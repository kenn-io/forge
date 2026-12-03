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
	"time"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

const (
	// GitHubTeamCacheTTL bounds how long cached GitHub org teams and team
	// member rosters are reused before refreshing from GitHub.
	GitHubTeamCacheTTL     = 15 * time.Minute
	githubTeamFetchTimeout = 30 * time.Second
)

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
type (
	githubTeamsOutput       struct{ Body []githubTeam }
	githubTeamReposOutput   struct{ Body []githubTeamRepo }
	githubTeamMembersOutput struct{ Body []githubTeamMember }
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
	if _, ok := errors.AsType[*ghclient.MissingRouteError](err); ok {
		return httpapi.BadRequest(httpapi.CodeBadRequest, "Team lookup needs a GitHub user credential for this organization. In config.toml, add a [[github_owner_tokens]] entry with this organization as owner, its GitHub hostname as host, and token_env or token_file. Restart Forge and reopen this picker. Repository-only tokens are not used.", nil)
	}
	if errors.Is(err, ghclient.ErrMissingWriteIdentity) {
		return httpapi.BadRequest(httpapi.CodeBadRequest, "Forge uses your GitHub user credential to look up teams. Configure a personal token or run gh auth login, then restart Forge and reopen this picker.", nil)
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

func (s *Handlers) configuredGitHubOrgs(org, hostFilter string) ([]configuredGitHubOrg, bool) {
	if s.Cfg == nil || s.CfgMu == nil {
		return nil, false
	}
	s.CfgMu.Lock()
	var repos []config.Repo
	airplaneMode := false
	if *s.Cfg != nil {
		repos = append(repos, (*s.Cfg).Repos...)
		airplaneMode = (*s.Cfg).AirplaneMode
	}
	s.CfgMu.Unlock()

	seen := make(map[string]struct{})
	out := make([]configuredGitHubOrg, 0, 1)
	for _, r := range repos {
		if !strings.EqualFold(r.PlatformOrDefault(), "github") {
			continue
		}
		if !strings.EqualFold(r.Owner, org) {
			continue
		}
		host := strings.ToLower(strings.TrimSpace(r.PlatformHostOrDefault()))
		if hostFilter != "" && host != hostFilter {
			continue
		}
		if _, dup := seen[host]; dup {
			continue
		}
		seen[host] = struct{}{}
		out = append(out, configuredGitHubOrg{host: host, owner: r.Owner})
	}
	return out, airplaneMode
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

func (s *Handlers) ensureOrgTeamsCached(ctx context.Context, host, owner string, airplaneMode bool) error {
	now := s.teamNow()
	syncedAt, err := s.Db.GetGitHubOrgTeamsSyncTime(ctx, host, owner)
	if err != nil {
		return err
	}
	if syncedAt != nil && (now.Sub(*syncedAt) < GitHubTeamCacheTTL || airplaneMode) {
		return nil
	}
	if airplaneMode {
		return nil
	}
	return s.doTeamSync(ctx, "org:"+host+"/"+strings.ToLower(owner), func(fetchCtx context.Context) error {
		syncedAt, err := s.Db.GetGitHubOrgTeamsSyncTime(fetchCtx, host, owner)
		if err != nil {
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
		teams, err := reader.ListOrgTeams(fetchCtx, owner)
		if err != nil {
			if isGitHubNotFound(err) {
				// Cache an empty team catalog for personal accounts or invisible orgs so
				// repeated typing does not reissue 404 requests until the TTL expires.
				if cacheErr := s.Db.ReplaceGitHubOrgTeams(fetchCtx, host, owner, nil, now); cacheErr != nil {
					slog.Debug("cache empty github org teams failed", "host", host, "org", owner, "err", cacheErr)
				}
				return err
			}
			if syncedAt != nil {
				slog.Warn("refresh github org teams failed, keeping cached catalog", "host", host, "org", owner, "err", err)
				return nil
			}
			return err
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
		return s.Db.ReplaceGitHubOrgTeams(fetchCtx, host, owner, rows, now)
	})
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
		return nil, orgErr
	}
	now := s.teamNow()
	if team.MembersSyncedAt != nil && (now.Sub(*team.MembersSyncedAt) < GitHubTeamCacheTTL || airplaneMode) {
		return s.Db.ListGitHubTeamMembers(ctx, host, owner, slug)
	}
	if airplaneMode {
		return s.Db.ListGitHubTeamMembers(ctx, host, owner, slug)
	}
	syncErr := s.doTeamSync(ctx, "members:"+host+"/"+strings.ToLower(owner)+"/"+strings.ToLower(slug), func(fetchCtx context.Context) error {
		team, err := s.Db.GetGitHubOrgTeam(fetchCtx, host, owner, slug)
		if err != nil || team == nil {
			return err
		}
		now := s.teamNow()
		if team.MembersSyncedAt != nil && now.Sub(*team.MembersSyncedAt) < GitHubTeamCacheTTL {
			return nil
		}
		client, err := (*s.Syncer).DirectClientForHost(host)
		if err != nil {
			if team.MembersSyncedAt != nil {
				return nil
			}
			return err
		}
		reader, ok := client.(ghclient.TeamReader)
		if !ok {
			if team.MembersSyncedAt != nil {
				return nil
			}
			return platform.UnsupportedCapability(platform.KindGitHub, host, "github-teams")
		}
		users, err := reader.ListTeamMembers(fetchCtx, owner, slug)
		if err != nil {
			if isGitHubNotFound(err) {
				if cacheErr := s.Db.ReplaceGitHubTeamMembers(fetchCtx, host, owner, slug, nil, now); cacheErr != nil {
					slog.Debug("cache empty github team members failed", "host", host, "org", owner, "slug", slug, "err", cacheErr)
				}
				return err
			}
			if team.MembersSyncedAt != nil {
				slog.Warn("refresh github team members failed, keeping cached roster", "host", host, "org", owner, "slug", slug, "err", err)
				return nil
			}
			return err
		}
		logins := make([]string, 0, len(users))
		for _, u := range users {
			if u != nil && u.GetLogin() != "" {
				logins = append(logins, u.GetLogin())
			}
		}
		return s.Db.ReplaceGitHubTeamMembers(fetchCtx, host, owner, slug, logins, now)
	})
	members, readErr := s.Db.ListGitHubTeamMembers(ctx, host, owner, slug)
	if readErr != nil {
		return nil, readErr
	}
	if syncErr != nil && len(members) == 0 {
		return nil, syncErr
	}
	return members, nil
}

// EnsureSearchTeamsCached resolves any GitHub @org/team and @org mentions in
// search against configured GitHub organizations, populating the local SQLite
// cache before list SQL queries execute.
func (s *Handlers) EnsureSearchTeamsCached(ctx context.Context, search string) {
	teams := db.ParseSearchQuery(search).Teams()
	if len(teams) == 0 || s.Db == nil || s.Syncer == nil || *s.Syncer == nil {
		return
	}
	for _, team := range teams {
		orgs, airplaneMode := s.configuredGitHubOrgs(team.Org, "")
		for _, target := range orgs {
			if team.Slug == "" {
				if _, err := s.ensureOrgMembersCached(ctx, target.host, target.owner, airplaneMode); err != nil && !isGitHubNotFound(err) {
					slog.Warn("resolve github org filter failed", "host", target.host, "org", target.owner, "err", err)
				}
				continue
			}
			if _, err := s.ensureTeamMembersCached(ctx, target.host, target.owner, team.Slug, airplaneMode); err != nil && !isGitHubNotFound(err) {
				slog.Warn("resolve github team filter failed", "host", target.host, "org", target.owner, "slug", team.Slug, "err", err)
			}
		}
	}
}

func (s *Handlers) ensureOrgMembersCached(ctx context.Context, host, owner string, airplaneMode bool) ([]string, error) {
	now := s.teamNow()
	syncedAt, err := s.Db.GetGitHubOrgMembersSyncTime(ctx, host, owner)
	if err != nil {
		return nil, err
	}
	if syncedAt != nil && (now.Sub(*syncedAt) < GitHubTeamCacheTTL || airplaneMode) {
		return s.Db.ListGitHubOrgMembers(ctx, host, owner)
	}
	if airplaneMode {
		return s.Db.ListGitHubOrgMembers(ctx, host, owner)
	}
	syncErr := s.doTeamSync(ctx, "org-members:"+host+"/"+strings.ToLower(owner), func(fetchCtx context.Context) error {
		syncedAt, err := s.Db.GetGitHubOrgMembersSyncTime(fetchCtx, host, owner)
		if err != nil {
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
		users, err := reader.ListOrgMembers(fetchCtx, owner)
		if err != nil {
			if isGitHubNotFound(err) {
				if cacheErr := s.Db.ReplaceGitHubOrgMembers(fetchCtx, host, owner, nil, now); cacheErr != nil {
					slog.Debug("cache empty github org members failed", "host", host, "org", owner, "err", cacheErr)
				}
				return err
			}
			if syncedAt != nil {
				slog.Warn("refresh github org members failed, keeping cached roster", "host", host, "org", owner, "err", err)
				return nil
			}
			return err
		}
		logins := make([]string, 0, len(users))
		for _, u := range users {
			if u != nil && u.GetLogin() != "" {
				logins = append(logins, u.GetLogin())
			}
		}
		return s.Db.ReplaceGitHubOrgMembers(fetchCtx, host, owner, logins, now)
	})
	members, readErr := s.Db.ListGitHubOrgMembers(ctx, host, owner)
	if readErr != nil {
		return nil, readErr
	}
	if syncErr != nil && len(members) == 0 {
		return nil, syncErr
	}
	return members, nil
}

// ListGitHubOrgMembers returns the cached/refreshed member logins of a GitHub
// organization for client-side list filters (Workspaces, Worklists).
func (s *Handlers) ListGitHubOrgMembers(ctx context.Context, input *githubOrgMembersInput) (*githubTeamMembersOutput, error) {
	host, org := normalizeTeamInput(input.PlatformHost, input.Org)
	if org == "" {
		return nil, httpapi.Validation("query.org", "org is required")
	}
	orgs, airplaneMode := s.configuredGitHubOrgs(org, host)
	if host != "" {
		if len(orgs) == 0 {
			return nil, httpapi.Validation("query.org", "organization and host must match a configured GitHub repository")
		}
		if s.Db == nil || s.Syncer == nil || *s.Syncer == nil {
			return nil, httpapi.Internal("GitHub organization lookup unavailable")
		}
		members, err := s.ensureOrgMembersCached(ctx, orgs[0].host, orgs[0].owner, airplaneMode)
		if err != nil {
			return nil, teamProblem(err, orgs[0].host)
		}
		out := &githubTeamMembersOutput{Body: make([]githubTeamMember, 0, len(members))}
		for _, login := range members {
			out.Body = append(out.Body, githubTeamMember{PlatformHost: orgs[0].host, Login: login})
		}
		return out, nil
	}

	out := &githubTeamMembersOutput{Body: make([]githubTeamMember, 0)}
	if len(orgs) == 0 {
		return out, nil
	}
	if s.Db == nil || s.Syncer == nil || *s.Syncer == nil {
		return nil, httpapi.Internal("GitHub organization lookup unavailable")
	}
	for _, target := range orgs {
		members, err := s.ensureOrgMembersCached(ctx, target.host, target.owner, airplaneMode)
		if err != nil {
			if isGitHubNotFound(err) {
				continue
			}
			return nil, teamProblem(err, target.host)
		}
		for _, login := range members {
			out.Body = append(out.Body, githubTeamMember{PlatformHost: target.host, Login: login})
		}
	}
	slices.SortFunc(out.Body, func(a, b githubTeamMember) int {
		if c := cmp.Compare(a.PlatformHost, b.PlatformHost); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login))
	})
	return out, nil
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
	orgs, airplaneMode := s.configuredGitHubOrgs(org, host)
	if host != "" {
		if len(orgs) == 0 {
			return nil, httpapi.Validation("query.org", "organization and host must match a configured GitHub repository")
		}
		if s.Db == nil || s.Syncer == nil || *s.Syncer == nil {
			return nil, httpapi.Internal("GitHub team lookup unavailable")
		}
		members, err := s.ensureTeamMembersCached(ctx, orgs[0].host, orgs[0].owner, slug, airplaneMode)
		if err != nil {
			return nil, teamProblem(err, orgs[0].host)
		}
		out := &githubTeamMembersOutput{Body: make([]githubTeamMember, 0, len(members))}
		for _, login := range members {
			out.Body = append(out.Body, githubTeamMember{PlatformHost: orgs[0].host, Login: login})
		}
		return out, nil
	}

	out := &githubTeamMembersOutput{Body: make([]githubTeamMember, 0)}
	if len(orgs) == 0 {
		return out, nil
	}
	if s.Db == nil || s.Syncer == nil || *s.Syncer == nil {
		return nil, httpapi.Internal("GitHub team lookup unavailable")
	}
	for _, target := range orgs {
		members, err := s.ensureTeamMembersCached(ctx, target.host, target.owner, slug, airplaneMode)
		if err != nil {
			if isGitHubNotFound(err) {
				continue
			}
			return nil, teamProblem(err, target.host)
		}
		for _, login := range members {
			out.Body = append(out.Body, githubTeamMember{PlatformHost: target.host, Login: login})
		}
	}
	slices.SortFunc(out.Body, func(a, b githubTeamMember) int {
		if c := cmp.Compare(a.PlatformHost, b.PlatformHost); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login))
	})
	return out, nil
}
