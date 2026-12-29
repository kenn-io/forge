package daemonclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
)

func TestRemoteOriginAndTrust(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		assert.Fail(t, "contacted another origin")
	}))
	t.Cleanup(other.Close)
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/forge/custom":
			assert.Equal(t, "Basic caller", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusNoContent)
		case "/forge/redirect":
			assert.Equal(t, "Bearer test", r.Header.Get("Authorization"))
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		default:
			assert.Fail(t, "unexpected path", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	pin := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	cfg := config.Remote{URL: srv.URL + "/forge/", Token: "test", Certificate: pin}
	client, err := NewRemote(cfg, "", 0)
	require.NoError(t, err)
	request := func(target string) *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		require.NoError(t, err)
		return req
	}
	req := request(srv.URL + "/forge/redirect")
	resp, err := client.Client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
	assert.Empty(t, req.Header.Get("Authorization"))
	req = request(srv.URL + "/forge/custom")
	req.Header.Set("Authorization", "Basic caller")
	resp, err = client.Client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)

	spoof := request(srv.URL + "/forge/custom")
	spoof.Host = "elsewhere.example.test"
	for _, req := range []*http.Request{
		spoof, request(other.URL + "/forge/custom"), request(strings.Replace(srv.URL, "https:", "http:", 1) + "/forge/custom"),
		request(srv.URL + "/forge%2Fother"), request(srv.URL + "/forge-other"), request(srv.URL + "/forge/%2e%2e/other"), request(srv.URL + "/forge/a%2F..%2Fother"),
	} {
		resp, err := client.Client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		require.ErrorContains(t, err, "outside configured remote")
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	wrong := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	for _, certificate := range []string{"", wrong} {
		cfg.Certificate = certificate
		untrusted, err := NewRemote(cfg, "", 0)
		require.NoError(t, err)
		resp, err := untrusted.Client.Do(request(srv.URL + "/forge/redirect"))
		if resp != nil {
			_ = resp.Body.Close()
		}
		require.ErrorAs(t, err, new(x509.UnknownAuthorityError))
	}
	assert.Equal(t, int32(2), calls.Load())
}

func TestCredentialProviderRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		p := credentialProvider{fetch: func(ctx context.Context) ([]byte, error) {
			n := calls.Add(1)
			select {
			case <-release:
				return fmt.Appendf(nil, `{"version":1,"token":"token-%d","expires_at":%q}`, n, time.Now().Add(time.Minute).Format(time.RFC3339)), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		// Start one renewal, then join it from independent callers before
		// canceling the request that started it.
		first, cancelFirst := context.WithCancel(t.Context())
		firstDone := make(chan error, 1)
		go func() {
			_, err := p.get(first)
			firstDone <- err
		}()
		synctest.Wait()
		results := make(chan string, 4)
		for range cap(results) {
			go func() {
				lease, err := p.get(t.Context())
				if err != nil {
					results <- err.Error()
					return
				}
				results <- lease.token
			}()
		}
		synctest.Wait()
		assert.Equal(t, int32(1), calls.Load())
		cancelFirst()
		require.ErrorIs(t, <-firstDone, context.Canceled)
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := p.get(canceled)
		require.ErrorIs(t, err, context.Canceled)
		close(release)
		for range cap(results) {
			assert.Equal(t, "token-1", <-results)
		}
		time.Sleep(40 * time.Second)
		lease, err := p.get(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "token-1", lease.token)
		time.Sleep(15 * time.Second)
		lease, err = p.get(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "token-2", lease.token)
	})
}

func TestCredentialProviderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := credentialProvider{fetch: func(ctx context.Context) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		start := time.Now()
		_, err := p.get(t.Context())
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, time.Minute, time.Since(start))
	})
}

