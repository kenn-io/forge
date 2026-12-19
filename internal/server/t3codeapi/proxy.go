// Package t3codeapi serves an authenticated reverse proxy for embedding a
// host-local T3 Code thread's chat panel inside a Forge workspace pane.
package t3codeapi

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/t3code"
	"go.kenn.io/forge/internal/tracing"
)

const (
	proxyRoutePrefix      = "/api/t3code"
	maxRewrittenBodyBytes = 8 << 20
	wsReadLimit           = 32 << 20
)

// Handlers serves the authenticated T3 Code embed proxy.
type Handlers struct {
	Client   *t3code.Client
	BasePath string
	// CheckOrigin rejects a cross-origin browser request of any method and
	// returns false after writing the response. The proxy answers with
	// Forge's own T3 Code session, so another site must not read or open it.
	CheckOrigin func(http.ResponseWriter, *http.Request) bool

	transport http.RoundTripper
	wsClient  *http.Client
}

// NewHandlers constructs T3 Code proxy handlers bound to client and basePath.
func NewHandlers(client *t3code.Client, basePath string) *Handlers {
	baseTransport := &http.Transport{
		Proxy:                 nil,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	return &Handlers{
		Client:    client,
		BasePath:  basePath,
		transport: tracing.HTTPTransport(baseTransport),
		wsClient: &http.Client{
			Transport: &http.Transport{
				Proxy: nil,
			},
		},
	}
}

// ProxyAPIConfig returns the Huma config for the hidden /api/t3code/ proxy mount.
func ProxyAPIConfig() huma.Config {
	cfg := huma.DefaultConfig("kenn-forge t3code proxy", "0.1.0")
	cfg.OpenAPIPath = ""
	cfg.DocsPath = ""
	cfg.SchemasPath = ""
	return cfg
}

// RegisterProxyAPI registers /api/t3code/ proxy operations on a "/api"-prefixed Huma API.
func (h *Handlers) RegisterProxyAPI(api huma.API) {
	for _, method := range []string{
		http.MethodGet,
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
		http.MethodOptions,
		http.MethodHead,
	} {
		op := &huma.Operation{
			OperationID: "proxy-t3code-" + strings.ToLower(method),
			Method:      method,
			Path:        "/t3code/",
			Hidden:      true,
		}
		if method == http.MethodGet {
			httpapi.AddTransportRoutes(op,
				httpapi.TransportRoute{
					Method:    http.MethodGet,
					Path:      "/api/t3code/ws",
					Transport: httpapi.TransportWebSocket,
				},
			)
		}
		api.Adapter().Handle(op, func(ctx huma.Context) {
			r, w := humago.Unwrap(ctx)
			h.ServeHTTP(w, r)
		})
	}
}

func (h *Handlers) effectiveProxyBase() string {
	base := strings.TrimSpace(h.BasePath)
	if base == "" || base == "/" {
		return proxyRoutePrefix
	}
	return strings.TrimRight(base, "/") + proxyRoutePrefix
}

func stripProxyPrefix(path string) string {
	trimmed := strings.TrimPrefix(path, proxyRoutePrefix)
	if trimmed == "" {
		return "/"
	}
	if !strings.HasPrefix(trimmed, "/") {
		return "/" + trimmed
	}
	return trimmed
}

// ServeHTTP forwards HTTP and WebSocket requests under /api/t3code/* to the
// local T3 Code server with Forge's server-held T3 session cookie and injects
// the chat-panel-only embed shim into HTML responses.
func (h *Handlers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Client == nil || h.CheckOrigin == nil {
		http.Error(w, "T3 Code proxy is not configured", http.StatusServiceUnavailable)
		return
	}
	if !h.CheckOrigin(w, r) {
		return
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		h.serveWebSocket(w, r)
		return
	}
	h.serveHTTPRequest(w, r)
}

func (h *Handlers) serveHTTPRequest(w http.ResponseWriter, r *http.Request) {
	session, err := h.Client.EnsureSession(r.Context(), false)
	if err != nil {
		h.writeProxyError(w, r, "", "session", err)
		return
	}
	resp, err := h.doUpstreamHTTP(r, session)
	if err != nil {
		h.writeProxyError(w, r, session.Origin, "request", err)
		return
	}
	// T3 Code answers a cookie it no longer accepts with 401, or with 200
	// {"authenticated":false} on its session check. A 403 refuses an action
	// for a valid session, so it keeps the cookie.
	rejected := resp.StatusCode == http.StatusUnauthorized || sessionCheckSignedOut(r, resp)
	if rejected {
		// The next request pairs again instead of reusing the cached cookie.
		h.Client.InvalidateSession(session.CookieValue)
	}
	// Only safe methods are replayed: T3 may have acted on a rejected write.
	if rejected && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		resp.Body.Close()
		retrySession, retryErr := h.Client.EnsureSession(r.Context(), true)
		if retryErr != nil {
			h.writeProxyError(w, r, "", "renew", retryErr)
			return
		}
		session = retrySession
		resp, err = h.doUpstreamHTTP(r, session)
		if err != nil {
			h.writeProxyError(w, r, session.Origin, "request", err)
			return
		}
	}
	defer resp.Body.Close()

	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	hasBody := r.Method != http.MethodHead &&
		resp.StatusCode != http.StatusNotModified && resp.StatusCode != http.StatusNoContent
	// T3 Code marks its app shell as unframeable. Only that document gets
	// Forge's framing policy, including on HEAD and 304 replies, and the embed
	// script; previews and downloads keep T3's own sandbox policy.
	// The policy alone identifies it: a 304 reply carries no Content-Type.
	isAppShell := strings.TrimSpace(resp.Header.Get("Content-Security-Policy")) == t3AppShellFramePolicy
	isHTML := isAppShell && strings.Contains(contentType, "text/html")
	if isPanelRequest(r) && (resp.StatusCode >= http.StatusBadRequest || resp.StatusCode < http.StatusMultipleChoices && !isHTML) {
		reason := "unexpectedPage"
		if resp.StatusCode >= http.StatusBadRequest {
			reason = "upstream"
		} else if strings.Contains(contentType, "text/html") {
			reason = "framePolicy"
		}
		h.writePanelError(w, r, http.StatusBadGateway, t3code.SessionError{Step: reason, Origin: session.Origin, Status: resp.StatusCode})
		return
	}
	// Only T3 Code's own stylesheets point at its root; a stylesheet served
	// as a preview or download keeps its bytes.
	isCSS := strings.Contains(contentType, "text/css") && strings.HasPrefix(stripProxyPrefix(r.URL.Path), "/assets/")
	rewriting := hasBody && (isHTML || isCSS)

	copyUpstreamHeaders(w.Header(), resp.Header, rewriting, isAppShell)
	rewriteLocation(w.Header(), resp.Request.URL, h.effectiveProxyBase())
	if isAppShell {
		applyEmbedFrameHeaders(w.Header())
	}

	if rewriting {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRewrittenBodyBytes+1))
		if readErr != nil {
			h.writeProxyError(w, r, session.Origin, "read", errors.New("failed to read T3 Code response"))
			return
		}
		if len(body) > maxRewrittenBodyBytes {
			h.writeProxyError(w, r, session.Origin, "tooLarge", errors.New("T3 Code response exceeded rewrite limit"))
			return
		}
		proxyBase := h.effectiveProxyBase()
		if isHTML {
			body = rewriteHTML(body, proxyBase)
		} else {
			body = rewriteCSS(body, proxyBase)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(resp.StatusCode)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return
	}

	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		_, _ = io.Copy(w, resp.Body)
		return
	}
	// Event streams send small events that must not wait in the response
	// buffer.
	flusher := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			_ = flusher.Flush()
		}
		if readErr != nil {
			return
		}
	}
}

