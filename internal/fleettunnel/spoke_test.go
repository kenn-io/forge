package fleettunnel

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDialErrorDropsSplitCharacter(t *testing.T) {
	t.Parallel()
	// The dialer keeps 1024 bytes, which ends inside the emoji.
	body := strings.Repeat("a", 1017) + "👩‍💻"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(hub.Close)
	client, err := NewClient(ClientOptions{
		URL:     hub.URL,
		Header:  func() (http.Header, error) { return http.Header{}, nil },
		Handler: http.NotFoundHandler(),
	})
	require.NoError(t, err)

	_, err = client.runOnce(t.Context())

	require.Error(t, err)
	assert.EqualError(t, err, errors.Unwrap(err).Error()+": "+strings.Repeat("a", 1000))
}
