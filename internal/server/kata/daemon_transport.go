package kata

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	katacatalog "go.kenn.io/forge/internal/kata"
	"go.kenn.io/forge/internal/tracing"
)

const (
	kataDaemonReadTimeout  = 20 * time.Second
	maxKataDaemonReadBytes = 128 << 20
)

type kataDaemonReadResult struct {
	status int
	body   []byte
}

// kataDaemonHTTPClient returns the handler's shared client for d so daemon
// reads reuse pooled connections. Local and remote TCP daemons use separate
// proxy policies; each Unix socket gets its own dialer.
func (h *Handler) kataDaemonHTTPClient(d katacatalog.Daemon) (*http.Client, string, error) {
	target, transport, err := kataDaemonProxyTarget(d.URL)
	if err != nil {
		return nil, "", err
	}
	base := strings.TrimSuffix(target.String(), "/")
	key := ""
	if transport != nil {
		key = d.URL
	} else if d.Local {
		key = "local"
	}
	h.daemonClientsMu.Lock()
	defer h.daemonClientsMu.Unlock()
	if client, ok := h.daemonClients[key]; ok {
		return client, base, nil
	}
	if transport == nil {
		transport = kataTCPTransport(d, h.newHTTPTransport)
	}
	client := &http.Client{
		Transport: tracing.HTTPTransport(transport),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	h.daemonClients[key] = client
	return client, base, nil
}

// DefaultDaemonHTTPClient builds a redirect-safe client using the standard
// Kata transport, including Unix-socket targets. Each call owns a new
// transport, so it closes every connection after its response.
func DefaultDaemonHTTPClient(d katacatalog.Daemon) (*http.Client, string, error) {
	target, transport, err := kataDaemonProxyTarget(d.URL)
	if err != nil {
		return nil, "", err
	}
	if transport == nil {
		transport = kataTCPTransport(d, newDefaultKataDaemonTransport)
	}
	transport = disposableKataDaemonTransport(transport)
	return &http.Client{
		Transport: tracing.HTTPTransport(transport),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, strings.TrimSuffix(target.String(), "/"), nil
}

func kataDaemonProxyTarget(target string) (*url.URL, http.RoundTripper, error) {
	parsed, err := url.Parse(target)
	if err != nil {
		return nil, nil, err
	}
	switch parsed.Scheme {
	case "http", "https":
		if strings.TrimSpace(parsed.Hostname()) == "" {
			return nil, nil, errors.New("daemon url must include a host")
		}
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.Fragment = ""
		return parsed, nil, nil
	case "unix":
		if strings.TrimSpace(parsed.Path) == "" {
			return nil, nil, errors.New("daemon url must include a socket path")
		}
		socketPath := parsed.Path
		return &url.URL{Scheme: "http", Host: "kata.invalid"}, &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", socketPath)
			},
			// Close pooled connections to a socket nothing reads any more,
			// such as one dropped from the catalog.
			IdleConnTimeout: 90 * time.Second,
		}, nil
	default:
		return nil, nil, errors.New("daemon url scheme must be http, https, or unix")
	}
}

func kataTCPTransport(d katacatalog.Daemon, factory func() http.RoundTripper) http.RoundTripper {
	transport := factory()
	if tcp, ok := transport.(*http.Transport); ok && d.Local {
		// Never send local credentials through an environment proxy.
		// An interface address can disappear after discovery.
		tcp.Proxy = func(req *http.Request) (*url.URL, error) {
			return nil, katacatalog.ValidateLocalTarget(katacatalog.Daemon{URL: req.URL.String()})
		}
	}
	return transport
}

func newDefaultKataDaemonTransport() http.RoundTripper {
	return (&http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}).Clone()
}

func disposableKataDaemonTransport(transport http.RoundTripper) http.RoundTripper {
	concrete, ok := transport.(*http.Transport)
	if !ok {
		return transport
	}
	owned := concrete.Clone()
	owned.DisableKeepAlives = true
	return owned
}

// kataProjectHTTPClient keeps the daemon read bound when using its generated client.
type kataProjectHTTPClient struct{ client *http.Client }

func (c kataProjectHTTPClient) Do(ctx context.Context, request *http.Request) (*http.Response, error) {
	response, err := c.client.Do(request.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	response.Body = http.MaxBytesReader(nil, response.Body, maxKataDaemonReadBytes)
	return response, nil
}
