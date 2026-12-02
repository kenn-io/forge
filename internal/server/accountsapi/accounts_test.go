package accountsapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/stacktest"
	"golang.org/x/oauth2"
)

func accountMux(h *Handler) *http.ServeMux {
	h.Lock = &sync.Mutex{}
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

type contentionLock struct {
	mu        sync.Mutex
	contended chan struct{}
}

func (l *contentionLock) Lock() {
	if !l.mu.TryLock() {
		close(l.contended)
		l.mu.Lock()
	}
}

func (l *contentionLock) Unlock() { l.mu.Unlock() }

func TestConnectAccountValidatesAndWritesTokenPerHost(t *testing.T) {
	const kind, host = "forgejo", "code.example.org"
	dir := t.TempDir()
	connected := false
	h := &Handler{
		List: func(string, string) ([]Account, string) {
			return []Account{{Kind: kind, Host: host, Ready: connected, Credential: connected}}, dir
		},
		Validate: func(_ context.Context, gotKind, gotHost, token string) (string, error) {
			require.Equal(t, kind, gotKind)
			require.Equal(t, host, gotHost)
			if token != "valid-token" && token != "new-token" {
				return "", errors.New("rejected")
			}
			return "user", nil
		},
		Connect: func(_ context.Context, _, _, path string) (bool, error) {
			require.Equal(t, filepath.Join(dir, "provider-tokens", kind+"-"+host+".token"), path)
			return false, nil
		},
	}
	mux := accountMux(h)
	body := func(token string) string {
		return fmt.Sprintf(`{"kind":%q,"host":%q,"token":%q}`, kind, host, token)
	}
	res := accountRequest(t, mux, http.MethodPost, "/accounts", body("bad"))
	require.Equal(t, http.StatusBadRequest, res.Code)
	_, err := os.Stat(filepath.Join(dir, "provider-tokens"))
	require.True(t, os.IsNotExist(err))
	res = accountRequest(t, mux, http.MethodPost, "/accounts", body("valid-token"))
	require.Equal(t, http.StatusOK, res.Code)
	require.NotContains(t, res.Body.String(), "valid-token")
	path := filepath.Join(dir, "provider-tokens", kind+"-"+host+".token")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "valid-token", string(data))
	connected = true
	res = accountRequest(t, mux, http.MethodPost, "/accounts", body("new-token"))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "new-token", string(data))
	files, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, files, 1)
	info, err := os.Stat(path)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	t.Run("separate hosts", func(t *testing.T) {
		dir := t.TempDir()
		paths := map[string]string{}
		h := &Handler{
			List:     func(string, string) ([]Account, string) { return nil, dir },
			Validate: func(context.Context, string, string, string) (string, error) { return "user", nil },
			Connect:  func(_ context.Context, _, host, path string) (bool, error) { paths[host] = path; return false, nil },
		}
		mux := accountMux(h)
		for _, host := range []string{"git.example.org:123", "git.example.org_123"} {
			res := accountRequest(t, mux, http.MethodPost, "/accounts", fmt.Sprintf(`{"kind":"forgejo","host":%q,"token":%q}`, host, host))
			require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		}
		require.NotEqual(t, paths["git.example.org:123"], paths["git.example.org_123"])
		for host, path := range paths {
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, host, string(data))
		}
	})
}

func TestConnectAccountRestartResultIsScopedToReadyHost(t *testing.T) {
	for _, tc := range []struct {
		name, kind, host   string
		ready, wantRestart bool
	}{
		{"ready forgejo", "forgejo", "ready.example.org", true, false},
		{"unready forgejo", "forgejo", "ready.example.org", false, true},
		{"app github", "github", "github.com", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			connected := false
			h := &Handler{
				List: func(string, string) ([]Account, string) {
					return []Account{{Kind: tc.kind, Host: tc.host, Ready: tc.ready && connected}}, dir
				},
				Validate: func(context.Context, string, string, string) (string, error) { return "user", nil },
				Connect:  func(context.Context, string, string, string) (bool, error) { connected = true; return true, nil },
			}
			res := accountRequest(t, accountMux(h), http.MethodPost, "/accounts", fmt.Sprintf(`{"kind":%q,"host":%q,"token":"token"}`, tc.kind, tc.host))
			require.Equal(t, http.StatusOK, res.Code, res.Body.String())
			require.Contains(t, res.Body.String(), fmt.Sprintf(`"ready":%t`, tc.ready))
			require.Contains(t, res.Body.String(), fmt.Sprintf(`"restartRequired":%t`, tc.wantRestart))
		})
	}
}

func TestConnectAccountRejectsUnsupportedHostsAndReportsField(t *testing.T) {
	h := &Handler{List: func(string, string) ([]Account, string) { return nil, t.TempDir() }}
	mux := accountMux(h)
	require.Equal(t, http.StatusBadRequest, accountRequest(t, mux, http.MethodPost, "/accounts", `{"kind":"bitbucket","host":"bitbucket.org","token":"x"}`).Code)
	res := accountRequest(t, mux, http.MethodPost, "/accounts", `{"kind":"forgejo","host":"https://code.example.org","token":"x"}`)
	require.Equal(t, http.StatusBadRequest, res.Code)
	require.Contains(t, res.Body.String(), "body.host")
	require.Contains(t, res.Body.String(), "scheme")
}

