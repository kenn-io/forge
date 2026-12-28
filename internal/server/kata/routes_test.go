package kata

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	katacatalog "go.kenn.io/forge/internal/kata"
	"go.kenn.io/forge/internal/server/httpapi"
)

type kataDaemonWire struct {
	ID               string `json:"id"`
	URL              string `json:"url"`
	Default          bool   `json:"default"`
	Auth             string `json:"auth"`
	Health           string `json:"health"`
	APISchemaVersion string `json:"api_schema_version,omitempty"`
	Hint             string `json:"hint,omitempty"`
}

type kataDaemonRosterWire struct {
	Daemons []kataDaemonWire `json:"daemons"`
	Source  string           `json:"source,omitempty"`
}

func TestKataDaemonsEndpointIgnoresForgeConfigAndLegacyEnvCatalogSources(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	var probes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		writeKataHealthOK(w)
	}))
	defer upstream.Close()

	t.Setenv("KATA_HOME", t.TempDir())
	t.Setenv("KATA_AUTH_TOKEN", "")
	t.Setenv("KATA_DB", "")
	t.Setenv("KATA_URL", upstream.URL)
	t.Setenv("KATA_TOKEN", "legacy-secret")
	srv, _, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"

[[daemon]]
name = "kenn-forge-owned"
url = "`+upstream.URL+`"
`, &mockGH{})

	rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/daemons", nil)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())

	raw := rr.Body.String()
	var body kataDaemonRosterWire
	require.NoError(json.NewDecoder(bytes.NewReader([]byte(raw))).Decode(&body))
	assert.Equal("kata runtime dir", body.Source)
	require.Len(body.Daemons, 1)
	assert.Equal("local", body.Daemons[0].ID)
	assert.True(body.Daemons[0].Default)
	assert.Equal("down", body.Daemons[0].Health)
	assert.Contains(body.Daemons[0].Hint, "kata daemon start")
	assert.Zero(probes.Load())
	assert.NotContains(raw, "kenn-forge-owned")
	assert.NotContains(raw, "legacy-secret")
}

func TestKataDaemonsEndpointReportsHealthAndRedactsSecrets(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	connected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal("/secret/path/api/v1/health", r.URL.Path)
		assert.Equal("Bearer prod-secret", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"api_schema_version":"0.13.0"}`))
	}))
	defer connected.Close()
	authRequired := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer authRequired.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_PROD_TOKEN", "prod-secret")
	writeKataServerCatalog(t, home, `
active_daemon = "prod"

[[daemon]]
name = "prod"
url = "`+connected.URL+`/secret/path?token=leak"
token_env = "KATA_PROD_TOKEN"

[[daemon]]
name = "work"
url = "`+authRequired.URL+`"
`)
	srv, _ := setupTestServer(t)

	rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/daemons", nil)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())

	var body kataDaemonRosterWire
	require.NoError(json.NewDecoder(rr.Body).Decode(&body))
	require.Len(body.Daemons, 2)

	assert.Equal("kata catalog", body.Source)
	assert.Equal("prod", body.Daemons[0].ID)
	assert.True(body.Daemons[0].Default)
	assert.Equal("token", body.Daemons[0].Auth)
	assert.Equal("connected", body.Daemons[0].Health)
	assert.Equal("0.13.0", body.Daemons[0].APISchemaVersion)
	assert.NotContains(body.Daemons[0].URL, "secret")
	assert.NotContains(rr.Body.String(), "prod-secret")
	assert.NotContains(rr.Body.String(), "token=leak")

	assert.Equal("work", body.Daemons[1].ID)
	assert.False(body.Daemons[1].Default)
	assert.Equal("none", body.Daemons[1].Auth)
	assert.Equal("auth_required", body.Daemons[1].Health)
}

