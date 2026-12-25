package workspaceapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	managedworktree "go.kenn.io/kit/git/managed"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
)

func TestKillProjectRuntimeTmuxSessionTreatsServerExitAsGone(t *testing.T) {
	command := []string{"sh", "-c", "echo 'server exited unexpectedly' >&2; exit 1"}
	err := killProjectRuntimeTmuxSession(t.Context(), command, "session")
	require.NoError(t, err)
}

func TestRegisterProjectUsesHubRepositoryIdentity(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := dbtest.Open(t)
	handler := New(Deps{
		DB: database,
		ResolveRepository: func(
			ctx context.Context, route providerplane.RepositoryRoute, _ platform.RepositoryKey,
		) (*db.Repo, error) {
			entry, err := database.ObserveRepository(ctx, db.RepoIdentity{
				Platform: route.Provider, PlatformHost: route.PlatformHost,
				Key:   platform.RepositoryIDKey(1001),
				Owner: route.Owner, Name: route.Name,
			})
			if err != nil {
				return nil, err
			}
			return &entry.Repository, nil
		},
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(handler.Shutdown(ctx))
	})
	created, err := handler.registerProjectAtPath(
		t.Context(), t.TempDir(), "Widget",
		&platformIdentityPayload{
			Platform: "github", PlatformHost: "github.com",
			Owner: "acme", Name: "widget",
		},
		"main",
	)
	require.NoError(err)
	var platformRepoID int64
	require.NoError(database.ReadDB().QueryRowContext(t.Context(), `
		SELECT r.platform_repo_id
		FROM forge_projects p
		JOIN forge_repos r ON r.id = p.repo_id
		WHERE p.id = ?`, created.ID).Scan(&platformRepoID))
	require.Equal(int64(1001), platformRepoID)
}

func TestRegisterProjectWithoutHubLinksOnlyTrackedRepository(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		trackRoute bool
	}{
		{name: "tracked route links repository", trackRoute: true},
		{name: "untracked route stays unlinked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			database := dbtest.Open(t)
			var trackedRepoID int64
			if tt.trackRoute {
				var err error
				trackedRepoID, err = reposeed.Seed(t.Context(), database, db.RepoIdentity{
					Platform: "github", PlatformHost: "github.com",
					Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
				})
				require.NoError(err)
			}
			handler := New(Deps{DB: database})
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
				defer cancel()
				require.NoError(handler.Shutdown(ctx))
			})

			created, err := handler.registerProjectAtPath(
				t.Context(), t.TempDir(), "Widget",
				&platformIdentityPayload{
					Platform: "github", PlatformHost: "github.com",
					Owner: "acme", Name: "widget",
				},
				"main",
			)
			require.NoError(err)

			var repoID sql.NullInt64
			require.NoError(database.ReadDB().QueryRowContext(t.Context(),
				`SELECT repo_id FROM forge_projects WHERE id = ?`, created.ID,
			).Scan(&repoID))
			repos, err := database.ListRepos(t.Context())
			require.NoError(err)
			if tt.trackRoute {
				assert.Equal(sql.NullInt64{Int64: trackedRepoID, Valid: true}, repoID)
				assert.Len(repos, 1)
				return
			}
			assert.False(repoID.Valid)
			assert.Empty(repos, "registration must not create a repository row")
		})
	}
}

func TestWorktreeLifecycleProblemMapsExistingBranch(t *testing.T) {
	t.Parallel()
	err := worktreeLifecycleProblem(
		managedworktree.ErrBranchAlreadyExists, "body.setup_script",
	)

	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(t, ok, "want *ProblemError, got %T", err)
	assert.Equal(t, http.StatusConflict, problem.Status)
	assert.Equal(t, httpapi.CodeBranchConflict, problem.Code)
}

func TestManagedWorktreeExecutionUsesSharedProcessLimiter(t *testing.T) { //nolint:paralleltest // swaps the procutil default limiter
	require := require.New(t)
	restore := procutil.SetDefaultLimiterForTest(
		procutil.NewLimiterWithAcquireTimeout(1, time.Millisecond), //nolint:kennlint // deadlinetest: the held process slot must expire for both managed worktree commands
	)
	t.Cleanup(restore)
	release, err := procutil.TryAcquire(t.Context(), "hold test slot")
	require.NoError(err)
	t.Cleanup(release)

	_, err = runManagedWorktreeGit(
		t.Context(), gitsafe.Runner(), t.TempDir(), "status",
	)
	require.ErrorIs(err, procutil.ErrProcessLimitReached)

	err = runManagedWorktreeHook(t.Context(), managedworktree.HookCommand{
		Script: "/bin/true", Dir: t.TempDir(), Env: os.Environ(),
	})
	require.ErrorIs(err, procutil.ErrProcessLimitReached)
}

