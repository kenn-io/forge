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
	Kind   string `json:"kind"`
	Host   string `json:"host"`
	Ready  bool   `json:"ready"`
	Reason string `json:"reason,omitempty"`
}

type Handler struct {
	List          func() ([]Account, string)
	Validate      func(context.Context, string, string, string) (string, error)
	Connect       func(context.Context, string, string, string) error
	RunBackground func(func(context.Context)) bool
	Device        DeviceFlow
}

type listOutput struct {
	Body struct {
		Accounts []Account `json:"accounts"`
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
		Kind  string `json:"kind"`
		Host  string `json:"host"`
		Login string `json:"login"`
	}
}

func (h *Handler) Register(api huma.API) {
	huma.Get(api, "/accounts", h.list, httpapi.DocumentOperation("list-accounts", "List provider accounts", "Accounts"))
	huma.Post(api, "/accounts", h.connect, httpapi.DocumentOperation("connect-account", "Connect a provider account", "Accounts"))
	huma.Post(api, "/accounts/github/device", h.startDevice, httpapi.DocumentOperation("start-github-device", "Start GitHub sign in", "Accounts"))
	huma.Get(api, "/accounts/github/device", h.getDevice, httpapi.DocumentOperation("get-github-device", "Get GitHub sign in status", "Accounts"))
}

func (h *Handler) list(context.Context, *struct{}) (*listOutput, error) {
	accounts, _ := h.List()
	out := &listOutput{}
	out.Body.Accounts = accounts
	return out, nil
}

func (h *Handler) connect(ctx context.Context, input *connectInput) (*connectOutput, error) {
	kind := strings.ToLower(strings.TrimSpace(input.Body.Kind))
	if kind != "gitlab" && kind != "forgejo" && kind != "gitea" {
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest, "unsupported provider", nil)
	}
	return h.save(ctx, kind, input.Body.Host, input.Body.Token)
}

func (h *Handler) save(ctx context.Context, kind, host, token string) (*connectOutput, error) {
	host, err := config.NormalizePlatformHost(kind, host)
	token = strings.TrimSpace(token)
	if err != nil || host == "" || token == "" {
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest, "host and token are required", nil)
	}
	accounts, dataDir := h.List()
	for _, account := range accounts {
		if account.Kind == kind && account.Host == host && account.Ready {
			return nil, httpapi.Conflict(httpapi.CodeConflict, "already connected", nil)
		}
	}
	login, err := h.Validate(ctx, kind, host, token)
	if err != nil {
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
		var problem huma.StatusError
		if errors.As(err, &problem) {
			return nil, problem
		}
		return nil, httpapi.Internal("could not start provider")
	}
	out := &connectOutput{}
	out.Body.Kind, out.Body.Host, out.Body.Login = kind, host, login
	return out, nil
}
