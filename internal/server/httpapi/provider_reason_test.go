package httpapi

import (
	"errors"
	"io"
	"net/http"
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
)

func TestProviderReason(t *testing.T) {
	assert.Equal(t, "title: missing", ProviderReason(&gh.ErrorResponse{Errors: []gh.Error{{Field: "title", Code: "missing"}}}))

	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"own approval", &gh.ErrorResponse{Message: "Validation Failed", Errors: []gh.Error{{Message: "Can not approve your own pull request"}}}, "Validation Failed; Can not approve your own pull request"},
		{"request URL", &gh.ErrorResponse{Message: "Access denied https://api.github.com/repos/o/r/comments?x=1: conversation locked"}, "Access denied (link in Copy details): conversation locked"},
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
	assert.Contains(t, p.Details["providerError"], "POST https://gitea.test/api/v1/repos/acme/widgets/issues/42/comments: 403")
	assert.Contains(t, p.Details["providerError"], "private")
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
	assert.Equal(t, "timeout", unknown.Details["providerError"])

	reset := time.Date(2026, 5, 19, 12, 0, 0, 0, time.UTC)
	err := &platform.Error{Code: platform.ErrCodeRateLimited, Provider: platform.KindGitHub, ResetAt: &reset, Err: &gh.ErrorResponse{Message: "Limit exceeded: glpat-synthetic123"}}
	p := ProviderMutationProblem(err, "github", "github.com", "the approval").(*ProblemError)
	assert.Equal(t, CodeRateLimited, p.Code)
	assert.Equal(t, http.StatusTooManyRequests, p.Status)
	assert.Equal(t, "2026-05-19T12:00:00Z", p.Details["retryAfter"])
	assert.Equal(t, "GitHub refused the approval: Limit exceeded: [REDACTED]", p.Detail)
	assert.NotContains(t, p.Details["providerError"], "glpat-")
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
		assert.Equal(t, stale.Error(), p.Details["providerError"])
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.github.com/repos/o/r/issues", nil)
	denied := &gh.ErrorResponse{Response: &http.Response{Request: req, StatusCode: http.StatusForbidden}, Message: "SAML enforcement"}
	p = ProviderMutationProblem(denied, "github", "github.com", "the new issue").(*ProblemError)
	assert.NotEqual(t, CodeMutationOutcomeUnknown, p.Code)
	assert.Equal(t, "GitHub refused the new issue: SAML enforcement", p.Detail)
	assert.Equal(t, denied.Error(), p.Details["providerError"])

	stale = &platform.Error{Code: platform.ErrCodeStaleState, Provider: platform.KindGitHub, Err: &gh.ErrorResponse{Message: "Head SHA changed."}}
	p = ProviderActionProblem(stale, "github", "github.com", "the suggestion").(*ProblemError)
	assert.Equal(t, "stale_state", p.Details["reason"])
	assert.Contains(t, p.Detail, "GitHub refused the suggestion: Head SHA changed")
	assert.Contains(t, p.Detail, "changed. Target changed since it was reviewed; refresh and retry")
	assert.Equal(t, stale.Error(), p.Details["providerError"])
}

func TestBitbucketCopyDetails(t *testing.T) {
	for _, response := range []error{
		&bitbucket.UnexpectedResponseStatusError{StatusCode: 403, Body: []byte(`{"error":{"message":"Sign in https://example.org/login"}}`)},
		&bitbucketdc.HTTPError{StatusCode: 403, Body: []byte(`{"errors":[{"message":"Sign in https://example.org/login"}]}`)},
	} {
		err := &platform.Error{Code: platform.ErrCodePermissionDenied, Provider: platform.KindBitbucket, Err: response}
		p := ProviderActionProblem(err, "bitbucket", "example.org", "the comment").(*ProblemError)
		assert.Contains(t, p.Detail, "Sign in (link in Copy details)")
		assert.NotContains(t, p.Detail, "https://example.org/login")
		assert.Contains(t, p.Details["providerError"], "https://example.org/login")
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
		assert.Equal(t, err.Error(), p.Details["providerError"])
	}
}
