package workspaceapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace/prmonitor"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitealike"
)

type pushedHeadProviderClient struct {
	ghclient.Client
	getPullRequest func(context.Context, string, string, int) (*gh.PullRequest, error)
	getRepository  func(context.Context, string, string) (*gh.Repository, error)
	ciCalls        atomic.Int64
}

func (c *pushedHeadProviderClient) GetRepository(
	ctx context.Context, owner, name string,
) (*gh.Repository, error) {
	if c.getRepository != nil {
		return c.getRepository(ctx, owner, name)
	}
	return c.Client.GetRepository(ctx, owner, name)
}

// GetRepositoryByID serves the widget fixture by its provider ID; the shared
// fixture client only knows routes it has seeded items for.
func (c *pushedHeadProviderClient) GetRepositoryByID(
	ctx context.Context, owner, name string, id int64,
) (*gh.Repository, error) {
	if id == testutil.FixtureRepoID("acme", "widget") {
		return c.GetRepository(ctx, "acme", "widget")
	}
	return c.Client.GetRepositoryByID(ctx, owner, name, id)
}

func (c *pushedHeadProviderClient) GetPullRequest(
	ctx context.Context, owner, name string, number int,
) (*gh.PullRequest, error) {
	return c.getPullRequest(ctx, owner, name, number)
}

func (c *pushedHeadProviderClient) GetCombinedStatus(
	ctx context.Context, owner, name, ref string,
) (*gh.CombinedStatus, error) {
	c.ciCalls.Add(1)
	return c.Client.GetCombinedStatus(ctx, owner, name, ref)
}

type pushedHeadIntegrationFixture struct {
	database *db.DB
	handler  *Handler
	events   []Event
	jobs     []func()
}

func newPushedHeadIntegrationFixture(
	t *testing.T,
	provider *pushedHeadProviderClient,
) *pushedHeadIntegrationFixture {
	t.Helper()
	database := dbtest.Open(t)
	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": provider},
		database,
		nil,
		[]ghclient.RepoRef{{
			Platform: "github", PlatformHost: "github.com",
			Owner: "acme", Name: "widget",
		}},
		time.Minute,
		nil,
		nil,
	)
	t.Cleanup(syncer.Stop)
	fixture := &pushedHeadIntegrationFixture{database: database}
	manager := workspacetest.NewManager(t, database, t.TempDir())
	fixture.handler = New(Deps{
		DB: database, Workspaces: manager, Syncer: syncer,
		Broadcast: func(event Event) uint64 {
			fixture.events = append(fixture.events, event)
			return uint64(len(fixture.events))
		},
		EnqueueDetailSync: func(
			_ string,
			_ []any,
			_ db.Repo, _ int,
			run func(context.Context) error,
			onSuccess func(context.Context),
		) bool {
			fixture.jobs = append(fixture.jobs, func() {
				ctx := t.Context()
				if err := run(ctx); err == nil {
					onSuccess(ctx)
				}
			})
			return true
		},
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(t, fixture.handler.Shutdown(ctx))
	})
	return fixture
}

func newPushedHeadProvider(
	getPullRequest func(context.Context, string, string, int) (*gh.PullRequest, error),
) *pushedHeadProviderClient {
	return &pushedHeadProviderClient{
		Client:         testutil.NewFixtureClient(),
		getPullRequest: getPullRequest,
	}
}

