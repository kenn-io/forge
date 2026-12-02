package accountsapi

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	"go.kenn.io/forge/internal/server/httpapi"
	"golang.org/x/oauth2"
)

// githubClientID is the public ID of Forge's device-flow OAuth app.
const githubClientID = ""

type DeviceFlow struct{ Config *oauth2.Config }

type deviceStartOutput struct {
	Body struct {
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		DeviceCode      string `json:"device_code"`
		Interval        int64  `json:"interval"`
		ExpiresIn       int64  `json:"expires_in"`
	}
}
type deviceExchangeInput struct {
	Body struct {
		DeviceCode string `json:"device_code"`
	}
}
type deviceExchangeOutput struct {
	Body struct {
		State       string `json:"state"`
		Interval    int64  `json:"interval,omitempty"`
		AccessToken string `json:"access_token,omitempty"`
	}
}

func (h *Handler) deviceConfig() *oauth2.Config {
	if h.Device.Config != nil {
		return h.Device.Config
	}
	return &oauth2.Config{ClientID: githubClientID, Scopes: []string{"repo", "read:org"}, Endpoint: oauth2.Endpoint{
		DeviceAuthURL: "https://github.com/login/device/code", TokenURL: "https://github.com/login/oauth/access_token", AuthStyle: oauth2.AuthStyleInParams,
	}}
}

func (h *Handler) startDevice(ctx context.Context, _ *struct{}) (*deviceStartOutput, error) {
	cfg := h.deviceConfig()
	if cfg.ClientID == "" {
		return nil, httpapi.ServiceUnavailable("GitHub sign in is unavailable")
	}
	auth, err := cfg.DeviceAuth(ctx)
	if err != nil {
		return nil, httpapi.Upstream("Could not start GitHub sign in", "github", "github.com")
	}
	out := &deviceStartOutput{}
	out.Body.UserCode, out.Body.VerificationURI, out.Body.DeviceCode = auth.UserCode, auth.VerificationURI, auth.DeviceCode
	out.Body.Interval, out.Body.ExpiresIn = auth.Interval, int64(time.Until(auth.Expiry).Seconds())
	return out, nil
}

func (h *Handler) exchangeDevice(ctx context.Context, input *deviceExchangeInput) (*deviceExchangeOutput, error) {
	cfg := h.deviceConfig()
	if cfg.ClientID == "" {
		return nil, httpapi.ServiceUnavailable("GitHub sign in is unavailable")
	}
	if strings.TrimSpace(input.Body.DeviceCode) == "" {
		return nil, httpapi.Validation("body.device_code", "Enter a device code")
	}
	token, err := cfg.Exchange(ctx, "", oauth2.SetAuthURLParam("grant_type", "urn:ietf:params:oauth:grant-type:device_code"), oauth2.SetAuthURLParam("device_code", input.Body.DeviceCode))
	out := &deviceExchangeOutput{}
	if err == nil {
		out.Body.State, out.Body.AccessToken = "connected", token.AccessToken
		return out, nil
	}
	retrieve, ok := errors.AsType[*oauth2.RetrieveError](err)
	if !ok {
		return nil, httpapi.Upstream("Could not check GitHub sign in", "github", "github.com")
	}
	switch retrieve.ErrorCode {
	case "authorization_pending":
		out.Body.State = "pending"
	case "slow_down":
		var payload struct {
			Interval int64 `json:"interval"`
		}
		if err := json.Unmarshal(retrieve.Body, &payload); err != nil {
			return nil, httpapi.Upstream("Could not check GitHub sign in", "github", "github.com")
		}
		out.Body.State, out.Body.Interval = "slowDown", payload.Interval
	case "access_denied":
		out.Body.State = "denied"
	case "expired_token", "token_expired":
		out.Body.State = "expired"
	default:
		return nil, httpapi.Upstream("Could not check GitHub sign in", "github", "github.com")
	}
	return out, nil
}
