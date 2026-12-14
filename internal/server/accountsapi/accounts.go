package accountsapi

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/secretfile"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/kit/atomicfile"
)

type Account struct {
	Kind       string `json:"kind"`
	Host       string `json:"host"`
	Ready      bool   `json:"ready"`
	Credential bool   `json:"credential"`
	Reason     string `json:"reason,omitempty"`
}

// Handler serves the accounts API. An empty owner means the host's account;
// otherwise the token is for that one GitHub organization.
type Handler struct {
	List     func(string, string) ([]Account, string)
	Validate func(ctx context.Context, kind, host, owner, token string) (string, error)
	Connect  func(ctx context.Context, kind, host, owner, tokenPath string) (bool, error)
	Lock     sync.Locker
}

type listOutput struct {
	Body struct {
		Accounts []Account `json:"accounts"`
	}
}
type connectInput struct {
	Body struct {
		Kind  string  `json:"kind"`
		Host  string  `json:"host"`
		Owner *string `json:"owner,omitempty" doc:"GitHub organization this token is for. Omit to connect the host account."`
		Token string  `json:"token"`
	}
}
type connectOutput struct {
	Body struct {
		Kind            string `json:"kind"`
		Host            string `json:"host"`
		Login           string `json:"login"`
		Ready           bool   `json:"ready"`
		Reason          string `json:"reason,omitempty"`
		RestartRequired bool   `json:"restartRequired"`
	}
}

func (h *Handler) Register(api huma.API) {
	huma.Get(api, "/accounts", h.list, httpapi.DocumentOperation("list-accounts", "List provider accounts", "Accounts"))
	huma.Post(api, "/accounts", h.connect, httpapi.DocumentOperation("connect-account", "Connect a provider account", "Accounts"))
}

func (h *Handler) list(context.Context, *struct{}) (*listOutput, error) {
	accounts, _ := h.List("", "")
	out := &listOutput{}
	out.Body.Accounts = accounts
	return out, nil
}

func (h *Handler) connect(ctx context.Context, input *connectInput) (*connectOutput, error) {
	kind := strings.ToLower(strings.TrimSpace(input.Body.Kind))
	host := strings.TrimSpace(input.Body.Host)
	if host == "" || strings.Contains(host, "/") {
		return nil, httpapi.Validation("body.host", "Enter a hostname and optional port without a scheme or path")
	}
	host, err := config.NormalizePlatformHost(kind, host)
	if err != nil {
		return nil, httpapi.Validation("body.host", "Enter a valid hostname and optional port")
	}
	if !config.AccountConnectable(kind, host) {
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest, "unsupported provider host", nil)
	}
	owner := ""
	if input.Body.Owner != nil {
		owner = strings.TrimSpace(*input.Body.Owner)
		switch {
		case kind != "github":
			return nil, httpapi.Validation("body.owner", "Organization tokens are for GitHub only")
		case owner == "":
			return nil, httpapi.Validation("body.owner", "Enter an organization")
		case !config.ExactGitHubOwner(owner):
			return nil, httpapi.Validation("body.owner", "Enter one GitHub organization name")
		}
	}
	token := strings.TrimSpace(input.Body.Token)
	if token == "" {
		return nil, httpapi.Validation("body.token", "Enter a token")
	}
	h.Lock.Lock()
	defer h.Lock.Unlock()
	login, err := h.Validate(ctx, kind, host, owner, token)
	if err != nil {
		if problem, ok := errors.AsType[huma.StatusError](err); ok {
			return nil, problem
		}
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest, "provider rejected the account or could not be reached", nil)
	}
	_, dataDir := h.List(kind, host)
	restartRequired, err := h.connectWithToken(ctx, kind, host, owner, token, dataDir)
	if err != nil {
		return nil, err
	}
	accounts, _ := h.List(kind, host)
	out := &connectOutput{}
	out.Body.Kind, out.Body.Host, out.Body.Login = kind, host, login
	out.Body.RestartRequired = restartRequired
	for _, account := range accounts {
		if account.Kind == kind && strings.EqualFold(account.Host, host) {
			out.Body.Ready, out.Body.Reason = account.Ready, account.Reason
			out.Body.RestartRequired = restartRequired && (kind == "github" || !account.Ready)
			break
		}
	}
	return out, nil
}

func (h *Handler) connectWithToken(ctx context.Context, kind, host, owner, token, dataDir string) (bool, error) {
	dir := filepath.Join(dataDir, "provider-tokens")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, httpapi.Internal("create token directory")
	}
	name := kind + "-" + url.QueryEscape(host)
	if owner != "" {
		name += "@" + url.QueryEscape(strings.ToLower(owner))
	}
	path := filepath.Join(dir, name+".token")
	previousToken, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return false, httpapi.Internal("read provider token")
	}
	if err := atomicfile.WriteFile(path, []byte(token), atomicfile.WithPrivate()); err != nil {
		return false, httpapi.Internal("save provider token")
	}
	var restartRequired bool
	var err error
	// Saving settings that point at a token Forge refuses to read would leave
	// the account broken, so read it back first.
	if _, readBackErr := secretfile.Read(path); readBackErr != nil {
		err = httpapi.BadRequest(httpapi.CodeBadRequest,
			"the saved token file is not safe to read; remove other users' write access to the provider-tokens folder, the data directory, and its parents: "+
				readBackErr.Error(), nil)
	} else {
		restartRequired, err = h.Connect(ctx, kind, host, owner, path)
	}
	if err != nil {
		var rollbackErr error
		if readErr == nil {
			rollbackErr = atomicfile.WriteFile(path, previousToken, atomicfile.WithPrivate())
		} else {
			rollbackErr = os.Remove(path)
		}
		if rollbackErr != nil {
			return false, httpapi.Internal("restore provider token")
		}
		return false, err
	}
	return restartRequired, nil
}
