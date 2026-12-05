package github

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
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

func newAutoMergeTestClient(t *testing.T, mutationResponse string) (*Client, *[]graphQLRequest) {
	t.Helper()
	var requests []graphQLRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req graphQLRequest
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests = append(requests, req)
		w.Header().Set("Content-Type", "application/json")
		if len(requests) == 1 {
			_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequest":{"id":"PR_node"}}}}`))
			return
		}
		_, _ = w.Write([]byte(mutationResponse))
	}))
	t.Cleanup(srv.Close)
	return &Client{
		now:             time.Now,
		graphQLContext:  func(ctx context.Context) context.Context { return ctx },
		httpClient:      srv.Client(),
		graphQLEndpoint: srv.URL,
	}, &requests
}

// newDotComAutoMergeTestClient is a github.com client whose GraphQL endpoint
// answers the first request, the state read, with state and every later one
// with mutationResponse.
func newDotComAutoMergeTestClient(t *testing.T, state, mutationResponse string) (*Client, *[]graphQLRequest) {
	t.Helper()
	var requests []graphQLRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req graphQLRequest
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests = append(requests, req)
		w.Header().Set("Content-Type", "application/json")
		if len(requests) == 1 {
			_, _ = io.WriteString(w, state)
			return
		}
		_, _ = io.WriteString(w, mutationResponse)
	}))
	t.Cleanup(srv.Close)
	return &Client{
		now:             time.Now,
		platformHost:    "github.com",
		graphQLContext:  func(ctx context.Context) context.Context { return ctx },
		httpClient:      srv.Client(),
		graphQLEndpoint: srv.URL,
	}, &requests
}

// GitHub refuses auto-merge for a pull request in a native stack unless the
// mutation includes the stack ("Auto-merge is not supported for stacked pull
// requests"), and reports the stack's request on every pull request it covers.
func TestStackedPullRequestAutoMergeIncludesTheStack(t *testing.T) {
	const (
		stackedOff = `{"data":{"repository":{"autoMergeAllowed":true,"pullRequest":{"id":"PR_node","mergeStateStatus":"BLOCKED","stack":{"number":3},"autoMergeRequest":null,"stackAutoMergeRequest":null}}}}`
		// A pull request below the one auto-merge was enabled on.
		coveredBelow = `{"data":{"repository":{"autoMergeAllowed":true,"pullRequest":{"id":"PR_node","mergeStateStatus":"BLOCKED","stack":{"number":3},"autoMergeRequest":null,"stackAutoMergeRequest":{"enabledAt":"2026-11-04T12:00:00Z"}}}}}`
		unstackedOff = `{"data":{"repository":{"autoMergeAllowed":true,"pullRequest":{"id":"PR_node","mergeStateStatus":"BLOCKED","stack":null,"autoMergeRequest":null,"stackAutoMergeRequest":null}}}}`
		unstackedOn  = `{"data":{"repository":{"autoMergeAllowed":true,"pullRequest":{"id":"PR_node","mergeStateStatus":"BLOCKED","stack":null,"autoMergeRequest":{"enabledAt":"2026-11-04T12:00:00Z"},"stackAutoMergeRequest":null}}}}`
		enabled      = `{"data":{"enablePullRequestAutoMerge":{"pullRequest":{"autoMergeRequest":{"enabledAt":"2026-11-04T12:00:00Z"}}}}}`
		disabled     = `{"data":{"disablePullRequestAutoMerge":{"pullRequest":{"autoMergeRequest":null}}}}`
	)

	t.Run("state of a pull request the stack request covers", func(t *testing.T) {
		c, requests := newDotComAutoMergeTestClient(t, coveredBelow, "")
		state, err := c.PullRequestAutoMergeState(t.Context(), "acme", "widget", 6)
		require.NoError(t, err)
		assert.Equal(t, platform.AutoMergeState{RepositoryAllows: true, Enabled: true}, state)
		assert.Contains(t, (*requests)[0].Query, "autoMergeRequest(includeStack: true)")
	})

	t.Run("enable in a stack", func(t *testing.T) {
		c, requests := newDotComAutoMergeTestClient(t, stackedOff, enabled)
		require.NoError(t, c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "", "", "squash", "head-sha"))
		require.Len(t, *requests, 2)
		assert.Contains(t, (*requests)[1].Query, "includeStack: true}")
		assert.Equal(t, "PR_node", (*requests)[1].Variables["pullRequestId"])
		assert.Equal(t, "head-sha", (*requests)[1].Variables["expectedHeadOid"])
	})

	t.Run("enable outside a stack", func(t *testing.T) {
		c, requests := newDotComAutoMergeTestClient(t, unstackedOff, enabled)
		require.NoError(t, c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "", "", "squash", "head-sha"))
		require.Len(t, *requests, 2)
		assert.NotContains(t, (*requests)[1].Query, "includeStack")
	})

	t.Run("enable on a pull request the stack request already covers", func(t *testing.T) {
		c, requests := newDotComAutoMergeTestClient(t, coveredBelow, "")
		require.NoError(t, c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 6, "", "", "squash", ""))
		assert.Len(t, *requests, 1, "auto-merge already on sends no mutation")
	})

	t.Run("disable from a pull request the stack request covers", func(t *testing.T) {
		c, requests := newDotComAutoMergeTestClient(t, coveredBelow, disabled)
		require.NoError(t, c.DisablePullRequestAutoMerge(t.Context(), "acme", "widget", 6))
		require.Len(t, *requests, 2)
		assert.Contains(t, (*requests)[1].Query, "disablePullRequestAutoMerge(input: {pullRequestId: $pullRequestId, includeStack: true})")
	})

	t.Run("disable outside a stack", func(t *testing.T) {
		c, requests := newDotComAutoMergeTestClient(t, unstackedOn, disabled)
		require.NoError(t, c.DisablePullRequestAutoMerge(t.Context(), "acme", "widget", 7))
		require.Len(t, *requests, 2)
		assert.NotContains(t, (*requests)[1].Query, "includeStack")
	})
}

