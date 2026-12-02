package gitealike

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestIssueTimeline429RetainsRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header string
		wait   time.Duration
	}{
		{name: "future", header: "120", wait: 2 * time.Minute},
		{name: "missing", wait: platform.DefaultThrottle},
		{name: "elapsed", header: "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {tc.header}}, Body: io.NopCloser(strings.NewReader("rate limited")), Request: r}, nil
			})}
			now := time.Now()
			_, _, err := ReadIssueTimelinePage(t.Context(), client, "https://forge.example", platform.RepoRef{Owner: "owner", Name: "repo"}, 3, PageOptions{Page: 1, PageSize: 100})
			err = NewProvider(platform.KindGitea, "forge.example", nil).MapError(err)
			require.ErrorIs(t, err, platform.ErrRateLimited)
			var platformErr *platform.Error
			require.ErrorAs(t, err, &platformErr)
			if tc.wait == 0 {
				assert.Nil(t, platformErr.ResetAt)
				return
			}
			require.NotNil(t, platformErr.ResetAt)
			assert.WithinDuration(t, now.Add(tc.wait), *platformErr.ResetAt, time.Second)
		})
	}
}
