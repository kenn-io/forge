package gitealike

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMergeRejectionDetails(t *testing.T) {
	for body, reason := range map[string]string{`{"message":"locked"}`: "locked", `{"url":"internal"}`: "", "<html>proxy</html>": ""} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		url := server.URL + "/api/v1/repos/org/repo/pulls/1/merge"
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, nil)
		require.NoError(t, err)
		transport := &MergeRejectionCaptureTransport{Capture: NewMergeRejectionCapture()}
		resp, err := transport.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		var failure *HTTPError
		require.ErrorAs(t, MergeRejectionError(transport.Capture.Take(), 0), &failure)
		assert.Equal(t, reason, failure.Message)
		assert.EqualError(t, failure.ErrorWithBody(), "POST "+url+": 403")
	}
}