func TestKataDaemonsEndpointRejectsUnsetTokenEnv(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KENN_FORGE_KATA_MISSING_TOKEN", "")
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "work"
url = "https://kata.example.com"
token_env = "KENN_FORGE_KATA_MISSING_TOKEN"
`)
	srv, _ := setupTestServer(t)

	rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/daemons", nil)

	require.Equal(http.StatusBadRequest, rr.Code, rr.Body.String())
	problem := decodeProblem(t, rr)
	assert.Equal(httpapi.CodeBadRequest, problem.Code)
	assert.Contains(problem.Detail, "token_env")
	assert.Contains(problem.Detail, "KENN_FORGE_KATA_MISSING_TOKEN")
}

func TestKataDaemonsEndpointRejectsInvalidCatalog(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "work"
url = "https://kata.example.com"

[[daemon]]
name = "work"
local = true
`)
	srv, _ := setupTestServer(t)

	rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/daemons", nil)

	require.Equal(http.StatusBadRequest, rr.Code, rr.Body.String())
	problem := decodeProblem(t, rr)
	assert.Equal(httpapi.CodeBadRequest, problem.Code)
	assert.Contains(problem.Detail, "duplicate")
	assert.Contains(problem.Detail, "work")
}

func TestKataDaemonsEndpointReportsDownLocalWithHint(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_AUTH_TOKEN", "")
	t.Setenv("KATA_DB", "")
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "local"
local = true
`)
	srv, _ := setupTestServer(t)

	rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/daemons", nil)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())

	var body kataDaemonRosterWire
	require.NoError(json.NewDecoder(rr.Body).Decode(&body))
	require.Len(body.Daemons, 1)
	assert.True(body.Daemons[0].Default)
	assert.Equal("down", body.Daemons[0].Health)
	assert.Contains(body.Daemons[0].Hint, "kata daemon start")
}

func TestKataDaemonsEndpointDoesNotReportAuthRequiredForLocalNoAuthDaemon(t *testing.T) {
	assert := assert.New(t)

	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer daemon.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_AUTH_TOKEN", "")
	t.Setenv("KATA_DB", "")
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "local"
local = true
`)
	writeKataProxyRuntimeRecord(t, daemon.URL)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)

	assert.Equal("none", got["local"].Auth)
	assert.Equal("down", got["local"].Health)
}

func TestKataDaemonsEndpointLocalDaemonDoesNotUseTokenAuth(t *testing.T) {
	assert := assert.New(t)

	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(r.Header.Get("Authorization"))
		writeKataHealthOK(w)
	}))
	defer daemon.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_AUTH_TOKEN", "")
	t.Setenv("KATA_DB", "")
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "local"
local = true
token = "local-secret"
`)
	writeKataProxyRuntimeRecord(t, daemon.URL)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)

	assert.Equal("none", got["local"].Auth)
	assert.Equal("connected", got["local"].Health)
}

func TestKataDaemonsEndpointLocalDaemonUsesKataAuthTokenEnv(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal("Bearer local-secret", r.Header.Get("Authorization"))
		writeKataHealthOK(w)
	}))
	defer daemon.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_AUTH_TOKEN", "local-secret")
	t.Setenv("KATA_DB", "")
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "local"
local = true
`)
	writeKataProxyRuntimeRecord(t, daemon.URL)
	srv, _ := setupTestServer(t)

	rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/daemons", nil)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	assert.NotContains(rr.Body.String(), "local-secret")

	var body kataDaemonRosterWire
	require.NoError(json.NewDecoder(rr.Body).Decode(&body))
	require.Len(body.Daemons, 1)
	assert.Equal("token", body.Daemons[0].Auth)
	assert.Equal("connected", body.Daemons[0].Health)
}

func TestKataDaemonsEndpointLocalDaemonIgnoresTokenEnv(t *testing.T) {
	assert := assert.New(t)

	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(r.Header.Get("Authorization"))
		writeKataHealthOK(w)
	}))
	defer daemon.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_AUTH_TOKEN", "")
	t.Setenv("KATA_DB", "")
	t.Setenv("KENN_FORGE_KATA_MISSING_TOKEN", "")
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "local"
local = true
token_env = "KENN_FORGE_KATA_MISSING_TOKEN"
`)
	writeKataProxyRuntimeRecord(t, daemon.URL)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)

	assert.Equal("none", got["local"].Auth)
	assert.Equal("connected", got["local"].Health)
}

func TestKataDaemonsEndpointRedactsMalformedTargetErrors(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "bad"
url = "http://user:s3cr3t@%zz?token=leak"
`)
	srv, _ := setupTestServer(t)

	rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/daemons", nil)

	require.Equal(http.StatusBadRequest, rr.Code, rr.Body.String())
	assert.NotContains(rr.Body.String(), "s3cr3t")
	assert.NotContains(rr.Body.String(), "user:")
	assert.NotContains(rr.Body.String(), "token=leak")
	assert.Contains(rr.Body.String(), "invalid url")
}