// A github.com credential whose schema lacks native stacks still reads
// auto-merge, so deferral and cancel keep working for its pull requests.
func TestAutoMergeStateFallsBackWhenTheSchemaRejectsStackFields(t *testing.T) {
	c, requests := newDotComAutoMergeTestClient(t,
		`{"errors":[{"message":"Field 'stack' doesn't exist on type 'PullRequest'"}]}`,
		`{"data":{"repository":{"autoMergeAllowed":true,"pullRequest":{"id":"PR_node","mergeStateStatus":"BLOCKED","autoMergeRequest":{"enabledAt":"2026-11-04T12:00:00Z"}}}}}`)

	state, err := c.PullRequestAutoMergeState(t.Context(), "acme", "widget", 7)
	require.NoError(t, err)
	assert.Equal(t, platform.AutoMergeState{RepositoryAllows: true, Enabled: true}, state)
	require.Len(t, *requests, 2)
	assert.Equal(t, pullRequestAutoMergeStateQuery, (*requests)[1].Query)
}

// Any other error from the stack-aware read is not a missing schema, so it
// fails the read instead of retrying.
func TestAutoMergeStateKeepsOtherErrorsFromTheStackRead(t *testing.T) {
	c, requests := newDotComAutoMergeTestClient(t,
		`{"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`, "")

	_, err := c.PullRequestAutoMergeState(t.Context(), "acme", "widget", 7)
	require.ErrorContains(t, err, "Resource not accessible")
	assert.Len(t, *requests, 1)
}

// Enterprise Server has no native stacks, and its schema rejects the fields
// that read them.
func TestEnterpriseServerAutoMergeStateDoesNotAskAboutStacks(t *testing.T) {
	c, requests := newAutoMergeTestClient(t, "")
	c.platformHost = "ghe.example.com"
	_, err := c.PullRequestAutoMergeState(t.Context(), "acme", "widget", 7)
	require.NoError(t, err)
	assert.NotContains(t, (*requests)[0].Query, "stack")
	assert.NotContains(t, (*requests)[0].Query, "includeStack")
}

