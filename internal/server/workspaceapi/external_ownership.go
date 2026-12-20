package workspaceapi

import (
	"context"
	"path/filepath"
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

func (s *Handler) workspaceRegistrationIdentity(ctx context.Context, summary *db.WorkspaceSummary) (platform.RepositoryIdentity, error) {
	// Inactive catalog entries have no key in workspace summaries. Preserve
	// the original hold even when the route has a new occupant.
	if summary.RepoKey.IsZero() && summary.Workspace.RepoID != 0 {
		repo, err := s.db.GetRepoByID(ctx, summary.Workspace.RepoID)
		if err != nil || repo == nil {
			return platform.RepositoryIdentity{}, err
		}
		return platform.RepositoryIdentity{Provider: repo.Platform, PlatformHost: repo.PlatformHost, Key: repo.Key}.Canonical(), nil
	}

	return platform.RepositoryIdentity{Provider: summary.Platform, PlatformHost: summary.PlatformHost, Key: summary.RepoKey}.Canonical(), nil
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
	repo, err := s.workspaceRegistrationIdentity(ctx, ws)
	return err == nil && repo.Valid() && repo != registration.Repo
}
