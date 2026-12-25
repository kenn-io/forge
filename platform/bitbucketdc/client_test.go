package bitbucketdc_test

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/bitbucketdc"
)

type credential string

func (c credential) Token(context.Context) (string, error) { return string(c), nil }
func (credential) Invalidate(string)                       {}

var ref = platform.RepoRef{Platform: platform.KindBitbucket, Host: "bitbucket.example.com", Owner: "PROJECT", Name: "widgets", Key: platform.RepositoryIDKey(42)}

func client(t *testing.T, handler func(*http.Request) (int, string)) *bitbucketdc.Client {
	t.Helper()

	assert := assert.New(t)
	c, err := bitbucketdc.NewClient(ref.Host, credential("user:token"), platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		assert.Equal("bitbucket.example.com", r.URL.Host)
		user, token, ok := r.BasicAuth()
		require.True(t, ok)
		assert.Equal("user", user)
		assert.Equal("token", token)
		code, body := handler(r)
		return &http.Response{StatusCode: code, Status: http.StatusText(code), Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}), nil)
	require.NoError(t, err)
	return c
}

func TestRepositoryReadError(t *testing.T) {
	c := client(t, func(*http.Request) (int, string) { return http.StatusForbidden, "denied" })
	_, err := c.GetRepository(t.Context(), ref)
	require.ErrorIs(t, err, platform.ErrPermissionDenied)
	assert.NotContains(t, err.Error(), "https://")
	var response *bitbucketdc.HTTPError
	require.ErrorAs(t, err, &response)
}

func TestRepositoryIdentityAndDefaultBranch(t *testing.T) {
	assert := assert.New(t)
	c := client(t, func(r *http.Request) (int, string) {
		switch r.URL.Path {
		case "/rest/api/latest/projects/PROJECT/repos/widgets":
			return 200, `{"id":42,"slug":"widgets","origin":{"id":41},"project":{"key":"PROJECT"},"links":{"clone":[{"name":"http","href":"https://bitbucket.example.com/scm/project/widgets.git"}]}}`
		case "/rest/api/latest/repos":
			return 200, `{"values":[],"isLastPage":true}`
		case "/rest/api/latest/projects/PROJECT/repos/widgets/default-branch":
			return 200, `{"id":"refs/heads/main","displayId":"main"}`
		default:
			return 404, `{}`
		}
	})
	repo, err := c.GetRepository(t.Context(), ref)
	require.NoError(t, err)
	assert.Equal(platform.RepositoryIDKey(42), repo.Ref.Key)
	assert.True(repo.Fork)
	assert.Equal("main", repo.DefaultBranch)
	assert.Equal("https://bitbucket.example.com/scm/project/widgets.git", repo.CloneURL)
	wrong := ref
	wrong.Key = platform.RepositoryIDKey(99)
	_, err = c.GetRepository(t.Context(), wrong)
	require.ErrorIs(t, err, platform.ErrProviderContract)
}

func TestPullPaginationUsesNextPageStart(t *testing.T) {
	assert := assert.New(t)
	c := client(t, func(r *http.Request) (int, string) {
		assert.Equal("/rest/api/latest/projects/PROJECT/repos/widgets/pull-requests", r.URL.Path)
		assert.Equal("OPEN", r.URL.Query().Get("state"))
		switch r.URL.Query().Get("start") {
		case "0":
			return 200, `{"values":[{"id":7,"state":"OPEN","title":"First","fromRef":{"id":"refs/heads/feature","latestCommit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","repository":{"links":{"clone":[{"name":"http","href":"https://bitbucket.example.com/scm/project/widgets.git"}]}}},"createdDate":1788220800000}],"isLastPage":false,"nextPageStart":37}`
		case "37":
			return 200, `{"values":[{"id":8,"state":"OPEN","title":"Second"}],"isLastPage":true}`
		default:
			return 400, `{}`
		}
	})
	rows, err := c.ListOpenMergeRequests(t.Context(), ref)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal("feature", rows[0].HeadBranch)
	assert.Equal("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", rows[0].HeadSHA)
	assert.Equal(8, rows[1].Number)
}