func TestEnablePullRequestAutoMergeSendsMergeChoices(t *testing.T) {
	require := require.New(t)
	c, requests := newAutoMergeTestClient(t,
		`{"data":{"enablePullRequestAutoMerge":{"pullRequest":{"autoMergeRequest":{"enabledAt":"2026-11-04T12:00:00Z"}}}}}`)

	err := c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "Title", "Body", "squash", "head-sha")
	require.NoError(err)

	require.Len(*requests, 2)
	assert.Equal(t, map[string]any{
		"pullRequestId":   "PR_node",
		"mergeMethod":     "SQUASH",
		"commitHeadline":  "Title",
		"commitBody":      "Body",
		"expectedHeadOid": "head-sha",
	}, (*requests)[1].Variables)
}

func TestEnablePullRequestAutoMergeOmitsDefaultMessage(t *testing.T) {
	require := require.New(t)
	c, requests := newAutoMergeTestClient(t,
		`{"data":{"enablePullRequestAutoMerge":{"pullRequest":{"autoMergeRequest":{"enabledAt":"2026-11-04T12:00:00Z"}}}}}`)

	err := c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "", "", "merge", "")
	require.NoError(err)

	require.Len(*requests, 2)
	vars := (*requests)[1].Variables
	assert.Equal(t, "MERGE", vars["mergeMethod"])
	assert.Nil(t, vars["commitHeadline"])
	assert.Nil(t, vars["commitBody"])
	assert.Nil(t, vars["expectedHeadOid"])
}

func TestEnablePullRequestAutoMergeReportsRefusalAsConflict(t *testing.T) {
	// The error GitHub returned for a merged pull request, observed live.
	c, _ := newAutoMergeTestClient(t,
		`{"data":{"enablePullRequestAutoMerge":null},"errors":[{"type":"UNPROCESSABLE","path":["enablePullRequestAutoMerge"],"message":"Pull request Pull request is already merged"}]}`)

	err := c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "", "", "merge", "head-sha")
	require.ErrorContains(t, err, "Pull request is already merged")
	require.ErrorIs(t, err, &platform.Error{Code: platform.ErrCodeConflict}, "GitHub's refusal reaches the user as a conflict")
}

func TestEnablePullRequestAutoMergeExecutionErrorLeavesOutcomeUnknown(t *testing.T) {
	// GraphQL can return a null field with an error after the mutation ran,
	// for example when resolving its payload fails.
	c, _ := newAutoMergeTestClient(t,
		`{"data":{"enablePullRequestAutoMerge":null},"errors":[{"path":["enablePullRequestAutoMerge","pullRequest"],"message":"Something went wrong while executing your query."}]}`)

	err := c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "", "", "merge", "head-sha")
	require.Error(t, err)
	require.NotErrorIs(t, err, &platform.Error{Code: platform.ErrCodeConflict},
		"an execution error does not prove GitHub left auto-merge off")
}

func TestEnablePullRequestAutoMergeAcceptsAutoMergeAlreadyOn(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequest":{"id":"PR_node","autoMergeRequest":{"enabledAt":"2026-11-04T12:00:00Z"}}}}}`))
	}))
	t.Cleanup(srv.Close)
	c := &Client{
		now:             time.Now,
		graphQLContext:  func(ctx context.Context) context.Context { return ctx },
		httpClient:      srv.Client(),
		graphQLEndpoint: srv.URL,
	}

	err := c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "", "", "merge", "head-sha")
	require.NoError(t, err)
	assert.Equal(t, 1, requests, "a retry after a lost answer finds auto-merge on and sends no second mutation")
}

func TestEnablePullRequestAutoMergeTrustsAcceptanceBesideErrors(t *testing.T) {
	c, _ := newAutoMergeTestClient(t,
		`{"data":{"enablePullRequestAutoMerge":{"pullRequest":{"autoMergeRequest":{"enabledAt":"2026-11-04T12:00:00Z"}}}},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible"}]}`)

	err := c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "", "", "merge", "head-sha")
	require.NoError(t, err)
}