func (h *Handlers) doUpstreamHTTP(r *http.Request, session *t3code.Session) (*http.Response, error) {
	upstreamURL, err := url.Parse(session.Origin)
	if err != nil {
		return nil, fmt.Errorf("invalid T3 Code origin: %w", err)
	}
	upstreamURL.Path = stripProxyPrefix(r.URL.Path)
	if r.URL.RawPath != "" {
		upstreamURL.RawPath = stripProxyPrefix(r.URL.RawPath)
	}
	if !isPanelRequest(r) {
		upstreamURL.RawQuery = r.URL.RawQuery
	}

	req, err := http.NewRequestWithContext(r.Context(), r.Method, upstreamURL.String(), r.Body)
	if err != nil {
		return nil, err
	}
	// Without the length, the body goes upstream chunked and T3 Code cannot
	// check an upload's size before reading it.
	req.ContentLength = r.ContentLength
	copyRequestHeaders(req.Header, r.Header)
	// Request uncompressed bodies over loopback so HTML/CSS rewriting works
	// directly without gzip/br decoding overhead.
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cookie", session.CookieHeader())
	req.Header.Set("Origin", session.Origin)
	req.Host = upstreamURL.Host
	if ref := r.Header.Get("Referer"); ref != "" {
		if refURL, parseErr := url.Parse(ref); parseErr == nil {
			refURL.Scheme = upstreamURL.Scheme
			refURL.Host = upstreamURL.Host
			if rest, ok := strings.CutPrefix(refURL.Path, h.effectiveProxyBase()); ok {
				refURL.Path = rest
				if refURL.Path == "" {
					refURL.Path = "/"
				}
			} else {
				refURL.Path = stripProxyPrefix(refURL.Path)
			}
			refURL.RawPath = ""
			req.Header.Set("Referer", refURL.String())
		}
	}

	return h.transport.RoundTrip(req)
}

