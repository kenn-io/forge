package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func projectRef() platform.RepoRef {
	return platform.RepoRef{
		Platform: platform.KindGitLab,
		Host:     "gitlab.example.com",
		Owner:    "group",
		Name:     "project",
		RepoPath: "group/project",
		WebURL:   "https://gitlab.example.com/group/project",
		// Non-zero so projectScopedArg skips the lookup round trip.
		Key: platform.RepositoryIDKey(42),
	}
}

// decodeBody decodes a fake-API request body. It uses assert rather than
// require because it runs inside httptest handler goroutines.
func decodeBody(t *testing.T, r *http.Request, into any) bool {
	t.Helper()
	return assert.NoError(t, json.NewDecoder(r.Body).Decode(into))
}

func TestGitLabCommentMutations(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		method     string
		call       func(*Client) (author, body string, dedupeKey string, directURL string, err error)
		wantDedupe string
		wantURL    string
	}{
		{
			name:   "create merge request comment",
			path:   "/api/v4/projects/42/merge_requests/7/notes",
			method: http.MethodPost,
			call: func(client *Client) (string, string, string, string, error) {
				event, err := client.CreateMergeRequestComment(
					t.Context(), projectRef(), 7, "hello mr",
				)
				return event.Author, event.Body, event.DedupeKey, event.DirectURL, err
			},
			wantDedupe: "gitlab:gitlab.example.com:group/project:mr:7:note:9001",
			wantURL:    "https://gitlab.example.com/group/project/-/merge_requests/7#note_9001",
		},
		{
			name:   "edit merge request comment",
			path:   "/api/v4/projects/42/merge_requests/7/notes/9001",
			method: http.MethodPut,
			call: func(client *Client) (string, string, string, string, error) {
				event, err := client.EditMergeRequestComment(
					t.Context(), projectRef(), 7, 9001, "hello mr",
				)
				return event.Author, event.Body, event.DedupeKey, event.DirectURL, err
			},
			wantDedupe: "gitlab:gitlab.example.com:group/project:mr:7:note:9001",
			wantURL:    "https://gitlab.example.com/group/project/-/merge_requests/7#note_9001",
		},
		{
			name:   "reply to merge request discussion",
			path:   "/api/v4/projects/42/merge_requests/7/discussions/0123456789abcdef0123456789abcdef01234567/notes",
			method: http.MethodPost,
			call: func(client *Client) (string, string, string, string, error) {
				event, err := client.ReplyToThread(
					t.Context(),
					projectRef(),
					7,
					"0123456789abcdef0123456789abcdef01234567",
					"hello mr",
				)
				return event.Author, event.Body, event.DedupeKey, event.DirectURL, err
			},
			wantDedupe: "gitlab:gitlab.example.com:group/project:mr:7:note:9001",
			wantURL:    "https://gitlab.example.com/group/project/-/merge_requests/7#note_9001",
		},
		{
			name:   "create issue comment",
			path:   "/api/v4/projects/42/issues/11/notes",
			method: http.MethodPost,
			call: func(client *Client) (string, string, string, string, error) {
				event, err := client.CreateIssueComment(
					t.Context(), projectRef(), 11, "hello mr",
				)
				return event.Author, event.Body, event.DedupeKey, event.DirectURL, err
			},
			wantDedupe: "gitlab:gitlab.example.com:group/project:issue:11:note:9001",
			wantURL:    "https://gitlab.example.com/group/project/-/issues/11#note_9001",
		},
		{
			name:   "edit issue comment",
			path:   "/api/v4/projects/42/issues/11/notes/9001",
			method: http.MethodPut,
			call: func(client *Client) (string, string, string, string, error) {
				event, err := client.EditIssueComment(
					t.Context(), projectRef(), 11, 9001, "hello mr",
				)
				return event.Author, event.Body, event.DedupeKey, event.DirectURL, err
			},
			wantDedupe: "gitlab:gitlab.example.com:group/project:issue:11:note:9001",
			wantURL:    "https://gitlab.example.com/group/project/-/issues/11#note_9001",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			var sawRequest bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.EscapedPath() != tt.path {
					http.NotFound(w, r)
					return
				}
				sawRequest = true
				assert.Equal(tt.method, r.Method)
				var payload struct {
					Body string `json:"body"`
				}
				decodeBody(t, r, &payload)
				assert.Equal("hello mr", payload.Body)
				writeJSON(w, `{
					"id": 9001,
					"body": "hello mr",
					"author": {"username": "ada"},
					"created_at": "2026-06-01T10:00:00Z"
				}`)
			}))
			defer server.Close()

			author, body, dedupeKey, directURL, err := tt.call(newTestClient(t, server.URL))
			require.NoError(err)
			require.True(sawRequest)
			assert.Equal("ada", author)
			assert.Equal("hello mr", body)
			assert.Equal(tt.wantDedupe, dedupeKey)
			assert.Equal(tt.wantURL, directURL)
		})
	}
}

