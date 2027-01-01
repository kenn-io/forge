package bitbucket_test

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"uuid"

	sdk "github.com/ktrysmt/go-bitbucket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/bitbucket"
)

type credential string

func (c credential) Token(context.Context) (string, error) { return string(c), nil }
func (credential) Invalidate(string)                       {}

var cloudRepositoryUUID = uuid.MustParse("11111111-1111-4111-8111-111111111111")

var ref = platform.RepoRef{Platform: platform.KindBitbucket, Host: "bitbucket.org", Owner: "team", Name: "widgets", Key: platform.RepositoryUUIDKey(cloudRepositoryUUID)}

func client(t *testing.T, token string, handle func(*http.Request) (int, string)) *bitbucket.Client {
	t.Helper()

	assert := assert.New(t)
	c, err := bitbucket.NewClient("bitbucket.org", credential(token), platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		assert.Equal("api.bitbucket.org", r.URL.Host)
		code, body := handle(r)
		return &http.Response{StatusCode: code, Status: http.StatusText(code), Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}), nil)
	require.NoError(t, err)
	return c
}

func TestRepositoryIdentityAndAuthentication(t *testing.T) {
	assert := assert.New(t)
	for _, token := range []string{"bearer-secret", "user@example.com:api-secret"} {
		t.Run(token, func(t *testing.T) {
			c := client(t, token, func(r *http.Request) (int, string) {
				if strings.Contains(r.URL.Path, "/permissions/") {
					assert.Equal("/2.0/user/workspaces/new-team/permissions/repositories", r.URL.Path)
					return 403, `{}`
				}
				assert.Equal("/2.0/repositories/{}/{11111111-1111-4111-8111-111111111111}", r.URL.Path)
				if strings.Contains(token, ":") {
					u, p, ok := r.BasicAuth()
					assert.True(ok)
					assert.Equal("user@example.com", u)
					assert.Equal("api-secret", p)
				} else {
					assert.Equal("Bearer bearer-secret", r.Header.Get("Authorization"))
				}
				return 200, `{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"new-team/renamed","parent":{"type":"repository"},"has_issues":false,"mainbranch":{"name":"main"},"links":{"html":{"href":"https://bitbucket.org/new-team/renamed"},"clone":[{"name":"https","href":"https://bitbucket.org/new-team/renamed.git"}]}}`
			})
			r, err := c.GetRepository(t.Context(), ref)
			require.NoError(t, err)
			assert.Equal(platform.RepositoryUUIDKey(cloudRepositoryUUID), r.Ref.Key)
			assert.Equal("new-team/renamed", r.Ref.RepoPath)
			assert.Equal("https://bitbucket.org/new-team/renamed.git", r.CloneURL)
			assert.True(r.Fork)
			assert.Equal("main", r.DefaultBranch)
		})
	}
}

func TestRepositoryLookupWithoutSavedIdentity(t *testing.T) {
	lookup := ref
	lookup.Key = platform.RepositoryKey{}
	c := client(t, "secret", func(r *http.Request) (int, string) {
		assert.Equal(t, "/2.0/repositories/team/widgets", r.URL.Path)
		return 200, `{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets"}`
	})
	repo, err := c.GetRepository(t.Context(), lookup)
	require.NoError(t, err)
	assert.Equal(t, platform.RepositoryUUIDKey(cloudRepositoryUUID), repo.Ref.Key)
}

func TestRepositoryLookupRejectsDifferentIdentity(t *testing.T) {
	c := client(t, "secret", func(r *http.Request) (int, string) {
		assert.Equal(t, "/2.0/repositories/{}/{11111111-1111-4111-8111-111111111111}", r.URL.Path)
		return 200, `{"uuid":"{22222222-2222-4222-8222-222222222222}","full_name":"new-team/renamed"}`
	})
	repo, err := c.GetRepository(t.Context(), ref)
	require.ErrorIs(t, err, platform.ErrProviderContract)
	assert.Equal(t, platform.RepositoryKey{}, repo.Ref.Key)
}

