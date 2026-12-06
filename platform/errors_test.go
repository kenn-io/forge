package platform

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
)

func TestUnreachableRecognizesHTTP2GoAway(t *testing.T) {
	rawListener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	listener, ok := rawListener.(*net.TCPListener)
	require.True(t, ok)
	defer listener.Close()

	// Serve HTTP/2 directly on one goroutine so the initial SETTINGS frame is
	// always written before GOAWAY, and half-close the write side before
	// draining so the client reads GOAWAY + EOF instead of an early TCP reset.
	serverErr := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.AcceptTCP()
		if acceptErr != nil {
			serverErr <- acceptErr
			return
		}
		defer conn.Close()

		framer := http2.NewFramer(conn, conn)
		if err := framer.WriteSettings(); err != nil {
			serverErr <- err
			return
		}
		preface := make([]byte, len(http2.ClientPreface))
		if _, err := io.ReadFull(conn, preface); err != nil {
			serverErr <- err
			return
		}
		var streamID uint32
		for streamID == 0 {
			frame, err := framer.ReadFrame()
			if err != nil {
				serverErr <- err
				return
			}
			if headers, ok := frame.(*http2.HeadersFrame); ok {
				streamID = headers.StreamID
			}
		}
		if err := framer.WriteGoAway(streamID, http2.ErrCodeInternal, nil); err != nil {
			serverErr <- err
			return
		}
		if err := conn.CloseWrite(); err != nil {
			serverErr <- err
			return
		}
		_, _ = io.Copy(io.Discard, conn)
		serverErr <- nil
	}()

	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: &protocols}
	defer transport.CloseIdleConnections()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+listener.Addr().String(), nil)
	require.NoError(t, err)

	client := &http.Client{Transport: transport}
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	transport.CloseIdleConnections()
	_ = listener.Close()

	require.NoError(t, <-serverErr)
	require.Error(t, err)
	require.ErrorContains(t, err, "server sent GOAWAY")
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