func TestEnablePullRequestAutoMergeFailedReadIsNotARefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream timeout", http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	c := &Client{
		now:             time.Now,
		graphQLContext:  func(ctx context.Context) context.Context { return ctx },
		httpClient:      srv.Client(),
		graphQLEndpoint: srv.URL,
	}

	err := c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "", "", "merge", "head-sha")
	require.Error(t, err)
	require.NotErrorIs(t, err, &platform.Error{Code: platform.ErrCodeConflict},
		"a failed read says nothing about an auto-merge an earlier attempt may have enabled")
}

func TestEnablePullRequestAutoMergeLostAnswerIsNotARefusal(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequest":{"id":"PR_node"}}}}`))
			return
		}
		http.Error(w, "upstream timeout", http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	c := &Client{
		now:             time.Now,
		graphQLContext:  func(ctx context.Context) context.Context { return ctx },
		httpClient:      srv.Client(),
		graphQLEndpoint: srv.URL,
	}

	err := c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "", "", "merge", "head-sha")
	require.Error(t, err)
	require.NotErrorIs(t, err, &platform.Error{Code: platform.ErrCodeConflict},
		"GitHub may have enabled auto-merge before the response was lost")
}

func TestPullRequestAutoMergeStateReadsSettingAndRequest(t *testing.T) {
	tests := []struct {
		name string
		body string
		want platform.AutoMergeState
	}{
		{
			name: "allowed and off",
			body: `{"data":{"repository":{"autoMergeAllowed":true,"pullRequest":{"id":"PR_node","autoMergeRequest":null}}}}`,
			want: platform.AutoMergeState{RepositoryAllows: true},
		},
		{
			name: "disallowed",
			body: `{"data":{"repository":{"autoMergeAllowed":false,"pullRequest":{"id":"PR_node","autoMergeRequest":null}}}}`,
			want: platform.AutoMergeState{},
		},
		{
			name: "mergeable now, so GitHub would refuse",
			body: `{"data":{"repository":{"autoMergeAllowed":true,"pullRequest":{"id":"PR_node","mergeStateStatus":"UNSTABLE","autoMergeRequest":null}}}}`,
			want: platform.AutoMergeState{RepositoryAllows: true, MergeableNow: true},
		},
		{
			name: "allowed and waiting on required checks",
			body: `{"data":{"repository":{"autoMergeAllowed":true,"pullRequest":{"id":"PR_node","mergeStateStatus":"BLOCKED","autoMergeRequest":null}}}}`,
			want: platform.AutoMergeState{RepositoryAllows: true},
		},
		{
			name: "on",
			body: `{"data":{"repository":{"autoMergeAllowed":true,"pullRequest":{"id":"PR_node","autoMergeRequest":{"enabledAt":"2026-11-04T12:00:00Z"}}}}}`,
			want: platform.AutoMergeState{RepositoryAllows: true, Enabled: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(srv.Close)
			c := &Client{
				now:             time.Now,
				graphQLContext:  func(ctx context.Context) context.Context { return ctx },
				httpClient:      srv.Client(),
				graphQLEndpoint: srv.URL,
			}

			state, err := c.PullRequestAutoMergeState(t.Context(), "acme", "widget", 7)
			require.NoError(t, err)
			assert.Equal(t, tt.want, state)
		})
	}
}

// bearerTransport sends every request as one credential.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

// newSplitCredentialClient reads as the sync App and writes as the user, as
// a split-auth host does; answer serves each request by its credential.
func newSplitCredentialClient(t *testing.T, answer func(token string, w http.ResponseWriter, r *http.Request)) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		answer(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), w, r)
	}))
	t.Cleanup(srv.Close)
	return &Client{
		now:             time.Now,
		graphQLContext:  func(ctx context.Context) context.Context { return ctx },
		httpClient:      &http.Client{Transport: bearerTransport{token: "sync-app", base: srv.Client().Transport}},
		httpWriteClient: &http.Client{Transport: bearerTransport{token: "merge-user", base: srv.Client().Transport}},
		graphQLEndpoint: srv.URL,
	}
}