func TestPullPaginationAndNormalization(t *testing.T) {
	assert := assert.New(t)
	calls := 0
	c := client(t, "secret", func(r *http.Request) (int, string) {
		calls++
		assert.Equal("Bearer secret", r.Header.Get("Authorization"))
		if calls == 1 {
			assert.Equal("OPEN", r.URL.Query().Get("state"))
			assert.Equal("50", r.URL.Query().Get("pagelen"))
			return 200, `{"values":[{"id":7,"state":"OPEN","title":"First","author":{"uuid":"{author}","display_name":"User A"},"source":{"branch":{"name":"feature"},"commit":{"hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},"destination":{"branch":{"name":"main"},"commit":{"hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}},"created_on":"2026-09-01T14:00:00+02:00"}],"next":"https://api.bitbucket.org/2.0/next-page"}`
		}
		assert.Equal("/2.0/next-page", r.URL.Path)
		return 200, `{"values":[{"id":8,"state":"OPEN","title":"Second"}]}`
	})
	rows, err := c.ListOpenMergeRequests(t.Context(), ref)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(7, rows[0].Number)
	assert.Equal("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", rows[0].HeadSHA)
	assert.Equal("{author}", rows[0].Author)
	assert.Equal("User A", rows[0].AuthorDisplayName)
	assert.True(c.MergeRequestAuthoredBy(rows[0], "{author}"))
	assert.False(c.MergeRequestAuthoredBy(rows[0], "User A"))
	assert.Equal("2026-09-01T12:00:00Z", rows[0].CreatedAt.Format("2006-01-02T15:04:05Z07:00"))
	assert.Equal(8, rows[1].Number)
	assert.Equal(2, calls)
}

func TestIncompletePagesReturnNoInventory(t *testing.T) {
	assert := assert.New(t)
	for _, next := range []string{"https://api.bitbucket.org/2.0/broken", "https://other.example.test/steal"} {
		t.Run(next, func(t *testing.T) {
			calls := 0
			c := client(t, "secret", func(r *http.Request) (int, string) {
				calls++
				if calls == 1 {
					return 200, `{"values":[{"id":7,"state":"OPEN"}],"next":"` + next + `"}`
				}
				return 200, `{malformed`
			})
			rows, err := c.ListOpenMergeRequests(t.Context(), ref)
			require.Error(t, err)
			assert.Nil(rows)
			if strings.Contains(next, "other.example.test") {
				assert.Equal(1, calls)
			}
		})
	}
}

func TestCommentsPreserveThreadsAndSkipDeleted(t *testing.T) {
	assert := assert.New(t)
	c := client(t, "secret", func(r *http.Request) (int, string) {
		assert.Equal("/2.0/repositories/team/{11111111-1111-4111-8111-111111111111}/pullrequests/7/comments/", r.URL.Path)
		return 200, `{"values":[{"id":10,"deleted":true},{"id":12,"content":{"raw":"reply"},"parent":{"id":10},"user":{"uuid":"{user}","display_name":"Cat Ruiz"}},{"id":13,"deleted":true},{"id":14,"inline":{"path":"main.go","to":2}}]}`
	})
	rows, err := c.ListMergeRequestEvents(t.Context(), ref, 7)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal("10", rows[0].ThreadID)
	assert.Equal("reply", rows[0].Body)
	assert.Equal("{user}", rows[0].Author)
	assert.Equal("Cat Ruiz", rows[0].BitbucketNames["{user}"])
}

func TestEditedReplyLeavesStoredThreadUnchanged(t *testing.T) {
	assert := assert.New(t)
	c := client(t, "secret", func(r *http.Request) (int, string) {
		assert.Equal("PUT", r.Method)
		assert.Equal("/2.0/repositories/team/{11111111-1111-4111-8111-111111111111}/pullrequests/7/comments/13", r.URL.Path)
		return 200, `{"id":13,"content":{"raw":"edited"},"parent":{"id":12}}`
	})
	event, err := c.EditMergeRequestComment(t.Context(), ref, 7, 13, "edited")
	require.NoError(t, err)
	assert.Equal("edited", event.Body)
	assert.Empty(event.ThreadID, "the parent of a nested reply is not its thread root")
}

