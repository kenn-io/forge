package accountsapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestDeviceExchange(t *testing.T) {
	t.Run("connects without returning token", func(t *testing.T) {
		var polls atomic.Int32
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil || r.Form.Get("device_code") != "device-code" {
				http.Error(w, "invalid device code", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if polls.Add(1) == 1 {
				_, _ = fmt.Fprint(w, `{"error":"authorization_pending"}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"access_token":"private-token","token_type":"bearer"}`)
		}))
		defer provider.Close()
		dir := t.TempDir()
		h := &Handler{
			Device: &oauth2.Config{ClientID: "test-client", Endpoint: oauth2.Endpoint{TokenURL: provider.URL, AuthStyle: oauth2.AuthStyleInParams}},
			List: func(string, string) ([]Account, string) {
				return []Account{{Kind: "github", Host: "github.com", Ready: true}}, dir
			},
			Validate: func(_ context.Context, kind, host, token string) (string, error) {
				require.Equal(t, "github", kind)
				require.Equal(t, "github.com", host)
				require.Equal(t, "private-token", token)
				return "user", nil
			},
			Connect: func(_ context.Context, _, _, path string) (bool, error) {
				require.Equal(t, filepath.Join(dir, "provider-tokens", "github-github.com.token"), path)
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, "private-token", string(data))
				return true, nil
			},
		}
		res := accountRequest(t, accountMux(h), http.MethodPost, "/accounts/github/device/token", `{"device_code":"device-code","interval":1,"expires_in":10}`)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		require.Contains(t, res.Body.String(), `"state":"connected"`)
		require.Contains(t, res.Body.String(), `"login":"user"`)
		require.Contains(t, res.Body.String(), `"restartRequired":true`)
		require.NotContains(t, res.Body.String(), "private-token")
		require.EqualValues(t, 2, polls.Load())
	})
	t.Run("denied", func(t *testing.T) {
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"error":"access_denied"}`)
		}))
		defer provider.Close()
		h := &Handler{Device: &oauth2.Config{ClientID: "test-client", Endpoint: oauth2.Endpoint{TokenURL: provider.URL, AuthStyle: oauth2.AuthStyleInParams}}}
		res := accountRequest(t, accountMux(h), http.MethodPost, "/accounts/github/device/token", `{"device_code":"device-code","interval":1,"expires_in":10}`)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		require.Contains(t, res.Body.String(), `"state":"denied"`)
	})
}
