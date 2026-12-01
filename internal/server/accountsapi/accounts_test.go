package accountsapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/require"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/httpapi"
	"golang.org/x/oauth2"
)

func TestConnectAccountStoresOnlyValidatedToken(t *testing.T) {
	dir := t.TempDir()
	var savedPath string
	ready := false
	h := &Handler{
		List: func() ([]Account, string) {
			return []Account{{Kind: "forgejo", Host: "code.example.org", Ready: ready}}, dir
		},
		Validate: func(_ context.Context, kind, host, token string) (string, error) {
			if token != "valid-token" {
				return "", errors.New("rejected")
			}
			require.Equal(t, "forgejo", kind)
			require.Equal(t, "code.example.org", host)
			return "user-a", nil
		},
		Connect: func(_ context.Context, _, _, path string) error { savedPath = path; ready = true; return nil },
	}
	_, err := h.save(t.Context(), "forgejo", "code.example.org", "invalid-token")
	require.Error(t, err)
	_, err = os.Stat(filepath.Join(dir, "provider-tokens"))
	require.True(t, os.IsNotExist(err))

	out, err := h.save(t.Context(), "forgejo", "code.example.org", "valid-token")
	require.NoError(t, err)
	require.Equal(t, "user-a", out.Body.Login)
	data, err := os.ReadFile(savedPath)
	require.NoError(t, err)
	require.Equal(t, "valid-token", string(data))
	info, err := os.Stat(savedPath)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	_, err = h.save(t.Context(), "forgejo", "code.example.org", "other-token")
	require.Error(t, err)
	data, err = os.ReadFile(savedPath)
	require.NoError(t, err)
	require.Equal(t, "valid-token", string(data))
}

func TestFailedConnectionPreservesPreviousToken(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "provider-tokens"), 0o700))
	oldPath := filepath.Join(dir, "provider-tokens", "forgejo-code.example.org-old.token")
	require.NoError(t, os.WriteFile(oldPath, []byte("old-token"), 0o600))
	h := &Handler{
		List: func() ([]Account, string) {
			return []Account{{Kind: "forgejo", Host: "code.example.org", Ready: false}}, dir
		},
		Validate: func(context.Context, string, string, string) (string, error) { return "user", nil },
		Connect:  func(context.Context, string, string, string) error { return errors.New("publication failed") },
	}
	_, err := h.save(t.Context(), "forgejo", "code.example.org", "new-token")
	require.Error(t, err)
	old, err := os.ReadFile(oldPath)
	require.NoError(t, err)
	require.Equal(t, "old-token", string(old))
	files, err := os.ReadDir(filepath.Join(dir, "provider-tokens"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, filepath.Base(oldPath), files[0].Name())
}

func TestConnectAccountReplacesReadyCredential(t *testing.T) {
	dir := t.TempDir()
	var saved string
	h := &Handler{
		List: func() ([]Account, string) {
			return []Account{{Kind: "forgejo", Host: "code.example.org", Ready: true}}, dir
		},
		Validate: func(context.Context, string, string, string) (string, error) { return "user", nil },
		Connect:  func(_ context.Context, _, _, path string) error { saved = path; return nil },
	}
	_, err := h.save(t.Context(), "forgejo", "code.example.org", "new-token")
	require.NoError(t, err)
	token, err := os.ReadFile(saved)
	require.NoError(t, err)
	require.Equal(t, "new-token", string(token))
}

func TestConnectAccountRejectsHostScheme(t *testing.T) {
	h := &Handler{}
	_, err := h.save(t.Context(), "forgejo", "https://code.example.org", "token")
	require.Error(t, err)
	var problem *httpapi.ProblemError
	require.ErrorAs(t, err, &problem)
	require.Equal(t, "body.host", problem.Details["field"])
	require.Contains(t, problem.Detail, "scheme")
}