func TestCommentDeletes(t *testing.T) {
	assert := assert.New(t)
	var deleted []string
	c := client(t, "secret", func(r *http.Request) (int, string) {
		assert.Equal("DELETE", r.Method)
		deleted = append(deleted, strings.TrimPrefix(r.URL.Path, "/2.0/repositories/team/{11111111-1111-4111-8111-111111111111}"))
		return 204, ""
	})
	require.NoError(t, c.DeleteMergeRequestComment(t.Context(), ref, 7, 13))
	require.NoError(t, c.DeleteIssueComment(t.Context(), ref, 4, 20))
	assert.Equal([]string{"/pullrequests/7/comments/13", "/issues/4/comments/20"}, deleted)
}

func TestMergeAndStaleHead(t *testing.T) {
	assert := assert.New(t)
	for _, head := range []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"} {
		t.Run(head, func(t *testing.T) {
			writes := 0
			c := client(t, "secret", func(r *http.Request) (int, string) {
				if r.Method == http.MethodGet {
					return 200, `{"id":7,"state":"OPEN","source":{"commit":{"hash":"` + head + `"}}}`
				}
				writes++
				assert.Equal("/2.0/repositories/team/{11111111-1111-4111-8111-111111111111}/pullrequests/7/merge", r.URL.Path)
				var body map[string]any
				require.NoError(t, json.UnmarshalRead(r.Body, &body))
				assert.Equal("squash", body["merge_strategy"])
				assert.Equal("Title\n\nDetails", body["message"])
				return 200, `{"id":7,"state":"MERGED","merge_commit":{"hash":"merged"}}`
			})
			result, err := c.MergeMergeRequest(t.Context(), ref, 7, "Title", "Details", "squash", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", false)
			if head == "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
				require.ErrorIs(t, err, platform.ErrStaleState)
				assert.Zero(writes)
			} else {
				require.NoError(t, err)
				assert.True(result.Merged)
				assert.Equal("merged", result.SHA)
				assert.Equal(1, writes)
			}
		})
	}
}

func TestErrorMappingAndCancellation(t *testing.T) {
	assert := assert.New(t)
	for code, want := range map[int]error{401: platform.ErrPermissionDenied, 403: platform.ErrPermissionDenied, 404: platform.ErrNotFound, 429: platform.ErrRateLimited} {
		c := client(t, "secret", func(*http.Request) (int, string) { return code, `{}` })
		_, err := c.GetMergeRequest(t.Context(), ref, 7)
		require.ErrorIs(t, err, want)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c, err := bitbucket.NewClient("bitbucket.org", credential("secret"), platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	}), nil)
	require.NoError(t, err)
	_, err = c.GetMergeRequest(ctx, ref, 7)
	assert.ErrorIs(err, context.Canceled)
}

func TestInlineRepliesStayInReviewThreads(t *testing.T) {
	assert := assert.New(t)
	c := client(t, "secret", func(*http.Request) (int, string) {
		return 200, `{"values":[{"id":10,"inline":{"path":"main.go","from":3},"content":{"raw":"change this"}},{"id":12,"parent":{"id":10},"content":{"raw":"fixed"}}]}`
	})
	events, err := c.ListMergeRequestEvents(t.Context(), ref, 7)
	require.NoError(t, err)
	assert.Empty(events)
	threads, err := c.ListMergeRequestReviewThreads(t.Context(), ref, 7)
	require.NoError(t, err)
	require.Len(t, threads, 2)
	assert.Equal("10", threads[1].ProviderThreadID)
	assert.Equal("fixed", threads[1].Body)
	assert.Equal("LEFT", threads[1].Range.Side)
	assert.Equal(3, threads[1].Range.Line)
}