func (h *Handlers) serveWebSocket(w http.ResponseWriter, r *http.Request) {
	session, err := h.Client.EnsureSession(r.Context(), false)
	if err != nil {
		h.writeProxyError(w, r, "", "session", err)
		return
	}
	upstreamConn, resp, err := h.dialUpstreamWS(r.Context(), r, session)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil && resp != nil && resp.StatusCode == http.StatusUnauthorized {
		h.Client.InvalidateSession(session.CookieValue)
		retrySession, retryErr := h.Client.EnsureSession(r.Context(), true)
		if retryErr == nil {
			var retryResp *http.Response
			upstreamConn, retryResp, err = h.dialUpstreamWS(r.Context(), r, retrySession)
			if retryResp != nil && retryResp.Body != nil {
				_ = retryResp.Body.Close()
			}
		}
	}
	if err != nil {
		slog.Warn("dial upstream T3 Code websocket", "path", r.URL.Path, "err", err)
		http.Error(w, "T3 Code websocket unavailable", http.StatusBadGateway)
		return
	}
	defer func() { _ = upstreamConn.CloseNow() }()
	upstreamConn.SetReadLimit(wsReadLimit)

	// CheckOrigin already compared the browser Origin with Forge's
	// public authority, including trusted reverse proxies and Vite's
	// same-origin dev proxy. coder/websocket compares only the raw Host.
	acceptOpts := &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		CompressionMode:    websocket.CompressionContextTakeover,
	}
	if proto := upstreamConn.Subprotocol(); proto != "" {
		acceptOpts.Subprotocols = []string{proto}
	}
	clientConn, err := websocket.Accept(w, r, acceptOpts)
	if err != nil {
		slog.Warn("accept browser T3 Code websocket", "path", r.URL.Path, "err", err)
		return
	}
	defer func() { _ = clientConn.CloseNow() }()
	clientConn.SetReadLimit(wsReadLimit)

	bridgeWebSockets(r.Context(), clientConn, upstreamConn)
}

func (h *Handlers) dialUpstreamWS(
	ctx context.Context,
	r *http.Request,
	session *t3code.Session,
) (*websocket.Conn, *http.Response, error) {
	u, err := url.Parse(session.Origin)
	if err != nil {
		return nil, nil, err
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return nil, nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	u.Path = stripProxyPrefix(r.URL.Path)
	if r.URL.RawPath != "" {
		u.RawPath = stripProxyPrefix(r.URL.RawPath)
	}
	u.RawQuery = r.URL.RawQuery

	headers := http.Header{}
	headers.Set("Cookie", session.CookieHeader())
	headers.Set("Origin", session.Origin)
	var subprotocols []string
	for _, value := range r.Header.Values("Sec-WebSocket-Protocol") {
		for proto := range strings.SplitSeq(value, ",") {
			if proto = strings.TrimSpace(proto); proto != "" {
				subprotocols = append(subprotocols, proto)
			}
		}
	}
	return websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		Subprotocols:    subprotocols,
		HTTPClient:      h.wsClient,
		HTTPHeader:      headers,
		CompressionMode: websocket.CompressionContextTakeover,
	})
}