func TestIncompletePageFailsInventory(t *testing.T) {
	assert := assert.New(t)
	c := client(t, func(*http.Request) (int, string) {
		return 200, `{"values":[{"id":7,"state":"OPEN"}],"isLastPage":false}`
	})
	rows, err := c.ListOpenMergeRequests(t.Context(), ref)
	require.ErrorIs(t, err, platform.ErrProviderContract)
	assert.Nil(rows)
}

func TestMergeBindsVersionAndRejectsMovedHead(t *testing.T) {
	assert := assert.New(t)
	for _, head := range []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"} {
		t.Run(head, func(t *testing.T) {
			writes := 0
			c := client(t, func(r *http.Request) (int, string) {
				if r.Method == http.MethodGet {
					return 200, `{"id":7,"version":13,"state":"OPEN","fromRef":{"latestCommit":"` + head + `"}}`
				}
				writes++
				assert.Equal("/rest/api/latest/projects/PROJECT/repos/widgets/pull-requests/7/merge", r.URL.Path)
				assert.Equal("13", r.URL.Query().Get("version"))
				var body map[string]any
				require.NoError(t, json.UnmarshalRead(r.Body, &body))
				assert.Equal("squash", body["strategyId"])
				return 200, `{"id":7,"state":"MERGED","properties":{"mergeCommit":{"id":"cccccccccccccccccccccccccccccccccccccccc"}}}`
			})
			result, err := c.MergeMergeRequest(t.Context(), ref, 7, "Title", "Body", "squash", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", false)
			if head[0] == 'b' {
				require.ErrorIs(t, err, platform.ErrStaleState)
				assert.Zero(writes)
			} else {
				require.NoError(t, err)
				assert.True(result.Merged)
				assert.Equal(1, writes)
			}
		})
	}
}

func TestCIChecksUseStatusInventory(t *testing.T) {
	created := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	updated := created.Add(time.Minute)
	for _, tc := range []struct {
		name, dates        string
		started, completed *time.Time
	}{
		{"both dates", `,"createdDate":1788220800000,"updatedDate":1788220860000`, &created, &updated},
		{"equal dates", `,"createdDate":1788220800000,"updatedDate":1788220800000`, &created, &created},
		{"only updated date", `,"updatedDate":1788220860000`, nil, &updated},
		{"only created date", `,"createdDate":1788220800000`, &created, nil},
		{"only date added", `,"dateAdded":1788220860000`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			c := client(t, func(r *http.Request) (int, string) {
				assert.Equal("/rest/build-status/latest/commits/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", r.URL.Path)
				return 200, `{"values":[{"key":"build","name":"Build","state":"SUCCESSFUL"` + tc.dates + `}],"isLastPage":true}`
			})
			checks, err := c.ListCIChecks(t.Context(), ref, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
			require.NoError(t, err)
			require.Len(t, checks, 1)
			assert.Equal("completed", checks[0].Status)
			assert.Equal("success", checks[0].Conclusion)
			assert.Equal(tc.started, checks[0].StartedAt)
			assert.Equal(tc.completed, checks[0].CompletedAt)
		})
	}
}

func TestCIChecksUseBuildKeyWithoutDisplayName(t *testing.T) {
	c := client(t, func(*http.Request) (int, string) {
		return 200, `{"values":[
			{"key":"lint","state":"FAILED","url":"https://ci.example/run"},
			{"key":"unit","name":null,"state":"SUCCESSFUL","url":"https://ci.example/run"},
			{"key":"docs","name":"Documentation","state":"INPROGRESS","url":"https://ci.example/run"}
		],"isLastPage":true}`
	})
	checks, err := c.ListCIChecks(t.Context(), ref, "abc123")
	require.NoError(t, err)
	got := make([]string, 0, len(checks))
	for _, check := range checks {
		got = append(got, check.Name+" "+check.Status+" "+check.Conclusion)
	}
	assert.Equal(t, []string{"lint completed failure", "unit completed success", "Documentation in_progress "}, got)
}