func TestWorkspacePushedHeadPassRefreshesProviderAndPublishesWireEvents(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	var newHead string
	newTitle := "Updated after push"
	provider := newPushedHeadProvider(func(
		_ context.Context, owner, name string, number int,
	) (*gh.PullRequest, error) {
		require.Equal("acme", owner)
		require.Equal("widget", name)
		require.Equal(1, number)
		return pushedHeadPullRequest(newTitle, newHead), nil
	})
	fixture := newPushedHeadIntegrationFixture(t, provider)
	worktreePath, oldHead := setupPushedHeadIntegrationWorktree(t)
	repoID := seedPushedHeadIntegrationPR(t, fixture.database, oldHead)
	insertPushedHeadIntegrationWorkspace(t, fixture.database, worktreePath)
	newHead = pushPushedHeadIntegrationCommit(t, worktreePath)

	fixture.handler.runWorkspacePushedHeadObserverPass(t.Context())

	require.Len(fixture.events, 2)
	assert.Equal("workspace_pushed_head_changed", fixture.events[0].Type)
	assert.Equal("workspace_pr_refresh_queued", fixture.events[1].Type)
	require.Len(fixture.jobs, 1)
	payloadJSON, err := json.Marshal(fixture.events[0].Data)
	require.NoError(err)
	var payload WorkspacePushedHeadChangedPayload
	require.NoError(json.Unmarshal(payloadJSON, &payload))
	assert.Equal("ws-pr", payload.WorkspaceID)
	assert.Equal("github", payload.Provider)
	assert.Equal("github.com", payload.PlatformHost)
	assert.Equal("acme/widget", payload.RepoPath)
	assert.Equal(oldHead, payload.OldSHA)
	assert.Equal(newHead, payload.NewSHA)

	fixture.jobs[0]()
	require.Len(fixture.events, 3)
	assert.Equal("pr_detail_refreshed", fixture.events[2].Type)
	stored, err := fixture.database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(err)
	require.NotNil(stored)
	assert.Equal(newTitle, stored.Title)
	assert.Equal(newHead, stored.PlatformHeadSHA)
}

func TestWorkspacePushedHeadPassIgnoresLocalOnlyCommit(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	var detailSyncCalls atomic.Int64
	provider := newPushedHeadProvider(func(
		context.Context, string, string, int,
	) (*gh.PullRequest, error) {
		detailSyncCalls.Add(1)
		return nil, nil
	})
	fixture := newPushedHeadIntegrationFixture(t, provider)
	worktreePath, pushedHead := setupPushedHeadIntegrationWorktree(t)
	repoID := seedPushedHeadIntegrationPR(t, fixture.database, pushedHead)
	insertPushedHeadIntegrationWorkspace(t, fixture.database, worktreePath)
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "feature.txt"), []byte("local only\n"), 0o644,
	))
	runGit(t, worktreePath, "add", ".")
	runGit(t, worktreePath, "commit", "-m", "local-only commit")

	fixture.handler.runWorkspacePushedHeadObserverPass(t.Context())

	assert.Empty(fixture.events)
	assert.Empty(fixture.jobs)
	assert.Zero(detailSyncCalls.Load())
	stored, err := fixture.database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(err)
	require.NotNil(stored)
	assert.Equal("Old title", stored.Title)
	assert.Equal(pushedHead, stored.PlatformHeadSHA)
}

func TestWorkspacePushedHeadPassStopsAfterNonConvergingRefresh(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	providerHead := "e2e0000000000000000000000000000000000000"
	var detailSyncCalls atomic.Int64
	provider := newPushedHeadProvider(func(
		context.Context, string, string, int,
	) (*gh.PullRequest, error) {
		detailSyncCalls.Add(1)
		return pushedHeadPullRequest("Moved elsewhere", providerHead), nil
	})
	fixture := newPushedHeadIntegrationFixture(t, provider)
	worktreePath, _ := setupPushedHeadIntegrationWorktree(t)
	seedPushedHeadIntegrationPR(t, fixture.database, providerHead)
	insertPushedHeadIntegrationWorkspace(t, fixture.database, worktreePath)

	fixture.handler.runWorkspacePushedHeadObserverPass(t.Context())
	require.Len(fixture.jobs, 1)
	fixture.jobs[0]()
	require.Equal(int64(1), detailSyncCalls.Load())
	eventsAfterRefresh := len(fixture.events)

	fixture.handler.runWorkspacePushedHeadObserverPass(t.Context())
	assert.Len(fixture.events, eventsAfterRefresh)
	assert.Len(fixture.jobs, 1)
	assert.Equal(int64(1), detailSyncCalls.Load())

	pushPushedHeadIntegrationCommit(t, worktreePath)
	fixture.handler.runWorkspacePushedHeadObserverPass(t.Context())
	require.Len(fixture.jobs, 2)
	assert.Equal("workspace_pushed_head_changed", fixture.events[eventsAfterRefresh].Type)
	assert.Equal("workspace_pr_refresh_queued", fixture.events[eventsAfterRefresh+1].Type)
	fixture.jobs[1]()
	assert.Equal(int64(2), detailSyncCalls.Load())
}

