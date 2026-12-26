package platform_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

type sequenceSource struct {
	tokens            []string
	invalidated       int
	invalidatedTokens []string
}

func (s *sequenceSource) Token(context.Context) (string, error) {
	token := s.tokens[0]
	if len(s.tokens) > 1 {
		s.tokens = s.tokens[1:]
	}
	return token, nil
}

func (s *sequenceSource) Invalidate(token string) {
	s.invalidated++
	s.invalidatedTokens = append(s.invalidatedTokens, token)
}

func TestAuthTransportReadsTokenEachRequest(t *testing.T) {
	const token = "rejection-test-token"
	src := &sequenceSource{tokens: []string{"first", token}}
	var auth []string
	var status int
	rt := platform.AuthTransport{
		Source:    src,
		SetHeader: platform.BearerAuthHeader,
		Base: platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			auth = append(auth, req.Header.Get("Authorization"))
			return &http.Response{StatusCode: status, Body: http.NoBody}, nil
		}),
	}
	send := func(method string, code int) {
		t.Helper()
		status = code
		req, err := http.NewRequestWithContext(t.Context(), method, "https://api.example.test", nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}

	send(http.MethodGet, http.StatusOK)
	send(http.MethodGet, http.StatusOK)
	assert.Equal(t, []string{"Bearer first", "Bearer " + token}, auth)

	send(http.MethodPost, http.StatusUnauthorized)
	assert.False(t, platform.TokenRejected(token))
	send(http.MethodGet, http.StatusUnauthorized)
	assert.True(t, platform.TokenRejected(token))
	send(http.MethodGet, http.StatusForbidden)
	assert.True(t, platform.TokenRejected(token))
	send(http.MethodGet, http.StatusFound)
	assert.True(t, platform.TokenRejected(token))
	send(http.MethodGet, http.StatusNotModified)
	assert.False(t, platform.TokenRejected(token))
	send(http.MethodGet, http.StatusUnauthorized)
	assert.True(t, platform.TokenRejected(token))
	send(http.MethodGet, http.StatusOK)
	assert.False(t, platform.TokenRejected(token))
}

func TestRetryOnUnauthorizedInvalidatesAndRetriesOnce(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	src := &sequenceSource{tokens: []string{"old", "new"}}
	var auth []string
	calls := 0
	rt := platform.AuthTransport{
		Source: src,
		Base: platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			auth = append(auth, req.Header.Get("Authorization"))
			status := http.StatusUnauthorized
			if calls == 2 {
				status = http.StatusOK
			}
			return &http.Response{
				StatusCode: status,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
		SetHeader:           platform.BearerAuthHeader,
		RetryOnUnauthorized: true,
	}

	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, "https://api.example.test", nil,
	)
	require.NoError(err)
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		t.Cleanup(func() {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
		})
	}
	require.NoError(err)

	assert.Equal(http.StatusOK, resp.StatusCode)
	assert.Equal(1, src.invalidated)
	assert.Equal([]string{"old"}, src.invalidatedTokens)
	assert.Equal([]string{"Bearer old", "Bearer new"}, auth)
}

func TestRetryOnUnauthorizedDoesNotRetryForbidden(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	src := &sequenceSource{tokens: []string{"old", "new"}}
	calls := 0
	rt := platform.AuthTransport{
		Source: src,
		Base: platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
		SetHeader:           platform.BearerAuthHeader,
		RetryOnUnauthorized: true,
	}

	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, "https://api.example.test", nil,
	)
	require.NoError(err)
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		t.Cleanup(func() {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
		})
	}
	require.NoError(err)

	assert.Equal(http.StatusForbidden, resp.StatusCode)
	assert.Equal(1, calls)
	assert.Equal(0, src.invalidated)
}

func TestRetryOnUnauthorizedReplaysGetBody(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	src := &sequenceSource{tokens: []string{"old", "new"}}
	var bodies []string
	calls := 0
	rt := platform.AuthTransport{
		Source: src,
		Base: platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			body, err := io.ReadAll(req.Body)
			require.NoError(err)
			bodies = append(bodies, string(body))
			status := http.StatusUnauthorized
			if calls == 2 {
				status = http.StatusOK
			}
			return &http.Response{
				StatusCode: status,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
		SetHeader:           platform.BearerAuthHeader,
		RetryOnUnauthorized: true,
	}

	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost, "https://api.example.test",
		strings.NewReader("payload"),
	)
	require.NoError(err)
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		t.Cleanup(func() {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
		})
	}
	require.NoError(err)

	assert.Equal(http.StatusOK, resp.StatusCode)
	assert.Equal([]string{"payload", "payload"}, bodies)
	assert.Equal(1, src.invalidated)
}

func TestRetryOnUnauthorizedDoesNotRetryUnrewindableBody(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	src := &sequenceSource{tokens: []string{"old", "new"}}
	calls := 0
	rt := platform.AuthTransport{
		Source: src,
		Base: platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
		SetHeader:           platform.BearerAuthHeader,
		RetryOnUnauthorized: true,
	}

	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost, "https://api.example.test",
		io.NopCloser(strings.NewReader("payload")),
	)
	require.NoError(err)
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		t.Cleanup(func() {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
		})
	}
	require.NoError(err)

	assert.Equal(http.StatusUnauthorized, resp.StatusCode)
	assert.Equal(1, calls)
	assert.Equal(0, src.invalidated)
}

func TestAuthTransportRejectsRequestOutsideAllowedOrigin(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	src := &sequenceSource{tokens: []string{"secret"}}
	called := false
	rt := platform.AuthTransport{
		Source:        src,
		AllowedOrigin: "https://api.example.test/base/path",
		Base: platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			called = true
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("{}")),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
		SetHeader: platform.BearerAuthHeader,
	}

	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, "https://evil.example.test", nil,
	)
	require.NoError(err)
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		t.Cleanup(func() {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
		})
	}

	require.Error(err)
	assert.Nil(resp)
	assert.False(called)
	assert.Equal([]string{"secret"}, src.tokens)
}

func TestAuthTransportRejectsCrossOriginRedirectBeforeAuth(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	src := &sequenceSource{tokens: []string{"first", "second"}}
	redirected := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected = true
		assert.Empty(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal("Bearer first", r.Header.Get("Authorization"))
		http.Redirect(w, r, target.URL+"/redirected", http.StatusFound)
	}))
	defer origin.Close()

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: platform.AuthTransport{
			Source:        src,
			AllowedOrigin: origin.URL,
			Base:          http.DefaultTransport,
			SetHeader:     platform.BearerAuthHeader,
		},
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL+"/start", nil)
	require.NoError(err)
	resp, err := client.Do(req)

	require.Error(err)
	if resp != nil {
		_ = resp.Body.Close()
	}
	assert.False(redirected)
	assert.Equal([]string{"second"}, src.tokens)
}