func TestGitLabDeleteCommentMutations(t *testing.T) {
	tests := []struct {
		name string
		path string
		call func(*Client) error
	}{
		{
			name: "merge request comment",
			path: "/api/v4/projects/42/merge_requests/7/notes/9001",
			call: func(client *Client) error {
				return client.DeleteMergeRequestComment(t.Context(), projectRef(), 7, 9001)
			},
		},
		{
			name: "issue comment",
			path: "/api/v4/projects/42/issues/11/notes/9001",
			call: func(client *Client) error {
				return client.DeleteIssueComment(t.Context(), projectRef(), 11, 9001)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(http.MethodDelete, r.Method)
				assert.Equal(tt.path, r.URL.EscapedPath())
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()

			assert.NoError(tt.call(newTestClient(t, server.URL)))
		})
	}
}

func TestGitLabSetMergeRequestStateSendsStateEvent(t *testing.T) {
	tests := []struct {
		state          string
		wantStateEvent string
		responseState  string
		wantState      string
	}{
		{state: "closed", wantStateEvent: "close", responseState: "closed", wantState: "closed"},
		{state: "open", wantStateEvent: "reopen", responseState: "opened", wantState: "open"},
	}
	for _, tt := range tests {
		t.Run(tt.state, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.EscapedPath() != "/api/v4/projects/42/merge_requests/7" {
					http.NotFound(w, r)
					return
				}
				assert.Equal(http.MethodPut, r.Method)
				var payload struct {
					StateEvent string `json:"state_event"`
				}
				decodeBody(t, r, &payload)
				assert.Equal(tt.wantStateEvent, payload.StateEvent)
				writeJSON(w, `{"id": 7001, "iid": 7, "title": "MR", "state": "`+tt.responseState+`"}`)
			}))
			defer server.Close()

			mr, err := newTestClient(t, server.URL).SetMergeRequestState(
				t.Context(), projectRef(), 7, tt.state,
			)
			require.NoError(err)
			assert.Equal(tt.wantState, mr.State)
			assert.Equal(7, mr.Number)
		})
	}
}

func TestGitLabSetIssueStateSendsStateEvent(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v4/projects/42/issues/11" {
			http.NotFound(w, r)
			return
		}
		assert.Equal(http.MethodPut, r.Method)
		var payload struct {
			StateEvent string `json:"state_event"`
		}
		decodeBody(t, r, &payload)
		assert.Equal("close", payload.StateEvent)
		writeJSON(w, `{"id": 8001, "iid": 11, "title": "Bug", "state": "closed"}`)
	}))
	defer server.Close()

	issue, err := newTestClient(t, server.URL).SetIssueState(
		t.Context(), projectRef(), 11, "closed",
	)
	require.NoError(err)
	assert.Equal("closed", issue.State)
	assert.Equal(11, issue.Number)
}