func TestConnectAccountFailureRestoresToken(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing bool
	}{{"new token", false}, {"existing token", true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "provider-tokens", "github-github.com.token")
			if tc.existing {
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte("old-token"), 0o600))
			}
			h := &Handler{
				List:     func(string, string) ([]Account, string) { return nil, dir },
				Validate: func(context.Context, string, string, string) (string, error) { return "user", nil },
				Connect: func(_ context.Context, _, _, gotPath string) (bool, error) {
					require.Equal(t, path, gotPath)
					data, err := os.ReadFile(gotPath)
					require.NoError(t, err)
					require.Equal(t, "new-token", string(data))
					return false, errors.New("settings failed")
				},
			}
			res := accountRequest(t, accountMux(h), http.MethodPost, "/accounts", `{"kind":"github","host":"github.com","token":"new-token"}`)
			require.Equal(t, http.StatusInternalServerError, res.Code)
			data, err := os.ReadFile(path)
			if tc.existing {
				require.NoError(t, err)
				require.Equal(t, "old-token", string(data))
			} else {
				require.ErrorIs(t, err, os.ErrNotExist)
			}
		})
	}
}

func TestConcurrentConnectSerializesTokenReplacement(t *testing.T) {
	dir := t.TempDir()
	firstStarted, releaseFirst := make(chan struct{}), make(chan struct{})
	defer close(releaseFirst)
	var connects atomic.Int32
	h := &Handler{
		List: func(string, string) ([]Account, string) { return nil, dir },
		Validate: func(_ context.Context, _, _, token string) (string, error) {
			return token, nil
		},
		Connect: func(_ context.Context, _, _, _ string) (bool, error) {
			if connects.Add(1) == 1 {
				close(firstStarted)
				<-releaseFirst
			}
			return false, nil
		},
	}
	mux := accountMux(h)
	lock := &contentionLock{contended: make(chan struct{})}
	h.Lock = lock
	first, second := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() {
		first <- accountRequest(t, mux, http.MethodPost, "/accounts", `{"kind":"github","host":"github.com","token":"first"}`)
	}()
	<-firstStarted
	go func() {
		second <- accountRequest(t, mux, http.MethodPost, "/accounts", `{"kind":"github","host":"github.com","token":"second"}`)
	}()
	select {
	case <-lock.contended:
	case res := <-second:
		require.FailNow(t, "second connection completed before the first", "status %d", res.Code)
	case <-time.After(10 * time.Second):
		stacktest.Dump(t)
		require.FailNow(t, "second connection did not reach the lock")
	}
	path := filepath.Join(dir, "provider-tokens", "github-github.com.token")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "first", string(data))
	releaseFirst <- struct{}{}
	require.Equal(t, http.StatusOK, (<-first).Code)
	require.Equal(t, http.StatusOK, (<-second).Code)
	require.EqualValues(t, 2, connects.Load())
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "second", string(data))
}

func TestConcurrentConnectRejectsDifferentGitHubIdentity(t *testing.T) {
	dir := t.TempDir()
	firstStarted, releaseFirst := make(chan struct{}), make(chan struct{})
	defer close(releaseFirst)
	var published atomic.Bool
	var connects atomic.Int32
	h := &Handler{
		List: func(string, string) ([]Account, string) { return nil, dir },
		Validate: func(_ context.Context, _, _, token string) (string, error) {
			if token == "second" && published.Load() {
				return "", huma.Error409Conflict("different identity")
			}
			return token, nil
		},
		Connect: func(_ context.Context, _, _, _ string) (bool, error) {
			if connects.Add(1) == 1 {
				close(firstStarted)
				<-releaseFirst
				published.Store(true)
			}
			return false, nil
		},
	}
	mux := accountMux(h)
	lock := &contentionLock{contended: make(chan struct{})}
	h.Lock = lock
	first, second := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() {
		first <- accountRequest(t, mux, http.MethodPost, "/accounts", `{"kind":"github","host":"github.com","token":"first"}`)
	}()
	<-firstStarted
	go func() {
		second <- accountRequest(t, mux, http.MethodPost, "/accounts", `{"kind":"github","host":"github.com","token":"second"}`)
	}()
	select {
	case <-lock.contended:
	case <-time.After(10 * time.Second):
		stacktest.Dump(t)
		require.FailNow(t, "second connection did not reach the lock")
	}
	releaseFirst <- struct{}{}
	require.Equal(t, http.StatusOK, (<-first).Code)
	require.Equal(t, http.StatusConflict, (<-second).Code)
	require.EqualValues(t, 1, connects.Load())
	data, err := os.ReadFile(filepath.Join(dir, "provider-tokens", "github-github.com.token"))
	require.NoError(t, err)
	require.Equal(t, "first", string(data))
}

func TestGitHubSignInUnavailableWithoutClientID(t *testing.T) {
	h := &Handler{List: func(string, string) ([]Account, string) { return nil, t.TempDir() }, Device: &oauth2.Config{}}
	mux := accountMux(h)
	require.Contains(t, accountRequest(t, mux, http.MethodGet, "/accounts", "").Body.String(), `"githubSignIn":false`)
	require.Equal(t, http.StatusServiceUnavailable, accountRequest(t, mux, http.MethodPost, "/accounts/github/device", "").Code)
}