func TestCreateProjectWorktreeFromMergeRequestUsesHubFacts(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		return strings.TrimSpace(string(gitfixture.Run(t, dir, args...)))
	}
	origin := filepath.Join(t.TempDir(), "origin")
	require.NoError(os.MkdirAll(origin, 0o755))
	runGit(origin, "init", "-q", "-b", "main")
	runGit(origin, "config", "user.email", "test@example.com")
	runGit(origin, "config", "user.name", "Test User")
	runGit(origin, "config", "commit.gpgsign", "false")
	runGit(origin, "commit", "--allow-empty", "-m", "initial")
	runGit(origin, "checkout", "-q", "-b", "feature/seven")
	runGit(origin, "commit", "--allow-empty", "-m", "pull request head")
	headSHA := runGit(origin, "rev-parse", "HEAD")
	runGit(origin, "update-ref", "refs/pull/7/head", headSHA)
	runGit(origin, "checkout", "-q", "main")
	projectRoot := filepath.Join(t.TempDir(), "project")
	runGit(filepath.Dir(projectRoot), "clone", "-q", origin, projectRoot)

	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{
		DisplayName: "Widget", LocalPath: projectRoot,
		RepoID: sql.NullInt64{Int64: repoID, Valid: true}, DefaultBranch: "main",
	})
	require.NoError(err)
	facts := MergeRequestWorktreeFacts{
		Number: 7, URL: "https://github.com/acme/widget/pull/7",
		State: "open", Title: "Federated worktree", HeadBranch: "feature/seven",
		HeadRepoCloneURL: origin, ExpectedHeadSHA: headSHA,
	}
	resolver := stubLaunchSpecResolver{mergeRequestFacts: &facts}
	coordinator, err := workspace.NewRepositoryCoordinator("")
	require.NoError(err)
	handler := New(Deps{
		RepositoryWorktrees:        coordinator,
		DB:                         database,
		Resolver:                   httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{DB: database}),
		MergeRequestWorktreeSource: resolver,
		EnrichmentDisabled:         true,
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(handler.Shutdown(ctx))
	})
	mux := http.NewServeMux()
	api := humago.NewWithPrefix(mux, "/api/v1", huma.DefaultConfig("workspace test", "1"))
	handler.Register(api)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	destination := filepath.Join(t.TempDir(), "worktree")
	body, err := json.Marshal(map[string]any{
		"number": 7, "branch": "review/pr-7", "path": destination,
	})
	require.NoError(err)
	response, err := server.Client().Post(
		server.URL+"/api/v1/projects/"+project.ID+"/worktrees/from-merge-request",
		"application/json", bytes.NewReader(body),
	)
	require.NoError(err)
	defer response.Body.Close()

	responseBody, err := io.ReadAll(response.Body)
	require.NoError(err)
	require.Equal(http.StatusCreated, response.StatusCode, string(responseBody))
	assert.Equal(headSHA, runGit(destination, "rev-parse", "HEAD"))
	localMR, err := database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 7)
	require.NoError(err)
	assert.Nil(localMR)
}

// A rollback that leaves files behind must not hide why creation failed:
// the response keeps the cause's status and code and flags the leftovers.
func TestWorktreeLifecycleProblemKeepsCauseWhenCleanupIsIncomplete(t *testing.T) {
	t.Parallel()
	cleanup := fmt.Errorf("%w: path %q", managedworktree.ErrWorktreeCleanupIncomplete, "/work/checkout")
	for _, tt := range []struct {
		name   string
		cause  error
		status int
		code   httpapi.ProblemCode
	}{
		{"hook failure", &managedworktree.HookError{Script: "setup.sh", ExitCode: 3, Stderr: "boom"}, http.StatusUnprocessableEntity, httpapi.CodeHookFailed},
		{"branch conflict", managedworktree.ErrBranchAlreadyExists, http.StatusConflict, httpapi.CodeBranchConflict},
		{"unclassified", errors.New("disk full"), http.StatusInternalServerError, httpapi.CodeInternalError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := worktreeLifecycleProblem(errors.Join(tt.cause, cleanup), "body.setup_script")

			problem, ok := errors.AsType[*httpapi.ProblemError](err)
			require.True(t, ok, "want *ProblemError, got %T", err)
			assert.Equal(t, tt.status, problem.Status)
			assert.Equal(t, tt.code, problem.Code)
			assert.Equal(t, true, problem.Details["cleanupIncomplete"])
			assert.Contains(t, problem.Detail, "/work/checkout")
		})
	}
}