func TestGitLabSetStateRejectsUnknownState(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	client, err := NewClient("gitlab.example.com", testTokenSource("token"), WithTransport(http.DefaultTransport))
	require.NoError(err)

	var platformErr *platform.Error
	_, err = client.SetMergeRequestState(t.Context(), projectRef(), 7, "merged")
	require.ErrorAs(err, &platformErr)
	assert.Equal(platform.ErrCodeInvalidRepoRef, platformErr.Code)
	assert.Equal("state", platformErr.Field)

	_, err = client.SetIssueState(t.Context(), projectRef(), 11, "locked")
	require.ErrorAs(err, &platformErr)
	assert.Equal(platform.ErrCodeInvalidRepoRef, platformErr.Code)
}

func TestGitLabMergeMergeRequestMapsMethods(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		wantSquash  bool
		wantMessage map[string]string
		response    string
		wantSHA     string
	}{
		{
			name:       "squash uses squash flag and squash message",
			method:     "squash",
			wantSquash: true,
			wantMessage: map[string]string{
				"squash_commit_message": "Squash title\n\nSquash body",
			},
			response: `{
				"id": 7001, "iid": 7, "state": "merged",
				"squash_commit_sha": "squash-sha", "sha": "head-sha"
			}`,
			wantSHA: "squash-sha",
		},
		{
			name:       "merge keeps squash off and sets merge message",
			method:     "merge",
			wantSquash: false,
			wantMessage: map[string]string{
				"merge_commit_message": "Squash title\n\nSquash body",
			},
			response: `{
				"id": 7001, "iid": 7, "state": "merged",
				"merge_commit_sha": "merge-sha", "sha": "head-sha"
			}`,
			wantSHA: "merge-sha",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7" {
					writeJSON(w, `{"id": 7001, "iid": 7, "squash": false, "squash_on_merge": false}`)
					return
				}
				if r.URL.EscapedPath() != "/api/v4/projects/42/merge_requests/7/merge" {
					http.NotFound(w, r)
					return
				}
				assert.Equal(http.MethodPut, r.Method)
				var payload map[string]any
				decodeBody(t, r, &payload)
				assert.Equal(tt.wantSquash, payload["squash"])
				assert.Equal("reviewed-head", payload["sha"])
				for key, want := range tt.wantMessage {
					assert.Equal(want, payload[key])
				}
				writeJSON(w, tt.response)
			}))
			defer server.Close()

			result, err := newTestClient(t, server.URL).MergeMergeRequest(
				t.Context(), projectRef(), 7,
				"Squash title", "Squash body", tt.method, "reviewed-head",
				false,
			)
			require.NoError(err)
			assert.True(result.Merged)
			assert.Equal(tt.wantSHA, result.SHA)
		})
	}
}

