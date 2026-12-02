package platform

import (
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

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
