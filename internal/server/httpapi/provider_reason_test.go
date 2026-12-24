package httpapi

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	bitbucket "github.com/ktrysmt/go-bitbucket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gitlab "gitlab.com/gitlab-org/api/client-go/v3"

	"go.kenn.io/forge/internal/testutil/tokenauthtest"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/bitbucketdc"
	"go.kenn.io/forge/platform/gitea"
	"go.kenn.io/forge/platform/gitealike"
	"go.kenn.io/forge/platform/github"
	forgegitlab "go.kenn.io/forge/platform/gitlab"
)

func TestProviderReason(t *testing.T) {
	assert.Equal(t, "title: missing", ProviderReason(&gh.ErrorResponse{Errors: []gh.Error{{Field: "title", Code: "missing"}}}))

	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"own approval", &gh.ErrorResponse{Message: "Validation Failed", Errors: []gh.Error{{Message: "Can not approve your own pull request"}}}, "Validation Failed; Can not approve your own pull request"},
		{"provider link", &gh.ErrorResponse{Message: "Access denied https://api.github.com/repos/o/r/comments?x=1: conversation locked"}, "Access denied https://api.github.com/repos/o/r/comments?x=1: conversation locked"},
		{"primary limit", &gh.RateLimitError{Message: "API rate limit exceeded"}, "API rate limit exceeded"},
		{"secondary limit", &gh.AbuseRateLimitError{Message: "Please wait"}, "Please wait"},
		{"gitlab", &gitlab.ErrorResponse{StatusCode: 400, Body: []byte(`{"message":{"title":["can't be blank"],"labels":["is invalid"]}}`)}, "labels is invalid; title can't be blank"},
		{"gitlab OAuth", &gitlab.ErrorResponse{StatusCode: 403, Body: []byte(`{"error":"insufficient_scope","error_description":"The request requires higher privileges."}`)}, "The request requires higher privileges."},
		{"gitea", &gitealike.HTTPError{StatusCode: 403, Err: errors.New("Issue is locked")}, "Issue is locked"},
		{"forgejo", &gitealike.HTTPError{StatusCode: 403, Err: errors.New("unknown API Error: html")}, ""},
		{"raw body", &gitealike.HTTPError{StatusCode: 403, Err: errors.New("403 Forbidden: {body}")}, ""},
		{"status", &gitealike.HTTPError{StatusCode: 403, Message: "403 Forbidden"}, ""},
		{"cloud", &bitbucket.UnexpectedResponseStatusError{StatusCode: 403, Body: []byte(`{"error":{"message":"Denied"}}`)}, "Denied"},
		{"data center", &bitbucketdc.HTTPError{StatusCode: 403, Body: []byte(`{"errors":[{"message":"Locked"}]}`)}, "Locked"},
		{"html", &gitealike.HTTPError{StatusCode: 403, Err: errors.New("<html>oops</html>")}, ""},
		{"success status", &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusOK}, Message: "unexpected body"}, ""},
		{"server error", &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusBadGateway}, Message: "proxy failed"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, ProviderReason(tc.err)) })
	}
}