func TestForgetProjectWorktreeRuntimeSessionIfExitedWaitsForBusyWriter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		ctx := t.Context()
		database := dbtest.Open(t)
		runtime := localruntime.NewManager(localruntime.Options{})
		t.Cleanup(runtime.Shutdown)
		handler := New(Deps{DB: database, Runtime: runtime})
		t.Cleanup(func() {
			shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			require.NoError(handler.Shutdown(shutdownCtx))
		})
		project, err := database.CreateProject(ctx, db.CreateProjectInput{
			LocalPath: t.TempDir(), DisplayName: "Example", DefaultBranch: "main",
		})
		require.NoError(err)
		worktree, err := database.CreateProjectWorktree(ctx, db.CreateProjectWorktreeInput{
			ProjectID: project.ID, Branch: "feature", Path: t.TempDir(),
		})
		require.NoError(err)
		session := localruntime.SessionInfo{
			Key: worktree.ID + "_helper", WorkspaceID: ProjectWorktreeRuntimeScope(worktree.ID),
			TargetKey: "helper", TmuxSession: "project-runtime-exited",
			CreatedAt: time.Date(2026, 11, 12, 3, 37, 1, 0, time.UTC),
		}
		require.NoError(database.UpsertProjectWorktreeTmuxSession(ctx, &db.ProjectWorktreeTmuxSession{
			WorktreeID: worktree.ID, SessionKey: session.Key, SessionName: session.TmuxSession,
			TargetKey: session.TargetKey, CreatedAt: session.CreatedAt,
		}))

		// SQLite has one writer. This cleanup once gave its delete two seconds,
		// and nothing removes the row of a dead session later. Hold it longer.
		held := make(chan struct{})
		release := make(chan struct{})
		holderDone := make(chan error, 1)
		go func() {
			holderDone <- database.Tx(context.WithoutCancel(ctx), func(*sql.Tx) error {
				close(held)
				<-release
				return nil
			})
		}()
		<-held
		// The synctest clock makes these three seconds pass at once.
		releaseTimer := time.AfterFunc(3*time.Second, func() { close(release) })
		defer releaseTimer.Stop()

		handler.forgetProjectWorktreeRuntimeSessionIfExited(
			ctx, session.WorkspaceID, worktree.ID, session,
		)

		require.NoError(<-holderDone)
		rows, err := database.ListProjectWorktreeTmuxSessions(ctx, worktree.ID)
		require.NoError(err)
		require.Empty(rows)
	})
}

func TestCreateProjectWorkspaceRejectsMissingAndStaleProjects(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	handler := New(Deps{DB: database, Workspaces: workspacetest.NewManager(t, database, t.TempDir())})
	_, err := handler.createProjectWorkspace(t.Context(), &createProjectWorkspaceInput{ProjectID: "missing"})
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok)
	require.Equal(http.StatusNotFound, problem.Status)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "example", LocalPath: t.TempDir()})
	require.NoError(err)
	require.NoError(database.MarkProjectStale(t.Context(), project.ID, time.Now()))
	listed, err := handler.listProjects(t.Context(), nil)
	require.NoError(err)
	require.Len(listed.Body.Projects, 1)
	require.True(listed.Body.Projects[0].IsStale)
	_, err = handler.createProjectWorkspace(t.Context(), &createProjectWorkspaceInput{ProjectID: project.ID})
	problem, ok = errors.AsType[*httpapi.ProblemError](err)
	require.True(ok)
	require.Equal(http.StatusConflict, problem.Status)
}

func TestCreateProjectWorkspaceReturnsExistingBranch(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "example", LocalPath: t.TempDir()})
	require.NoError(err)
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "existing", ProjectID: project.ID, RepoName: project.DisplayName, ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey: db.AdHocWorkspaceItemKey("feature"), GitHeadRef: "feature", WorktreePath: t.TempDir(), Status: "ready",
	}))
	handler := New(Deps{DB: database, Workspaces: workspacetest.NewManager(t, database, t.TempDir())})
	input := &createProjectWorkspaceInput{ProjectID: project.ID}
	branch := "feature"
	input.Body.Branch = &branch
	result, err := handler.createProjectWorkspace(t.Context(), input)
	require.NoError(err)
	require.Equal(http.StatusAccepted, result.Status)
	require.Equal("existing", result.Body.ID)
	require.False(result.Body.Created)
}

func TestDeleteProjectWithManagedWorkspacePreservesWorktreeSession(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "example", LocalPath: t.TempDir()})
	require.NoError(err)
	worktree, err := database.CreateProjectWorktree(t.Context(), db.CreateProjectWorktreeInput{ProjectID: project.ID, Branch: "main", Path: t.TempDir()})
	require.NoError(err)
	require.NoError(database.UpsertProjectWorktreeTmuxSession(t.Context(), &db.ProjectWorktreeTmuxSession{
		WorktreeID: worktree.ID, SessionKey: "session", SessionName: "fixture", TargetKey: "shell", CreatedAt: time.Now(),
	}))
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "workspace", ProjectID: project.ID, RepoName: project.DisplayName, ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey: "adhoc:feature", GitHeadRef: "feature", WorktreePath: t.TempDir(), Status: "ready",
	}))
	handler := New(Deps{DB: database, TmuxCommand: []string{"true"}})
	_, err = handler.deleteProject(t.Context(), &projectIDInput{ProjectID: project.ID})
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(ok)
	require.Equal(http.StatusConflict, problem.Status)
	sessions, err := database.ListProjectWorktreeTmuxSessions(t.Context(), worktree.ID)
	require.NoError(err)
	require.Len(sessions, 1)
}
