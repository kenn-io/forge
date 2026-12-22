package pulltest

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
	platformgithub "go.kenn.io/forge/platform/github"
)

// A sync finds that the pull request moved to another base and that a job
// failed, but one request of the CI read fails. Merge after CI must be refused.
func TestDeferMergeRefusesAFailureKnownFromAPartialCIRead(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	unavailable := errors.New("connection reset")
	tests := []struct {
		name   string
		stored string
		status string
		mock   func(*serverfake.MockGH)
	}{
		{
			name:   "a passing check run shares the name of a failed commit status",
			status: "failure",
			stored: `[{"name":"build","status":"completed","conclusion":"failure","app":"build"}]`,
			mock: func(m *serverfake.MockGH) {
				m.GetCombinedStatusFn = func(context.Context, string, string, string) (*gh.CombinedStatus, error) {
					return nil, unavailable
				}
			},
		},
		{
			name:   "check runs are refused after one named like its app failed",
			status: "failure",
			stored: `[{"name":"Example CI","status":"completed","conclusion":"failure","app":"Example CI"}]`,
			mock: func(m *serverfake.MockGH) {
				m.ListCheckRunsForRefFn = func(context.Context, string, string, string) ([]*gh.CheckRun, error) {
					return nil, &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden}}
				}
				m.GetCombinedStatusFn = func(context.Context, string, string, string) (*gh.CombinedStatus, error) {
					return &gh.CombinedStatus{Statuses: []*gh.RepoStatus{{Context: new("deploy"), State: new("pending")}}}, nil
				}
			},
		},
		{
			name:   "a workflow failed before it created a job",
			status: "success",
			stored: `[{"name":"build","status":"completed","conclusion":"success","app":"GitHub Actions"}]`,
			mock: func(m *serverfake.MockGH) {
				m.GetRequiredChecksFn = func(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
					return platformgithub.RequiredChecks{}, unavailable
				}
				m.ListAllWorkflowRunsFn = func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
					return []*gh.WorkflowRun{{
						ID: new(int64(9)), WorkflowID: new(int64(2)), CheckSuiteID: new(int64(200)), Event: new("pull_request"),
						Name: new("Gate"), Path: new(".github/workflows/gate.yml"),
						Status: new("completed"), Conclusion: new("startup_failure"),
					}}, nil
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)
			now := time.Now().UTC().Truncate(time.Second)
			mock := &serverfake.MockGH{
				GetPullRequestFn: func(_ context.Context, _, _ string, number int) (*gh.PullRequest, error) {
					return &gh.PullRequest{
						ID: new(int64(1000)), Number: &number, State: new("open"), Title: new("Retargeted"),
						HTMLURL: new("https://github.com/acme/widget/pull/1"), User: &gh.User{Login: new("alice")},
						CreatedAt: &gh.Timestamp{Time: now}, UpdatedAt: &gh.Timestamp{Time: now.Add(time.Minute)},
						Head: &gh.PullRequestBranch{SHA: new("head-sha"), Ref: new("feature")},
						Base: &gh.PullRequestBranch{SHA: new("base-sha"), Ref: new("release/1.x")},
					}, nil
				},
				ListCheckRunsForRefFn: func(context.Context, string, string, string) ([]*gh.CheckRun, error) {
					return []*gh.CheckRun{{
						ID: new(int64(1)), Name: new("build"), Status: new("completed"), Conclusion: new("success"),
						App: &gh.App{Name: new("GitHub Actions")}, CheckSuite: &gh.CheckSuite{ID: new(int64(100))},
					}}, nil
				},
			}
			tt.mock(mock)
			srv, database := servertest.SetupTestServerWithMock(t, mock)
			serverfake.SeedPR(t, database, "acme", "widget", 1,
				serverfake.WithSeedPRHeadSHA("head-sha"), serverfake.WithSeedPRCI(tt.status, tt.stored))
			client := servertest.SetupTestClient(t, srv)
			synced, err := client.HTTP.SyncPullWithResponse(t.Context(), &generated.SyncPullRequestOptions{
				PathParams: &generated.SyncPullPath{Provider: "gh", Owner: "acme", Name: "widget", Number: 1},
			})
			require.NoError(err)
			require.Equal(http.StatusOK, synced.StatusCode, string(synced.Body))
			require.Equal("release/1.x", synced.JSON200.MergeRequest.BaseBranch)
			repo, err := database.GetRepoByIdentity(t.Context(), serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
			require.NoError(err)
			require.NoError(database.UpdateDiffSHAs(t.Context(), repo.ID, 1, "head-sha", "base-sha", "base-sha"))

			resp, _ := client.HTTP.DeferMergePullWithResponse(t.Context(), &generated.DeferMergePullRequestOptions{
				PathParams: &generated.DeferMergePullPath{Provider: "gh", Owner: "acme", Name: "widget", Number: 1},
				Body:       &generated.MergePRInputBody{Method: "squash", ExpectedHeadSha: new("head-sha")},
			})

			require.NotNil(resp)
			require.Equal(http.StatusConflict, resp.StatusCode, string(resp.Body))
			assert.Contains(t, string(resp.Body), `"ci_failed"`)
		})
	}
}