func TestGitLabMergeCommitClearsMRSquashBeforeAccept(t *testing.T) {
	t.Run("disables squash on MR before merging", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		var steps []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				steps = append(steps, "get")
				writeJSON(w, `{"id": 7001, "iid": 7, "sha": "head-sha", "squash": true, "squash_on_merge": true}`)
			case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				steps = append(steps, "update")
				var payload map[string]any
				decodeBody(t, r, &payload)
				assert.Equal(false, payload["squash"])
				writeJSON(w, `{"id": 7001, "iid": 7, "squash": false, "squash_on_merge": false}`)
			case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7/merge":
				steps = append(steps, "merge")
				writeJSON(w, `{"id": 7001, "iid": 7, "state": "merged", "merge_commit_sha": "merge-sha", "sha": "head-sha"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		result, err := newTestClient(t, server.URL).MergeMergeRequest(
			t.Context(), projectRef(), 7, "Merge title", "Merge body", "merge", "head-sha", false,
		)
		require.NoError(err)
		assert.True(result.Merged)
		assert.Equal("merge-sha", result.SHA)
		assert.Equal([]string{"get", "update", "merge"}, steps)
	})

	t.Run("does not merge when disabling squash fails", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		merged := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				writeJSON(w, `{"id": 7001, "iid": 7, "sha": "head-sha", "squash": true, "squash_on_merge": true}`)
			case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				w.WriteHeader(http.StatusForbidden)
				writeJSON(w, `{"message": "403 Forbidden"}`)
			case r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7/merge":
				merged = true
				writeJSON(w, `{"id": 7001, "iid": 7, "state": "merged"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		_, err := newTestClient(t, server.URL).MergeMergeRequest(
			t.Context(), projectRef(), 7, "Merge title", "Merge body", "merge", "head-sha", false,
		)
		require.Error(err)
		assert.False(merged)
	})

	t.Run("does not merge when GitLab keeps squash enabled", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		merged := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				writeJSON(w, `{"id": 7001, "iid": 7, "sha": "head-sha", "squash": false, "squash_on_merge": true}`)
			case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				writeJSON(w, `{"id": 7001, "iid": 7, "squash": false, "squash_on_merge": true}`)
			case r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7/merge":
				merged = true
				writeJSON(w, `{"id": 7001, "iid": 7, "state": "merged"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		_, err := newTestClient(t, server.URL).MergeMergeRequest(
			t.Context(), projectRef(), 7, "Merge title", "Merge body", "merge", "head-sha", false,
		)
		require.Error(err)
		var platformErr *platform.Error
		require.ErrorAs(err, &platformErr)
		assert.Contains(platformErr.Hint, "squash commits enabled")
		assert.False(merged)
	})

	t.Run("rejects stale head before clearing squash on MR", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		updated := false
		merged := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				writeJSON(w, `{"id": 7001, "iid": 7, "sha": "newer-head", "squash": true, "squash_on_merge": true}`)
			case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				updated = true
				writeJSON(w, `{"id": 7001, "iid": 7, "squash": false}`)
			case r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7/merge":
				merged = true
				writeJSON(w, `{"id": 7001, "iid": 7, "state": "merged"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		_, err := newTestClient(t, server.URL).MergeMergeRequest(
			t.Context(), projectRef(), 7, "Merge title", "Merge body", "merge", "reviewed-head", false,
		)
		var platformErr *platform.Error
		require.ErrorAs(err, &platformErr)
		assert.Equal(platform.ErrCodeStaleState, platformErr.Code)
		assert.False(updated, "must not mutate squash on an unreviewed head")
		assert.False(merged)
	})

	t.Run("rejects diff_refs head mismatch and missing live head before clearing squash", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{
				name: "missing sha with mismatched diff_refs.head_sha",
				body: `{"id": 7001, "iid": 7, "diff_refs": {"head_sha": "newer-head"}, "squash": true}`,
			},
			{
				name: "missing both sha and diff_refs.head_sha",
				body: `{"id": 7001, "iid": 7, "squash": true}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				assert := assert.New(t)
				require := require.New(t)
				updated := false
				merged := false
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
						writeJSON(w, tc.body)
					case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
						updated = true
						writeJSON(w, `{"id": 7001, "iid": 7, "squash": false}`)
					case r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7/merge":
						merged = true
						writeJSON(w, `{"id": 7001, "iid": 7, "state": "merged"}`)
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()

				_, err := newTestClient(t, server.URL).MergeMergeRequest(
					t.Context(), projectRef(), 7, "Merge title", "Merge body", "merge", "reviewed-head", false,
				)
				var platformErr *platform.Error
				require.ErrorAs(err, &platformErr)
				assert.Equal(platform.ErrCodeStaleState, platformErr.Code)
				assert.False(updated, "must not clear squash without confirming live head")
				assert.False(merged)
			})
		}
	})

	t.Run("preserves squash-cleared side effect when accept fails with stale head", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				writeJSON(w, `{"id": 7001, "iid": 7, "sha": "reviewed-head", "squash": true}`)
			case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				writeJSON(w, `{"id": 7001, "iid": 7, "sha": "reviewed-head", "squash": false, "squash_on_merge": false}`)
			case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7/merge":
				w.WriteHeader(http.StatusConflict)
				writeJSON(w, `{"message": "SHA does not match HEAD of source branch"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		_, err := newTestClient(t, server.URL).MergeMergeRequest(
			t.Context(), projectRef(), 7, "Merge title", "Merge body", "merge", "reviewed-head", false,
		)
		var platformErr *platform.Error
		require.ErrorAs(err, &platformErr)
		assert.Equal(platform.ErrCodeStaleState, platformErr.Code)
		assert.Contains(platformErr.Hint, "squash commits was already disabled")
	})

	t.Run("preserves squash-cleared side effect when accept fails with transport timeout", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				writeJSON(w, `{"id": 7001, "iid": 7, "sha": "reviewed-head", "squash": true}`)
			case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7":
				writeJSON(w, `{"id": 7001, "iid": 7, "sha": "reviewed-head", "squash": false, "squash_on_merge": false}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		baseTransport := server.Client().Transport
		if baseTransport == nil {
			baseTransport = http.DefaultTransport
		}
		client := newTestClient(t, server.URL, WithTransport(mergeTimeoutTransport{base: baseTransport}))

		_, err := client.MergeMergeRequest(
			t.Context(), projectRef(), 7, "Merge title", "Merge body", "merge", "reviewed-head", false,
		)
		var platformErr *platform.Error
		require.ErrorAs(err, &platformErr)
		assert.Equal(platform.ErrCodeTransient, platformErr.Code)
		assert.Contains(platformErr.Hint, "squash commits was already disabled")
	})
}

type mergeTimeoutTransport struct {
	base http.RoundTripper
}

func (m mergeTimeoutTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7/merge" {
		return nil, context.DeadlineExceeded
	}
	return m.base.RoundTrip(r)
}

func TestGitLabMergeMergeRequestClassifies409s(t *testing.T) {
	tests := []struct {
		name            string
		expectedHeadSHA string
		message         string
		wantCode        platform.PlatformErrorCode
	}{
		{
			name:            "sha-bound head mismatch is stale",
			expectedHeadSHA: "old-head",
			message:         "SHA does not match HEAD of source branch",
			wantCode:        platform.ErrCodeStaleState,
		},
		{
			name:            "sha-bound but unrelated conflict stays a conflict",
			expectedHeadSHA: "old-head",
			message:         "merge request is not mergeable",
			wantCode:        platform.ErrCodeConflict,
		},
		{
			name:            "sha mentioned without head mismatch stays a conflict",
			expectedHeadSHA: "old-head",
			message:         "commit sha was rejected by a push rule",
			wantCode:        platform.ErrCodeConflict,
		},
		{
			name:            "unbound 409 stays a conflict",
			expectedHeadSHA: "",
			message:         "SHA does not match HEAD of source branch",
			wantCode:        platform.ErrCodeConflict,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.EscapedPath() != "/api/v4/projects/42/merge_requests/7/merge" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"message": "` + tt.message + `"}`))
			}))
			defer server.Close()

			_, err := newTestClient(t, server.URL).MergeMergeRequest(
				t.Context(), projectRef(), 7,
				"title", "message", "squash", tt.expectedHeadSHA,
				false,
			)
			var platformErr *platform.Error
			require.ErrorAs(err, &platformErr)
			assert.Equal(tt.wantCode, platformErr.Code)
			assert.Equal("merge_merge_request", platformErr.Capability)
			assert.Equal("gitlab.example.com", platformErr.PlatformHost)
		})
	}
}