func bridgeWebSockets(ctx context.Context, client, upstream *websocket.Conn) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)
	pump := func(from, to *websocket.Conn) {
		defer wg.Done()
		defer cancel()
		for {
			typ, data, err := from.Read(ctx)
			if err != nil {
				return
			}
			if err := to.Write(ctx, typ, data); err != nil {
				return
			}
		}
	}
	go pump(client, upstream)
	go pump(upstream, client)
	wg.Wait()
}

var hopByHopHeaders = map[string]struct{}{
	"Connection":          {},
	"Keep-Alive":          {},
	"Proxy-Authenticate":  {},
	"Proxy-Authorization": {},
	"Te":                  {},
	"Trailer":             {},
	"Transfer-Encoding":   {},
	"Upgrade":             {},
}

func copyRequestHeaders(dst, src http.Header) {
	for k, vals := range src {
		canon := http.CanonicalHeaderKey(k)
		if _, skip := hopByHopHeaders[canon]; skip {
			continue
		}
		// Never leak Forge credentials, cookies, identity, or forwarding
		// headers to T3 Code.
		switch {
		case canon == "Cookie", canon == "Authorization", canon == "Host", canon == "Origin",
			canon == "Referer", canon == "Forwarded",
			strings.HasPrefix(canon, "X-Forwarded-"), strings.HasPrefix(canon, "Tailscale-"):
			continue
		}
		for _, v := range vals {
			dst.Add(canon, v)
		}
	}
}

// t3AppShellFramePolicy is the policy T3 Code serves its app shell with.
const t3AppShellFramePolicy = "frame-ancestors 'none'"

func copyUpstreamHeaders(dst, src http.Header, rewritingBody, appShell bool) {
	for k, vals := range src {
		canon := http.CanonicalHeaderKey(k)
		if _, skip := hopByHopHeaders[canon]; skip {
			continue
		}
		switch {
		case canon == "Set-Cookie":
			continue
		// T3 Code allows any origin to read its API because a browser sends
		// another site no T3 cookie. Through the proxy the reply carries
		// Forge's session, so it must stay same-origin.
		case strings.HasPrefix(canon, "Access-Control-"):
			continue
		}
		switch canon {
		case "X-Frame-Options", "Content-Security-Policy":
			if appShell {
				continue
			}
		case "Content-Length", "Content-Encoding":
			if rewritingBody {
				continue
			}
		}
		for _, v := range vals {
			dst.Add(canon, v)
		}
	}
}

// sessionCheckSignedOut reports whether T3 Code's session check answered that
// the cookie is not signed in. The body is kept for the browser.
func sessionCheckSignedOut(r *http.Request, resp *http.Response) bool {
	if resp.StatusCode != http.StatusOK || stripProxyPrefix(r.URL.Path) != "/api/auth/session" {
		return false
	}
	// Put back what was read, so the browser still gets the whole reply.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), resp.Body), resp.Body}
	if err != nil {
		return false
	}
	var reply struct {
		Authenticated *bool `json:"authenticated"`
	}
	return json.Unmarshal(body, &reply) == nil && reply.Authenticated != nil && !*reply.Authenticated
}

// rewriteLocation keeps redirects inside the proxy. T3 Code redirects to a
// root-relative path or to its own origin.
func rewriteLocation(h http.Header, upstream *url.URL, proxyBase string) {
	location := h.Get("Location")
	if location == "" || upstream == nil {
		return
	}
	target, err := url.Parse(location)
	if err != nil {
		return
	}
	if target.IsAbs() {
		if target.Scheme != upstream.Scheme || target.Host != upstream.Host {
			return
		}
	} else if !strings.HasPrefix(target.Path, "/") || strings.HasPrefix(location, "//") {
		return
	}
	rewritten := url.URL{
		Path:     strings.TrimRight(proxyBase, "/") + target.Path,
		RawQuery: target.RawQuery,
		Fragment: target.Fragment,
	}
	h.Set("Location", rewritten.String())
}

func applyEmbedFrameHeaders(h http.Header) {
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Security-Policy", "frame-ancestors 'self'")
}

// Only the initial chat navigation asks for a panel. Previews, downloads
// and API requests must keep their own responses and framing policies.
func isPanelRequest(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.RawQuery == "forge-embed"
}