func TestWorkspacePushedHeadPassIgnoresRemovedPullRequest(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	var detailSyncCalls atomic.Int64
	provider := newPushedHeadProvider(func(
		context.Context, string, string, int,
	) (*gh.PullRequest, error) {
		detailSyncCalls.Add(1)
		return nil, nil
	})
	fixture := newPushedHeadIntegrationFixture(t, provider)
	worktreePath, oldHead := setupPushedHeadIntegrationWorktree(t)
	repoID := seedPushedHeadIntegrationPR(t, fixture.database, oldHead)
	insertPushedHeadIntegrationWorkspace(t, fixture.database, worktreePath)
	pushPushedHeadIntegrationCommit(t, worktreePath)
	markPushedHeadIntegrationPRRemoved(t, fixture.database, repoID)

	fixture.handler.runWorkspacePushedHeadObserverPass(t.Context())

	require.Empty(fixture.events)
	require.Empty(fixture.jobs)
	require.Zero(detailSyncCalls.Load())
	require.Zero(provider.ciCalls.Load())
}

func TestWorkspacePushedHeadQueuedRefreshRechecksRemovedPullRequest(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	var detailSyncCalls atomic.Int64
	provider := newPushedHeadProvider(func(
		context.Context, string, string, int,
	) (*gh.PullRequest, error) {
		detailSyncCalls.Add(1)
		return nil, nil
	})
	fixture := newPushedHeadIntegrationFixture(t, provider)
	worktreePath, oldHead := setupPushedHeadIntegrationWorktree(t)
	repoID := seedPushedHeadIntegrationPR(t, fixture.database, oldHead)
	insertPushedHeadIntegrationWorkspace(t, fixture.database, worktreePath)
	pushPushedHeadIntegrationCommit(t, worktreePath)

	fixture.handler.runWorkspacePushedHeadObserverPass(t.Context())
	require.Len(fixture.jobs, 1)
	markPushedHeadIntegrationPRRemoved(t, fixture.database, repoID)
	fixture.jobs[0]()

	require.Zero(detailSyncCalls.Load())
	require.Zero(provider.ciCalls.Load())
	require.Len(fixture.events, 2, "removed pull must not publish refresh success")
}

func TestWorkspacePushedHeadQueuedCIRefreshRechecksRemovedPullRequest(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	provider := newPushedHeadProvider(func(
		context.Context, string, string, int,
	) (*gh.PullRequest, error) {
		return nil, nil
	})
	fixture := newPushedHeadIntegrationFixture(t, provider)
	worktreePath, headSHA := setupPushedHeadIntegrationWorktree(t)
	repoID := seedPushedHeadIntegrationPR(t, fixture.database, headSHA)
	insertPushedHeadIntegrationWorkspace(t, fixture.database, worktreePath)
	require.NoError(fixture.database.UpdateMRCIStatusForHead(
		t.Context(), repoID, 1, headSHA, nil, func(db.CIState) (db.CIState, error) {
			return db.CIState{Status: "pending", ChecksJSON: `[]`, HadPending: true}, nil
		},
	))
	change := prmonitor.PushedHeadUpdate{
		WorkspaceID: "ws-pr", RepoID: repoID, Provider: platform.KindGitHub,
		PlatformHost: "github.com", RepoPath: "acme/widget",
		Owner: "acme", Name: "widget", Number: 1, NewSHA: headSHA,
	}

	fixture.handler.maybeEnqueuePushedHeadCIRefresh(t.Context(), change)
	require.Len(fixture.jobs, 1)
	markPushedHeadIntegrationPRRemoved(t, fixture.database, repoID)
	fixture.jobs[0]()

	require.Zero(provider.ciCalls.Load())
	require.Len(fixture.events, 1, "removed pull must not publish CI refresh success")
}

