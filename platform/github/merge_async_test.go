package github_test

import (
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/github"
)

// fakeAsyncMerge is a GitHub.com merge-async endpoint whose operation
// finishes completeAfter the submission. A zero completeAfter never finishes.
// It records when each request arrives.
type fakeAsyncMerge struct {
	t             *testing.T
	completeAfter time.Duration
	submittedAt   time.Time
	requests      []time.Time
}

// assertPollSpacing checks every gap between consecutive requests: never
// faster than GitHub's documented once a second, never slower than 5s.
func (f *fakeAsyncMerge) assertPollSpacing(t *testing.T) {
	t.Helper()

	for i := 1; i < len(f.requests); i++ {
		gap := f.requests[i].Sub(f.requests[i-1])
		assert.GreaterOrEqual(t, gap, time.Second, "request %d", i)
		assert.LessOrEqual(t, gap, 5*time.Second, "request %d", i)
	}
}

func (f *fakeAsyncMerge) roundTrip(req *http.Request) (*http.Response, error) {
	const operationPath = "/repos/acme/widget/pulls/7/merge-async"
	f.requests = append(f.requests, time.Now())
	status, body := http.StatusOK, `{"status":"pending","details":{"uuid":"operation-id"}}`
	switch {
	case req.Method == http.MethodPut && req.URL.Path == operationPath && f.submittedAt.IsZero():
		f.submittedAt = time.Now()
		status = http.StatusAccepted
	case req.Method == http.MethodGet && req.URL.Path == operationPath+"/operation-id" && !f.submittedAt.IsZero():
		if f.completeAfter > 0 && time.Since(f.submittedAt) >= f.completeAfter {
			body = `{"status":"merged","details":{"message":"Pull request merged.","sha":"merge-sha"}}`
		}
	default:
		assert.Fail(f.t, "unexpected request", "%s %s", req.Method, req.URL.Path)
		status, body = http.StatusNotFound, `{"message":"Not Found"}`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func (f *fakeAsyncMerge) client(t *testing.T) *github.Client {
	t.Helper()

	return asyncMergeClient(t, f.roundTrip)
}

func asyncMergeClient(t *testing.T, roundTrip platform.RoundTripFunc) *github.Client {
	t.Helper()

	httpClient := &http.Client{Transport: roundTrip}
	client, err := github.NewClient(github.ClientConfig{
		Host: "github.com", Read: httpClient, Write: httpClient, Notifications: httpClient,
		Clock: time.Now,
	})
	require.NoError(t, err)
	return client
}

func TestMergeAsyncReportsCompletionWithinOnePollInterval(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		completeAfter time.Duration
		maxLag        time.Duration
	}{
		{"one second", time.Second, 0},
		{"a few seconds", 2400 * time.Millisecond, 1210 * time.Millisecond},
		{"ten seconds", 10 * time.Second, 2 * time.Second},
		{"three minutes", 3 * time.Minute, 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				assert := assert.New(t)
				fake := &fakeAsyncMerge{t: t, completeAfter: tc.completeAfter}

				result, err := fake.client(t).MergePullRequest(
					t.Context(), "acme", "widget", 7, "title", "message", "squash", "head", false,
				)
				require.NoError(t, err)
				assert.True(result.GetMerged())
				assert.Equal("merge-sha", result.GetSHA())

				lag := time.Since(fake.submittedAt) - tc.completeAfter
				assert.GreaterOrEqual(lag, time.Duration(0))
				assert.LessOrEqual(lag, tc.maxLag, "merge noticed too late")
				fake.assertPollSpacing(t)
			})
		})
	}
}

func TestMergeAsyncGivesUpAfterFourMinutes(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		assert := assert.New(t)
		fake := &fakeAsyncMerge{t: t}

		result, err := fake.client(t).MergePullRequest(
			t.Context(), "acme", "widget", 7, "title", "message", "squash", "head", false,
		)
		assert.Nil(result)
		require.ErrorContains(t, err, "GitHub did not finish the request within 4m0s")

		elapsed := time.Since(fake.submittedAt)
		assert.GreaterOrEqual(elapsed, 4*time.Minute)
		assert.LessOrEqual(elapsed, 4*time.Minute+5*time.Second)
		fake.assertPollSpacing(t)
		// The submission plus at most 60 polls: polling every second would
		// spend 240 requests of the hourly limit on a merge that never finishes.
		assert.LessOrEqual(len(fake.requests), 61)
	})
}

func TestEnqueueWithRequestAlreadyPendingOnGitHub(t *testing.T) {
	t.Parallel()

	const refusal = "GitHub is still working on an earlier request to merge or queue this pull request"
	for _, tc := range []struct {
		name          string
		pendingAction string
		pendingHead   string
		outcome       string
		wantErr       string
		wantRequests  []string
	}{
		{
			name:          "same queue request is followed until queued",
			pendingAction: "merge_queue", pendingHead: "reviewed-head",
			outcome:      `{"status":"enqueued","details":{"message":"Pull request was added to the merge queue."}}`,
			wantRequests: []string{"PUT merge-async", "GET earlier-op"},
		},
		{
			name:          "same queue request reports why it failed",
			pendingAction: "merge_queue", pendingHead: "reviewed-head",
			outcome:      `{"status":"failed","details":{"message":"Required checks have not passed."}}`,
			wantErr:      "Required checks have not passed.",
			wantRequests: []string{"PUT merge-async", "GET earlier-op"},
		},
		{
			name:          "queue request for another commit is refused",
			pendingAction: "merge_queue", pendingHead: "older-head",
			wantErr:      refusal,
			wantRequests: []string{"PUT merge-async"},
		},
		{
			name:          "direct merge is refused",
			pendingAction: "direct_merge", pendingHead: "reviewed-head",
			wantErr:      refusal,
			wantRequests: []string{"PUT merge-async"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				assert := assert.New(t)
				var requests []string
				client := asyncMergeClient(t, func(req *http.Request) (*http.Response, error) {
					requests = append(requests, req.Method+" "+path.Base(req.URL.Path))
					status, body := http.StatusOK, tc.outcome
					if req.Method == http.MethodPut {
						status = http.StatusConflict
						body = fmt.Sprintf(`{"status":"pending","details":{
							"message":"A merge request already exists for this pull request.",
							"uuid":"earlier-op","merge_method":"default",
							"merge_action":%q,"expected_head_sha":%q}}`, tc.pendingAction, tc.pendingHead)
					}
					return &http.Response{
						StatusCode: status,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(body)),
						Request:    req,
					}, nil
				})

				result, err := client.EnqueuePullRequest(t.Context(), "acme", "widget", 7, "reviewed-head")
				if tc.wantErr == "" {
					require.NoError(t, err)
					assert.True(result.Queued)
				} else {
					require.ErrorContains(t, err, tc.wantErr)
					assert.False(result.Queued)
				}
				assert.Equal(tc.wantRequests, requests)
			})
		})
	}
}
