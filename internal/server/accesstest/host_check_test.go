package accesstest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"

	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
)

// setupHostCheckServer builds a Server with the given
// HostCheckOptions so each row in the wire-level table controls
// bind, allowed_hosts, and trust_reverse_proxy precisely. The
// override is passed via ServerOptions, which takes precedence in
// resolveHostCheckOptions over both the cfg=nil fallback and the
// test-friendly AllowLoopbackAnyPort relaxation.
func setupHostCheckServer(t *testing.T, opts authapi.HostCheckOptions) *server.Server {
	t.Helper()

	return setupHostCheckServerWithToken(t, opts, "")
}

// hostCheckServers builds one server for each distinct set of options. The host
// check depends only on those options and the request, so cases can share.
func hostCheckServers(t *testing.T) func(authapi.HostCheckOptions) *server.Server {
	t.Helper()
	servers := make(map[string]*server.Server)
	return func(opts authapi.HostCheckOptions) *server.Server {
		key := fmt.Sprintf("%+v", opts)
		if servers[key] == nil {
			servers[key] = setupHostCheckServer(t, opts)
		}
		return servers[key]
	}
}

func setupHostCheckServerWithToken(
	t *testing.T, opts authapi.HostCheckOptions, token string,
) *server.Server {
	t.Helper()
	database := dbtest.Open(t)
	syncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	return server.New(database, syncer, serverfake.EmptyFrontend(), "/", nil, server.ServerOptions{
		HostCheck: opts,
		DaemonAccess: authapi.DaemonAccessOptions{
			Token: token, RequireAPIAuth: token != "",
		},
	})
}

func serveDirectDaemonRequest(t *testing.T, srv *server.Server, bearer string, headers http.Header) int {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, serverfake.DirectDaemonRequest(t, bearer, headers))
	return rr.Code
}

func TestWildcardListenerKeepsHostAndDirectBearerBoundary(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	for _, bind := range []config.HostKey{{Host: "0.0.0.0", Port: "8091"}, {Host: "[::]", Port: "8091"}} {
		t.Run(bind.Host, func(t *testing.T) {
			assert := assert.New(t)
			srv := setupHostCheckServerWithToken(t, authapi.HostCheckOptions{Bind: bind, TrustReverseProxy: true}, "daemon-secret")
			authority := "127.0.0.1:8091"
			if bind.Host == "[::]" {
				authority = "[::1]:8091"
			}
			request := serverfake.DirectDaemonRequest(t, "daemon-secret", nil)
			request.Host = authority
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, request)
			assert.Equal(http.StatusOK, rr.Code)
			for _, tc := range []struct{ host, remote, forwarded string }{
				{authority, "192.0.2.10:1234", ""},
				{"attacker.example:8091", "127.0.0.1:1234", ""},
				{net.JoinHostPort(config.LoopbackHostForBind(strings.Trim(bind.Host, "[]")), "9"), "127.0.0.1:1234", ""},
				{authority, "127.0.0.1:1234", "attacker.example:8091"},
			} {
				request := serverfake.DirectDaemonRequest(t, "daemon-secret", nil)
				request.Host, request.RemoteAddr = tc.host, tc.remote
				if tc.forwarded != "" {
					request.Header.Set("X-Forwarded-Host", tc.forwarded)
				}
				rr := httptest.NewRecorder()
				srv.ServeHTTP(rr, request)
				assert.Equal(http.StatusForbidden, rr.Code)
			}
			health := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+authority+"/healthz", nil)
			health.RemoteAddr = "127.0.0.1:1234"
			health.Header.Set("X-Forwarded-Host", authority)
			rr = httptest.NewRecorder()
			srv.ServeHTTP(rr, health)
			assert.Equal(http.StatusOK, rr.Code)
		})
	}
}

// TestDirectDaemonBearerHostIntegration protects middleware ordering. Direct
// bearer requests bypass proxy Host interpretation, while any forwarded shape
// remains subject to the existing proxy validation and rejection rules.
func TestDirectDaemonBearerHostIntegration(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv := setupHostCheckServerWithToken(t, authapi.HostCheckOptions{
		Bind:              serverfake.BindLoopback8091(),
		TrustReverseProxy: true,
	}, "daemon-secret")
	assert.Equal(t, http.StatusOK, serveDirectDaemonRequest(t, srv, "daemon-secret", nil))
	assert.Equal(t, http.StatusForbidden, serveDirectDaemonRequest(t, srv, "", nil))
	assert.Equal(t, http.StatusForbidden, serveDirectDaemonRequest(t, srv, "wrong", nil))
}