func TestLookupPushedHeadMRDoesNotFollowReusedRepositoryRoute(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	fixture := newPushedHeadIntegrationFixture(t, newPushedHeadProvider(nil))
	repoID := seedPushedHeadIntegrationPR(t, fixture.database, "old-head")
	replacementIdentity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	replacementIdentity.Key = platform.RepositoryIDKey(1002)
	replacement, err := fixture.database.ObserveRepository(
		t.Context(), replacementIdentity,
	)
	require.NoError(err)
	require.NotNil(replacement)

	repo, mr := fixture.handler.lookupPushedHeadMR(t.Context(), prmonitor.PushedHeadUpdate{
		WorkspaceID: "ws-pr", RepoID: repoID, Provider: platform.KindGitHub,
		PlatformHost: "github.com", RepoPath: "acme/widget",
		Owner: "acme", Name: "widget", Number: 1,
	})
	require.Nil(repo)
	require.Nil(mr)
}

func TestWorkspacePushedHeadQueuedRefreshStopsWhenRouteIsReusedDuringSync(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	var detailSyncCalls atomic.Int64
	provider := newPushedHeadProvider(func(
		context.Context, string, string, int,
	) (*gh.PullRequest, error) {
		detailSyncCalls.Add(1)
		return pushedHeadPullRequest("replacement title", "replacement-head"), nil
	})
	fixture := newPushedHeadIntegrationFixture(t, provider)
	worktreePath, oldHead := setupPushedHeadIntegrationWorktree(t)
	repoID := seedPushedHeadIntegrationPR(t, fixture.database, oldHead)
	insertPushedHeadIntegrationWorkspace(t, fixture.database, worktreePath)
	pushPushedHeadIntegrationCommit(t, worktreePath)

	fixture.handler.runWorkspacePushedHeadObserverPass(t.Context())
	require.Len(fixture.jobs, 1)
	provider.getRepository = func(
		ctx context.Context, owner, name string,
	) (*gh.Repository, error) {
		replacementIdentity := db.GitHubRepoIdentity("github.com", owner, name)
		replacementIdentity.Key = platform.RepositoryIDKey(1002)
		_, err := fixture.database.ObserveRepository(
			ctx, replacementIdentity,
		)
		require.NoError(err)
		allowed := true
		repositoryID, ok := replacementIdentity.Key.ID()
		require.True(ok)
		return &gh.Repository{
			Name: &name, ID: &repositoryID, Owner: &gh.User{Login: &owner},
			AllowSquashMerge: &allowed, AllowMergeCommit: &allowed,
			AllowRebaseMerge: &allowed,
		}, nil
	}

	fixture.jobs[0]()

	require.Zero(detailSyncCalls.Load())
	stored, err := fixture.database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(err)
	require.NotNil(stored)
	require.Equal("Old title", stored.Title)
	require.Equal(oldHead, stored.PlatformHeadSHA)
}

func pushedHeadPullRequest(title, headSHA string) *gh.PullRequest {
	state := "open"
	body := "updated body"
	url := "https://github.com/acme/widget/pull/1"
	now := gh.Timestamp{Time: time.Date(2026, 5, 20, 14, 15, 0, 0, time.UTC)}
	cloneURL := "https://github.com/acme/widget.git"
	fullName := "acme/widget"
	return &gh.PullRequest{
		ID:        new(int64(1001)),
		Number:    new(1),
		Title:     &title,
		Body:      &body,
		State:     &state,
		HTMLURL:   &url,
		User:      &gh.User{Login: new("octocat")},
		CreatedAt: &now,
		UpdatedAt: &now,
		Head: &gh.PullRequestBranch{
			Ref: new("feature"), SHA: &headSHA,
			Repo: &gh.Repository{CloneURL: &cloneURL, FullName: &fullName},
		},
		Base: &gh.PullRequestBranch{Ref: new("main"), SHA: new("base-sha")},
	}
}

func seedPushedHeadIntegrationPR(t *testing.T, database *db.DB, oldHead string) int64 {
	t.Helper()
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	repoID, err := reposeed.Seed(
		t.Context(), database, identity,
	)
	require.NoError(t, err)
	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 1001, Number: 1,
		URL: "https://github.com/acme/widget/pull/1", Title: "Old title",
		Author: "octocat", State: db.MergeRequestStateOpen, Body: "old body",
		HeadBranch: "feature", BaseBranch: "main", PlatformHeadSHA: oldHead,
		HeadRepoCloneURL: "https://github.com/acme/widget.git",
		CreatedAt:        now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(t, err)
	return repoID
}

