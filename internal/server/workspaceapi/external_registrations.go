package workspaceapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"uuid"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/platform"
	"go.kenn.io/kit/agenthook"
)

const registrationPath = "/external-agent-registrations"

type ExternalAgentRepository struct {
	Provider                string    `json:"provider"`
	PlatformHost            string    `json:"platform_host"`
	PlatformRepoID          int64     `json:"platform_repo_id,omitempty"`
	BitbucketRepositoryUUID uuid.UUID `json:"bitbucket_repository_uuid,omitzero"`
}

type registerExternalAgentInput struct {
	Body struct {
		Agent     string                  `json:"agent"`
		SessionID string                  `json:"session_id"`
		Repo      ExternalAgentRepository `json:"repo"`
	}
}

type ExternalAgentRegistrationResponse struct {
	ID           string                   `json:"id"`
	Agent        string                   `json:"agent"`
	Repo         *ExternalAgentRepository `json:"repo,omitempty"`
	RegisteredAt time.Time                `json:"registered_at"`
	Observation  string                   `json:"observation" enum:"unknown,observed,ended,stale" doc:"Last retained hook evidence. Does not establish liveness."`
}

type ExternalAgentRegistrationsResponse struct {
	Registrations []ExternalAgentRegistrationResponse `json:"registrations"`
}

type forgetExternalAgentInput struct {
	ID string `path:"id"`
}

func (s *Handler) registerExternalAgentRegistrations(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "register-external-agent", Method: http.MethodPost, Path: registrationPath,
		Summary: "Observe a native agent conversation without adopting it", Tags: []string{"Activity"},
	}, s.registerExternalAgent)
	huma.Register(api, huma.Operation{
		OperationID: "list-external-agent-registrations", Method: http.MethodGet, Path: registrationPath,
		Summary: "List local external agent observations", Tags: []string{"Activity"},
	}, s.listExternalAgentRegistrations)
	huma.Register(api, huma.Operation{
		OperationID: "delete-external-agent-registration", Method: http.MethodDelete, Path: registrationPath + "/{id}",
		Summary: "Forget an external agent registration", Tags: []string{"Activity"}, DefaultStatus: http.StatusNoContent,
	}, s.deleteExternalAgentRegistration)
}

func (s *Handler) requireRegistrationAccess(ctx context.Context) error {
	if !authapi.DirectDaemonRequest(ctx) {
		return httpapi.Forbidden("direct daemon bearer authentication required", nil)
	}
	if s.db == nil {
		return httpapi.ServiceUnavailable("local repository catalog unavailable")
	}
	return nil
}

func (s *Handler) registerExternalAgent(ctx context.Context, input *registerExternalAgentInput) (*httpapi.BodyOutput[ExternalAgentRegistrationResponse], error) {
	if err := s.requireRegistrationAccess(ctx); err != nil {
		return nil, err
	}
	parsed, err := agenthook.ParseAgent(input.Body.Agent)
	if err != nil {
		return nil, httpapi.Validation("body.agent", "unsupported agent")
	}
	agent := string(parsed)
	sessionID := input.Body.SessionID
	if sessionID == "" || sessionID != strings.TrimSpace(sessionID) || strings.IndexFunc(sessionID, unicode.IsControl) >= 0 {
		return nil, httpapi.Validation("body.session_id", "invalid native session identifier")
	}
	in := input.Body.Repo
	key, err := httpapi.RequestRepositoryKey("body.repo.platform_repo_id", in.PlatformRepoID, in.BitbucketRepositoryUUID)
	if err != nil {
		return nil, err
	}
	identity := platform.RepositoryIdentity{Provider: in.Provider, PlatformHost: in.PlatformHost, Key: key}.Canonical()
	if !identity.Valid() {
		return nil, httpapi.Validation("body.repo", "verified repository identity is required")
	}
	repo, err := s.db.GetActiveRepoByProviderID(ctx, identity)
	if err != nil {
		return nil, httpapi.Internal("read repository failed")
	}
	if repo == nil || repo.Identity() != identity {
		return nil, httpapi.NotFound(httpapi.CodeRepoNotFound, "active repository not found", nil)
	}
	// T3 inventory may not yet have a thread-to-conversation link.
	defer s.externalRepositoryLocks.Lock(strconv.FormatInt(repo.ID, 10))()
	defer s.externalOwnershipLocks.Lock(sessionID)()
	defer s.externalReportLocks.Lock(sessionID)()
	occupied, err := s.conversationOwned(ctx, repo, agent, sessionID)
	if err != nil {
		return nil, httpapi.Internal("check native conversation ownership failed")
	}
	if occupied {
		return nil, httpapi.Conflict(httpapi.CodeConflict, "conversation is already owned", nil)
	}
	hook, err := s.db.GetExternalAgentSession(ctx, agent, sessionID)
	if err != nil {
		return nil, httpapi.Internal("read external hook failed")
	}
	if hook != nil {
		origin, err := s.hookRepository(ctx, hook)
		if err != nil {
			return nil, httpapi.Internal("check hook repository failed")
		}
		if origin != identity || externalSessionOwned(hook) {
			return nil, httpapi.Conflict(httpapi.CodeConflict, "conversation ownership or origin is ambiguous", nil)
		}
	}
	r, err := s.db.RegisterExternalAgent(ctx, agent, sessionID, identity)
	if errors.Is(err, db.ErrExternalRegistrationConflict) {
		return nil, httpapi.Conflict(httpapi.CodeConflict, "conversation already registered for another repository", nil)
	}
	if err != nil {
		return nil, httpapi.Internal("save external agent registration failed")
	}
	return &httpapi.BodyOutput[ExternalAgentRegistrationResponse]{Body: registrationResponse(r, hook)}, nil
}