func TestApprovalRevokedAfterHeadChanges(t *testing.T) {
	assert := assert.New(t)
	reads, writes := 0, []string{}
	c := client(t, "secret", func(r *http.Request) (int, string) {
		if r.Method == http.MethodGet {
			reads++
			head := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			if reads > 1 {
				head = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			}
			return 200, `{"id":7,"state":"OPEN","source":{"commit":{"hash":"` + head + `"}}}`
		}
		assert.Equal("/2.0/repositories/team/{11111111-1111-4111-8111-111111111111}/pullrequests/7/approve", r.URL.Path)
		writes = append(writes, r.Method)
		if r.Method == http.MethodDelete {
			return 204, ""
		}
		return 200, `{"user":{"uuid":"{reviewer}"},"approved":true,"participated_on":"2026-09-01T12:00:00Z"}`
	})
	_, err := c.ApproveMergeRequest(t.Context(), ref, 7, "", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	require.ErrorIs(t, err, platform.ErrStaleState)
	assert.Equal([]string{"POST", "DELETE"}, writes)
}

func TestIssueCreationAndCommentWrites(t *testing.T) {
	assert := assert.New(t)
	c := client(t, "secret", func(r *http.Request) (int, string) {
		assert.Equal("POST", r.Method)
		var body map[string]any
		require.NoError(t, json.UnmarshalRead(r.Body, &body))
		if strings.HasSuffix(r.URL.Path, "/issues") {
			assert.Equal("Bug", body["title"])
			assert.Equal(map[string]any{"raw": "Details"}, body["content"])
			return 201, `{"id":4,"state":"new","title":"Bug","reporter":{"uuid":"{bob}","display_name":"Bob Stone"},"assignee":{"uuid":"{ann}","nickname":"ann"},"content":{"raw":"Details"}}`
		}
		assert.Equal(map[string]any{"raw": "Reply"}, body["content"])
		return 201, `{"id":5,"user":{"uuid":"{cat}"},"content":{"raw":"Reply"}}`
	})
	issue, err := c.CreateIssue(t.Context(), ref, "Bug", "Details")
	require.NoError(t, err)
	assert.Equal(4, issue.Number)
	assert.Equal("{bob}", issue.Author)
	assert.Equal("Bob Stone", issue.BitbucketNames["{bob}"])
	assert.Equal([]string{"{ann}"}, issue.Assignees)
	assert.Equal("ann", issue.BitbucketNames["{ann}"])
	event, err := c.CreateIssueComment(t.Context(), ref, 4, "Reply")
	require.NoError(t, err)
	assert.Equal("Reply", event.Body)
	assert.Equal("{cat}", event.Author)
	assert.Equal(int64(5), event.PlatformID)
}

func TestPullResolvesEmbeddedSourceRepositoryAndCommit(t *testing.T) {
	assert := assert.New(t)
	c := client(t, "secret", func(r *http.Request) (int, string) {
		if strings.Contains(r.URL.Path, "/commit/") {
			assert.Equal("/2.0/repositories/contributor/{33333333-3333-4333-8333-333333333333}/commit/abcdef012345", r.URL.Path)
			return 200, `{"hash":"abcdef0123456789abcdef0123456789abcdef01"}`
		}
		return 200, `{"id":7,"state":"OPEN","source":{"branch":{"name":"feature"},"commit":{"hash":"abcdef012345"},"repository":{"uuid":"{33333333-3333-4333-8333-333333333333}","full_name":"contributor/widgets"}}}`
	})
	pull, err := c.GetMergeRequest(t.Context(), ref, 7)
	require.NoError(t, err)
	assert.Equal("abcdef0123456789abcdef0123456789abcdef01", pull.HeadSHA)
	assert.Equal("https://bitbucket.org/contributor/widgets.git", pull.HeadRepoCloneURL)
	assert.False(pull.HeadRepoCloneURLUnknown)
}

func TestPullCommitExpansionNotFoundIsProviderContract(t *testing.T) {
	c := client(t, "secret", func(r *http.Request) (int, string) {
		if strings.Contains(r.URL.Path, "/commit/") {
			return 404, `{"type":"error","error":{"message":"Not found"}}`
		}
		return 200, `{"id":7,"state":"OPEN","source":{"branch":{"name":"feature"},"commit":{"hash":"abcdef012345"}}}`
	})
	_, err := c.GetMergeRequest(t.Context(), ref, 7)
	require.Error(t, err)
	// A missing commit must not look like a missing pull request: callers fall
	// back to the same-numbered issue on ErrNotFound.
	require.NotErrorIs(t, err, platform.ErrNotFound)
	require.ErrorIs(t, err, platform.ErrProviderContract)
}

func TestReviewerUpdatesPreserveExistingUsers(t *testing.T) {
	assert := assert.New(t)
	c := client(t, "secret", func(r *http.Request) (int, string) {
		assert.Equal("/2.0/repositories/team/{11111111-1111-4111-8111-111111111111}/pullrequests/7", r.URL.Path)
		if r.Method == http.MethodGet {
			return 200, `{"reviewers":[{"uuid":"{22222222-2222-4222-8222-222222222222}"}]}`
		}
		assert.Equal(http.MethodPut, r.Method)
		var body struct {
			Reviewers []struct {
				UUID string `json:"uuid"`
			} `json:"reviewers"`
		}
		require.NoError(t, json.UnmarshalRead(r.Body, &body))
		require.Len(t, body.Reviewers, 2)
		assert.Equal("{22222222-2222-4222-8222-222222222222}", body.Reviewers[0].UUID)
		assert.Equal("{33333333-3333-4333-8333-333333333333}", body.Reviewers[1].UUID)
		return 200, `{"reviewers":[{"uuid":"{22222222-2222-4222-8222-222222222222}"},{"uuid":"{33333333-3333-4333-8333-333333333333}"}]}`
	})
	reviewers, err := c.RequestMergeRequestReviewers(t.Context(), ref, 7, []string{"{33333333-3333-4333-8333-333333333333}", "{22222222-2222-4222-8222-222222222222}"})
	require.NoError(t, err)
	assert.Equal([]string{"{22222222-2222-4222-8222-222222222222}", "{33333333-3333-4333-8333-333333333333}"}, reviewers)
}

func TestThreadResolutionUsesRootComment(t *testing.T) {
	var methods []string
	c := client(t, "secret", func(r *http.Request) (int, string) {
		assert.Equal(t, "/2.0/repositories/team/{11111111-1111-4111-8111-111111111111}/pullrequests/7/comments/12/resolve", r.URL.Path)
		methods = append(methods, r.Method)
		return 204, ""
	})
	require.NoError(t, c.ResolveDiffReviewThread(t.Context(), ref, 7, "12"))
	require.NoError(t, c.UnresolveDiffReviewThread(t.Context(), ref, 7, "12"))
	assert.Equal(t, []string{"POST", "DELETE"}, methods)

	c = client(t, "token", func(*http.Request) (int, string) {
		return http.StatusForbidden, `{"type":"error","error":{"message":"discussion is locked","detail":"extra"}}`
	})
	err := c.ResolveDiffReviewThread(t.Context(), ref, 7, "42")
	require.ErrorIs(t, err, platform.ErrPermissionDenied)
	assert.NotContains(t, err.Error(), "https://")
	var response *sdk.UnexpectedResponseStatusError
	require.ErrorAs(t, err, &response)
	assert.Contains(t, string(response.Body), "discussion is locked")
}

func TestListTagsReadsNewestTagsOnce(t *testing.T) {
	assert := assert.New(t)
	requests := 0
	c := client(t, "token", func(r *http.Request) (int, string) {
		requests++
		assert.Equal("/2.0/repositories/team/{11111111-1111-4111-8111-111111111111}/refs/tags", r.URL.Path)
		assert.Equal("-target.date", r.URL.Query().Get("sort"))
		assert.Equal("3", r.URL.Query().Get("pagelen"))
		return 200, `{"values":[{"name":"v10","target":{"hash":"bbb"},"links":{"html":{"href":"https://bitbucket.org/team/widgets/commits/tag/v10"}}}],"next":"https://api.bitbucket.org/2.0/next"}`
	})
	tags, err := c.ListTags(t.Context(), ref)
	require.NoError(t, err)
	require.Len(t, tags, 1)
	assert.Equal("v10", tags[0].Name)
	assert.Equal("bbb", tags[0].SHA)
	assert.Equal("https://bitbucket.org/team/widgets/commits/tag/v10", tags[0].URL)
	assert.Equal(1, requests)
}

func TestRepositoryReportsPrivacy(t *testing.T) {
	tests := []struct {
		name    string
		privacy string
		want    *bool
	}{
		{name: "private", privacy: `,"is_private":true`, want: new(true)},
		{name: "public", privacy: `,"is_private":false`, want: new(false)},
		{name: "omitted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookup := ref
			lookup.Key = platform.RepositoryKey{}
			c := client(t, "secret", func(*http.Request) (int, string) {
				return 200, `{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets"` + tt.privacy + `}`
			})
			repo, err := c.GetRepository(t.Context(), lookup)
			require.NoError(t, err)
			assert.Equal(t, tt.want, repo.Private)
		})
	}
}