// TestDirectDaemonBearerClassificationWithoutGeneralAPIAuth protects the
// distinction between the direct-listener credential and optional API auth.
// A native client must still bypass proxy Host interpretation without forcing
// proxied browser/API traffic to authenticate.
func TestDirectDaemonBearerClassificationWithoutGeneralAPIAuth(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	database := dbtest.Open(t)
	syncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := server.New(database, syncer, serverfake.EmptyFrontend(), "/", nil, server.ServerOptions{
		HostCheck: authapi.HostCheckOptions{
			Bind:              serverfake.BindLoopback8091(),
			Allowed:           []config.HostKey{{Host: "mm.example.com"}},
			TrustReverseProxy: true,
		},
		DaemonAccess: authapi.DaemonAccessOptions{Token: "daemon-secret"},
	})
	assert.Equal(t, http.StatusOK, serveDirectDaemonRequest(t, srv, "daemon-secret", nil))
	assert.Equal(t, http.StatusOK, serveDirectDaemonRequest(t, srv, "", http.Header{
		"X-Forwarded-Host": {"mm.example.com"},
	}))
}

// TestHostCheckBackendHost exercises Step 1+2 of the spec: parse
// the request Host and validate against bind, loopback synonyms at
// the bind port, and any configured allowlist entries.
//
// Bind for every case is 127.0.0.1:8091.
func TestHostCheckBackendHost(t *testing.T) {
	serverfake.RunParallelServerTest(t)

	cases := []struct {
		name    string
		allowed []config.HostKey
		host    string
		status  int
	}{
		// Loopback synonyms at the bind port — always accepted.
		{name: "direct loopback IP", allowed: nil, host: "127.0.0.1:8091", status: http.StatusOK},
		{name: "direct localhost", allowed: nil, host: "localhost:8091", status: http.StatusOK},
		{name: "direct IPv6 loopback", allowed: nil, host: "[::1]:8091", status: http.StatusOK},
		{name: "uppercase host accepted", allowed: nil, host: "LOCALHOST:8091", status: http.StatusOK},

		// Bind-derived rejections.
		{name: "wrong port", allowed: nil, host: "127.0.0.1:9999", status: http.StatusForbidden},
		{name: "attacker host (DNS rebinding)", allowed: nil, host: "attacker.example:8091", status: http.StatusForbidden},
		{name: "empty Host", allowed: nil, host: "", status: http.StatusForbidden},
		{name: "malformed Host", allowed: nil, host: "][", status: http.StatusForbidden},
		{name: "port-only Host", allowed: nil, host: ":8091", status: http.StatusForbidden},

		// allowed_hosts entries.
		{
			name:    "allowed_hosts hit, exact port",
			allowed: []config.HostKey{{Host: "mm.local", Port: "8091"}},
			host:    "mm.local:8091", status: http.StatusOK,
		},
		{
			name:    "allowed_hosts miss, wrong port",
			allowed: []config.HostKey{{Host: "mm.local", Port: "8091"}},
			host:    "mm.local:9999", status: http.StatusForbidden,
		},
		{
			name:    "allowed_hosts bare entry hits bare Host",
			allowed: []config.HostKey{{Host: "mm.local", Port: ""}},
			host:    "mm.local", status: http.StatusOK,
		},
		{
			name:    "allowed_hosts bare entry rejects ported Host",
			allowed: []config.HostKey{{Host: "mm.local", Port: ""}},
			host:    "mm.local:8091", status: http.StatusForbidden,
		},
		{
			name:    "IPv6 allowed_hosts hit",
			allowed: []config.HostKey{{Host: "[::1]", Port: "8443"}},
			host:    "[::1]:8443", status: http.StatusOK,
		},
		{
			name:    "allowed_hosts attacker miss",
			allowed: []config.HostKey{{Host: "mm.local", Port: "8091"}},
			host:    "attacker.example:8091", status: http.StatusForbidden,
		},
	}
	serverFor := hostCheckServers(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := serverFor(authapi.HostCheckOptions{
				Bind:    serverfake.BindLoopback8091(),
				Allowed: tc.allowed,
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil)
			req.Host = tc.host
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			assert.Equal(t, tc.status, rr.Code, rr.Body.String())
		})
	}
}

