package platform

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
)

func TestUnreachableRecognizesHTTP2GoAway(t *testing.T) {
	type connKey struct{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		conn := r.Context().Value(connKey{}).(net.Conn)
		_ = http2.NewFramer(conn, conn).WriteGoAway(1, http2.ErrCodeInternal, nil)
		_ = conn.Close()
	}))
	server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, connKey{}, conn)
	}
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	resp, err := server.Client().Get(server.URL)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.Error(t, err)
	require.True(t, Unreachable(err), "HTTP/2 GOAWAY error: %T: %v", err, err)
}

func TestUnreachableRecognizesHTTP2StreamReset(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("reset stream")
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	response, err := server.Client().Get(server.URL)
	if err != nil {
		require.True(t, Unreachable(err), "HTTP/2 request error: %T: %v", err, err)
		return
	}
	defer response.Body.Close()
	_, err = io.ReadAll(response.Body)
	require.Error(t, err)
	require.True(t, Unreachable(err), "HTTP/2 body error: %T: %v", err, err)
}

func TestUnreachableRejectsRemoteClientCertificateAlert(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "unexpected success")
	}))
	server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	server.StartTLS()
	defer server.Close()

	response, err := server.Client().Get(server.URL)
	if response != nil {
		defer response.Body.Close()
	}
	require.Error(t, err)
	require.False(t, Unreachable(err), "TLS alert error: %T: %v", err, err)
}

func TestUnreachableIgnoresStreamResetText(t *testing.T) {
	require.False(t, Unreachable(errors.New("stream error: stream ID 1; INTERNAL_ERROR")))
}