func (h *Handlers) writeProxyError(w http.ResponseWriter, r *http.Request, origin, stage string, err error) {
	status := http.StatusBadGateway
	if errors.Is(err, t3code.ErrServerUnavailable) || errors.Is(err, t3code.ErrCLIUnavailable) {
		status = http.StatusServiceUnavailable
	}
	if !isPanelRequest(r) {
		http.Error(w, err.Error(), status)
		return
	}
	failure := t3code.SessionError{Step: stage, Origin: origin}
	if connection, ok := errors.AsType[*t3code.SessionError](err); ok {
		failure = *connection
	}
	switch {
	case errors.Is(err, t3code.ErrCLIUnavailable):
		failure.Step = "cli"
	case errors.Is(err, t3code.ErrUnsupportedProtocol):
		failure.Step = "protocol"
	case failure.Step == "request" && errors.Is(err, context.DeadlineExceeded):
		failure.Step = "timeout"
	}
	h.writePanelError(w, r, status, failure)
}

// The frame's load event hides the response status. Share only discovery
// metadata, never the request URL, cookie, pairing output or response body.
func (h *Handlers) writePanelError(w http.ResponseWriter, r *http.Request, status int, failure t3code.SessionError) {
	path := t3code.RuntimePath(h.Client.Home())
	cli, searched := h.Client.ResolveBinary()
	slog.WarnContext(r.Context(), "T3 Code panel failed",
		"reason", failure.Step, "status", status, "upstream_status", failure.Status,
		"runtime_file", path, "origin", failure.Origin, "cli", cli, "searched", searched)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	applyEmbedFrameHeaders(w.Header())
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html><meta name="forge-t3-error" content="%s" data-status="%d" data-runtime="%s" data-origin="%s" data-cli="%s" data-searched="%s">`,
		html.EscapeString(failure.Step), failure.Status, html.EscapeString(path), html.EscapeString(failure.Origin), html.EscapeString(cli), html.EscapeString(strings.Join(searched, "\n")))
}

var (
	htmlRootAttrRE = regexp.MustCompile(`(\b(?:src|href)\s*=\s*["'])(/[^/"'][^"']*["'])`)
	cssRootURLRE   = regexp.MustCompile(`(url\(\s*["']?)(/[^/"')][^)]*\))`)
	headOpenRE     = regexp.MustCompile(`(?i)<head[^>]*>`)
)

func rewriteHTML(body []byte, proxyBase string) []byte {
	prefix := strings.TrimRight(proxyBase, "/")
	out := htmlRootAttrRE.ReplaceAllFunc(body, func(match []byte) []byte {
		sub := htmlRootAttrRE.FindSubmatch(match)
		if len(sub) != 3 {
			return match
		}
		attrPrefix, pathPart := sub[1], sub[2]
		if bytes.HasPrefix(pathPart, []byte(prefix+"/")) {
			return match
		}
		var buf bytes.Buffer
		buf.Write(attrPrefix)
		buf.WriteString(prefix)
		buf.Write(pathPart)
		return buf.Bytes()
	})
	shim := []byte(buildEmbedShimScript(prefix))
	if loc := headOpenRE.FindIndex(out); loc != nil {
		var buf bytes.Buffer
		buf.Grow(len(out) + len(shim))
		buf.Write(out[:loc[1]])
		buf.Write(shim)
		buf.Write(out[loc[1]:])
		return buf.Bytes()
	}
	return append(shim, out...)
}

func rewriteCSS(body []byte, proxyBase string) []byte {
	prefix := strings.TrimRight(proxyBase, "/")
	return cssRootURLRE.ReplaceAllFunc(body, func(match []byte) []byte {
		sub := cssRootURLRE.FindSubmatch(match)
		if len(sub) != 3 {
			return match
		}
		urlPrefix, pathPart := sub[1], sub[2]
		if bytes.HasPrefix(pathPart, []byte(prefix+"/")) {
			return match
		}
		var buf bytes.Buffer
		buf.Write(urlPrefix)
		buf.WriteString(prefix)
		buf.Write(pathPart)
		return buf.Bytes()
	})
}

//go:embed embed.js
var embedScript string

func buildEmbedShimScript(proxyBase string) string {
	return `<script data-forge-t3-embed="1" data-proxy-base="` + html.EscapeString(proxyBase) + `">` + embedScript + `</script>`
}