func TestCIChecksUseBuildKeyWithoutDisplayName(t *testing.T) {
	c := client(t, "secret", func(*http.Request) (int, string) {
		return 200, `{"values":[
			{"key":"lint","state":"FAILED","url":"https://ci.example/run"},
			{"key":"unit","name":null,"state":"SUCCESSFUL","url":"https://ci.example/run"},
			{"key":"e2e","name":"","state":"INPROGRESS","url":"https://ci.example/run"},
			{"key":"docs","name":"Documentation","state":"SUCCESSFUL","url":"https://ci.example/run"}
		]}`
	})
	checks, err := c.ListCIChecks(t.Context(), ref, "abc123")
	require.NoError(t, err)
	got := make([]string, 0, len(checks))
	for _, check := range checks {
		got = append(got, check.Name+" "+check.Status+" "+check.Conclusion)
	}
	assert.Equal(t, []string{"lint completed failure", "unit completed success", "e2e in_progress ", "Documentation completed success"}, got)
}

func TestListOpenMergeRequestsRejectsPageLenOver50(t *testing.T) {
	assert := assert.New(t)
	c := client(t, "secret", func(r *http.Request) (int, string) {
		if r.URL.Query().Get("pagelen") != "50" {
			return http.StatusBadRequest, `{"type":"error","error":{"message":"Invalid pagelen"}}`
		}
		return http.StatusOK, `{"values":[{"id":1,"state":"OPEN","title":"Works","source":{"branch":{"name":"fix"},"commit":{"hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},"destination":{"branch":{"name":"main"},"commit":{"hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}}]}`
	})
	rows, err := c.ListOpenMergeRequests(t.Context(), ref)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(1, rows[0].Number)
	assert.Equal("Works", rows[0].Title)
}