func setupPushedHeadIntegrationWorktree(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	worktree := filepath.Join(dir, "worktree")
	runGit(t, dir, "init", "--bare", "--initial-branch=main", remote)
	runGit(t, dir, "clone", remote, worktree)
	runGit(t, worktree, "config", "user.email", "test@test.com")
	runGit(t, worktree, "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(filepath.Join(worktree, "base.txt"), []byte("base\n"), 0o644))
	runGit(t, worktree, "add", ".")
	runGit(t, worktree, "commit", "-m", "base commit")
	runGit(t, worktree, "push", "origin", "main")
	runGit(t, worktree, "checkout", "-b", "feature")
	require.NoError(t, os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("first\n"), 0o644))
	runGit(t, worktree, "add", ".")
	runGit(t, worktree, "commit", "-m", "feature commit")
	runGit(t, worktree, "push", "-u", "origin", "feature")
	return worktree, gitSHA(t, worktree, "refs/remotes/origin/feature")
}

func pushPushedHeadIntegrationCommit(t *testing.T, worktree string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("second\n"), 0o644))
	runGit(t, worktree, "add", ".")
	runGit(t, worktree, "commit", "-m", "second feature commit")
	runGit(t, worktree, "push", "origin", "feature")
	return gitSHA(t, worktree, "refs/remotes/origin/feature")
}

func gitSHA(t *testing.T, dir, ref string) string {
	t.Helper()
	return runGitOutput(t, dir, "rev-parse", ref)
}

func runGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	output, err := gitsafe.Runner().Output(t.Context(), dir, args...)
	require.NoError(t, err)
	return strings.TrimSpace(string(output))
}

func insertPushedHeadIntegrationWorkspace(
	t *testing.T, database *db.DB, worktreePath string,
) {
	t.Helper()
	require.NoError(t, database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-pr", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 1,
		GitHeadRef: "feature", WorkspaceBranch: "feature",
		WorktreePath: worktreePath, TmuxSession: "kenn-forge-ws-pr", Status: "ready",
	}))
	require.NoError(t, database.PutWorkspaceLaunchSpec(
		t.Context(), "ws-pr", workspaceLaunchSpecForRequest(
			providerplane.WorkspaceLaunchRequest{
				Repository: providerplane.RepositoryRoute{
					Provider: "github", PlatformHost: "github.com",
					Owner: "acme", Name: "widget",
				},
				ItemType:   db.WorkspaceItemTypePullRequest,
				ItemNumber: 1, ItemKey: "1", GitHeadRef: "feature",
			},
			time.Now().UTC(),
		),
	))
}

func markPushedHeadIntegrationPRRemoved(
	t *testing.T, database *db.DB, repoID int64,
) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	_, err := database.WriteDB().ExecContext(t.Context(), `
		INSERT INTO forge_archive_items (
			repo_id, item_type, item_number, provider_item_id,
			provider_created_at, provider_updated_at, lifecycle_state
		) VALUES (?, 'merge_request', 1, 'pull-1', ?, ?, 'removed_upstream')`,
		repoID, now, now,
	)
	require.NoError(t, err)
}

type pushedHeadGiteaTransport struct {
	mu             sync.Mutex
	pr             gitealike.PullRequestDTO
	mergeableSeq   []bool
	getPRCallCount int
}

func (t *pushedHeadGiteaTransport) GetRepository(context.Context, string, string) (gitealike.RepositoryDTO, error) {
	return gitealike.RepositoryDTO{
		ID: 42, Owner: gitealike.UserDTO{UserName: "acme"}, Name: "widget",
		FullName: "acme/widget", DefaultBranch: "main",
	}, nil
}

func (t *pushedHeadGiteaTransport) GetRepositoryByID(ctx context.Context, _ int64) (gitealike.RepositoryDTO, error) {
	return t.GetRepository(ctx, "acme", "widget")
}

