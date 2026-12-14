package workspaceapi

import (
	"context"
	"errors"
	"net/http"

	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace"
)

type getWorkspaceGitCredentialInput struct {
	ID            string `path:"id"`
	Authorization string `header:"Authorization" required:"false"`
	Body          struct {
		Protocol string `json:"protocol"`
		Host     string `json:"host"`
	}
}

type getWorkspaceGitCredentialOutput struct {
	Body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
}

// getWorkspaceGitCredential hands a token to the local user's Git. It demands
// the daemon token even when API authentication is off.
func (s *Handler) getWorkspaceGitCredential(
	ctx context.Context, input *getWorkspaceGitCredentialInput,
) (*getWorkspaceGitCredentialOutput, error) {
	request := &http.Request{Header: http.Header{"Authorization": {input.Authorization}}}
	if !authapi.HasValidBearer(request, s.daemonToken) {
		return nil, httpapi.NewProblem(
			http.StatusUnauthorized, httpapi.CodeUnauthorized, "git credentials require the daemon token", nil,
		)
	}
	if s.workspaces == nil {
		return nil, httpapi.NotFound(httpapi.CodeNotFound, "no git credential for this workspace", nil)
	}
	username, password, err := s.workspaces.GitCredential(ctx, input.ID, input.Body.Protocol, input.Body.Host)
	if errors.Is(err, workspace.ErrGitCredentialNotServed) || errors.Is(err, workspace.ErrWorkspaceNotFound) {
		return nil, httpapi.NotFound(httpapi.CodeNotFound, "no git credential for this workspace", nil)
	}
	if err != nil {
		return nil, httpapi.Internal("resolve git credential: " + err.Error())
	}
	output := &getWorkspaceGitCredentialOutput{}
	output.Body.Username, output.Body.Password = username, password
	return output, nil
}