func TestGitLabMergeMergeRequestRejectsRebaseWithTypedError(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	// No fake server: rebase must fail before any API call because GitLab
	// selects rebase/fast-forward behavior via project settings, not per merge.
	client, err := NewClient("gitlab.example.com", testTokenSource("token"), WithTransport(http.DefaultTransport))
	require.NoError(err)

	_, err = client.MergeMergeRequest(
		t.Context(), projectRef(), 7, "title", "message", "rebase", "",
		false,
	)
	var platformErr *platform.Error
	require.ErrorAs(err, &platformErr)
	assert.Equal(platform.ErrCodeUnsupportedCapability, platformErr.Code)
	assert.Equal(platform.KindGitLab, platformErr.Provider)
	assert.Equal("merge_method_rebase", platformErr.Capability)
}

func TestGitLabCreateIssueAndEditContent(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var createSeen, editIssueSeen, editMRSeen bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.EscapedPath() == "/api/v4/projects/42/issues" && r.Method == http.MethodPost:
			createSeen = true
			var payload struct {
				Title       string `json:"title"`
				Description string `json:"description"`
			}
			decodeBody(t, r, &payload)
			assert.Equal("New issue", payload.Title)
			assert.Equal("Issue body", payload.Description)
			writeJSON(w, `{"id": 8002, "iid": 12, "title": "New issue", "description": "Issue body", "state": "opened"}`)
		case r.URL.EscapedPath() == "/api/v4/projects/42/issues/12" && r.Method == http.MethodPut:
			editIssueSeen = true
			var payload struct {
				Title       *string `json:"title"`
				Description *string `json:"description"`
			}
			decodeBody(t, r, &payload)
			if assert.NotNil(payload.Title) {
				assert.Equal("Edited title", *payload.Title)
			}
			assert.Nil(payload.Description)
			writeJSON(w, `{"id": 8002, "iid": 12, "title": "Edited title", "description": "Issue body", "state": "opened"}`)
		case r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7" && r.Method == http.MethodPut:
			editMRSeen = true
			var payload struct {
				Title       *string `json:"title"`
				Description *string `json:"description"`
			}
			decodeBody(t, r, &payload)
			assert.Nil(payload.Title)
			if assert.NotNil(payload.Description) {
				assert.Equal("Edited MR body", *payload.Description)
			}
			writeJSON(w, `{"id": 7001, "iid": 7, "title": "MR", "description": "Edited MR body", "state": "opened"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)

	issue, err := client.CreateIssue(t.Context(), projectRef(), "New issue", "Issue body")
	require.NoError(err)
	assert.Equal(12, issue.Number)
	assert.Equal("New issue", issue.Title)

	title := "Edited title"
	edited, err := client.EditIssueContent(t.Context(), projectRef(), 12, &title, nil)
	require.NoError(err)
	assert.Equal("Edited title", edited.Title)

	mrBody := "Edited MR body"
	mr, err := client.EditMergeRequestContent(t.Context(), projectRef(), 7, nil, &mrBody, nil)
	require.NoError(err)
	assert.Equal("Edited MR body", mr.Body)

	assert.True(createSeen)
	assert.True(editIssueSeen)
	assert.True(editMRSeen)
}

func TestGitLabApproveMergeRequestPostsNoteAndApproves(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var noteSeen, approveSeen bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests/7":
			writeJSON(w, `{"id": 7001, "iid": 7, "state": "opened", "sha": "reviewed-head"}`)
		case "/api/v4/projects/42/merge_requests/7/notes":
			noteSeen = true
			assert.Equal(http.MethodPost, r.Method)
			var payload struct {
				Body string `json:"body"`
			}
			decodeBody(t, r, &payload)
			assert.Equal("    make ship", payload.Body)
			writeJSON(w, `{"id": 9002, "body": "    make ship", "author": {"username": "ada"}}`)
		case "/api/v4/projects/42/merge_requests/7/approve":
			approveSeen = true
			assert.Equal(http.MethodPost, r.Method)
			var payload struct {
				SHA string `json:"sha"`
			}
			decodeBody(t, r, &payload)
			assert.Equal("reviewed-head", payload.SHA)
			writeJSON(w, `{"approved": true, "updated_at": "2026-06-01T10:00:00Z"}`)
		case "/api/v4/user":
			assert.Fail("unexpected user lookup")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	event, err := newTestClient(t, server.URL).ApproveMergeRequest(
		t.Context(), projectRef(), 7, "    make ship", "reviewed-head",
	)
	require.NoError(err)
	assert.True(noteSeen)
	assert.True(approveSeen)
	assert.Empty(event)
}

func newApproval401Server(t *testing.T, approved, allowNote, lookupFails bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if allowNote && r.URL.EscapedPath() == "/api/v4/projects/42/merge_requests/7/notes" {
			writeJSON(w, `{"id":9002}`)
			return
		}
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests/7/approve":
			http.Error(w, "401 Unauthorized", http.StatusUnauthorized)
		case "/api/v4/projects/42/merge_requests/7/approvals":
			if lookupFails {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, fmt.Sprintf(`{"user_has_approved":%t}`, approved))
		default:
			assert.Failf(t, "unexpected request", "%s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
}

func TestGitLabApproveMergeRequestAlreadyApproved(t *testing.T) {
	for _, tc := range []struct {
		name, body            string
		approved, lookupFails bool
	}{
		{"already approved", "", true, false},
		{"already approved with comment", "ship it", true, false},
		{"not approved by this user", "", false, false},
		{"approval lookup failed with comment", "ship it", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newApproval401Server(t, tc.approved, tc.body != "", tc.lookupFails)
			defer server.Close()

			_, err := newTestClient(t, server.URL).ApproveMergeRequest(t.Context(), projectRef(), 7, tc.body, "")
			require.Error(t, err)
			var platformErr *platform.Error
			require.ErrorAs(t, err, &platformErr)
			assert.Equal(t, "gitlab.example.com", platformErr.PlatformHost)
			if !tc.approved {
				assert.Equal(t, platform.ErrCodePermissionDenied, platformErr.Code)
				if tc.body != "" {
					assert.Contains(t, err.Error(), "review comment was posted, then the approve request returned an error")
				}
				return
			}
			assert.Equal(t, platform.ErrCodeConflict, platformErr.Code)
			want := "conflict for gitlab/gitlab.example.com: you already approved this merge request"
			if tc.body != "" {
				want = "review comment was posted, then the approve request returned an error; retrying will repeat the comment: " + want
			}
			assert.Equal(t, want, err.Error())
			var reason interface {
				error
				ProviderReason() string
			}
			require.ErrorAs(t, err, &reason)
			assert.Equal(t, "you already approved this merge request", reason.ProviderReason())
		})
	}
}

func TestGitLabApproveMergeRequestSkipsNoteForEmptyBody(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var noteSeen bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests/7/notes":
			noteSeen = true
			writeJSON(w, `{"id": 9002}`)
		case "/api/v4/projects/42/merge_requests/7/approve":
			writeJSON(w, `{"approved": true}`)
		case "/api/v4/user":
			assert.Fail("unexpected user lookup")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	event, err := newTestClient(t, server.URL).ApproveMergeRequest(
		t.Context(), projectRef(), 7, "   ", "",
	)
	require.NoError(err)
	assert.False(noteSeen)
	assert.Empty(event)
}

func TestGitLabApproveMergeRequestRejectsStaleHeadBeforePostingNote(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var noteSeen, approveSeen bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/42/merge_requests/7":
			writeJSON(w, `{"id": 7001, "iid": 7, "state": "opened", "sha": "new-head"}`)
		case "/api/v4/projects/42/merge_requests/7/notes":
			noteSeen = true
			writeJSON(w, `{"id": 9002}`)
		case "/api/v4/projects/42/merge_requests/7/approve":
			approveSeen = true
			writeJSON(w, `{"approved": true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	_, err := newTestClient(t, server.URL).ApproveMergeRequest(
		t.Context(), projectRef(), 7, "ship it", "reviewed-head",
	)
	var platformErr *platform.Error
	require.ErrorAs(err, &platformErr)
	assert.Equal(platform.ErrCodeStaleState, platformErr.Code)
	assert.Equal("gitlab.example.com", platformErr.PlatformHost)
	assert.False(noteSeen, "stale review must not post the comment")
	assert.False(approveSeen, "stale review must not approve")
}

func TestCombineCommitMessage(t *testing.T) {
	tests := []struct {
		name    string
		title   string
		message string
		want    string
	}{
		{name: "both", title: "Title", message: "Body", want: "Title\n\nBody"},
		{name: "title only", title: " Title ", message: "", want: "Title"},
		{name: "message only", title: "", message: "Body", want: "Body"},
		{name: "empty", title: " ", message: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, combineCommitMessage(tt.title, tt.message))
		})
	}
}