func TestKataDaemonsEndpointReportsAuthKindAndMetadata(t *testing.T) {
	assert := assert.New(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeKataHealthOK(w)
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
active_daemon = "home"

[[daemon]]
name = "home"
url = "`+upstream.URL+`"
token = "tok"

[[daemon]]
name = "work"
url = "`+upstream.URL+`"
`)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)

	assert.Equal("token", got["home"].Auth)
	assert.Equal("none", got["work"].Auth)
	assert.True(got["home"].Default)
	assert.False(got["work"].Default)
	assert.Equal(upstream.URL, got["home"].URL)
}

func TestKataDaemonsEndpointReportsUnreachableAsDown(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(err)
	addr := listener.Addr().String()
	require.NoError(listener.Close())

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "gone"
url = "http://`+addr+`"
`)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)

	assert.Equal("down", got["gone"].Health)
}

func TestKataDaemonsEndpointHealthOverUnixSocket(t *testing.T) {
	upstream := startTrackedKataUnixServer(t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeKataHealthOK(w)
		}),
	)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "u"
url = "`+upstream.target+`"
`)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)

	assert.Equal(t, "connected", got["u"].Health)
}

func TestKataDaemonsEndpointRecheckSeesRecoveredDaemon(t *testing.T) {
	var up atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeKataHealthOK(w)
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "home"
url = "`+upstream.URL+`"
`)
	srv, _ := setupTestServer(t)

	assert.Equal(t, "down", requestKataDaemonsByID(t, srv)["home"].Health)
	up.Store(true)
	assert.Equal(t, "connected", requestKataDaemonsByID(t, srv)["home"].Health)
}

func TestKataDaemonHealthCachesUntilFresh(t *testing.T) {
	var probes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		writeKataHealthOK(w)
	}))
	defer upstream.Close()
	h := New(Deps{Stop: t.Context()})
	d := katacatalog.Daemon{ID: "home", URL: upstream.URL}

	h.kataDaemonHealth("home", d, false)
	h.kataDaemonHealth("home", d, false)
	assert.Equal(t, int32(1), probes.Load())

	h.kataDaemonHealth("home", d, true)
	assert.Equal(t, int32(2), probes.Load())
}

func TestKataLocalDaemonBypassesRemoteProxy(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer daemon.Close()
	h := New(Deps{NewHTTPTransport: func() http.RoundTripper {
		return &http.Transport{Proxy: func(*http.Request) (*url.URL, error) {
			return nil, errors.New("remote proxy")
		}}
	}})
	for _, local := range []bool{false, true} {
		client, base, err := h.kataDaemonHTTPClient(katacatalog.Daemon{URL: daemon.URL, Local: local})
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		if !local {
			require.ErrorContains(t, err, "remote proxy")
			continue
		}
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
	}
}

func TestKataDaemonsEndpointHealthCacheSeparatesLocalAndRemoteMode(t *testing.T) {
	assert := assert.New(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_AUTH_TOKEN", "")
	t.Setenv("KATA_DB", "")
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "home"
url = "`+upstream.URL+`"
`)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)
	assert.Equal("auth_required", got["home"].Health)

	writeKataServerCatalog(t, home, `
[[daemon]]
name = "home"
local = true
`)
	writeKataProxyRuntimeRecord(t, upstream.URL)

	got = requestKataDaemonsByID(t, srv)
	assert.Equal("down", got["home"].Health)
}

func TestKataDaemonsEndpointHealthCacheSeparatesRemoteTokens(t *testing.T) {
	assert := assert.New(t)

	var mu sync.Mutex
	authorizations := []string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		authorizations = append(authorizations, auth)
		mu.Unlock()
		if auth == "Bearer first-secret" {
			writeKataHealthOK(w)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "home"
url = "`+upstream.URL+`"
token = "first-secret"
`)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)
	assert.Equal("connected", got["home"].Health)

	writeKataServerCatalog(t, home, `
[[daemon]]
name = "home"
url = "`+upstream.URL+`"
token = "second-secret"
`)

	got = requestKataDaemonsByID(t, srv)
	assert.Equal("auth_required", got["home"].Health)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal([]string{"Bearer first-secret", "Bearer second-secret"}, authorizations)
}

