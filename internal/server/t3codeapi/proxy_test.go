package t3codeapi

import (
	"bufio"
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/server/streamapi"
	"go.kenn.io/forge/internal/t3code"
)

var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

func TestRewriteHTMLAndCSS(t *testing.T) {
	t.Parallel()
	html := `<!doctype html><html><head><link rel="icon" href="/favicon.ico"/><script type="module" src="/assets/index.js"></script></head><body></body></html>`
	got := string(rewriteHTML([]byte(html), "/api/t3code"))
	assert.Contains(t, got, `href="/api/t3code/favicon.ico"`)
	assert.Contains(t, got, `src="/api/t3code/assets/index.js"`)
	// The frontend counts a frame as loaded only when this marker is present.
	assert.Contains(t, got, `<script data-forge-t3-embed="1" data-proxy-base="/api/t3code">`)

	css := `@font-face{src:url(/assets/font.woff2);background:url("/api/t3code/already.png")}`
	gotCSS := string(rewriteCSS([]byte(css), "/api/t3code"))
	assert.Contains(t, gotCSS, `url(/api/t3code/assets/font.woff2)`)
	assert.Contains(t, gotCSS, `url("/api/t3code/already.png")`)
}

func TestPanelSessionFailure(t *testing.T) { //nolint:paralleltest // captures the default logger
	var logs strings.Builder
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	home := filepath.Join(t.TempDir(), "T3 & Demo")
	client := t3code.NewClient("", t3code.WithT3Home(home))
	h := NewHandlers(client, "/")
	h.CheckOrigin = func(w http.ResponseWriter, r *http.Request) bool {
		return streamapi.CheckOriginForAnyMethod(w, r, false)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/t3code/env/private-thread?forge-embed", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.Contains(t, string(body), `name="forge-t3-error" content="missing"`)
	assert.Contains(t, string(body), `data-runtime="`+html.EscapeString(t3code.RuntimePath(home))+`"`)
	assert.NotContains(t, string(body), "private-thread")
	assert.Contains(t, logs.String(), "T3 Code panel failed")
	assert.Contains(t, logs.String(), "reason=missing")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/.well-known/t3/environment", r.URL.Path)
		http.Error(w, "private-response", http.StatusForbidden)
	}))
	t.Cleanup(upstream.Close)
	require.NoError(t, os.MkdirAll(filepath.Join(home, "userdata"), 0o755))
	state := fmt.Sprintf(`{"pid":%d,"port":3773,"origin":%q}`, os.Getpid(), upstream.URL)
	require.NoError(t, os.WriteFile(t3code.RuntimePath(home), []byte(state), 0o600))
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), `content="environment" data-status="403"`)
	assert.Contains(t, string(body), `data-origin="`+upstream.URL+`"`)
	assert.NotContains(t, string(body), "private-response")
	assert.Contains(t, logs.String(), "origin="+upstream.URL)
	assert.NotContains(t, logs.String(), "private-")
}