func TestGiteaRefusedComment(t *testing.T) {
	client, err := gitea.NewClient("gitea.test", tokenauthtest.Source("token"), gitea.WithServerVersion("1.24.6"),
		gitea.WithTransport(platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Request: req, StatusCode: http.StatusForbidden, Status: "403 Access Denied",
				Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"internal":"private"}`)),
			}, nil
		})))
	require.NoError(t, err)
	_, err = client.CreateIssueComment(t.Context(), platform.RepoRef{Owner: "acme", Name: "widgets"}, 42, "comment")
	require.ErrorIs(t, err, platform.ErrPermissionDenied)
	assert.NotContains(t, err.Error(), "https://")
	p := ProviderActionProblem(err, "gitea", "gitea.test", "the comment").(*ProblemError)
	assert.Equal(t, "The comment failed on Gitea.", p.Detail)
}

func TestForgeRefusalKeepsExplanation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := `{}`
		switch {
		case strings.HasSuffix(r.URL.Path, "/versions"):
			body = `[{"head_commit_sha":"head","base_commit_sha":"base","start_commit_sha":"base"}]`
		case strings.HasSuffix(r.URL.Path, "/draft_notes"):
			body = `{"id":55}`
		case strings.HasSuffix(r.URL.Path, "/users"):
			body = `[]`
		case strings.HasSuffix(r.URL.Path, "/projects/acme/widgets"):
			body = `{"id":1,"path_with_namespace":"acme/widgets"}`
		}
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	lab, err := forgegitlab.NewClient("gitlab.test", tokenauthtest.Source("token"),
		forgegitlab.WithTransport(http.DefaultTransport), forgegitlab.WithBaseURLForTesting(server.URL+"/api/v4"))
	require.NoError(t, err)
	tea, err := gitea.NewClient("gitea.test", tokenauthtest.Source("token"), gitea.WithServerVersion("1.24.6"),
		gitea.WithTransport(platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			body := `[]`
			if strings.HasSuffix(req.URL.Path, "/issues/42") {
				body = `{"number":42}`
			}
			return &http.Response{Request: req, StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})))
	require.NoError(t, err)
	repo := platform.RepoRef{Owner: "acme", Name: "widgets", RepoPath: "acme/widgets"}

	_, unplaced := lab.PublishDiffReviewDraft(t.Context(), repo, 7, platform.PublishDiffReviewDraftInput{
		Comments: []platform.LocalDiffReviewDraftComment{{Body: "note", Range: platform.DiffReviewLineRange{Path: "main.go", Side: "right", Line: 5, DiffHeadSHA: "head"}}},
	})
	_, comma := lab.SetMergeRequestLabels(t.Context(), repo, 7, []string{"a,b"})
	_, user := lab.SetMergeRequestAssignees(t.Context(), repo, 7, []string{"ghost"})
	_, label := tea.SetMergeRequestLabels(t.Context(), repo, 42, []string{"ghost"})

	for want, err := range map[string]error{
		"GitLab cannot find the reviewed line in the diff (main.go:5)": unplaced,
		`Label "a,b" contains a comma`:                                 comma,
		`GitLab user "ghost" not found`:                                user,
		`Label "ghost" not found in repository acme/widgets`:           label,
	} {
		require.Error(t, err)
		p := ProviderActionProblem(err, "gitlab", "gitlab.test", "the change").(*ProblemError)
		assert.Contains(t, p.Detail, "The change failed on GitLab. "+want)
	}
}

func TestProviderStatusTextMessage(t *testing.T) {
	client, err := gitea.NewClient("gitea.test", tokenauthtest.Source("token"), gitea.WithServerVersion("1.24.6"),
		gitea.WithTransport(platform.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Request: req, StatusCode: http.StatusForbidden, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"message":"Forbidden"}`)),
			}, nil
		})))
	require.NoError(t, err)
	_, err = client.CreateIssueComment(t.Context(), platform.RepoRef{Owner: "acme", Name: "widgets"}, 42, "comment")
	p := ProviderActionProblem(err, "gitea", "gitea.test", "the comment").(*ProblemError)
	assert.Equal(t, "Gitea refused the comment: Forbidden", p.Detail)
}