func TestUnavailableForkCommitKeepsPullRequestWithUnknownHead(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			assert := assert.New(t)
			c := client(t, "secret", func(r *http.Request) (int, string) {
				switch {
				case strings.Contains(r.URL.Path, "/repositories/contributor/"):
					return code, `{"type":"error","error":{"message":"That content is unavailable"}}`
				case strings.Contains(r.URL.Path, "/commit/bbbbbbbbbbbb"):
					return http.StatusOK, `{"hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`
				case strings.Contains(r.URL.Path, "/commit/cccccccccccc"):
					return http.StatusOK, `{"hash":"cccccccccccccccccccccccccccccccccccccccc"}`
				default:
					return http.StatusOK, `{"values":[
						{"id":78,"state":"OPEN","title":"From unavailable fork","source":{"branch":{"name":"patch"},"commit":{"hash":"aaaaaaaaaaaa"},"repository":{"uuid":"{33333333-3333-4333-8333-333333333333}","full_name":"contributor/widgets"}},"destination":{"branch":{"name":"main"},"commit":{"hash":"bbbbbbbbbbbb"},"repository":{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets"}}},
						{"id":79,"state":"OPEN","title":"From same repo","source":{"branch":{"name":"feature"},"commit":{"hash":"cccccccccccc"},"repository":{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets"}},"destination":{"branch":{"name":"main"},"commit":{"hash":"bbbbbbbbbbbb"},"repository":{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets"}}}
					]}`
				}
			})
			rows, err := c.ListOpenMergeRequests(t.Context(), ref)
			require.NoError(t, err)
			require.Len(t, rows, 2)
			assert.Equal(78, rows[0].Number)
			assert.Empty(rows[0].HeadSHA, "unavailable fork commit must remain unknown rather than abbreviated")
			assert.Equal("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", rows[0].BaseSHA)
			assert.Equal(79, rows[1].Number)
			assert.Equal("cccccccccccccccccccccccccccccccccccccccc", rows[1].HeadSHA)
		})
	}
}