func TestProxyHTTPAndWebSocket(t *testing.T) {
	t.Parallel()
	var seenCookie, seenTailscale string
	var seenForgeCookie bool
	var wsDials, uploadLength atomic.Int32
	releaseEvents := make(chan struct{})
	t.Cleanup(func() { close(releaseEvents) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/t3/environment":
			_, _ = w.Write([]byte(`{"environmentId":"env-1","orchestrationProtocolVersion":2}`))
		case "/api/auth/session":
			if r.Header.Get("Cookie") == "t3_session=upstream-tok" {
				if r.URL.Query().Has("large") {
					_, _ = w.Write([]byte(`{"authenticated":true,"pad":"` + strings.Repeat("x", 100<<10) + `"}`))
					return
				}
				_, _ = w.Write([]byte(`{"authenticated":true}`))
				return
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/api/auth/browser-session":
			http.SetCookie(w, &http.Cookie{Name: "t3_session", Value: "upstream-tok", Path: "/"})
			w.WriteHeader(http.StatusOK)
		case "/preview.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
			_, _ = w.Write([]byte(`<html><head></head><body>agent output</body></html>`))
		case "/api/upload":
			uploadLength.Store(int32(r.ContentLength))
		case "/api/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: first\n\n"))
			w.(http.Flusher).Flush()
			select {
			case <-releaseEvents:
			case <-r.Context().Done():
			}
		case "/old":
			seenTailscale = r.Header.Get("Tailscale-User-Login")
			http.Redirect(w, r, "/env-1/thread-9?from=old", http.StatusFound)
		case "/env-1/error":
			http.Error(w, "private response", http.StatusServiceUnavailable)
		case "/env-1/thread-9":
			assert.Empty(t, r.URL.RawQuery)
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
				w.WriteHeader(http.StatusNotModified)
				return
			}
			seenCookie = r.Header.Get("Cookie")
			seenForgeCookie = strings.Contains(seenCookie, "forge_auth")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
			http.SetCookie(w, &http.Cookie{Name: "t3_session", Value: "should-be-stripped"})
			_, _ = w.Write([]byte(`<!doctype html><html><head><script src="/assets/app.js"></script></head><body>ok</body></html>`))
		case "/ws":
			wsDials.Add(1)
			if r.Header.Get("Cookie") != "t3_session=upstream-tok" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			typ, msg, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			_ = conn.Write(r.Context(), typ, append([]byte("echo:"), msg...))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	client := t3code.NewClient(
		filepath.Join(t.TempDir(), "t3-session.json"),
		t3code.WithRuntimeStateReader(func(string) (*t3code.RuntimeState, error) {
			return &t3code.RuntimeState{Version: 1, PID: os.Getpid(), Port: 3774, Origin: upstream.URL}, nil
		}),
		t3code.WithPairTokenFunc(func(context.Context, string, *t3code.RuntimeState) (string, error) {
			return "pair-tok", nil
		}),
	)

	proxyHandlers := NewHandlers(client, "/")
	proxyHandlers.CheckOrigin = func(w http.ResponseWriter, r *http.Request) bool {
		return streamapi.CheckOriginForAnyMethod(w, r, false)
	}
	proxySrv := httptest.NewServer(proxyHandlers)
	t.Cleanup(proxySrv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, proxySrv.URL+"/api/t3code/env-1/thread-9?forge-embed", nil)
	require.NoError(t, err)
	req.Header.Set("Cookie", "forge_auth=top-secret")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "SAMEORIGIN", resp.Header.Get("X-Frame-Options"))
	assert.Equal(t, "frame-ancestors 'self'", resp.Header.Get("Content-Security-Policy"))
	assert.Empty(t, resp.Header.Get("Set-Cookie"))
	assert.Equal(t, "t3_session=upstream-tok", seenCookie)
	assert.False(t, seenForgeCookie)
	assert.Contains(t, string(body), `src="/api/t3code/assets/app.js"`)
	assert.Contains(t, string(body), `data-forge-t3-embed="1"`)

	get := func(path string, header http.Header) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, proxySrv.URL+path, nil)
		require.NoError(t, err)
		req.Header = header
		resp, err := noRedirects.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header, string(body)
	}

	status, _, failure := get("/api/t3code/env-1/error?forge-embed", nil)
	assert.Equal(t, http.StatusBadGateway, status)
	assert.Contains(t, failure, `content="upstream" data-status="503"`)
	assert.NotContains(t, failure, "private response")

	// An HTML response without the app shell policy must never get the shim.
	status, _, failure = get("/api/t3code/preview.html?forge-embed", nil)
	assert.Equal(t, http.StatusBadGateway, status)
	assert.Contains(t, failure, `content="framePolicy" data-status="200"`)
	assert.NotContains(t, failure, "agent output")
	assert.NotContains(t, failure, "data-forge-t3-embed")

	// A preview keeps T3's sandbox policy and gets no embed script.
	_, preview, previewBody := get("/api/t3code/preview.html", nil)
	assert.Equal(t, "default-src 'none'; sandbox", preview.Get("Content-Security-Policy"))
	assert.NotContains(t, previewBody, "data-forge-t3-embed")

	// Redirects stay inside the proxy, and Forge identity headers stay home.
	redirectStatus, redirect, _ := get("/api/t3code/old", http.Header{"Tailscale-User-Login": []string{"someone@example.com"}})
	assert.Equal(t, http.StatusFound, redirectStatus)
	assert.Equal(t, "/api/t3code/env-1/thread-9?from=old", redirect.Get("Location"))
	assert.Empty(t, seenTailscale)

	// An unchanged app shell has no body to rewrite, but keeps Forge's
	// framing policy so the cached shell can still load in the frame.
	notModified, notModifiedHeader, notModifiedBody := get("/api/t3code/env-1/thread-9", http.Header{"If-None-Match": []string{`"v1"`}})
	assert.Equal(t, http.StatusNotModified, notModified)
	assert.Empty(t, notModifiedBody)
	assert.Equal(t, "frame-ancestors 'self'", notModifiedHeader.Get("Content-Security-Policy"))
	assert.Equal(t, "SAMEORIGIN", notModifiedHeader.Get("X-Frame-Options"))

	// A session check larger than Forge reads to inspect it still arrives
	// whole.
	sessionStatus, _, sessionBody := get("/api/t3code/api/auth/session?large=1", nil)
	assert.Equal(t, http.StatusOK, sessionStatus)
	assert.Len(t, sessionBody, len(`{"authenticated":true,"pad":""}`)+100<<10)

	// An upload reaches T3 Code with its length, so T3 Code can check its
	// size before reading it.
	uploadReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, proxySrv.URL+"/api/t3code/api/upload", strings.NewReader("12345"))
	require.NoError(t, err)
	uploadReq.Header.Set("Origin", proxySrv.URL)
	uploadResp, err := http.DefaultClient.Do(uploadReq)
	require.NoError(t, err)
	_ = uploadResp.Body.Close()
	assert.Equal(t, int32(5), uploadLength.Load())

	// An event arrives while its stream stays open.
	eventsCtx, cancelEvents := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelEvents()
	eventsReq, err := http.NewRequestWithContext(eventsCtx, http.MethodGet, proxySrv.URL+"/api/t3code/api/events", nil)
	require.NoError(t, err)
	eventsResp, err := http.DefaultClient.Do(eventsReq)
	require.NoError(t, err)
	defer eventsResp.Body.Close()
	event, err := bufio.NewReader(eventsResp.Body).ReadString('\n')
	require.NoError(t, err, "the event stayed buffered in the proxy")
	assert.Equal(t, "data: first\n", event)

	wsURL := strings.Replace(proxySrv.URL, "http://", "ws://", 1) + "/api/t3code/ws?orchestrationProtocol=2"

	// Another site cannot open the socket that carries Forge's T3 session.
	_, crossResp, err := websocket.Dial(t.Context(), wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://evil.example"}, "Sec-Fetch-Site": []string{"cross-site"}},
	})
	require.Error(t, err)
	require.NotNil(t, crossResp)
	_ = crossResp.Body.Close()
	assert.Equal(t, http.StatusForbidden, crossResp.StatusCode)
	assert.Zero(t, wsDials.Load(), "a rejected handshake never reaches T3 Code")

	// Vite's dev proxy rewrites Host, but the browser reports the request as
	// same-origin.
	conn, wsResp, err := websocket.Dial(t.Context(), wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"http://localhost:5174"}, "Sec-Fetch-Site": []string{"same-origin"}},
	})
	if wsResp != nil && wsResp.Body != nil {
		_ = wsResp.Body.Close()
	}
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	require.NoError(t, conn.Write(t.Context(), websocket.MessageText, []byte("ping")))
	_, reply, err := conn.Read(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "echo:ping", string(reply))
}

