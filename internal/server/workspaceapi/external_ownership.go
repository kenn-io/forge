package workspaceapi

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/projects"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
	"go.kenn.io/kit/agenthook"
)

// A hook gives a local checkout, not a repository ID. Only a direct daemon
// hook whose origin still resolves in the local catalog provides evidence.
func (s *Handler) hookRepository(ctx context.Context, session *db.ExternalAgentSession) (platform.RepositoryIdentity, error) {
	if session.HookRepoID == 0 {
		return platform.RepositoryIdentity{}, nil
	}
	repo, err := s.externalOrigin(ctx, session.CWD)
	if err != nil || repo == nil || repo.ID != session.HookRepoID {
		return platform.RepositoryIdentity{}, err
	}
	return repo.Identity(), nil
}

func (s *Handler) externalOrigin(ctx context.Context, cwd string) (*db.ActiveRepo, error) {
	if !filepath.IsAbs(cwd) {
		return nil, nil
	}
	route, err := projects.ResolveIdentityFromPathWithKnownPlatforms(ctx, cwd, s.knownProjectPlatformHosts())
	if err != nil || route == nil {
		// A checkout can disappear between hooks. Its origin is then
		// unknown, but cancellation still stops the request.
		return nil, ctx.Err()
	}
	return s.db.GetRepoByIdentity(ctx, db.RepoIdentity{Platform: route.Platform, PlatformHost: route.Host, Owner: route.Owner, Name: route.Name})
}

func (s *Handler) projectRegistrationLink(ctx context.Context, projectID string) (platform.RepositoryIdentity, error) {
	project, err := s.db.GetProjectByID(ctx, projectID)
	if err != nil || project.PlatformIdentity == nil {
		return platform.RepositoryIdentity{}, err
	}
	link := project.PlatformIdentity
	return platform.RepositoryIdentity{Provider: link.Platform, PlatformHost: link.Host, Key: link.Key}.Canonical(), nil
}

// Registration protection follows every verified identity for a checkout.
// Neither a changed origin nor an inactive catalog entry releases a saved link.
type registrationRepositories []platform.RepositoryIdentity

func (repos registrationRepositories) with(id platform.RepositoryIdentity) registrationRepositories {
	id = id.Canonical()
	if id.Valid() && !slices.Contains(repos, id) {
		return append(repos, id)
	}
	return repos
}

func (s *Handler) workspaceRegistrationRepositories(ctx context.Context, ws *db.Workspace, key platform.RepositoryKey) (registrationRepositories, error) {
	var repos registrationRepositories
	if ws.ProjectID != "" {
		link, err := s.projectRegistrationLink(ctx, ws.ProjectID)
		if err != nil {
			return nil, err
		}
		repos = repos.with(link)
	}
	repos = repos.with(platform.RepositoryIdentity{Provider: ws.Platform, PlatformHost: ws.PlatformHost, Key: key})
	if key.IsZero() && ws.RepoID != 0 {
		// Workspace summaries only include provider keys for active repositories.
		repo, err := s.db.GetRepoByID(ctx, ws.RepoID)
		if err != nil {
			return nil, err
		}
		if repo != nil {
			repos = repos.with(platform.RepositoryIdentity{Provider: repo.Platform, PlatformHost: repo.PlatformHost, Key: repo.Key})
		}
	}
	origin, err := s.externalOrigin(ctx, ws.WorktreePath)
	if err != nil {
		return nil, err
	}
	if origin != nil {
		repos = repos.with(origin.Identity())
	}
	return repos, nil
}

// A linked project and a pull request may name different repositories
// from the checkout. Always lock their stable provider keys in the same order.
func (s *Handler) lockRegistrationRepositories(repos ...platform.RepositoryIdentity) func() {
	keys := make([]string, 0, len(repos))
	for _, repo := range repos {
		keys = append(keys, repo.Provider+"\x00"+repo.PlatformHost+"\x00"+repo.Key.String())
	}
	slices.Sort(keys)
	var unlock []func()
	for _, key := range slices.Compact(keys) {
		unlock = append(unlock, s.externalRepositoryLocks.Lock(key))
	}
	return func() {
		for _, release := range slices.Backward(unlock) {
			release()
		}
	}
}