func TestKataDaemonsEndpointHealthOverTrailingSlashURL(t *testing.T) {
	assert := assert.New(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeKataHealthOK(w)
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "home"
url = "`+upstream.URL+`/"
`)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)

	assert.Equal("connected", got["home"].Health)
}

func TestKataDaemonsEndpointPreservesConfigOrder(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeKataHealthOK(w)
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
active_daemon = "alpha"

[[daemon]]
name = "zeta"
url = "`+upstream.URL+`"

[[daemon]]
name = "alpha"
url = "`+upstream.URL+`"

[[daemon]]
name = "mid"
url = "`+upstream.URL+`"
`)
	srv, _ := setupTestServer(t)

	for range 5 {
		list := requestKataDaemons(t, srv)
		require.Len(list, 3)
		assert.Equal("zeta", list[0].ID)
		assert.Equal("alpha", list[1].ID)
		assert.Equal("mid", list[2].ID)
	}
}

func TestKataDaemonsEndpointReportsEffectiveDefaultForLoneDaemon(t *testing.T) {
	assert := assert.New(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeKataHealthOK(w)
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "only"
url = "`+upstream.URL+`"
`)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)

	assert.True(got["only"].Default)
}

func TestKataDaemonsEndpointRedactsDaemonURLCredentials(t *testing.T) {
	assert := assert.New(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeKataHealthOK(w)
	}))
	defer upstream.Close()

	hostport := upstream.URL[len("http://"):]
	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "home"
url = "http://user:s3cr3t@`+hostport+`/kata/pathsecret?access_token=leak"
`)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)["home"].URL

	assert.Equal("http://"+hostport, got)
	for _, secret := range []string{"s3cr3t", "user:", "access_token", "leak", "pathsecret"} {
		assert.NotContains(got, secret)
	}
}

func TestKataDaemonsEndpointDoesNotFollowProbeRedirects(t *testing.T) {
	assert := assert.New(t)

	var followed atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		followed.Store(true)
		writeKataHealthOK(w)
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "home"
url = "`+upstream.URL+`"
`)
	srv, _ := setupTestServer(t)

	got := requestKataDaemonsByID(t, srv)

	assert.Equal("down", got["home"].Health)
	assert.False(followed.Load())
}

func TestKataDaemonsEndpointCoalescesConcurrentProbes(t *testing.T) {
	assert := assert.New(t)

	var probes atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		writeKataHealthOK(w)
	}))
	defer upstream.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataServerCatalog(t, home, `
[[daemon]]
name = "home"
url = "`+upstream.URL+`"
`)
	srv, _ := setupTestServer(t)

	const n = 5
	start := make(chan struct{})
	statuses := make(chan int, n)
	var launched, done sync.WaitGroup
	launched.Add(n)
	done.Add(n)
	for range n {
		go func() {
			defer done.Done()
			launched.Done()
			<-start
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/kata/daemons", nil)
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			statuses <- rr.Code
		}()
	}
	launched.Wait()
	close(start)

	<-entered
	select {
	case <-entered:
	case <-time.After(250 * time.Millisecond): //nolint:kennlint // deadlinetest: shows the event does not happen; concurrent HTTP callers must share the blocked health probe
	}
	got := probes.Load()
	close(release)
	done.Wait()
	close(statuses)

	assert.Equal(int32(1), got)
	for status := range statuses {
		assert.Equal(http.StatusOK, status)
	}
}

func requestKataDaemonsByID(t *testing.T, srv *Server) map[string]kataDaemonWire {
	t.Helper()

	list := requestKataDaemons(t, srv)
	out := make(map[string]kataDaemonWire, len(list))
	for _, daemon := range list {
		out[daemon.ID] = daemon
	}
	return out
}

func requestKataDaemons(t *testing.T, srv *Server) []kataDaemonWire {
	t.Helper()

	rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/daemons", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var body kataDaemonRosterWire
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&body))
	return body.Daemons
}

func writeKataHealthOK(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true,"api_schema_version":"0.10.0"}`))
}

func writeKataServerCatalog(t *testing.T, home string, body string) {
	t.Helper()

	require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(body), 0o600))
}