func TestGitHubRefusedLookup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"errors":[{"type":"FORBIDDEN","message":"SAML enforcement"}]}`)
	}))
	defer server.Close()
	client, err := github.NewClient(github.ClientConfig{
		Read: server.Client(), Write: server.Client(), Notifications: server.Client(), Clock: time.Now,
		APIBase: server.URL + "/api/v3/", GraphQLEndpoint: server.URL, ViewerCacheTTL: time.Hour,
	})
	require.NoError(t, err)

	_, enable := client.EnablePullRequestAutoMerge(t.Context(), "acme", "widgets", 7, "", "", "merge", "")
	dequeue := client.DequeuePullRequest(t.Context(), "acme", "widgets", 7)

	for _, err := range []error{enable, dequeue} {
		p := ProviderMutationProblem(err, "github", "github.com", "the change").(*ProblemError)
		assert.Equal(t, CodeConflict, p.Code)
		assert.Equal(t, "GitHub refused the change: SAML enforcement", p.Detail)
	}
}

func TestGitLabApprovalAfterComment(t *testing.T) {
	const hint = "the review comment was already posted; retrying will repeat it"
	denied := &platform.Error{Provider: platform.KindGitLab, Code: platform.ErrCodePermissionDenied, Hint: hint}
	for _, body := range []string{`{"message":"Denied"}`, `{}`} {
		denied.Err = &gitlab.ErrorResponse{StatusCode: 403, Body: []byte(body)}
		p := ProviderActionProblem(denied, "gitlab", "gitlab.test", "the approval").(*ProblemError)
		assert.Contains(t, p.Detail, ". The review comment was already posted; retrying will repeat it")
	}
}

func TestIssueTitleRefusal(t *testing.T) {
	for _, provider := range []string{"gitea", "forgejo"} {
		err := &gitealike.HTTPError{StatusCode: 422, Message: "Title is too long"}
		p := ProviderMutationProblem(err, provider, "git.test", "the new issue").(*ProblemError)
		assert.NotEqual(t, CodeMutationOutcomeUnknown, p.Code)
		assert.Contains(t, p.Detail, "refused the new issue: Title is too long")
	}
}

func TestSuggestionOverlap(t *testing.T) {
	err := &platform.Error{Provider: platform.KindGitHub, Code: platform.ErrCodeInvalidArgument, Err: errors.New("suggestions contain overlapping line ranges")}
	p := ProviderActionProblem(err, "github", "github.com", "the suggestion").(*ProblemError)
	assert.Equal(t, CodeBadRequest, p.Code)
	assert.Equal(t, "Suggestions contain overlapping line ranges.", p.Detail)
}

func TestProviderActionProblem(t *testing.T) {
	pending := &platform.Error{Code: platform.ErrCodeConflict, Provider: platform.KindBitbucket, Hint: "Refresh before retrying."}
	assert.Equal(t, "Bitbucket didn't confirm the merge. Refresh before retrying.", ProviderActionProblem(pending, "bitbucket", "bitbucket.org", "the merge").(*ProblemError).Detail)
	unknown := ProviderMutationProblem(errors.New("timeout"), "github", "github.com", "the comment").(*ProblemError)
	assert.Equal(t, "GitHub didn't confirm whether it applied the comment.", unknown.Detail)

	reset := time.Date(2026, 5, 19, 12, 0, 0, 0, time.UTC)
	err := &platform.Error{Code: platform.ErrCodeRateLimited, Provider: platform.KindGitHub, ResetAt: &reset, Err: &gh.ErrorResponse{Message: "Limit exceeded: glpat-synthetic123"}}
	p := ProviderMutationProblem(err, "github", "github.com", "the approval").(*ProblemError)
	assert.Equal(t, CodeRateLimited, p.Code)
	assert.Equal(t, http.StatusTooManyRequests, p.Status)
	assert.Equal(t, "2026-05-19T12:00:00Z", p.Details["retryAfter"])
	assert.Equal(t, "GitHub refused the approval: Limit exceeded: [REDACTED]", p.Detail)
	assert.NotContains(t, p.Detail, "glpat-")
	p = ProviderActionProblem(errors.New("transport failed"), "github", "github.com", "the comment").(*ProblemError)
	assert.Equal(t, "The comment failed on GitHub.", p.Detail)
	p = ProviderActionProblem(tokenauth.ErrMissingToken, "github", "github.com", "the comment").(*ProblemError)
	assert.Equal(t, "The comment wasn't sent: Forge has no GitHub token.", p.Detail)
	assert.Equal(t, CodeMissingCredential, p.Code)
	stale := &platform.Error{Code: platform.ErrCodeStaleState}
	for action, want := range map[string]string{
		"the approval": "The approval failed on Bitbucket.",
		"the merge":    "The merge failed on Bitbucket.",
	} {
		p = ProviderActionProblem(stale, "bitbucket", "bitbucket.org", action).(*ProblemError)
		assert.Equal(t, want+" Target changed since it was reviewed; refresh and retry", p.Detail)
	}

	denied := &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden}, Message: "SAML enforcement"}
	p = ProviderMutationProblem(denied, "github", "github.com", "the new issue").(*ProblemError)
	assert.NotEqual(t, CodeMutationOutcomeUnknown, p.Code)
	assert.Equal(t, "GitHub refused the new issue: SAML enforcement", p.Detail)

	stale = &platform.Error{Code: platform.ErrCodeStaleState, Provider: platform.KindGitHub, Err: &gh.ErrorResponse{Message: "Head SHA changed."}}
	p = ProviderActionProblem(stale, "github", "github.com", "the suggestion").(*ProblemError)
	assert.Equal(t, "stale_state", p.Details["reason"])
	assert.Equal(t, "github", p.Details["provider"])
	assert.Contains(t, p.Detail, "GitHub refused the suggestion: Head SHA changed")
	assert.Contains(t, p.Detail, "changed. Target changed since it was reviewed; refresh and retry")
}

func TestBitbucketReasonKeepsProviderLink(t *testing.T) {
	for _, response := range []error{
		&bitbucket.UnexpectedResponseStatusError{StatusCode: 403, Body: []byte(`{"error":{"message":"Sign in https://example.org/login"}}`)},
		&bitbucketdc.HTTPError{StatusCode: 403, Body: []byte(`{"errors":[{"message":"Sign in https://example.org/login"}]}`)},
	} {
		err := &platform.Error{Code: platform.ErrCodePermissionDenied, Provider: platform.KindBitbucket, Err: response}
		p := ProviderActionProblem(err, "bitbucket", "example.org", "the comment").(*ProblemError)
		assert.Contains(t, p.Detail, "Sign in https://example.org/login")
	}
}

func TestMergeFailureWithoutReason(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusForbidden:      "The merge failed on Gitea.",
		http.StatusRequestTimeout: "Gitea didn't confirm the merge.",
		http.StatusBadGateway:     "Gitea didn't confirm the merge.",
		0:                         "Gitea didn't confirm the merge.",
	} {
		p := ProviderActionProblem(&gitealike.HTTPError{StatusCode: status}, "gitea", "gitea.test", "the merge").(*ProblemError)
		assert.Equal(t, want, p.Detail, status)
	}
}

func TestProviderRateLimitRefusals(t *testing.T) {
	limited := &platform.Error{Code: platform.ErrCodeRateLimited, Provider: platform.KindBitbucket, Err: &bitbucket.UnexpectedResponseStatusError{StatusCode: http.StatusTooManyRequests, Body: []byte("not JSON")}}
	p := ProviderActionProblem(limited, "bitbucket", "bitbucket.org", "the approval").(*ProblemError)
	assert.Equal(t, "The approval failed because Bitbucket's rate limit was reached. Wait before trying again.", p.Detail)

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.github.com/repos/o/r/issues", nil)
	resp := &http.Response{Request: req, StatusCode: http.StatusForbidden}
	retryAfter := time.Hour
	for _, err := range []error{
		&gh.RateLimitError{Response: resp, Rate: gh.Rate{Reset: gh.Timestamp{Time: time.Now().Add(retryAfter)}}, Message: "API rate limit of 60 still exceeded until noon, not making remote request."},
		&gh.AbuseRateLimitError{Response: resp, RetryAfter: &retryAfter, Message: "API secondary rate limit exceeded until noon, not making remote request."},
	} {
		assert.Empty(t, ProviderReason(err))
		p := ProviderMutationProblem(err, "github", "github.com", "the merge").(*ProblemError)
		assert.Equal(t, CodeRateLimited, p.Code)
		assert.NotEmpty(t, p.Details["retryAfter"])
		assert.Equal(t, "The merge failed because GitHub's rate limit was reached. Wait before trying again.", p.Detail)
	}
}
