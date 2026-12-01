package accountsapi

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.kenn.io/forge/internal/server/httpapi"
	"golang.org/x/oauth2"
)

// githubClientID must be set to the public ID of Forge's device-flow OAuth app.
const githubClientID = ""

type DeviceFlow struct {
	mu         sync.Mutex
	cancel     context.CancelFunc
	state      deviceStatus
	generation uint64
	Config     *oauth2.Config
}

type deviceStatus struct {
	State  string `json:"state"`
	Login  string `json:"login,omitempty"`
	Reason string `json:"reason,omitempty"`
}
type deviceStartOutput struct {
	Body struct {
		UserCode        string    `json:"user_code"`
		VerificationURI string    `json:"verification_uri"`
		Expiry          time.Time `json:"expiry"`
	}
}
type deviceStatusOutput struct{ Body deviceStatus }

func (h *Handler) startDevice(ctx context.Context, _ *struct{}) (*deviceStartOutput, error) {
	flow := &h.Device
	flow.mu.Lock()
	defer flow.mu.Unlock()
	flow.generation++
	generation := flow.generation
	if flow.cancel != nil {
		flow.cancel()
		flow.cancel = nil
	}
	cfg := flow.Config
	if cfg == nil {
		cfg = &oauth2.Config{ClientID: githubClientID, Scopes: []string{"repo", "read:org"}, Endpoint: oauth2.Endpoint{
			DeviceAuthURL: "https://github.com/login/device/code", TokenURL: "https://github.com/login/oauth/access_token", AuthStyle: oauth2.AuthStyleInParams,
		}}
	}
	if cfg.ClientID == "" {
		return nil, httpapi.ServiceUnavailable("GitHub sign in is unavailable")
	}
	auth, err := cfg.DeviceAuth(ctx)
	if err != nil {
		return nil, httpapi.Upstream("Could not start GitHub sign in", "github", "github.com")
	}
	flow.state = deviceStatus{State: "pending"}
	pollCtx, cancel := context.WithDeadline(context.Background(), auth.Expiry)
	flow.cancel = cancel
	out := &deviceStartOutput{}
	out.Body.UserCode, out.Body.VerificationURI, out.Body.Expiry = auth.UserCode, auth.VerificationURI, auth.Expiry
	started := h.RunBackground(func(parent context.Context) {
		stop := context.AfterFunc(parent, cancel)
		defer stop()
		defer cancel()
		token, err := cfg.DeviceAccessToken(pollCtx, auth)
		status := deviceStatus{State: "failed", Reason: "GitHub sign in failed"}
		if err == nil {
			_, saveErr := h.saveWithDevice(pollCtx, "github", "github.com", token.AccessToken, flow)
			if saveErr == nil {
				return
			} else {
				var problem *httpapi.ProblemError
				if errors.As(saveErr, &problem) && problem.Detail == identityMismatchMessage {
					status.Reason = identityMismatchMessage
				}
			}
		} else if errors.Is(err, context.DeadlineExceeded) {
			status = deviceStatus{State: "expired"}
		} else {
			var re *oauth2.RetrieveError
			if errors.As(err, &re) {
				switch re.ErrorCode {
				case "access_denied":
					status = deviceStatus{State: "denied"}
				case "expired_token":
					status = deviceStatus{State: "expired"}
				}
			}
		}
		flow.mu.Lock()
		defer flow.mu.Unlock()
		if flow.generation == generation && pollCtx.Err() != context.Canceled {
			flow.state = status
			flow.cancel = nil
		}
	})
	if !started {
		cancel()
		flow.cancel = nil
		return nil, httpapi.ServiceUnavailable("GitHub sign in is unavailable")
	}
	return out, nil
}

func (h *Handler) getDevice(context.Context, *struct{}) (*deviceStatusOutput, error) {
	h.Device.mu.Lock()
	defer h.Device.mu.Unlock()
	return &deviceStatusOutput{Body: h.Device.state}, nil
}

func (h *Handler) cancelDevice(context.Context, *struct{}) (*deviceStatusOutput, error) {
	h.Device.mu.Lock()
	defer h.Device.mu.Unlock()
	if h.Device.cancel != nil {
		h.Device.generation++
		h.Device.cancel()
		h.Device.cancel = nil
		h.Device.state = deviceStatus{State: "cancelled"}
	}
	return &deviceStatusOutput{Body: h.Device.state}, nil
}