// A direct thread link identifies an external conversation. Only a Forge
// runtime, mirror or handoff establishes that Forge controls the conversation.
type registrationEvidence struct {
	hook      *db.ExternalAgentSession
	ambiguous bool
	owned     bool
}

// A hook can establish activity without identifying a T3 Code thread.
// Only an unambiguous direct link lets the inventory rule out other threads.
func (e registrationEvidence) identifiesThread() bool {
	return !e.ambiguous && !e.owned && e.hook != nil && strings.TrimSpace(e.hook.T3CodeThreadID) != ""
}

func (e registrationEvidence) observation() string {
	switch {
	case e.ambiguous || e.owned:
		return "stale"
	case e.hook == nil:
		return "unknown"
	case e.hook.EndedAt != nil:
		return "ended"
	default:
		return "observed"
	}
}

// Admission and reads must agree when a terminal or saved ACP chat holds
// the native conversation independently of its hook or thread link.
func (s *Handler) registrationEvidence(ctx context.Context, repo platform.RepositoryIdentity, agent, sessionID string) (registrationEvidence, error) {
	e, err := s.registrationHookEvidence(ctx, repo, agent, sessionID)
	if err != nil || e.owned || e.ambiguous {
		return e, err
	}
	e.owned, err = s.conversationOwned(ctx, repo, agent, sessionID)
	return e, err
}

func (s *Handler) registrationHookEvidence(ctx context.Context, repo platform.RepositoryIdentity, agent, sessionID string) (registrationEvidence, error) {
	hook, err := s.db.GetExternalAgentSession(ctx, agent, sessionID)
	if err != nil || hook == nil {
		return registrationEvidence{}, err
	}
	origin, err := s.hookRepository(ctx, hook)
	if err != nil {
		return registrationEvidence{}, err
	}
	e := registrationEvidence{hook: hook, ambiguous: origin != repo, owned: externalSessionOwned(hook)}
	if hook.T3CodeThreadID != "" {
		owner, err := s.db.GetWorkspaceRuntimeSessionByT3CodeThread(ctx, hook.T3CodeThreadID)
		if err != nil {
			return registrationEvidence{}, err
		}
		e.owned = e.owned || owner != nil
	}
	return e, nil
}

func externalSessionOwned(hook *db.ExternalAgentSession) bool {
	return hook.WorkspaceID != "" || hook.RuntimeSessionKey != "" || hook.HandedOffAt != nil
}

// ACP target keys conventionally start with the agent name. Custom keys
// can also name a known adapter. An unknown adapter cannot rule out a
// collision within the same repository.
func registrationTarget(target localruntime.LaunchTarget, agent string) bool {
	matches := false
	known := false
	for _, name := range append([]string{target.Key}, target.Command...) {
		family, _, _ := strings.Cut(filepath.Base(name), "-")
		if parsed, err := agenthook.ParseAgent(family); err == nil {
			known = true
			matches = matches || string(parsed) == agent
		}
	}
	return matches || !known
}

// Callers importing reports hold the report lock through the runtime write.
// A missing workspace or unverifiable origin cannot disambiguate reused IDs.
func (s *Handler) importAllowed(ctx context.Context, workspaceID, agent, sessionID string) bool {
	registration, err := s.db.GetExternalAgentRegistration(ctx, agent, sessionID)
	if err != nil {
		return false
	}
	if registration == nil {
		return true
	}
	ws, err := s.db.GetWorkspaceSummary(ctx, workspaceID)
	if err != nil || ws == nil {
		return false
	}
	repos, err := s.workspaceRegistrationRepositories(ctx, &ws.Workspace, ws.RepoKey)
	return err == nil && len(repos) > 0 && !slices.Contains(repos, registration.Repo)
}
