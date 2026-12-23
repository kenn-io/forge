package httpapi

import (
	"errors"
	"net/http"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	bitbucket "github.com/ktrysmt/go-bitbucket"
	"github.com/stretchr/testify/assert"
	gitlab "gitlab.com/gitlab-org/api/client-go/v3"

	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/bitbucketdc"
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
		{"request URL", &gh.ErrorResponse{Message: "Access denied https://api.github.com/repos/o/r/comments?x=1: conversation locked"}, "Access denied: conversation locked"},
		{"primary limit", &gh.RateLimitError{Message: "API rate limit exceeded"}, "API rate limit exceeded"},
		{"secondary limit", &gh.AbuseRateLimitError{Message: "Please wait"}, "Please wait"},
		{"gitlab", &gitlab.ErrorResponse{StatusCode: 400, Body: []byte(`{"message":{"title":["can't be blank"],"labels":["is invalid"]}}`)}, "labels is invalid; title can't be blank"},
		{"gitea", &gitealike.HTTPError{StatusCode: 403, Err: errors.New("Issue is locked")}, "Issue is locked"},
		{"forgejo", &gitealike.HTTPError{StatusCode: 403, Err: errors.New("unknown API Error: html")}, ""},
		{"raw body", &gitealike.HTTPError{StatusCode: 403, Err: errors.New("403 Forbidden: {body}")}, ""},
		{"status", &gitealike.HTTPError{StatusCode: 403, Message: "403 Forbidden"}, ""},
		{"cloud", &bitbucket.UnexpectedResponseStatusError{StatusCode: 403, Body: []byte(`{"error":{"message":"Denied"}}`)}, "Denied"},
		{"data center", &bitbucketdc.HTTPError{StatusCode: 403, Body: []byte(`{"errors":[{"message":"Locked"}]}`)}, "Locked"},
		{"html", &gitlab.ErrorResponse{Body: []byte("<html>oops</html>")}, ""},
		{"empty", &bitbucketdc.HTTPError{StatusCode: 403}, ""},
		{"server error", &gh.ErrorResponse{Response: &http.Response{StatusCode: 502}, Message: "proxy failed"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, ProviderReason(tc.err)) })
	}
}

func TestProviderActionProblem(t *testing.T) {
	pending := &platform.Error{Code: platform.ErrCodeConflict, Provider: platform.KindBitbucket, Hint: "Refresh before retrying."}
	assert.Equal(t, "Bitbucket didn't confirm the merge.", ProviderActionProblem(pending, "bitbucket", "bitbucket.org", "the merge").(*ProblemError).Detail)
	unknown := ProviderMutationProblem(errors.New("timeout"), "github", "github.com", "the comment").(*ProblemError)
	assert.Equal(t, "GitHub didn't confirm whether it applied the comment.", unknown.Detail)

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
	stale := &platform.Error{Code: platform.ErrCodeStaleState, Hint: "Approval already posted"}
	assert.Equal(t, MapPlatformError(stale), ProviderActionProblem(stale, "github", "github.com", "the approval"))
}

func TestProviderRejection(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/o/r/issues", nil)
	denied := &gh.ErrorResponse{Response: &http.Response{Request: req, StatusCode: http.StatusForbidden}, Message: "SAML enforcement"}
	p := ProviderMutationProblem(denied, "github", "github.com", "the new issue").(*ProblemError)
	assert.NotEqual(t, CodeMutationOutcomeUnknown, p.Code)
	assert.Equal(t, "GitHub refused the new issue: SAML enforcement", p.Detail)
	assert.Equal(t, denied.Error(), p.Details["providerError"])

	stale := &platform.Error{Code: platform.ErrCodeStaleState, Provider: platform.KindGitHub, Err: &gh.ErrorResponse{Message: "Head SHA changed"}}
	p = ProviderActionProblem(stale, "github", "github.com", "the suggestion").(*ProblemError)
	assert.Equal(t, "stale_state", p.Details["reason"])
	assert.Contains(t, p.Detail, "GitHub refused the suggestion: Head SHA changed")
	assert.Contains(t, p.Detail, "refresh and retry")
	assert.Equal(t, stale.Error(), p.Details["providerError"])
}
