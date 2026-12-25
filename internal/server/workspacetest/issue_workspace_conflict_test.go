package workspacetest

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

// TestIssueWorkspaceConflictExposesTyped409ThroughGeneratedClient is a
// black-box migration of TestWorkspaceCreateIssueBranchConflictReturnsTyped409
// (still in internal/server/api_test.go). The original asserts the same
// behavior using a package-local serverfake.RawProblemDetail struct; this version
// decodes through generated.ErrorModel so a regression that drifts the
// 409 response shape away from the published OpenAPI contract fails this
// test.
//
// The migration is not a transport change — both shapes go through
// srv.ServeHTTP via the recorder transport. It is a package-boundary
// change: this file lives in package workspacetest, cannot reach into
// package server's unexported helpers, and uses the generated apiclient
// instead of the in-package doJSON helper. workspacetest/ is the natural
// home because setupWorkspaceServerFixture already wires up a real git
// remote, which apitest/ does not.
func TestIssueWorkspaceConflictExposesTyped409ThroughGeneratedClient(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)

	seedIssue(t, fixture.database, "acme", "widget", 7, "open")

	branch := "kenn-forge/issue-7"

	// Pre-create the requested branch so the next workspace request hits
	// the typed conflict path regardless of the default branch style.
	mainSHA := gitfixture.SHA(t, fixture.remote, "refs/heads/main")
	gitfixture.Run(
		t,
		fixture.bare,
		"update-ref", "refs/heads/"+branch, mainSHA,
	)

	resp, err := fixture.client.HTTP.CreateIssueWorkspaceWithResponse(t.Context(), &generated.CreateIssueWorkspaceRequestOptions{PathParams: &generated.CreateIssueWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(7)}, Body: &generated.CreateIssueWorkspaceInputBody{GitHeadRef: &branch}})
	require.Error(err)
	require.NotNil(resp)
	require.Equal(http.StatusConflict, resp.StatusCode, string(resp.Body))

	problem := resp.Error
	require.NotNil(problem, "default error model must be populated for 409")

	require.NotNil(problem.Type)
	assert.Equal(
		"urn:kenn-forge:error:issue-workspace-branch-conflict",
		*problem.Type,
	)
	require.NotNil(problem.Status)
	assert.EqualValues(http.StatusConflict, *problem.Status)
	require.NotNil(problem.Detail)
	assert.NotEmpty(*problem.Detail)

	require.NotNil(problem.Errors)
	locations := map[string]any{}
	for _, e := range problem.Errors {
		if e.Location == nil {
			continue
		}
		locations[*e.Location] = e.Value
	}
	assert.Equal(branch, locations["body.git_head_ref"])
	assert.Equal(
		branch+"-2",
		locations["body.suggested_git_head_ref"],
	)
}

func TestIssueWorkspaceReuseExistingBranchDoesNotReportCreated(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	seedIssue(t, fixture.database, "acme", "widget", 7, "open")

	branch := "kenn-forge/issue-7"
	mainSHA := gitfixture.SHA(t, fixture.remote, "refs/heads/main")
	gitfixture.Run(
		t,
		fixture.bare,
		"update-ref", "refs/heads/"+branch, mainSHA,
	)
	reuse := true

	resp, err := fixture.client.HTTP.CreateIssueWorkspaceWithResponse(t.Context(), &generated.CreateIssueWorkspaceRequestOptions{PathParams: &generated.CreateIssueWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(7)}, Body: &generated.CreateIssueWorkspaceInputBody{
		GitHeadRef:          &branch,
		ReuseExistingBranch: &reuse,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON202)
	assert.Nil(resp.JSON202.Created)
}

func TestIssueWorkspaceReuseMissingBranchReportsCreated(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	seedIssue(t, fixture.database, "acme", "widget", 7, "open")

	branch := "kenn-forge/issue-7"
	reuse := true
	resp, err := fixture.client.HTTP.CreateIssueWorkspaceWithResponse(t.Context(), &generated.CreateIssueWorkspaceRequestOptions{PathParams: &generated.CreateIssueWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(7)}, Body: &generated.CreateIssueWorkspaceInputBody{
		GitHeadRef:          &branch,
		ReuseExistingBranch: &reuse,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON202)
	require.NotNil(resp.JSON202.Created)
	assert.True(*resp.JSON202.Created)
}

func TestIssueWorkspaceCreateIgnoresBrokenCallerCwdForBranchValidation(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	seedIssue(t, fixture.database, "acme", "widget", 23, "open")

	branch := "kenn-forge/issue-23-federation-test"
	resp, err := fixture.client.HTTP.CreateIssueWorkspaceWithResponse(t.Context(), &generated.CreateIssueWorkspaceRequestOptions{PathParams: &generated.CreateIssueWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(23)}, Body: &generated.CreateIssueWorkspaceInputBody{GitHeadRef: &branch}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON202)

	ready := waitForWorkspaceReady(
		t, t.Context(), fixture.client, resp.JSON202.ID,
	)
	assert.Equal(branch, ready.GitHeadRef)
	assert.Equal("ready", ready.Status)
	assert.FileExists(filepath.Join(ready.WorktreePath, "base.txt"))
}

func TestIssueWorkspacePushedBranch(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	fixture := setupWorkspaceServerFixture(t, nil)
	seedIssue(t, fixture.database, "acme", "widget", 7, "open")
	branch := "kenn-forge/issue-7"
	tip := gitfixture.SHA(t, fixture.remote, "refs/heads/feature")
	gitfixture.Run(t, fixture.remote, "update-ref", "refs/heads/"+branch, tip)
	options := &generated.CreateIssueWorkspaceRequestOptions{PathParams: &generated.CreateIssueWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget", Number: 7}, Body: &generated.CreateIssueWorkspaceInputBody{GitHeadRef: &branch}}
	response, err := fixture.client.HTTP.CreateIssueWorkspaceWithResponse(t.Context(), options)
	require.Error(t, err)
	require.Equal(t, http.StatusConflict, response.StatusCode, string(response.Body))
	require.Equal(t, true, response.Error.Details["remote"])
	options.Body.ReuseExistingBranch = new(true)
	response, err = fixture.client.HTTP.CreateIssueWorkspaceWithResponse(t.Context(), options)
	require.NoError(t, err)
	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, response.JSON202.ID)
	require.Equal(t, tip, gitfixture.SHA(t, ready.WorktreePath, "HEAD"))
	require.Equal(t, "origin/"+branch+"\n", string(gitfixture.Run(t, ready.WorktreePath, "rev-parse", "--abbrev-ref", "@{upstream}")))
}
