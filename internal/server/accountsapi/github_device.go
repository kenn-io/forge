package accountsapi

import (
	"context"
	"errors"
	"math"
	"time"

	"go.kenn.io/forge/internal/server/httpapi"
	"golang.org/x/oauth2"
)

// githubClientID is the public ID of Forge's device-flow OAuth app.
const githubClientID = ""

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
		Interval   int64  `json:"interval"`
		ExpiresIn  int64  `json:"expires_in"`
	}
}
type deviceExchangeOutput struct {
	Body struct {
		State           string `json:"state"`
		Kind            string `json:"kind"`
		Host            string `json:"host"`
		Login           string `json:"login"`
		Ready           bool   `json:"ready"`
		Reason          string `json:"reason,omitempty"`
		RestartRequired bool   `json:"restartRequired"`
	}
}

func (h *Handler) deviceConfig() *oauth2.Config {
	if h.Device != nil {
		return h.Device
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
	out := &deviceExchangeOutput{}
	if input.Body.ExpiresIn <= 0 {
		out.Body.State = "expired"
		return out, nil
	}
	if input.Body.ExpiresIn > math.MaxInt64/int64(time.Second) {
		return nil, httpapi.Validation("body.expires_in", "Enter a valid expiry")
	}
	token, err := cfg.DeviceAccessToken(ctx, &oauth2.DeviceAuthResponse{
		DeviceCode: input.Body.DeviceCode,
		Interval:   input.Body.Interval,
		Expiry:     time.Now().Add(time.Duration(input.Body.ExpiresIn) * time.Second),
	})
	if err == nil {
		input := &connectInput{}
		input.Body.Kind, input.Body.Host, input.Body.Token = "github", "github.com", token.AccessToken
		account, err := h.connect(ctx, input)
		if err != nil {
			return nil, err
		}
		out.Body.State = "connected"
		out.Body.Kind, out.Body.Host, out.Body.Login = account.Body.Kind, account.Body.Host, account.Body.Login
		out.Body.Ready, out.Body.Reason, out.Body.RestartRequired = account.Body.Ready, account.Body.Reason, account.Body.RestartRequired
		return out, nil
	}
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		out.Body.State = "expired"
		return out, nil
	}
	retrieve, ok := errors.AsType[*oauth2.RetrieveError](err)
	if !ok {
		return nil, httpapi.Upstream("Could not check GitHub sign in", "github", "github.com")
	}
	switch retrieve.ErrorCode {
	case "access_denied":
		out.Body.State = "denied"
	case "expired_token", "token_expired":
		out.Body.State = "expired"
	default:
		return nil, httpapi.Upstream("Could not check GitHub sign in", "github", "github.com")
	}
	return out, nil
}
