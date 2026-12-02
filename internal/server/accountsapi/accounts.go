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
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/kit/atomicfile"
	"golang.org/x/oauth2"
)

type Account struct {
	Kind       string `json:"kind"`
	Host       string `json:"host"`
	Ready      bool   `json:"ready"`
	Credential bool   `json:"credential"`
	Reason     string `json:"reason,omitempty"`
}

type Handler struct {
	List     func(string, string) ([]Account, string)
	Validate func(context.Context, string, string, string) (string, error)
	Connect  func(context.Context, string, string, string) (bool, error)
	Lock     sync.Locker
	Device   *oauth2.Config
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
		RestartRequired bool   `json:"restartRequired"`
	}
}

func (h *Handler) Register(api huma.API) {
	huma.Get(api, "/accounts", h.list, httpapi.DocumentOperation("list-accounts", "List provider accounts", "Accounts"))
	huma.Post(api, "/accounts", h.connect, httpapi.DocumentOperation("connect-account", "Connect a provider account", "Accounts"))
	huma.Post(api, "/accounts/github/device", h.startDevice, httpapi.DocumentOperation("start-github-device", "Start GitHub sign in", "Accounts"))
	huma.Post(api, "/accounts/github/device/token", h.exchangeDevice, httpapi.DocumentOperation("exchange-github-device", "Exchange GitHub device code", "Accounts"))
}

func (h *Handler) list(context.Context, *struct{}) (*listOutput, error) {
	accounts, _ := h.List("", "")
	out := &listOutput{}
	out.Body.Accounts = accounts
	out.Body.GitHubSignIn = h.deviceConfig().ClientID != ""
	return out, nil
}

func (h *Handler) connect(ctx context.Context, input *connectInput) (*connectOutput, error) {
	kind := strings.ToLower(strings.TrimSpace(input.Body.Kind))
	host := strings.TrimSpace(input.Body.Host)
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
	token := strings.TrimSpace(input.Body.Token)
	if token == "" {
		return nil, httpapi.Validation("body.token", "Enter a token")
	}
	login, err := h.Validate(ctx, kind, host, token)
	if err != nil {
		if problem, ok := errors.AsType[huma.StatusError](err); ok {
			return nil, problem
		}
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest, "provider rejected the account or could not be reached", nil)
	}
	h.Lock.Lock()
	defer h.Lock.Unlock()
	accounts, dataDir := h.List(kind, host)
	for _, account := range accounts {
		if account.Kind == kind && strings.EqualFold(account.Host, host) && account.Credential {
			return nil, httpapi.Conflict(httpapi.CodeConflict, "provider host is already connected", nil)
		}
	}
	restartRequired, err := h.connectWithToken(ctx, kind, host, token, dataDir)
	if err != nil {
		return nil, err
	}
	accounts, _ = h.List(kind, host)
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

func (h *Handler) connectWithToken(ctx context.Context, kind, host, token, dataDir string) (bool, error) {
	dir := filepath.Join(dataDir, "provider-tokens")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, httpapi.Internal("create token directory")
	}
	path := filepath.Join(dir, kind+"-"+url.QueryEscape(host)+".token")
	previousToken, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return false, httpapi.Internal("read provider token")
	}
	if err := atomicfile.WriteFile(path, []byte(token), atomicfile.WithPrivate()); err != nil {
		return false, httpapi.Internal("save provider token")
	}
	restartRequired, err := h.Connect(ctx, kind, host, path)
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
		if problem, ok := errors.AsType[huma.StatusError](err); ok {
			return false, problem
		}
		return false, httpapi.Internal("could not save provider settings")
	}
	return restartRequired, nil
}
