package accountsapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/kit/atomicfile"
)

type Account struct {
	Kind            string `json:"kind"`
	Host            string `json:"host"`
	Ready           bool   `json:"ready"`
	Reason          string `json:"reason,omitempty"`
	RestartRequired bool   `json:"restartRequired,omitempty"`
}

type Handler struct {
	List     func() ([]Account, string)
	Validate func(context.Context, string, string, string) (string, error)
	Connect  func(context.Context, string, string, string) error
	Retry    func(context.Context) error
	Device   DeviceFlow
}

type listOutput struct {
	Body struct {
		Accounts     []Account `json:"accounts"`
		GitHubSignIn bool      `json:"githubSignIn"`
	}
}
type connectInput struct {
	Body struct {
		Kind  string `json:"kind"`
		Host  string `json:"host"`
		Token string `json:"token"`
	}
}
type connectOutput struct {
	Body struct {
		Kind            string `json:"kind"`
		Host            string `json:"host"`
		Login           string `json:"login"`
		Ready           bool   `json:"ready"`
		Reason          string `json:"reason,omitempty"`
		RestartRequired bool   `json:"restartRequired,omitempty"`
	}
}

func (h *Handler) Register(api huma.API) {
	huma.Get(api, "/accounts", h.list, httpapi.DocumentOperation("list-accounts", "List provider accounts", "Accounts"))
	huma.Post(api, "/accounts/retry", h.retry, httpapi.DocumentOperation("retry-accounts", "Retry saved provider accounts", "Accounts"))
	huma.Post(api, "/accounts", h.connect, httpapi.DocumentOperation("connect-account", "Connect a provider account", "Accounts"))
	huma.Post(api, "/accounts/github/device", h.startDevice, httpapi.DocumentOperation("start-github-device", "Start GitHub sign in", "Accounts"))
	huma.Post(api, "/accounts/github/device/token", h.exchangeDevice, httpapi.DocumentOperation("exchange-github-device", "Exchange GitHub device code", "Accounts"))
}

func (h *Handler) retry(ctx context.Context, input *struct{}) (*listOutput, error) {
	if err := h.Retry(ctx); err != nil {
		return nil, err
	}
	return h.list(ctx, input)
}

func (h *Handler) list(context.Context, *struct{}) (*listOutput, error) {
	accounts, _ := h.List()
	out := &listOutput{}
	out.Body.Accounts = accounts
	out.Body.GitHubSignIn = h.deviceConfig().ClientID != ""
	return out, nil
}

func (h *Handler) connect(ctx context.Context, input *connectInput) (*connectOutput, error) {
	kind := strings.ToLower(strings.TrimSpace(input.Body.Kind))
	return h.save(ctx, kind, input.Body.Host, input.Body.Token)
}

func (h *Handler) save(ctx context.Context, kind, host, token string) (*connectOutput, error) {
	host = strings.TrimSpace(host)
	if host == "" || strings.Contains(host, "://") || strings.Contains(host, "/") {
		return nil, httpapi.Validation("body.host", "Enter a hostname and optional port without a scheme or path")
	}
	host, err := config.NormalizePlatformHost(kind, host)
	if err != nil {
		return nil, httpapi.Validation("body.host", "Enter a valid hostname and optional port")
	}
	if !config.AccountConnectable(kind, host) {
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest, "unsupported provider host", nil)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, httpapi.Validation("body.token", "Enter a token")
	}
	accounts, dataDir := h.List()
	for _, account := range accounts {
		if account.Kind == kind && strings.EqualFold(account.Host, host) && account.Ready {
			return nil, httpapi.Conflict(httpapi.CodeConflict, "provider host is already connected", nil)
		}
	}
	login, err := h.Validate(ctx, kind, host, token)
	if err != nil {
		if problem, ok := errors.AsType[huma.StatusError](err); ok {
			return nil, problem
		}
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest, "provider rejected the account or could not be reached", nil)
	}
	dir := filepath.Join(dataDir, "provider-tokens")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, httpapi.Internal("create token directory")
	}
	path := filepath.Join(dir, kind+"-"+strings.ReplaceAll(host, ":", "_")+".token")
	if err := atomicfile.WriteFile(path, []byte(token), atomicfile.WithPrivate()); err != nil {
		return nil, httpapi.Internal("save provider token")
	}
	if err := h.Connect(ctx, kind, host, path); err != nil {
		if problem, ok := errors.AsType[huma.StatusError](err); ok {
			return nil, problem
		}
		return nil, httpapi.Internal("could not save provider settings")
	}
	accounts, _ = h.List()
	out := &connectOutput{}
	out.Body.Kind, out.Body.Host, out.Body.Login = kind, host, login
	for _, account := range accounts {
		if account.Kind == kind && strings.EqualFold(account.Host, host) {
			out.Body.Ready = account.Ready
			out.Body.Reason = account.Reason
			out.Body.RestartRequired = account.RestartRequired
			break
		}
	}
	return out, nil
}
