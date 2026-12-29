package daemonclient

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/tracing"
)

// NewRemote binds one HTTP client and its credentials to a Forge base URL.
// An explicit server may use URL basic auth or anonymous HTTP, as before.
func NewRemote(remote config.Remote, configPath string, timeout time.Duration) (*Client, error) {
	u, err := url.Parse(remote.URL)
	if err != nil {
		return nil, errors.New("invalid remote URL")
	}
	secret := remote.Secret(configPath)
	anonymousHTTP := u.Scheme == "http" && !remote.AllowInsecure && !config.IsLoopbackHostname(u.Hostname())
	if u.User != nil {
		if !secret.IsZero() || remote.CredentialProvider != nil {
			return nil, errors.New("cannot combine URL credentials and a bearer token")
		}
		// net/http already supplies Basic auth for explicit URLs.
		clean := *u
		clean.User = nil
		remote.URL = clean.String()
	} else if anonymousHTTP && secret.IsZero() && remote.CredentialProvider == nil {
		remote.AllowInsecure = true
	}
	if err := remote.Validate(); err != nil {
		return nil, err
	}

	base := http.DefaultTransport.(*http.Transport).Clone() //nolint:forbidigo // wrap this dedicated transport with tracing below
	if remote.Certificate != "" {
		pool, err := remote.CertificatePool()
		if err != nil {
			return nil, err
		}
		base.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	}
	transport := &remoteTransport{base: tracing.HTTPTransport(base), target: u, anonymousHTTP: anonymousHTTP}
	if remote.CredentialProvider != nil {
		transport.provider = &credentialProvider{fetch: func(ctx context.Context) ([]byte, error) {
			return runProvider(ctx, remote)
		}}
	} else if !secret.IsZero() {
		token, err := secret.Resolve()
		if err != nil {
			return nil, err
		}
		if err := config.ValidateRemoteToken(token.Value); err != nil {
			return nil, err
		}
		transport.token = token.Value
	}
	return &Client{
		BaseURL: strings.TrimRight(u.String(), "/"),
		Client: &http.Client{
			Timeout:       timeout,
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

type remoteTransport struct {
	base          http.RoundTripper
	target        *url.URL
	token         string
	provider      *credentialProvider
	anonymousHTTP bool
}

func (t *remoteTransport) accepts(req *http.Request) bool {
	u := req.URL
	if u.Opaque != "" || u.Scheme != t.target.Scheme || !strings.EqualFold(u.Host, t.target.Host) ||
		(req.Host != "" && !strings.EqualFold(req.Host, t.target.Host)) {
		return false
	}
	prefix := strings.TrimSuffix(t.target.EscapedPath(), "/")
	if path := u.EscapedPath(); path != prefix && !strings.HasPrefix(path, prefix+"/") {
		return false
	}
	for part := range strings.SplitSeq(u.Path, "/") {
		if part == "." || part == ".." || strings.ContainsRune(part, '\\') {
			return false
		}
	}
	return true
}

func hasAuthorization(header http.Header) bool {
	for key := range header {
		if strings.EqualFold(key, "Authorization") {
			return true
		}
	}
	return false
}

func (t *remoteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	reject := func(err error) (*http.Response, error) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	if !t.accepts(req) {
		return reject(errors.New("request outside configured remote origin or base path"))
	}
	if hasAuthorization(req.Header) {
		if t.anonymousHTTP {
			return reject(errors.New("remote: credentials require HTTPS or allow_insecure"))
		}
		return t.base.RoundTrip(req)
	}
	token := t.token
	var lease *credentialLease
	if t.provider != nil {
		var err error
		lease, err = t.provider.get(req.Context())
		if err != nil {
			return reject(err)
		}
		token = lease.token
	}
	if token != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := t.base.RoundTrip(req)
	if lease != nil && resp != nil && resp.StatusCode == http.StatusUnauthorized {
		t.provider.invalidate(lease)
	}
	return resp, err
}