func TestForkCommitAuthAndTransientErrorsStillFail(t *testing.T) {
	tests := []struct {
		name string
		code int
		want error
	}{
		{name: "unauthorized", code: http.StatusUnauthorized, want: platform.ErrPermissionDenied},
		{name: "rate limited", code: http.StatusTooManyRequests, want: platform.ErrRateLimited},
		{name: "server error", code: http.StatusBadGateway},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := client(t, "secret", func(r *http.Request) (int, string) {
				if strings.Contains(r.URL.Path, "/repositories/contributor/") {
					return tt.code, `{"type":"error","error":{"message":"failed"}}`
				}
				return http.StatusOK, `{"id":78,"state":"OPEN","title":"Fork PR","source":{"branch":{"name":"patch"},"commit":{"hash":"aaaaaaaaaaaa"},"repository":{"uuid":"{33333333-3333-4333-8333-333333333333}","full_name":"contributor/widgets"}}}`
			})
			_, err := c.GetMergeRequest(t.Context(), ref, 78)
			require.Error(t, err)
			if tt.want != nil {
				require.ErrorIs(t, err, tt.want)
			}
		})
	}
}

func TestDeprecatedIssueTrackerGoneMapsToFeatureDisabled(t *testing.T) {
	c := client(t, "secret", func(r *http.Request) (int, string) {
		if strings.Contains(r.URL.Path, "/issues") {
			return http.StatusGone, `{"type":"error","error":{"message":"CHANGE-3071 - Functionality has been deprecated"}}`
		}
		return http.StatusOK, `{"uuid":"{11111111-1111-4111-8111-111111111111}","full_name":"team/widgets","has_issues":true}`
	})
	_, err := c.ListOpenIssues(t.Context(), ref)
	require.ErrorIs(t, err, platform.ErrRepositoryFeatureDisabled)

	_, err = c.GetIssue(t.Context(), ref, 4)
	require.ErrorIs(t, err, platform.ErrRepositoryFeatureDisabled)

	_, err = c.ListIssueEvents(t.Context(), ref, 4)
	require.ErrorIs(t, err, platform.ErrRepositoryFeatureDisabled)

	_, err = c.CreateIssue(t.Context(), ref, "Bug", "Body")
	require.ErrorIs(t, err, platform.ErrRepositoryFeatureDisabled)

	err = c.DeleteIssueComment(t.Context(), ref, 4, 20)
	require.ErrorIs(t, err, platform.ErrRepositoryFeatureDisabled)
}

func TestSameRepoUUIDOnlySourceStillFailsWithoutCallerUUID(t *testing.T) {
	lookup := ref
	lookup.Key = platform.RepositoryKey{}
	c := client(t, "secret", func(r *http.Request) (int, string) {
		if strings.Contains(r.URL.Path, "/commit/") {
			return http.StatusNotFound, `{"type":"error","error":{"message":"Not found"}}`
		}
		return http.StatusOK, `{"id":7,"state":"OPEN","source":{"branch":{"name":"feature"},"commit":{"hash":"abcdef012345"},"repository":{"uuid":"{11111111-1111-4111-8111-111111111111}"}},"destination":{"branch":{"name":"main"},"commit":{"hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},"repository":{"uuid":"{11111111-1111-4111-8111-111111111111}"}}}`
	})
	_, err := c.GetMergeRequest(t.Context(), lookup, 7)
	require.ErrorIs(t, err, platform.ErrProviderContract)
}