func TestCredentialProviderRejectsInvalidResponse(t *testing.T) {
	for _, reply := range []string{
		`{"version":2,"token":"secret"}`, `{"version":1,"token":""}`,
		`{"version":1,"token":"secret\nvalue"}`, `{"version":1,"token":"secret"} {}`,
		`{"version":1,"token":"secret","expires_at":"bad"}`,
		`{"version":1,"token":"secret","expires_at":null}`,
		`{"version":1,"token":"secret","expires_at":"2001-01-01T00:00:00Z"}`,
	} {
		p := credentialProvider{fetch: func(context.Context) ([]byte, error) { return []byte(reply), nil }}
		_, err := p.get(t.Context())
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "secret")
	}
}

func TestRemote401InvalidatesOnlyRejectedLease(t *testing.T) {
	var calls, leases atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/pending":
			close(entered)
			<-release
			w.WriteHeader(http.StatusUnauthorized)
		case "/reject":
			w.WriteHeader(http.StatusUnauthorized)
		case "/own":
			assert.Equal(t, "Bearer other", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
		default:
			assert.Equal(t, "Bearer same-token", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)
	client, err := NewRemote(config.Remote{URL: server.URL}, "", 0)
	require.NoError(t, err)
	client.Client.Transport.(*remoteTransport).provider = &credentialProvider{fetch: func(context.Context) ([]byte, error) {
		leases.Add(1)
		return []byte(`{"version":1,"token":"same-token"}`), nil
	}}
	post := func(path string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, nil)
		if err != nil {
			assert.Fail(t, "post failed", "%v", err)
			return 0
		}
		if path == "/own" {
			req.Header.Set("Authorization", "Bearer other")
		}
		resp, err := client.Client.Do(req)
		if err != nil {
			assert.Fail(t, "post failed", "%v", err)
			return 0
		}
		assert.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}
	done := make(chan int, 1)
	go func() { done <- post("/pending") }()
	<-entered
	assert.Equal(t, 401, post("/reject"))
	assert.Equal(t, 204, post("/accepted"))
	assert.Equal(t, int32(2), leases.Load())
	close(release)
	assert.Equal(t, 401, <-done)
	assert.Equal(t, 401, post("/own"))
	assert.Equal(t, 204, post("/accepted"))
	assert.Equal(t, int32(2), leases.Load())
	assert.Equal(t, int32(5), calls.Load())
}

func TestCredentialHelper(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil || !assert.JSONEq(t, `{"version":1,"endpoint":"https://forge.example.test"}`, string(input)) ||
		os.Getenv("FORGE_TEST_HELPER_HOME") != "custom-home" {
		os.Exit(2)
	}
	_, _ = fmt.Fprintln(os.Stderr, "sensitive helper output")
	switch os.Args[len(os.Args)-1] {
	case "one literal $argument":
		_, _ = fmt.Print(`{"version":1,"token":"ok"}`)
	case "transient":
		os.Exit(1)
	case "oversized":
		_, _ = fmt.Print(strings.Repeat("x", (16<<10)+1))
	default:
		os.Exit(2)
	}
	os.Exit(0)
}

func TestCredentialHelperProtocol(t *testing.T) {
	exe, err := os.Executable()
	require.NoError(t, err)
	t.Setenv("FORGE_TEST_HELPER_HOME", "custom-home")
	for arg, problem := range map[string]string{
		"one literal $argument": "", "transient": "transient", "permanent": "configuration error", "oversized": "16 KiB",
	} {
		out, err := runProvider(t.Context(), config.Remote{URL: "https://forge.example.test", CredentialProvider: []string{exe, "-test.run=^TestCredentialHelper$", "--", arg}})
		if problem == "" {
			require.NoError(t, err)
			assert.JSONEq(t, `{"version":1,"token":"ok"}`, string(out))
		} else {
			require.ErrorContains(t, err, problem)
			assert.NotContains(t, err.Error(), "sensitive")
		}
	}
}

func TestRemotePlainHTTPRejectsCredentials(t *testing.T) {
	const target = "http://192.0.2.1"
	_, err := NewRemote(config.Remote{URL: target, Token: "test"}, "", 0)
	require.ErrorContains(t, err, "allow_insecure")
	_, err = NewRemote(config.Remote{URL: target, Token: "test", AllowInsecure: true}, "", 0)
	require.NoError(t, err)
}
