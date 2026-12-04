package hostapi

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCloseUnusedConnsOnShutdownDropsOnlyConnectionsWithoutRequests(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	finishRequest := sync.OnceFunc(func() { close(releaseRequest) })
	t.Cleanup(finishRequest)
	newConns := make(chan struct{}, 2)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(requestStarted)
			<-releaseRequest
			w.WriteHeader(http.StatusOK)
		}),
		ReadHeaderTimeout: 15 * time.Second,
		// The caller's own hook must keep seeing every state.
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				newConns <- struct{}{}
			}
		},
	}
	CloseUnusedConnsOnShutdown(srv)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(err)
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ln.Addr().String()+"/", nil)
	require.NoError(err)
	status := make(chan int, 1)
	go func() {
		resp, err := (&http.Client{Transport: transport}).Do(req)
		if err != nil {
			status <- 0
			return
		}
		_ = resp.Body.Close()
		status <- resp.StatusCode
	}()
	<-requestStarted
	awaitNewConn(t, newConns)
	unused, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", ln.Addr().String())
	require.NoError(err)
	t.Cleanup(func() { _ = unused.Close() })
	awaitNewConn(t, newConns)

	shutdownErr := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		shutdownErr <- srv.Shutdown(ctx)
	}()
	// Without the tracker, net/http keeps this connection open for about
	// five seconds and shutdown waits on it.
	_, err = unused.Read(make([]byte, 1))
	require.True(errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed), "read: %v", err)
	finishRequest()

	require.NoError(<-shutdownErr)
	require.ErrorIs(<-serveErr, http.ErrServerClosed)
	require.Equal(http.StatusOK, <-status, "shutdown dropped a connection serving a request")
}

func awaitNewConn(t *testing.T, newConns <-chan struct{}) {
	t.Helper()
	select {
	case <-newConns:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "the caller's ConnState hook never saw the connection")
	}
}