func TestProxyKeepsTheT3SessionSameOriginAndRenewsIt(t *testing.T) {
	t.Parallel()
	var pairs, upstreamHits atomic.Int32
	var signedOut atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		switch r.URL.Path {
		case "/.well-known/t3/environment":
			_, _ = w.Write([]byte(`{"environmentId":"env-1","orchestrationProtocolVersion":2}`))
			return
		case "/api/auth/browser-session":
			http.SetCookie(w, &http.Cookie{Name: "t3_session", Value: fmt.Sprintf("tok-%d", pairs.Load()), Path: "/"})
			return
		}
		upstreamHits.Add(1)
		switch r.URL.Path {
		case "/api/auth/session":
			// T3 Code stops accepting the first cookie it issued.
			authenticated := cookie != "" && (!signedOut.Load() || cookie != "t3_session=tok-1")
			_, _ = fmt.Fprintf(w, `{"authenticated":%t}`, authenticated)
		case "/api/projects":
			// T3 Code lets any origin read its API without a cookie.
			w.Header().Set("Access-Control-Allow-Origin", "*")
			_, _ = w.Write([]byte(`{"projects":[]}`))
		case "/api/policy":
			http.Error(w, "preview tunnels are off", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	client := t3code.NewClient(
		filepath.Join(t.TempDir(), "t3-session.json"),
		t3code.WithRuntimeStateReader(func(string) (*t3code.RuntimeState, error) {
			return &t3code.RuntimeState{Version: 1, PID: os.Getpid(), Port: 3774, Origin: upstream.URL}, nil
		}),
		t3code.WithPairTokenFunc(func(context.Context, string, *t3code.RuntimeState) (string, error) {
			pairs.Add(1)
			return "pair-tok", nil
		}),
	)
	handlers := NewHandlers(client, "/")
	handlers.CheckOrigin = func(w http.ResponseWriter, r *http.Request) bool {
		return streamapi.CheckOriginForAnyMethod(w, r, false)
	}
	proxy := httptest.NewServer(handlers)
	t.Cleanup(proxy.Close)
	get := func(path string, header http.Header) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, proxy.URL+path, nil)
		require.NoError(t, err)
		req.Header = header
		resp, err := noRedirects.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header, string(body)
	}
	sameOrigin := http.Header{"Sec-Fetch-Site": []string{"same-origin"}}

	// Another site can neither read the API through Forge's session nor be
	// told it may.
	status, _, _ := get("/api/t3code/api/projects", http.Header{"Origin": []string{"https://evil.example"}, "Sec-Fetch-Site": []string{"cross-site"}})
	assert.Equal(t, http.StatusForbidden, status)
	assert.Zero(t, upstreamHits.Load(), "a cross-site request never reaches T3 Code")
	status, header, _ := get("/api/t3code/api/projects", sameOrigin)
	assert.Equal(t, http.StatusOK, status)
	assert.Empty(t, header.Get("Access-Control-Allow-Origin"))

	// A 403 refuses an action for a valid session, so the session is kept.
	status, _, _ = get("/api/t3code/api/policy", sameOrigin)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, int32(1), pairs.Load())

	// T3 Code reports the cookie signed out on its session check: Forge pairs
	// again and answers with the new session.
	signedOut.Store(true)
	status, _, body := get("/api/t3code/api/auth/session", sameOrigin)
	assert.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `{"authenticated":true}`, body)
	assert.Equal(t, int32(2), pairs.Load())
}

