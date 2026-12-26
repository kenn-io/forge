package workspacetest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/platform"
)

func TestCreateProjectWorkspaceRequiresFirstCommit(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	require := require.New(t)
	fixture := setupWorkspaceServerFixture(t, nil)
	dir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, dir, "init", "-b", "main")
	project, err := fixture.database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Example", LocalPath: dir, DefaultBranch: "main"})
	require.NoError(err)
	options := &generated.CreateProjectWorkspaceRequestOptions{PathParams: &generated.CreateProjectWorkspacePath{ProjectID: project.ID}, Body: &generated.CreateProjectWorkspaceBody{Branch: new("work/example")}}

	response, err := fixture.client.HTTP.CreateProjectWorkspaceWithResponse(t.Context(), options)
	require.Error(err)
	require.Equal(http.StatusConflict, response.StatusCode, string(response.Body))
	require.Contains(string(response.Body), "Make a first commit in Example, then try again.")
	list, err := fixture.client.HTTP.ListWorkspacesWithResponse(t.Context())
	require.NoError(err)
	require.Empty(list.JSON200.Workspaces)

	gitfixture.Run(t, dir, "-c", "user.name=Example", "-c", "user.email=example@example.com", "commit", "--allow-empty", "-m", "First commit")
	response, err = fixture.client.HTTP.CreateProjectWorkspaceWithResponse(t.Context(), options)
	require.NoError(err)
	require.Equal(http.StatusAccepted, response.StatusCode, string(response.Body))
	require.NotNil(response.JSON202)
	waitForWorkspaceReady(t, t.Context(), fixture.client, response.JSON202.ID)
}

// Starting new work needs no provider item: a tracked repository plus an
// optional branch name is enough to get a materialized worktree.
func TestCreateAdHocWorkspaceMaterializesRequestedBranch(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	branch := "spike/rate-limits"

	resp, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{Branch: &branch}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON202)
	require.NotNil(resp.JSON202.Created)
	assert.True(*resp.JSON202.Created)
	assert.Equal("adhoc", resp.JSON202.ItemType)
	assert.EqualValues(0, resp.JSON202.ItemNumber)
	assert.Equal(branch, resp.JSON202.GitHeadRef)

	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, resp.JSON202.ID)
	assert.Equal(branch, ready.GitHeadRef)
	assert.Nil(ready.MrTitle)

	head := gitfixture.SHA(t, ready.WorktreePath, "HEAD")
	assert.Equal(gitfixture.SHA(t, fixture.remote, "refs/heads/main"), head,
		"ad-hoc workspaces branch from the repository default branch")
	checkedOut, err := os.ReadFile(filepath.Join(ready.WorktreePath, "base.txt"))
	require.NoError(err)
	assert.Equal("base\n", string(checkedOut))
}

func TestCreateAdHocWorkspaceKeepsRequestedRevisionThroughHTTP(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	require := require.New(t)
	assert := assert.New(t)
	fixture := setupWorkspaceServerFixture(t, nil)
	revision := gitfixture.SHA(t, fixture.remote, "refs/heads/feature")
	require.NotEqual(gitfixture.SHA(t, fixture.remote, "refs/heads/main"), revision)
	branch := "review/captured"
	// Invalid combinations must fail before any workspace is created.
	response, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{
		PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"},
		Body:       &generated.CreateRepoWorkspaceBody{Branch: &branch, SourceRevision: &revision, ReuseExistingBranch: new(true)},
	})
	require.Error(err)
	require.NotNil(response)
	assert.Equal(http.StatusBadRequest, response.StatusCode, string(response.Body))

	existing, main := "feature", gitfixture.SHA(t, fixture.remote, "refs/heads/main")
	response, err = fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{
		PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"},
		Body:       &generated.CreateRepoWorkspaceBody{Branch: &existing, SourceRevision: &main},
	})
	require.Error(err)
	require.Equal(http.StatusConflict, response.StatusCode, string(response.Body))
	assert.NotContains(response.Error.Details, "remote")
	assert.Contains(*response.Error.Detail, "new branch")

	response, err = fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{
		PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"},
		Body:       &generated.CreateRepoWorkspaceBody{Branch: &branch, SourceRevision: &revision},
	})
	require.NoError(err)
	require.NotNil(response.JSON202, string(response.Body))
	id := response.JSON202.ID
	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, id)
	assert.Equal(revision, gitfixture.SHA(t, ready.WorktreePath, "HEAD"))
	saved, err := fixture.database.GetWorkspaceLaunchSpec(t.Context(), id)
	require.NoError(err)
	require.NotNil(saved)
	assert.Equal(revision, saved.SourceRevision)
}

