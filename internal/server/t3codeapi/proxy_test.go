package t3codeapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/t3code"
)

func TestRewriteHTMLAndCSS(t *testing.T) {
	t.Parallel()
	html := `<!doctype html><html><head><link rel="icon" href="/favicon.ico"/><script type="module" src="/assets/index.js"></script></head><body></body></html>`
	got := string(rewriteHTML([]byte(html), "/api/t3code"))
	assert.Contains(t, got, `href="/api/t3code/favicon.ico"`)
	assert.Contains(t, got, `src="/api/t3code/assets/index.js"`)
	assert.Contains(t, got, `data-forge-t3-embed="1"`)
	assert.Contains(t, got, `const PREFIX = "/api/t3code";`)
	assert.Contains(t, got, `[data-slot="sidebar"]`)

	css := `@font-face{src:url(/assets/font.woff2);background:url("/api/t3code/already.png")}`
	gotCSS := string(rewriteCSS([]byte(css), "/api/t3code"))
	assert.Contains(t, gotCSS, `url(/api/t3code/assets/font.woff2)`)
	assert.Contains(t, gotCSS, `url("/api/t3code/already.png")`)
}

func TestProxyHTTPAndWebSocket(t *testing.T) {
	t.Parallel()
	var seenCookie string
	var seenForgeCookie bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/t3/environment":
			_, _ = w.Write([]byte(`{"environmentId":"env-1","orchestrationProtocolVersion":2}`))
		case "/api/auth/session":
			if r.Header.Get("Cookie") == "t3_session=upstream-tok" {
				_, _ = w.Write([]byte(`{"authenticated":true}`))
				return
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/api/auth/browser-session":
			http.SetCookie(w, &http.Cookie{Name: "t3_session", Value: "upstream-tok", Path: "/"})
			w.WriteHeader(http.StatusOK)
		case "/env-1/thread-9":
			seenCookie = r.Header.Get("Cookie")
			seenForgeCookie = strings.Contains(seenCookie, "forge_auth")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
			http.SetCookie(w, &http.Cookie{Name: "t3_session", Value: "should-be-stripped"})
			_, _ = w.Write([]byte(`<!doctype html><html><head><script src="/assets/app.js"></script></head><body>ok</body></html>`))
		case "/ws":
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
		t3code.WithPairTokenFunc(func(context.Context, string, *t3code.RuntimeState, []string) (string, error) {
			return "pair-tok", nil
		}),
	)

	proxyHandlers := NewHandlers(client, "/")
	proxySrv := httptest.NewServer(proxyHandlers)
	t.Cleanup(proxySrv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, proxySrv.URL+"/api/t3code/env-1/thread-9", nil)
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

	wsURL := strings.Replace(proxySrv.URL, "http://", "ws://", 1) + "/api/t3code/ws?orchestrationProtocol=2"
	// Simulate a dev proxy (e.g. Vite changeOrigin) where browser Origin differs from backend Host.
	conn, wsResp, err := websocket.Dial(t.Context(), wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"http://localhost:5174"}},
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