func TestPullRequestKeepsProviderCloseDate(t *testing.T) {
	closed := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, fields     string
		merged, closedAt *time.Time
	}{
		{"merged", `"state":"MERGED","closedDate":1788264000000`, &closed, &closed},
		{"declined", `"state":"DECLINED","closedDate":1788264000000`, nil, &closed},
		{"open", `"state":"OPEN"`, nil, nil},
		{"merged without a close date", `"state":"MERGED"`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := client(t, func(*http.Request) (int, string) {
				return 200, `{"id":7,"createdDate":1788260400000,"updatedDate":1788267600000,` + tc.fields + `}`
			})
			pr, err := c.GetMergeRequest(t.Context(), ref, 7)
			require.NoError(t, err)
			assert.Equal(t, tc.merged, pr.MergedAt)
			assert.Equal(t, tc.closedAt, pr.ClosedAt)
		})
	}
}

func TestEmptyRepositoryHasNoDefaultBranch(t *testing.T) {
	c := client(t, func(r *http.Request) (int, string) {
		if r.URL.Path == "/rest/api/latest/repos" {
			return 200, `{"values":[],"isLastPage":true}`
		}
		if strings.HasSuffix(r.URL.Path, "/default-branch") {
			return 404, `{}`
		}
		return 200, `{"id":42,"slug":"widgets","project":{"key":"PROJECT"}}`
	})
	repo, err := c.GetRepository(t.Context(), ref)
	require.NoError(t, err)
	assert.Empty(t, repo.DefaultBranch)
	assert.Equal(t, platform.RepositoryIDKey(42), repo.Ref.Key)
}

func TestRepositoryReportsPrivacy(t *testing.T) {
	tests := []struct {
		name         string
		repoField    string
		projectField string
		want         *bool
	}{
		{name: "repository and project closed", repoField: `,"public":false`, projectField: `,"public":false`, want: new(true)},
		{name: "public repository", repoField: `,"public":true`, projectField: `,"public":false`, want: new(false)},
		{name: "public project opens a closed repository", repoField: `,"public":false`, projectField: `,"public":true`, want: new(false)},
		{name: "public repository without project report", repoField: `,"public":true`, want: new(false)},
		{name: "closed repository without project report", repoField: `,"public":false`},
		{name: "omitted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := client(t, func(r *http.Request) (int, string) {
				if r.URL.Path == "/rest/api/latest/repos" {
					return 200, `{"values":[],"isLastPage":true}`
				}
				if strings.HasSuffix(r.URL.Path, "/default-branch") {
					return 404, `{}`
				}
				return 200, `{"id":42,"slug":"widgets"` + tt.repoField + `,"project":{"key":"PROJECT"` + tt.projectField + `}}`
			})
			repo, err := c.GetRepository(t.Context(), ref)
			require.NoError(t, err)
			assert.Equal(t, tt.want, repo.Private)
		})
	}
}

func TestListTagsReadsNewestTagsOnce(t *testing.T) {
	assert := assert.New(t)
	requests := 0
	c := client(t, func(r *http.Request) (int, string) {
		requests++
		assert.Equal("/rest/api/latest/projects/PROJECT/repos/widgets/tags", r.URL.Path)
		assert.Equal("limit=3&orderBy=MODIFICATION", r.URL.Query().Encode())
		return 200, `{"values":[{"displayId":"v10","latestCommit":"bbb"},{"displayId":"v9","latestCommit":"aaa"}],"isLastPage":false,"nextPageStart":3}`
	})
	tags, err := c.ListTags(t.Context(), ref)
	require.NoError(t, err)
	require.Len(t, tags, 2)
	assert.Equal("v10", tags[0].Name)
	assert.Equal("bbb", tags[0].SHA)
	assert.Equal(1, requests)
}

func TestEditMergeRequestContentRefusesAChangedDescription(t *testing.T) {
	assert := assert.New(t)
	writes := 0
	c := client(t, func(r *http.Request) (int, string) {
		if r.Method == http.MethodPut {
			writes++
		}
		return 200, `{"id":7,"version":4,"state":"OPEN","title":"First","description":"theirs"}`
	})
	body, expected := "mine", "old"
	read, err := c.EditMergeRequestContent(t.Context(), ref, 7, nil, &body, &expected)
	require.ErrorIs(t, err, platform.ErrStaleState)
	assert.Equal("theirs", read.Body)
	assert.Zero(writes)
	expected = "theirs"
	_, err = c.EditMergeRequestContent(t.Context(), ref, 7, nil, &body, &expected)
	require.NoError(t, err)
	assert.Equal(1, writes)
}