func TestCreateAdHocWorkspaceAfterRepositoryRouteReuse(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	replacementBare, err := fixture.clones.ClonePathForContext(
		gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: platform.RepositoryIDKey(2002)}),
		"github", "github.com", "acme", "widget",
	)
	require.NoError(err)
	require.NotEqual(fixture.bare, replacementBare)
	gitfixture.Run(t, t.TempDir(), "clone", "--bare", fixture.remote, replacementBare)
	gitfixture.Run(
		t, replacementBare, "remote", "set-url", "origin",
		"https://github.com/acme/widget.git",
	)
	gitfixture.Run(
		t, replacementBare, "config", "--add",
		"url."+fixture.remote+".insteadOf", "https://github.com/acme/widget.git",
	)
	current, err := fixture.database.ObserveRepository(
		t.Context(),
		db.RepoIdentity{
			Platform:     "github",
			PlatformHost: "github.com",
			Key:          platform.RepositoryIDKey(2002),
			Owner:        "acme",
			Name:         "widget",
		},
	)
	require.NoError(err)
	require.NotNil(current)

	branch := "spike/route-reuse"
	resp, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{Branch: &branch}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON202)

	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, resp.JSON202.ID)
	require.Equal(branch, ready.GitHeadRef)
	workspace, err := fixture.database.GetWorkspace(t.Context(), ready.ID)
	require.NoError(err)
	require.NotNil(workspace)
	require.Equal(current.Repository.ID, workspace.RepoID)

	// A picker may still hold the previous owner of this route. Neither a new
	// branch nor reuse of the replacement repository's workspace may redirect it.
	for _, route := range []string{
		"/api/v1/repo/gh/acme/widget/workspaces",
		"/api/v1/host/github.com/repo/gh/acme/widget/workspaces",
	} {
		for _, branch := range []string{"spike/route-reuse", "spike/stale-picker"} {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://forge.test"+route,
				strings.NewReader(fmt.Sprintf(`{"branch":%q,"platform_repo_id":3609862021}`, branch)))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			fixture.server.ServeHTTP(response, request)
			require.Equal(http.StatusNotFound, response.Code, response.Body.String())
			require.Contains(response.Body.String(), `"code":"repoNotFound"`)
		}
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://forge.test"+route,
			strings.NewReader(`{"branch":"spike/route-reuse","platform_repo_id":2002}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		fixture.server.ServeHTTP(response, request)
		require.Equal(http.StatusAccepted, response.Code, response.Body.String())
		require.Contains(response.Body.String(), ready.ID)
	}
}

func TestCreateAdHocWorkspaceFollowsCachedRepositoryRename(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert, require := assert.New(t), require.New(t)
	fixture := setupWorkspaceServerFixture(t, nil)
	_, err := fixture.database.ObserveRepository(t.Context(), db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(3609862021),
		Owner: "acme", Name: "widgets",
	})
	require.NoError(err)
	require.NoError(fixture.database.UpdateRepoProviderObservation(t.Context(), fixture.repoID, db.RepoProviderMetadata{
		CloneURL: "https://github.com/acme/widgets.git", DefaultBranch: "main",
	}, nil, nil))
	renamedBare, err := fixture.clones.ClonePathForContext(
		gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: platform.RepositoryIDKey(3609862021)}), "github", "github.com", "acme", "widgets",
	)
	require.NoError(err)
	gitfixture.Run(t, t.TempDir(), "clone", "--bare", fixture.remote, renamedBare)
	gitfixture.Run(t, renamedBare, "remote", "set-url", "origin", "https://github.com/acme/widgets.git")
	gitfixture.Run(t, renamedBare, "config", "--add", "url."+fixture.remote+".insteadOf", "https://github.com/acme/widgets.git")

	for _, platformRepoID := range []int64{0, 9999} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://forge.test/api/v1/repo/gh/acme/widget/workspaces",
			strings.NewReader(fmt.Sprintf(`{"branch":"work/missing","platform_repo_id":%d}`, platformRepoID)))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		fixture.server.ServeHTTP(response, request)
		require.Equal(http.StatusNotFound, response.Code, response.Body.String())
	}

	branch := "work/cached-rename"
	response, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{
		PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"},
		Body:       &generated.CreateRepoWorkspaceBody{Branch: &branch, PlatformRepoID: new(int64(3609862021))},
	})
	require.NoError(err)
	require.Equal(http.StatusAccepted, response.StatusCode, string(response.Body))
	require.NotNil(response.JSON202)
	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, response.JSON202.ID)
	stored, err := fixture.database.GetWorkspace(t.Context(), ready.ID)
	require.NoError(err)
	require.NotNil(stored)
	assert.Equal(fixture.repoID, stored.RepoID)
	assert.Equal("widgets", stored.RepoName)

	// Displacing the original from its new route makes its stable ID inactive.
	_, err = fixture.database.ObserveRepository(t.Context(), db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(2002),
		Owner: "acme", Name: "widgets",
	})
	require.NoError(err)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://forge.test/api/v1/repo/gh/acme/widget/workspaces",
		strings.NewReader(`{"branch":"work/cached-rename","platform_repo_id":3609862021}`))
	request.Header.Set("Content-Type", "application/json")
	rejected := httptest.NewRecorder()
	fixture.server.ServeHTTP(rejected, request)
	assert.Equal(http.StatusNotFound, rejected.Code, rejected.Body.String())
}

func TestCreateAdHocWorkspaceGeneratesBranchWhenOmitted(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)

	resp, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON202)
	assert.True(strings.HasPrefix(resp.JSON202.GitHeadRef, "kenn-forge/work-"),
		"generated branch %q should carry the work prefix", resp.JSON202.GitHeadRef)

	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, resp.JSON202.ID)
	assert.Equal(resp.JSON202.GitHeadRef, ready.GitHeadRef)
}

// A repeat request for the same branch reopens the workspace that already owns
// it rather than creating a second worktree.
func TestCreateAdHocWorkspaceReusesWorkspaceForSameBranch(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	branch := "spike/rate-limits"
	body := generated.CreateRepoWorkspaceBody{Branch: &branch}

	first, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: new(body)})
	require.NoError(err)
	require.Equal(http.StatusAccepted, first.StatusCode, string(first.Body))
	require.NotNil(first.JSON202)

	second, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: new(body)})
	require.NoError(err)
	require.Equal(http.StatusAccepted, second.StatusCode, string(second.Body))
	require.NotNil(second.JSON202)
	assert.Equal(first.JSON202.ID, second.JSON202.ID)
	assert.Nil(second.JSON202.Created)
	// Let background setup finish its clone before cleanup removes the
	// clone directory out from under it.
	waitForWorkspaceReady(t, t.Context(), fixture.client, first.JSON202.ID)

	listResp, err := fixture.client.HTTP.ListWorkspacesWithResponse(t.Context())
	require.NoError(err)
	require.NotNil(listResp.JSON200)
	adhoc := 0
	for _, ws := range listResp.JSON200.Workspaces {
		if ws.ItemType == "adhoc" {
			adhoc++
		}
	}
	assert.Equal(1, adhoc)
}

func TestCreateAdHocWorkspaceRejectsInvalidBranch(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	branch := "bad branch"

	resp, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{Branch: &branch}})
	require.Error(err)
	require.NotNil(resp)
	require.Equal(http.StatusBadRequest, resp.StatusCode, string(resp.Body))
}

func TestCreateAdHocWorkspaceRejectsUntrackedRepo(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	branch := "spike/thing"

	resp, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "unknown"}, Body: &generated.CreateRepoWorkspaceBody{Branch: &branch}})
	require.Error(err)
	require.NotNil(resp)
	require.Equal(http.StatusNotFound, resp.StatusCode, string(resp.Body))
}

func TestCreateAdHocWorkspaceExistingBranchIsUniquified(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	branch := "spike/rate-limits"
	mainSHA := gitfixture.SHA(t, fixture.remote, "refs/heads/main")
	gitfixture.Run(t, fixture.bare, "update-ref", "refs/heads/"+branch, mainSHA)

	resp, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{Branch: &branch}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON202)
	assert.Regexp(`^spike/rate-limits-[0-9a-f]{4}$`, resp.JSON202.GitHeadRef)

	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, resp.JSON202.ID)
	assert.Equal(resp.JSON202.GitHeadRef, ready.GitHeadRef)
	assert.Equal(resp.JSON202.GitHeadRef, workspaceGitOutput(
		t, ready.WorktreePath, "rev-parse", "--abbrev-ref", "HEAD",
	))
}

// When the requested branch exists, the workspace gets a suffixed branch. Asking
// for the same name again must still find that workspace.
func TestCreateWorkspaceForTakenBranchAgainReopensIt(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	const taken, nested = "topic", "topic/part"
	fixture := setupWorkspaceServerFixture(t, nil)
	gitfixture.Run(t, fixture.bare, "update-ref", "refs/heads/"+taken, gitfixture.SHA(t, fixture.remote, "refs/heads/main"))
	projectIDs := make([]string, 2)
	for i := range projectIDs {
		dir := gitfixture.ScratchDir(t)
		gitfixture.Run(t, dir, "init", "-b", "main")
		gitfixture.Run(t, dir, "-c", "user.name=Example", "-c", "user.email=example@example.com", "commit", "--allow-empty", "-m", "First commit")
		gitfixture.Run(t, dir, "branch", taken)
		project, err := fixture.database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Example", LocalPath: dir, DefaultBranch: "main"})
		require.NoError(t, err)
		projectIDs[i] = project.ID
	}
	inProject := func(projectID string) func(string) (*generated.WorkspaceResponse, error) {
		return func(branch string) (*generated.WorkspaceResponse, error) {
			response, err := fixture.client.HTTP.CreateProjectWorkspaceWithResponse(t.Context(), &generated.CreateProjectWorkspaceRequestOptions{
				PathParams: &generated.CreateProjectWorkspacePath{ProjectID: projectID}, Body: &generated.CreateProjectWorkspaceBody{Branch: &branch},
			})
			return response.JSON202, err
		}
	}
	inRepo := func(branch string) (*generated.WorkspaceResponse, error) {
		response, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{
			PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{Branch: &branch},
		})
		return response.JSON202, err
	}

	seen := map[string]bool{}
	for _, create := range []func(string) (*generated.WorkspaceResponse, error){inProject(projectIDs[0]), inProject(projectIDs[1]), inRepo} {
		for _, branch := range []string{taken, nested} {
			first, err := create(branch)
			require.NoError(t, err)
			require.NotEqual(t, branch, first.GitHeadRef)
			require.False(t, seen[first.ID], "another repository or name must not match")
			seen[first.ID] = true
			waitForWorkspaceReady(t, t.Context(), fixture.client, first.ID)

			for _, again := range []string{branch, first.GitHeadRef} {
				reopened, err := create(again)
				require.NoError(t, err)
				require.Equal(t, first.ID, reopened.ID, again)
				require.Nil(t, reopened.Created)
			}
		}
	}

	// Reuse asks for the taken branch itself, not for the suffixed one.
	reused, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{
		PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"},
		Body:       &generated.CreateRepoWorkspaceBody{Branch: new(taken), ReuseExistingBranch: new(true)},
	})
	require.NoError(t, err)
	require.Equal(t, taken, reused.JSON202.GitHeadRef)
	waitForWorkspaceReady(t, t.Context(), fixture.client, reused.JSON202.ID)
}

func TestCreateAdHocWorkspaceReusesExistingBranchWhenAsked(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	branch := "spike/rate-limits"
	mainSHA := gitfixture.SHA(t, fixture.remote, "refs/heads/main")
	gitfixture.Run(t, fixture.bare, "update-ref", "refs/heads/"+branch, mainSHA)
	reuse := true

	resp, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{
		Branch: &branch, ReuseExistingBranch: &reuse,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON202)
	assert.Nil(resp.JSON202.Created)

	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, resp.JSON202.ID)
	assert.Equal(branch, ready.GitHeadRef)
	checkedOut := workspaceGitOutput(
		t, ready.WorktreePath, "rev-parse", "--abbrev-ref", "HEAD",
	)
	assert.Equal(branch, checkedOut)
}

func TestCreateAdHocWorkspaceLinksExistingPullRequest(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	require := require.New(t)
	fixture := setupWorkspaceServerFixture(t, nil)
	pr, err := fixture.database.GetMergeRequestByRepoIDAndNumber(t.Context(), fixture.repoID, 1)
	require.NoError(err)
	require.NotNil(pr)
	pr.PlatformHeadSHA = gitfixture.SHA(t, fixture.remote, "refs/heads/feature")
	_, err = fixture.database.UpsertMergeRequest(t.Context(), pr)
	require.NoError(err)
	branch := "feature"
	resp, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{
		PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"},
		Body:       &generated.CreateRepoWorkspaceBody{Branch: &branch, ReuseExistingBranch: new(true)},
	})
	require.NoError(err)
	require.NotNil(resp.JSON202)
	waitForWorkspaceReady(t, t.Context(), fixture.client, resp.JSON202.ID)
	require.Eventually(func() bool {
		ws, err := fixture.database.GetWorkspace(t.Context(), resp.JSON202.ID)
		return err == nil && ws != nil && ws.AssociatedPRNumber != nil && *ws.AssociatedPRNumber == 1
	}, 5*time.Second, 25*time.Millisecond, "setup should link the existing pull request")
}

func TestCreateAdHocWorkspaceReuseMissingBranchReportsCreated(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	branch := "spike/rate-limits"
	reuse := true

	resp, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{
		Branch: &branch, ReuseExistingBranch: &reuse,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON202)
	require.NotNil(resp.JSON202.Created)
	assert.True(*resp.JSON202.Created)
}

// Reuse is the one case where work does not start at origin/HEAD: the existing
// branch is adopted at its own tip, however far that has diverged.
func TestCreateAdHocWorkspaceReuseStartsFromDivergedBranchTip(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	// The fixture's "feature" branch carries a commit that main does not.
	branch := "feature"
	featureSHA := gitfixture.SHA(t, fixture.remote, "refs/heads/"+branch)
	mainSHA := gitfixture.SHA(t, fixture.remote, "refs/heads/main")
	require.NotEqual(mainSHA, featureSHA)
	reuse := true

	resp, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{
		Branch: &branch, ReuseExistingBranch: &reuse,
	}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, resp.StatusCode, string(resp.Body))
	require.NotNil(resp.JSON202)

	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, resp.JSON202.ID)
	assert.Equal(branch, ready.GitHeadRef)
	assert.Equal(featureSHA, gitfixture.SHA(t, ready.WorktreePath, "HEAD"),
		"reuse adopts the existing branch tip, not origin/HEAD")
	_, err = os.Stat(filepath.Join(ready.WorktreePath, "new.txt"))
	assert.NoError(err, "the diverged commit's file should be checked out")
}

// Renaming the branch from inside the worktree is a shell action kenn-forge does
// not observe, so the workspace keeps its creation-time identity. The old name
// still resolves to it, while a new workspace request for the renamed branch
// receives a unique branch.
func TestCreateAdHocWorkspaceAfterInWorktreeBranchRename(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	assert := assert.New(t)
	require := require.New(t)

	fixture := setupWorkspaceServerFixture(t, nil)
	original := "spike/rate-limits"
	renamed := "spike/rate-limits-v2"

	created, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{Branch: &original}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, created.StatusCode, string(created.Body))
	require.NotNil(created.JSON202)
	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, created.JSON202.ID)

	gitfixture.Run(t, ready.WorktreePath, "branch", "-m", original, renamed)

	// Old name: still this workspace, because item_key is the creation-time
	// branch and is never rewritten.
	again, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{Branch: &original}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, again.StatusCode, string(again.Body))
	require.NotNil(again.JSON202)
	assert.Equal(created.JSON202.ID, again.JSON202.ID)

	unique, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{Branch: &renamed}})
	require.NoError(err)
	require.Equal(http.StatusAccepted, unique.StatusCode, string(unique.Body))
	require.NotNil(unique.JSON202)
	assert.Regexp(
		`^spike/rate-limits-v2-[0-9a-f]{4}$`,
		unique.JSON202.GitHeadRef,
	)
}

func TestCreateAdHocWorkspacePushedBranch(t *testing.T) {
	runParallelWorkspaceGitTest(t)
	fixture := setupWorkspaceServerFixture(t, nil)
	branch := "spike/pushed"
	tip := gitfixture.SHA(t, fixture.remote, "refs/heads/feature")
	gitfixture.Run(t, fixture.remote, "update-ref", "refs/heads/"+branch, tip)
	gitfixture.Run(t, fixture.bare, "update-ref", "refs/heads/"+branch, gitfixture.SHA(t, fixture.remote, "refs/heads/main"))
	options := &generated.CreateRepoWorkspaceRequestOptions{PathParams: &generated.CreateRepoWorkspacePath{Provider: "gh", Owner: "acme", Name: "widget"}, Body: &generated.CreateRepoWorkspaceBody{Branch: &branch}}
	response, err := fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), options)
	require.Error(t, err)
	require.Equal(t, http.StatusConflict, response.StatusCode, string(response.Body))
	require.Equal(t, true, response.Error.Details["remote"])
	options.Body.ReuseExistingBranch = new(true)
	response, err = fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), options)
	require.NoError(t, err)
	ready := waitForWorkspaceReady(t, t.Context(), fixture.client, response.JSON202.ID)
	require.Equal(t, tip, gitfixture.SHA(t, ready.WorktreePath, "HEAD"))
	require.Equal(t, "origin/"+branch, strings.TrimSpace(string(gitfixture.Run(t, ready.WorktreePath, "rev-parse", "--abbrev-ref", "@{upstream}"))))

	// A pushed branch that another worktree has checked out cannot be reused.
	parked := "spike/parked"
	gitfixture.Run(t, fixture.remote, "update-ref", "refs/heads/"+parked, tip)
	gitfixture.Run(t, ready.WorktreePath, "switch", "-c", parked)
	options.Body.Branch = &parked
	response, err = fixture.client.HTTP.CreateRepoWorkspaceWithResponse(t.Context(), options)
	require.Error(t, err)
	require.Equal(t, http.StatusConflict, response.StatusCode, string(response.Body))
	require.Equal(t, false, response.Error.Details["remote"])
}
