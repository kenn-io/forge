package kata

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	katacatalog "go.kenn.io/forge/internal/kata"
)

type stopObservingTransport struct {
	started chan struct{}
	ended   chan error
}

func (t *stopObservingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	close(t.started)
	<-r.Context().Done()
	t.ended <- r.Context().Err()
	return nil, r.Context().Err()
}

func TestKataDaemonHealthProbeEndsWhenShutdownStarts(t *testing.T) {
	t.Parallel()
	stop, startShutdown := context.WithCancel(t.Context())
	transport := &stopObservingTransport{started: make(chan struct{}), ended: make(chan error, 1)}
	h := New(Deps{
		Stop:             stop,
		NewHTTPTransport: func() http.RoundTripper { return transport },
	})
	health := make(chan kataDaemonHealth, 1)
	go func() {
		health <- h.kataDaemonHealth("work", katacatalog.Daemon{ID: "work", URL: "http://kata.example.test"}, false)
	}()
	<-transport.started

	startShutdown()

	// A probe still bounded only by its own timeout would end with
	// DeadlineExceeded instead.
	require.ErrorIs(t, <-transport.ended, context.Canceled)
	assert.Equal(t, "down", (<-health).State)
}