// TestHostCheckForwardedHost exercises Step 3: when
// trust_reverse_proxy is true, validate the Public Host derived
// from X-Forwarded-Host / Forwarded against the same accept-set.
// Always also exercises that DNS-rebinding rejections from Step 2
// run before any forwarded header is read.
func TestHostCheckForwardedHost(t *testing.T) {
	serverfake.RunParallelServerTest(t)

	cases := []struct {
		name              string
		allowed           []config.HostKey
		trustReverseProxy bool
		host              string
		xfh               string
		forwarded         string
		status            int
	}{
		{
			name:    "trust_reverse_proxy off, X-Forwarded-Host ignored",
			allowed: nil, trustReverseProxy: false,
			host: "attacker.example:8091", xfh: "127.0.0.1:8091",
			status: http.StatusForbidden,
		},
		{
			name:              "trust on, raw Host loopback, XFH in allowlist",
			allowed:           []config.HostKey{{Host: "mm.example.com", Port: ""}},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091", xfh: "mm.example.com",
			status: http.StatusOK,
		},
		{
			name:              "trust on, raw Host loopback, Forwarded in allowlist",
			allowed:           []config.HostKey{{Host: "mm.example.com", Port: ""}},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			forwarded:         "for=10.0.0.1;host=mm.example.com",
			status:            http.StatusOK,
		},
		{
			name:              "trust on, Forwarded quoted host",
			allowed:           []config.HostKey{{Host: "mm.example.com", Port: ""}},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			forwarded:         `host="mm.example.com"`,
			status:            http.StatusOK,
		},
		{
			name:              "trust on, multi-value XFH rejected",
			allowed:           []config.HostKey{{Host: "mm.example.com", Port: ""}},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			xfh:               "mm.example.com, other.example.com",
			status:            http.StatusForbidden,
		},
		{
			name:              "trust on, multi-value XFH rejected even when later entry is allowed",
			allowed:           []config.HostKey{{Host: "other.example.com", Port: ""}},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			xfh:               "mm.example.com, other.example.com",
			status:            http.StatusForbidden,
		},
		{
			name:              "trust on, multi-value Forwarded rejected",
			allowed:           []config.HostKey{{Host: "mm.example.com", Port: ""}},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			forwarded:         "host=mm.example.com, host=other.example.com",
			status:            http.StatusForbidden,
		},
		{
			name:              "trust on, both headers agree",
			allowed:           []config.HostKey{{Host: "mm.example.com", Port: ""}},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			xfh:               "mm.example.com",
			forwarded:         "host=mm.example.com",
			status:            http.StatusOK,
		},
		{
			name: "trust on, headers disagree",
			allowed: []config.HostKey{
				{Host: "mm.example.com", Port: ""},
				{Host: "other.example.com", Port: ""},
			},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			xfh:               "mm.example.com",
			forwarded:         "host=other.example.com",
			status:            http.StatusForbidden,
		},
		{
			name:              "trust on, neither forwarded header",
			allowed:           []config.HostKey{{Host: "mm.example.com", Port: ""}},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			status:            http.StatusForbidden,
		},
		{
			name:              "trust on, forwarded host NOT in allowlist",
			allowed:           nil,
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			xfh:               "attacker.example",
			status:            http.StatusForbidden,
		},
		{
			name:              "trust on, raw Host fails (DNS rebinding even with proxy on)",
			allowed:           []config.HostKey{{Host: "mm.example.com", Port: ""}},
			trustReverseProxy: true,
			host:              "attacker.example:8091",
			xfh:               "mm.example.com",
			status:            http.StatusForbidden,
		},
		{
			name:              "trust on, malformed Forwarded",
			allowed:           nil,
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			forwarded:         "wat",
			status:            http.StatusForbidden,
		},
		{
			name:              "trust on, Forwarded first entry lacks host=",
			allowed:           nil,
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			forwarded:         "for=10.0.0.1, host=mm.example.com",
			status:            http.StatusForbidden,
		},
		{
			name:              "trust on, present-but-malformed Forwarded with valid XFH",
			allowed:           []config.HostKey{{Host: "mm.example.com", Port: ""}},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			xfh:               "mm.example.com",
			forwarded:         "wat",
			status:            http.StatusForbidden,
		},
		{
			name:              "trust on, forwarded port mismatch",
			allowed:           []config.HostKey{{Host: "mm.example.com", Port: "8443"}},
			trustReverseProxy: true,
			host:              "127.0.0.1:8091",
			xfh:               "mm.example.com:9999",
			status:            http.StatusForbidden,
		},
	}
	serverFor := hostCheckServers(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := serverFor(authapi.HostCheckOptions{
				Bind:              serverfake.BindLoopback8091(),
				Allowed:           tc.allowed,
				TrustReverseProxy: tc.trustReverseProxy,
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil)
			req.Host = tc.host
			if tc.xfh != "" {
				req.Header.Set("X-Forwarded-Host", tc.xfh)
			}
			if tc.forwarded != "" {
				req.Header.Set("Forwarded", tc.forwarded)
			}
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			assert.Equal(t, tc.status, rr.Code, rr.Body.String())
		})
	}
}