func TestGitHubDeviceFlow(t *testing.T) {
	for _, tc := range []struct {
		name, response, want string
	}{
		{"accepted", `{"access_token":"device-token","token_type":"bearer"}`, "connected"},
		{"different account", `{"access_token":"device-token","token_type":"bearer"}`, "failed"},
		{"denied", `{"error":"access_denied"}`, "denied"},
		{"expired", `{"error":"expired_token"}`, "expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/device" {
					_, _ = io.WriteString(w, `{"device_code":"device-secret","user_code":"ABCD-1234","verification_uri":"https://example.org/device","expires_in":30,"interval":1}`)
					return
				}
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()
			var wg sync.WaitGroup
			ctx, cancel := context.WithCancel(t.Context())
			defer func() { cancel(); wg.Wait() }()
			dir := t.TempDir()
			oldPath := filepath.Join(dir, "provider-tokens", "existing.token")
			if tc.name == "different account" {
				require.NoError(t, os.MkdirAll(filepath.Dir(oldPath), 0o700))
				require.NoError(t, os.WriteFile(oldPath, []byte("existing-token"), 0o600))
			}
			h := &Handler{
				List: func() ([]Account, string) { return nil, dir },
				Validate: func(_ context.Context, _, _, token string) (string, error) {
					if tc.name == "different account" {
						return "", ghclient.ErrIdentityChanged
					}
					if token != "device-token" {
						return "", errors.New("unexpected token")
					}
					return "user-a", nil
				},
				Connect:       func(context.Context, string, string, string) error { return nil },
				RunBackground: func(fn func(context.Context)) bool { wg.Add(1); go func() { defer wg.Done(); fn(ctx) }(); return true },
				Device:        DeviceFlow{Config: &oauth2.Config{ClientID: "test-client", Endpoint: oauth2.Endpoint{DeviceAuthURL: server.URL + "/device", TokenURL: server.URL + "/token", AuthStyle: oauth2.AuthStyleInParams}}},
			}
			out, err := h.startDevice(t.Context(), nil)
			require.NoError(t, err)
			require.Equal(t, "ABCD-1234", out.Body.UserCode)
			pending, err := h.getDevice(t.Context(), nil)
			require.NoError(t, err)
			require.Equal(t, "pending", pending.Body.State)
			require.Eventually(t, func() bool { status, _ := h.getDevice(t.Context(), nil); return status.Body.State == tc.want }, 5*time.Second, 20*time.Millisecond)
			if tc.name == "different account" {
				status, _ := h.getDevice(t.Context(), nil)
				require.Equal(t, identityMismatchMessage, status.Body.Reason)
				token, err := os.ReadFile(oldPath)
				require.NoError(t, err)
				require.Equal(t, "existing-token", string(token))
				entries, err := os.ReadDir(filepath.Dir(oldPath))
				require.NoError(t, err)
				require.Len(t, entries, 1)
			}
		})
	}
}

func TestAccountHTTPResponsesOmitToken(t *testing.T) {
	dir := t.TempDir()
	h := &Handler{
		List:     func() ([]Account, string) { return []Account{{Kind: "forgejo", Host: "code.example.org"}}, dir },
		Validate: func(context.Context, string, string, string) (string, error) { return "user-a", nil },
		Connect:  func(context.Context, string, string, string) error { return nil },
	}
	mux := http.NewServeMux()
	h.Register(humago.New(mux, huma.DefaultConfig("test", "1")))
	for _, tc := range []struct{ method, body string }{
		{http.MethodGet, ""},
		{http.MethodPost, `{"kind":"forgejo","host":"code.example.org","token":"example-secret"}`},
	} {
		req := httptest.NewRequest(tc.method, "/accounts", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		require.Equal(t, http.StatusOK, res.Code)
		require.NotContains(t, res.Body.String(), "example-secret")
	}
}

func TestCancelGitHubDevicePreventsCredentialSave(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/device" {
			_, _ = io.WriteString(w, `{"device_code":"device-secret","user_code":"ABCD-1234","verification_uri":"https://example.org/device","expires_in":30,"interval":1}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"device-token","token_type":"bearer"}`)
	}))
	defer provider.Close()
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	dir := t.TempDir()
	connected := false
	h := &Handler{
		List: func() ([]Account, string) { return nil, dir },
		Validate: func(context.Context, string, string, string) (string, error) {
			close(entered)
			<-release
			return "user", nil
		},
		Connect:       func(context.Context, string, string, string) error { connected = true; return nil },
		RunBackground: func(fn func(context.Context)) bool { wg.Add(1); go func() { defer wg.Done(); fn(ctx) }(); return true },
		Device:        DeviceFlow{Config: &oauth2.Config{ClientID: "test-client", Endpoint: oauth2.Endpoint{DeviceAuthURL: provider.URL + "/device", TokenURL: provider.URL + "/token", AuthStyle: oauth2.AuthStyleInParams}}},
	}
	_, err := h.startDevice(t.Context(), nil)
	require.NoError(t, err)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("device validation did not start")
	}
	mux := http.NewServeMux()
	h.Register(humago.New(mux, huma.DefaultConfig("test", "1")))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, "/accounts/github/device", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `"cancelled"`)
	releaseOnce.Do(func() { close(release) })
	wg.Wait()
	require.False(t, connected)
	files, err := os.ReadDir(filepath.Join(dir, "provider-tokens"))
	require.NoError(t, err)
	require.Empty(t, files)
	status, err := h.getDevice(t.Context(), nil)
	require.NoError(t, err)
	require.Equal(t, "cancelled", status.Body.State)
}