func TestProxyNegotiatesTheSubprotocolT3CodeChooses(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/t3/environment":
			_, _ = w.Write([]byte(`{"environmentId":"env-1","orchestrationProtocolVersion":2}`))
		case "/api/auth/session":
			_, _ = w.Write([]byte(`{"authenticated":true}`))
		case "/api/auth/browser-session":
			http.SetCookie(w, &http.Cookie{Name: "t3_session", Value: "tok", Path: "/"})
		case "/ws":
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"t3.v2"}})
			if err != nil {
				return
			}
			defer conn.CloseNow()
			typ, msg, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			_ = conn.Write(r.Context(), typ, append([]byte(conn.Subprotocol()+":"), msg...))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	client := t3code.NewClient(
		filepath.Join(t.TempDir(), "t3-session.json"),
		t3code.WithRuntimeStateReader(func(string) (*t3code.RuntimeState, error) {
			return &t3code.RuntimeState{Version: 1, PID: os.Getpid(), Port: 3774, Origin: upstream.URL}, nil
		}),
		t3code.WithPairTokenFunc(func(context.Context, string, *t3code.RuntimeState) (string, error) {
			return "pair-tok", nil
		}),
	)
	handlers := NewHandlers(client, "/")
	handlers.CheckOrigin = func(w http.ResponseWriter, r *http.Request) bool {
		return streamapi.CheckOriginForAnyMethod(w, r, false)
	}
	proxy := httptest.NewServer(handlers)
	t.Cleanup(proxy.Close)

	conn, resp, err := websocket.Dial(t.Context(), strings.Replace(proxy.URL, "http://", "ws://", 1)+"/api/t3code/ws", &websocket.DialOptions{
		Subprotocols: []string{"t3.v1", "t3.v2"},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	assert.Equal(t, "t3.v2", conn.Subprotocol())
	require.NoError(t, conn.Write(t.Context(), websocket.MessageText, []byte("ping")))
	_, reply, err := conn.Read(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "t3.v2:ping", string(reply), "T3 Code chose the protocol the browser sees")
}