func TestPullRequestAutoMergeStateReadsAsTheMergeCredential(t *testing.T) {
	c := newSplitCredentialClient(t, func(token string, w http.ResponseWriter, _ *http.Request) {
		allowed := token == "merge-user"
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"autoMergeAllowed":%t,"pullRequest":{"id":"PR_node","mergeStateStatus":"BLOCKED","autoMergeRequest":null}}}}`, allowed)
	})

	state, err := c.PullRequestAutoMergeState(t.Context(), "acme", "widget", 7)
	require.NoError(t, err)
	assert.True(t, state.RepositoryAllows, "the credential that would enable auto-merge decides, not the sync App")
}

func TestEnablePullRequestAutoMergeFailsForADeniedMergeCredential(t *testing.T) {
	c := newSplitCredentialClient(t, func(token string, w http.ResponseWriter, _ *http.Request) {
		if token != "merge-user" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}],"data":{"repository":null}}`)
	})

	err := c.EnablePullRequestAutoMerge(t.Context(), "acme", "widget", 7, "", "", "merge", "head-sha")
	require.ErrorContains(t, err, "Resource not accessible by integration")
}

func TestAdaptPRCarriesAutoMergeRequest(t *testing.T) {
	enabledAt := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	off, err := NormalizePullRequest(platform.RepoRef{}, AdaptPR(&GraphQLPR{Number: 7, State: "OPEN"}))
	require.NoError(t, err)
	assert.False(t, off.AutoMergeEnabled)

	on, err := NormalizePullRequest(platform.RepoRef{}, AdaptPR(&GraphQLPR{
		Number: 7, State: "OPEN",
		AutoMergeRequest: &struct{ EnabledAt *time.Time }{EnabledAt: &enabledAt},
	}))
	require.NoError(t, err)
	assert.True(t, on.AutoMergeEnabled)
}

func TestDisablePullRequestAutoMerge(t *testing.T) {
	for _, tt := range []struct {
		name      string
		response  string
		wantError string
		// refused means GitHub left auto-merge as it was; otherwise the
		// outcome is unknown.
		refused bool
	}{
		{name: "accepted", response: `{"data":{"disablePullRequestAutoMerge":{"pullRequest":{"autoMergeRequest":null}}}}`},
		{name: "forbidden", response: `{"errors":[{"type":"FORBIDDEN","message":"Cannot disable auto-merge"}]}`, wantError: "Cannot disable auto-merge", refused: true},
		{
			// The answer GitHub gave for a merged pull request, observed live.
			name:      "unprocessable",
			response:  `{"data":{"disablePullRequestAutoMerge":null},"errors":[{"type":"UNPROCESSABLE","message":"Can't disable auto-merge for this pull request."}]}`,
			wantError: "Can't disable auto-merge", refused: true,
		},
		{
			name:      "execution error",
			response:  `{"data":{"disablePullRequestAutoMerge":null},"errors":[{"message":"Something went wrong while executing your query."}]}`,
			wantError: "Something went wrong",
		},
		{name: "unconfirmed", response: `{"data":{"disablePullRequestAutoMerge":null}}`, wantError: "does not confirm"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			c := newSplitCredentialClient(t, func(token string, w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "merge-user", token)
				calls++
				if calls == 1 {
					_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"id":"PR_node","autoMergeRequest":{"enabledAt":"2026-11-04T12:00:00Z"}}}}}`)
					return
				}
				var req graphQLRequest
				if err := json.UnmarshalRead(r.Body, &req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				assert.Contains(t, req.Query, "disablePullRequestAutoMerge(input:")
				assert.Equal(t, map[string]any{"pullRequestId": "PR_node"}, req.Variables)
				_, _ = io.WriteString(w, tt.response)
			})
			err := c.DisablePullRequestAutoMerge(t.Context(), "acme", "widget", 7)
			if tt.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantError)
				assert.Equal(t, tt.refused, errors.Is(err, &platform.Error{Code: platform.ErrCodeConflict}))
			}
			assert.Equal(t, 2, calls)
		})
	}
}