func (t *pushedHeadGiteaTransport) ListUserRepositories(context.Context, string, gitealike.PageOptions) ([]gitealike.RepositoryDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func (t *pushedHeadGiteaTransport) ListOrgRepositories(context.Context, string, gitealike.PageOptions) ([]gitealike.RepositoryDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func (t *pushedHeadGiteaTransport) ListOpenPullRequests(context.Context, platform.RepoRef, gitealike.PageOptions) ([]gitealike.PullRequestDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func (t *pushedHeadGiteaTransport) GetPullRequest(context.Context, platform.RepoRef, int) (gitealike.PullRequestDTO, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	idx := t.getPRCallCount
	t.getPRCallCount++
	pr := t.pr
	if len(t.mergeableSeq) > 0 {
		if idx >= len(t.mergeableSeq) {
			idx = len(t.mergeableSeq) - 1
		}
		v := t.mergeableSeq[idx]
		pr.Mergeable = &v
	}
	return pr, nil
}

func (t *pushedHeadGiteaTransport) ListPullRequestComments(context.Context, platform.RepoRef, int, gitealike.PageOptions) ([]gitealike.CommentDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func (t *pushedHeadGiteaTransport) ListPullRequestReviews(context.Context, platform.RepoRef, int, gitealike.PageOptions) ([]gitealike.ReviewDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func (t *pushedHeadGiteaTransport) ListPullRequestCommits(context.Context, platform.RepoRef, int, gitealike.PageOptions) ([]gitealike.CommitDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func (t *pushedHeadGiteaTransport) ListOpenIssues(context.Context, platform.RepoRef, gitealike.PageOptions) ([]gitealike.IssueDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func (t *pushedHeadGiteaTransport) GetIssue(context.Context, platform.RepoRef, int) (gitealike.IssueDTO, error) {
	return gitealike.IssueDTO{}, nil
}

func (t *pushedHeadGiteaTransport) ListIssueComments(context.Context, platform.RepoRef, int, gitealike.PageOptions) ([]gitealike.CommentDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func (t *pushedHeadGiteaTransport) ListReleases(context.Context, platform.RepoRef, gitealike.PageOptions) ([]gitealike.ReleaseDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func (t *pushedHeadGiteaTransport) ListTags(context.Context, platform.RepoRef, gitealike.PageOptions) ([]gitealike.TagDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func (t *pushedHeadGiteaTransport) ListStatuses(context.Context, platform.RepoRef, string, gitealike.PageOptions) ([]gitealike.StatusDTO, gitealike.Page, error) {
	return nil, gitealike.Page{}, nil
}

func TestWorkspacePushedHeadRechecksGiteaMergeableAfterPush(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name               string
		mergeableSeq       []bool
		wantState          string
		wantEnqueued       int
		wantRefreshedCount int
	}{
		{
			name:               "clears transient conflict on follow-up retry",
			mergeableSeq:       []bool{false, false, true},
			wantState:          "clean",
			wantEnqueued:       3,
			wantRefreshedCount: 2,
		},
		{
			name:               "stops after bounded retries when conflict persists",
			mergeableSeq:       []bool{false, false, false, true},
			wantState:          "dirty",
			wantEnqueued:       3,
			wantRefreshedCount: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				require := require.New(t)
				assert := assert.New(t)
				now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
				const newHead = "2222222222222222222222222222222222222222"

				transport := &pushedHeadGiteaTransport{
					pr: gitealike.PullRequestDTO{
						ID:        701,
						Index:     7,
						HTMLURL:   "https://gitea.example.com/acme/widget/pulls/7",
						Title:     "Clean after check",
						User:      gitealike.UserDTO{UserName: "ada"},
						State:     "open",
						Head:      gitealike.BranchDTO{Ref: "feature", SHA: newHead},
						Base:      gitealike.BranchDTO{Ref: "main", SHA: "base-tip"},
						MergeBase: "merge-base-1",
						Created:   now,
						Updated:   now,
					},
					// Gitea answers mergeable=false while still checking right after a
					// push, then mergeable=true once checking finishes without bumping updated_at.
					mergeableSeq: tc.mergeableSeq,
				}
				provider := gitealike.NewProvider(platform.KindGitea, "gitea.example.com", transport)
				registry, err := platform.NewRegistry(provider)
				require.NoError(err)

				database := dbtest.Open(t)
				identity := db.RepoIdentity{
					Platform:     "gitea",
					PlatformHost: "gitea.example.com",
					Owner:        "acme",
					Name:         "widget",
					RepoPath:     "acme/widget",
					Key:          platform.RepositoryIDKey(42),
				}
				repoID, err := reposeed.Seed(t.Context(), database, identity)
				require.NoError(err)
				_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
					RepoID: repoID, PlatformID: 701, Number: 7,
					URL: "https://gitea.example.com/acme/widget/pulls/7", Title: "Clean after check",
					Author: "ada", State: db.MergeRequestStateOpen,
					HeadBranch: "feature", BaseBranch: "main",
					PlatformHeadSHA: "1111111111111111111111111111111111111111",
					PlatformBaseSHA: "merge-base-1",
					CreatedAt:       now, UpdatedAt: now, LastActivityAt: now,
				})
				require.NoError(err)

				syncer := ghclient.NewSyncerWithRegistry(
					registry,
					database,
					nil,
					[]ghclient.RepoRef{{
						Platform:     platform.KindGitea,
						PlatformHost: "gitea.example.com",
						Owner:        "acme",
						Name:         "widget",
						RepoPath:     "acme/widget",
						Key:          platform.RepositoryIDKey(42),
					}},
					time.Minute,
					nil,
					map[string]*ghclient.SyncBudget{
						ghclient.RateBucketKey("gitea", "gitea.example.com", "host"): ghclient.NewSyncBudget(100),
					},
				)
				t.Cleanup(syncer.Stop)

				var eventsMu sync.Mutex
				var events []Event
				var enqueued atomic.Int32
				var jobsMu sync.Mutex
				var jobs []func()
				handler := New(Deps{
					DB:     database,
					Syncer: syncer,
					Broadcast: func(event Event) uint64 {
						eventsMu.Lock()
						defer eventsMu.Unlock()
						events = append(events, event)
						return uint64(len(events))
					},
					EnqueueDetailSync: func(
						_ string,
						_ []any,
						_ db.Repo, _ int,
						run func(context.Context) error,
						onSuccess func(context.Context),
					) bool {
						enqueued.Add(1)
						jobsMu.Lock()
						jobs = append(jobs, func() {
							if err := run(t.Context()); err == nil && onSuccess != nil {
								onSuccess(t.Context())
							}
						})
						jobsMu.Unlock()
						return true
					},
				})
				t.Cleanup(func() {
					shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
					defer cancel()
					require.NoError(handler.Shutdown(shutdownCtx))
				})

				drainJobs := func() {
					for {
						jobsMu.Lock()
						if len(jobs) == 0 {
							jobsMu.Unlock()
							return
						}
						job := jobs[0]
						jobs = jobs[1:]
						jobsMu.Unlock()
						job()
					}
				}

				change := prmonitor.PushedHeadUpdate{
					WorkspaceID:  "ws-7",
					RepoID:       repoID,
					Provider:     platform.KindGitea,
					PlatformHost: "gitea.example.com",
					RepoPath:     "acme/widget",
					Owner:        "acme",
					Name:         "widget",
					Number:       7,
					OldSHA:       "1111111111111111111111111111111111111111",
					NewSHA:       newHead,
				}
				require.True(handler.enqueueWorkspacePushedHeadRefresh(t.Context(), change))

				// Initial sync immediately after push observes dirty.
				drainJobs()
				stored, err := database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 7)
				require.NoError(err)
				require.NotNil(stored)
				assert.Equal("dirty", stored.MergeableState)

				// First recheck after 2s still sees dirty and schedules the second recheck.
				time.Sleep(2 * time.Second)
				synctest.Wait()
				drainJobs()
				stored, err = database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 7)
				require.NoError(err)
				assert.Equal("dirty", stored.MergeableState)

				// Second recheck after 4s runs and either clears the conflict or stops.
				time.Sleep(4 * time.Second)
				synctest.Wait()
				drainJobs()

				// Advancing further virtual time must not enqueue more retries.
				time.Sleep(time.Minute)
				synctest.Wait()
				drainJobs()

				stored, err = database.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 7)
				require.NoError(err)
				require.NotNil(stored)
				assert.Equal(tc.wantState, stored.MergeableState)
				assert.Equal(int32(tc.wantEnqueued), enqueued.Load())

				eventsMu.Lock()
				refreshedCount := 0
				for _, ev := range events {
					if ev.Type == "pr_detail_refreshed" {
						refreshedCount++
					}
				}
				eventsMu.Unlock()
				assert.Equal(tc.wantRefreshedCount, refreshedCount)
			})
		})
	}
}