func TestCrossOriginProtectionUsesValidatedForwardedHost(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	cases := []struct {
		name       string
		header     string
		value      string
		origin     string
		wantStatus int
	}{
		{
			name:       "X-Forwarded-Host matches Origin",
			header:     "X-Forwarded-Host",
			value:      "forge.example:8080",
			origin:     "http://forge.example:8080",
			wantStatus: http.StatusAccepted,
		},
		{
			name:       "Forwarded host matches Origin",
			header:     "Forwarded",
			value:      "for=192.0.2.10;host=forge.example:8080",
			origin:     "http://forge.example:8080",
			wantStatus: http.StatusAccepted,
		},
		{
			name:       "forwarded host does not match Origin",
			header:     "X-Forwarded-Host",
			value:      "forge.example:8080",
			origin:     "http://other.example:8080",
			wantStatus: http.StatusForbidden,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := setupHostCheckServer(t, authapi.HostCheckOptions{
				Bind: serverfake.BindLoopback8091(),
				Allowed: []config.HostKey{
					{Host: "forge.example", Port: "8080"},
				},
				TrustReverseProxy: true,
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/sync", nil)
			req.Host = "127.0.0.1:8091"
			req.Header.Set(tc.header, tc.value)
			req.Header.Set("Origin", tc.origin)
			rr := httptest.NewRecorder()

			srv.ServeHTTP(rr, req)

			require.Equal(t, tc.wantStatus, rr.Code, rr.Body.String())
		})
	}
}

// TestHostCheck403BodyShape pins the 403 body shape used by the
// middleware. The body must be valid JSON of the form
// {"error":"..."} and the value must name both config knobs so an
// operator can debug a rejected request from curl output alone.
func TestHostCheck403BodyShape(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv := setupHostCheckServer(t, authapi.HostCheckOptions{
		Bind: serverfake.BindLoopback8091(),
	})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil)
	req.Host = "attacker.example:8091"
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)

	require := require.New(t)
	assert := assert.New(t)
	require.Equal(http.StatusForbidden, rr.Code)
	body, err := io.ReadAll(rr.Body)
	require.NoError(err)
	var payload struct {
		Error string `json:"error"`
	}
	require.NoError(json.Unmarshal(body, &payload))
	assert.Contains(payload.Error, "allowed_hosts")
	assert.Contains(payload.Error, "trust_reverse_proxy")
}

// TestHostCheckEphemeralPortFollowsListener pins the port-0 contract:
// a config bind of 127.0.0.1:0 means "kernel-assigned", so Serve must
// repoint the accept-set at the actual bound port — otherwise every
// request to an ephemeral-port daemon is rejected.
func TestHostCheckEphemeralPortFollowsListener(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv := setupHostCheckServer(t, authapi.HostCheckOptions{
		Bind: config.HostKey{Host: "127.0.0.1", Port: "0"},
	})
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(err)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.WithoutCancel(t.Context())) })

	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	require.NoError(err)
	defer resp.Body.Close()
	assert.Equal(http.StatusOK, resp.StatusCode)

	// The accept-set follows the real port — other ports still reject.
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodGet, "http://"+ln.Addr().String()+"/healthz", nil,
	)
	require.NoError(err)
	req.Host = "127.0.0.1:9"
	wrong, err := http.DefaultClient.Do(req)
	require.NoError(err)
	defer wrong.Body.Close()
	assert.Equal(http.StatusForbidden, wrong.StatusCode)
}