func externalSessionOwned(hook *db.ExternalAgentSession) bool {
	return hook.T3CodeThreadID != "" || hook.WorkspaceID != "" || hook.RuntimeSessionKey != "" || hook.HandedOffAt != nil
}

func (s *Handler) conversationOwned(ctx context.Context, repo *db.ActiveRepo, agent, sessionID string) (bool, error) {
	workspaces, err := s.db.ListWorkspaces(ctx)
	if err != nil {
		return false, err
	}
	for _, ws := range workspaces {
		if ws.ProjectID != "" {
			repos, err := s.workspaceRegistrationRepositories(ctx, &ws, platform.RepositoryKey{})
			if err != nil {
				return false, err
			}
			if !slices.Contains(repos, repo.Identity()) {
				continue
			}
		} else if ws.RepoID != repo.ID {
			continue
		}
		rows, err := s.db.ListWorkspaceRuntimeSessions(ctx, ws.ID)
		if err != nil {
			return false, err
		}
		var keys []string
		for _, row := range rows {
			if row.ConversationID == sessionID && (row.ConversationAgent == "" || row.ConversationAgent == agent) {
				return true, nil
			}
			keys = append(keys, row.SessionKey)
		}
		for _, report := range s.agentActivity.LiveReportsForWorkspace(ws.WorktreePath, keys) {
			if report.SessionID == sessionID && report.Agent == agent {
				return true, nil
			}
		}
		if s.runtime == nil {
			continue
		}
		chats, err := s.workspaceChats(ctx, ws.ID)
		if err != nil {
			return false, err
		}
		if held, err := s.runtime.ACPSessionHeld(ws.ID, sessionID, chats); err != nil || held {
			return held, err
		}
	}
	return false, nil
}

func registrationResponse(r db.ExternalAgentRegistration, hook *db.ExternalAgentSession) ExternalAgentRegistrationResponse {
	repo := ExternalAgentRepository{Provider: r.Repo.Provider, PlatformHost: r.Repo.PlatformHost}
	repo.PlatformRepoID, repo.BitbucketRepositoryUUID = r.Repo.Key.Wire()
	result := ExternalAgentRegistrationResponse{ID: r.ID, Agent: r.Agent, Repo: &repo, RegisteredAt: r.RegisteredAt, Observation: "unknown"}
	if hook != nil {
		result.Observation = "observed"
		if hook.EndedAt != nil {
			result.Observation = "ended"
		}
	}
	return result
}

func (s *Handler) listExternalAgentRegistrations(ctx context.Context, _ *struct{}) (*httpapi.BodyOutput[ExternalAgentRegistrationsResponse], error) {
	if err := s.requireRegistrationAccess(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.ListExternalAgentRegistrations(ctx)
	if err != nil {
		return nil, httpapi.Internal("list external agent registrations failed")
	}
	out := &httpapi.BodyOutput[ExternalAgentRegistrationsResponse]{}
	out.Body.Registrations = make([]ExternalAgentRegistrationResponse, 0, len(rows))
	for _, r := range rows {
		repo, err := s.db.GetActiveRepoByProviderID(ctx, r.Repo)
		if err != nil {
			return nil, httpapi.Internal("read repository failed")
		}
		hook, err := s.db.GetExternalAgentSession(ctx, r.Agent, r.SessionID)
		if err != nil {
			return nil, httpapi.Internal("read external hook failed")
		}
		result := registrationResponse(r, hook)
		if repo == nil {
			result.Repo = nil
			result.Observation = "stale"
		} else if hook != nil {
			origin, err := s.hookRepository(ctx, hook)
			if err != nil {
				return nil, httpapi.Internal("check hook repository failed")
			}
			if origin != r.Repo || externalSessionOwned(hook) {
				result.Observation = "stale"
			}
		}
		out.Body.Registrations = append(out.Body.Registrations, result)
	}
	return out, nil
}

func (s *Handler) deleteExternalAgentRegistration(ctx context.Context, input *forgetExternalAgentInput) (*struct{}, error) {
	if err := s.requireRegistrationAccess(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.ListExternalAgentRegistrations(ctx)
	if err != nil {
		return nil, httpapi.Internal("read external agent registration failed")
	}
	for _, r := range rows {
		if r.ID != input.ID {
			continue
		}
		defer s.externalOwnershipLocks.Lock(r.SessionID)()
		defer s.externalReportLocks.Lock(r.SessionID)()
		if err := s.db.DeleteExternalAgentRegistration(ctx, input.ID); err != nil {
			return nil, httpapi.Internal("forget external agent registration failed")
		}
		s.externalSessions.forget(externalSessionID{r.Agent, r.SessionID})
		break
	}
	return nil, nil
}
