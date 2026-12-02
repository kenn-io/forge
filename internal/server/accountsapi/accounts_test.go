package accountsapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func accountMux(h *Handler) *http.ServeMux {
	mux := http.NewServeMux()
	h.Register(humago.New(mux, huma.DefaultConfig("test", "1")))
	return mux
}

func accountRequest(t *testing.T, mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	return res
}

func TestRetrySavedAccount(t *testing.T) {
	ready := false
	h := &Handler{
		List: func() ([]Account, string) {
			return []Account{{Kind: "forgejo", Host: "code.example.org", Ready: ready}}, ""
		},
		Retry: func(context.Context) error { ready = true; return nil },
	}
	res := accountRequest(t, accountMux(h), http.MethodPost, "/accounts/retry", "")
	require.Equal(t, http.StatusOK, res.Code)
	require.Contains(t, res.Body.String(), `"ready":true`)
}

func TestConnectReportsRestartRequired(t *testing.T) {
	dir := t.TempDir()
	h := &Handler{
		List: func() ([]Account, string) {
			return []Account{{Kind: "github", Host: "github.com", RestartRequired: true}}, dir
		},
		Validate: func(context.Context, string, string, string) (string, error) { return "user", nil },
		Connect:  func(context.Context, string, string, string) error { return nil },
	}
	res := accountRequest(t, accountMux(h), http.MethodPost, "/accounts", `{"kind":"github","host":"github.com","token":"example-token"}`)
	require.Equal(t, http.StatusOK, res.Code)
	require.Contains(t, res.Body.String(), `"restartRequired":true`)
}

func TestConnectAccountTokenAndLiveHost(t *testing.T) {
	dir := t.TempDir()
	ready := false
	h := &Handler{
		List: func() ([]Account, string) {
			return []Account{{Kind: "forgejo", Host: "code.example.org", Ready: ready}}, dir
		},
		Validate: func(_ context.Context, _, _, token string) (string, error) {
			if token != "valid-token" {
				return "", errors.New("rejected")
			}
			return "user", nil
		},
		Connect: func(_ context.Context, _, _, path string) error {
			require.Equal(t, filepath.Join(dir, "provider-tokens", "forgejo-code.example.org.token"), path)
			return nil
		},
	}
	mux := accountMux(h)
	res := accountRequest(t, mux, http.MethodPost, "/accounts", `{"kind":"forgejo","host":"code.example.org","token":"bad"}`)
	require.Equal(t, http.StatusBadRequest, res.Code)
	_, err := os.Stat(filepath.Join(dir, "provider-tokens"))
	require.True(t, os.IsNotExist(err))
	body := `{"kind":"forgejo","host":"code.example.org","token":"valid-token"}`
	for range 2 {
		res = accountRequest(t, mux, http.MethodPost, "/accounts", body)
		require.Equal(t, http.StatusOK, res.Code)
		require.NotContains(t, res.Body.String(), "valid-token")
	}
	path := filepath.Join(dir, "provider-tokens", "forgejo-code.example.org.token")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "valid-token", string(data))
	files, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, files, 1)
	info, err := os.Stat(path)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	ready = true
	res = accountRequest(t, mux, http.MethodPost, "/accounts", body)
	require.Equal(t, http.StatusConflict, res.Code)
	t.Run("github", func(t *testing.T) {
		dir := t.TempDir()
		h := &Handler{
			List: func() ([]Account, string) { return nil, dir },
			Validate: func(_ context.Context, kind, host, token string) (string, error) {
				require.Equal(t, "github", kind)
				require.Equal(t, "github.com", host)
				require.Equal(t, "example-token", token)
				return "user", nil
			},
			Connect: func(context.Context, string, string, string) error { return nil },
		}
		res := accountRequest(t, accountMux(h), http.MethodPost, "/accounts", `{"kind":"github","host":"github.com","token":"example-token"}`)
		require.Equal(t, http.StatusOK, res.Code)
		data, err := os.ReadFile(filepath.Join(dir, "provider-tokens", "github-github.com.token"))
		require.NoError(t, err)
		require.Equal(t, "example-token", string(data))
	})
}

func TestConnectAccountRejectsUnsupportedHostsAndReportsField(t *testing.T) {
	h := &Handler{List: func() ([]Account, string) { return nil, t.TempDir() }}
	mux := accountMux(h)
	require.Equal(t, http.StatusBadRequest, accountRequest(t, mux, http.MethodPost, "/accounts", `{"kind":"bitbucket","host":"bitbucket.org","token":"x"}`).Code)
	res := accountRequest(t, mux, http.MethodPost, "/accounts", `{"kind":"forgejo","host":"https://code.example.org","token":"x"}`)
	require.Equal(t, http.StatusBadRequest, res.Code)
	require.Contains(t, res.Body.String(), "body.host")
	require.Contains(t, res.Body.String(), "scheme")
}

func TestGitHubDeviceExchangeIsStateless(t *testing.T) {
	response := `{"error":"authorization_pending"}`
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/device" {
			_, _ = io.WriteString(w, `{"device_code":"device-secret","user_code":"ABCD-1234","verification_uri":"https://example.org/device","expires_in":900,"interval":5}`)
			return
		}
		assert.NoError(t, r.ParseForm())
		assert.Equal(t, "device-secret", r.Form.Get("device_code"))
		assert.Equal(t, "urn:ietf:params:oauth:grant-type:device_code", r.Form.Get("grant_type"))
		_, _ = io.WriteString(w, response)
	}))
	defer provider.Close()
	h := &Handler{List: func() ([]Account, string) { return nil, t.TempDir() }, Device: DeviceFlow{Config: &oauth2.Config{ClientID: "test-client", Endpoint: oauth2.Endpoint{DeviceAuthURL: provider.URL + "/device", TokenURL: provider.URL + "/token", AuthStyle: oauth2.AuthStyleInParams}}}}
	mux := accountMux(h)
	start := accountRequest(t, mux, http.MethodPost, "/accounts/github/device", "")
	require.Equal(t, http.StatusOK, start.Code)
	require.Contains(t, start.Body.String(), "device-secret")
	for _, tc := range []struct {
		response, state string
		interval        int
	}{
		{`{"error":"authorization_pending"}`, "pending", 0}, {`{"error":"slow_down","interval":10}`, "slowDown", 10}, {`{"error":"access_denied"}`, "denied", 0}, {`{"error":"expired_token"}`, "expired", 0}, {`{"access_token":"example-token","token_type":"bearer"}`, "connected", 0},
	} {
		response = tc.response
		res := accountRequest(t, mux, http.MethodPost, "/accounts/github/device/token", `{"device_code":"device-secret"}`)
		require.Equal(t, http.StatusOK, res.Code)
		var got struct {
			State       string `json:"state"`
			Interval    int    `json:"interval"`
			AccessToken string `json:"access_token"`
		}
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &got))
		require.Equal(t, tc.state, got.State)
		require.Equal(t, tc.interval, got.Interval)
		if tc.state == "connected" {
			require.Equal(t, "example-token", got.AccessToken)
		}
	}
}

func TestGitHubSignInUnavailableWithoutClientID(t *testing.T) {
	h := &Handler{List: func() ([]Account, string) { return nil, t.TempDir() }}
	mux := accountMux(h)
	require.Contains(t, accountRequest(t, mux, http.MethodGet, "/accounts", "").Body.String(), `"githubSignIn":false`)
	require.Equal(t, http.StatusServiceUnavailable, accountRequest(t, mux, http.MethodPost, "/accounts/github/device", "").Code)
}
