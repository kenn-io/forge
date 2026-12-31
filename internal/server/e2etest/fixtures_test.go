package e2etest

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/servertest"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

type localHealthResponse struct {
	Status string `json:"status"`
}

func setupTestServer(t *testing.T) (*server.Server, *db.DB) {
	t.Helper()
	database := dbtest.Open(t)

	syncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)

	srv := servertest.New(t, database, syncer, nil, "/", nil, server.ServerOptions{
		HostCheckAllowLoopbackAnyPort: true,
	})
	return srv, database
}

// setupTestServerWithSSEBufferSize boots a server whose SSE replay
// buffer holds the configured number of recent events. Used to exercise
// the stale-cursor path with a small, deterministic ring.
func setupTestServerWithSSEBufferSize(
	t *testing.T, size int,
) (*server.Server, *db.DB, *config.Config) {
	t.Helper()
	database := dbtest.Open(t)

	syncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)

	cfg := &config.Config{
		Host:          "127.0.0.1",
		Port:          8091,
		BasePath:      "/",
		SSEBufferSize: size,
	}
	srv := servertest.New(t, database, syncer, nil, "/", cfg, server.ServerOptions{
		HostCheck: authapi.HostCheckOptions{
			Bind:                 config.HostKey{Host: "127.0.0.1", Port: "8091"},
			AllowLoopbackAnyPort: true,
		},
	})
	return srv, database, cfg
}

func setupWithBasePath(t *testing.T, basePath string, _ any) *server.Server {
	t.Helper()
	database := dbtest.Open(t)

	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": &mockGH{}},
		database, nil, nil, time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)
	return servertest.New(t, database, syncer, nil, basePath, nil, server.ServerOptions{
		HostCheckAllowLoopbackAnyPort: true,
	})
}

func setupTestServerWithConfig(t *testing.T) (*server.Server, *db.DB, string) {
	t.Helper()
	return setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
`, &mockGH{})
}

func setupTestServerWithConfigContent(
	t *testing.T,
	cfgContent string,
	mock *mockGH,
) (*server.Server, *db.DB, string) {
	t.Helper()
	srv, database, cfgPath, _ := setupTestServerWithConfigContentAndSyncer(
		t, cfgContent, mock,
	)
	return srv, database, cfgPath
}

func setupTestServerWithConfigContentAndSyncer(
	t *testing.T,
	cfgContent string,
	mock *mockGH,
) (*server.Server, *db.DB, string, *ghclient.Syncer) {
	t.Helper()
	return setupTestServerWithConfigContentOptionsAndSyncer(
		t, cfgContent, mock, server.ServerOptions{
			HostCheckAllowLoopbackAnyPort: true,
		},
	)
}

func setupTestServerWithConfigContentAndOptions(
	t *testing.T,
	cfgContent string,
	mock *mockGH,
	options server.ServerOptions,
) (*server.Server, *db.DB, string) {
	t.Helper()
	options.HostCheckAllowLoopbackAnyPort = true
	srv, database, cfgPath, _ := setupTestServerWithConfigContentOptionsAndSyncer(
		t, cfgContent, mock, options,
	)
	return srv, database, cfgPath
}

func setupTestServerWithConfigContentOptionsAndSyncer(
	t *testing.T,
	cfgContent string,
	mock *mockGH,
	options server.ServerOptions,
) (*server.Server, *db.DB, string, *ghclient.Syncer) {
	t.Helper()

	dir := t.TempDir()
	database := dbtest.Open(t)

	cfgPath := filepath.Join(dir, "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o644))

	cfg, err := config.Load(cfgPath)
	require.NoError(t, err)

	clients := map[string]ghclient.Client{"github.com": mock}
	resolved := ghclient.ResolveConfiguredRepos(t.Context(), clients, cfg.Repos)
	syncer := ghclient.NewSyncer(
		clients, database, nil, resolved.Expanded, time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)

	srv := servertest.NewWithConfig(
		t, database, syncer, nil, nil, cfg, cfgPath, options,
	)
	return srv, database, cfgPath, syncer
}

func gracefulShutdown(t *testing.T, srv *server.Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()
	require.NoError(t, srv.Shutdown(ctx))
}

type mockGH struct {
	getRateLimitSnapshotFn     func(context.Context) (*platformgithub.RateLimitSnapshot, error)
	getRepositoryFn            func(context.Context, string, string) (*gh.Repository, error)
	getRepositoryByIDFn        func(context.Context, string, int64) (*gh.Repository, error)
	servedRoutesMu             sync.Mutex
	servedRoutes               map[int64]mockGHRoute
	getPullRequestFn           func(context.Context, string, string, int) (*gh.PullRequest, error)
	listOpenPullRequestsFn     func(context.Context, string, string) ([]*gh.PullRequest, error)
	listReposByOwnerFn         func(context.Context, string) ([]*gh.Repository, error)
	mergePullRequestFn         func(context.Context, string, string, int, string, string, string, string) (*gh.PullRequestMergeResult, error)
	createReviewWithCommentsFn func(context.Context, string, string, int, string, string, string, []*gh.DraftReviewComment) (*gh.PullRequestReview, error)
	dismissReviewFn            func(context.Context, string, string, int, int64, string) (*gh.PullRequestReview, error)
	listNotificationsFn        func(context.Context, ghclient.NotificationListOptions) ([]ghclient.NotificationThread, bool, error)
	getNotificationThreadFn    func(context.Context, string) (ghclient.NotificationThread, error)
	markNotificationReadFn     func(context.Context, string) error
}

func (m *mockGH) ListOpenPullRequests(ctx context.Context, owner, repo string) ([]*gh.PullRequest, error) {
	if m.listOpenPullRequestsFn != nil {
		return m.listOpenPullRequestsFn(ctx, owner, repo)
	}
	return nil, nil
}

func (m *mockGH) GetRateLimitSnapshot(ctx context.Context) (*platformgithub.RateLimitSnapshot, error) {
	if m.getRateLimitSnapshotFn != nil {
		return m.getRateLimitSnapshotFn(ctx)
	}
	return nil, nil
}

func (m *mockGH) ListRepositoriesByOwner(ctx context.Context, owner string) ([]*gh.Repository, error) {
	if m.listReposByOwnerFn != nil {
		return m.listReposByOwnerFn(ctx, owner)
	}
	return nil, nil
}

func (m *mockGH) GetPullRequest(ctx context.Context, owner, repo string, number int) (*gh.PullRequest, error) {
	if m.getPullRequestFn != nil {
		return m.getPullRequestFn(ctx, owner, repo, number)
	}
	return nil, nil
}
func (m *mockGH) GetUser(context.Context, string) (*gh.User, error) { return nil, nil }
func (m *mockGH) GetLatestRelease(context.Context, string, string) (*gh.RepositoryRelease, error) {
	return nil, nil
}

func (m *mockGH) ListReleases(context.Context, string, string, int) ([]*gh.RepositoryRelease, bool, error) {
	return nil, false, nil
}

func (m *mockGH) ListTags(context.Context, string, string, int) ([]*gh.RepositoryTag, error) {
	return nil, nil
}

func (m *mockGH) ListOpenIssues(context.Context, string, string) ([]*gh.Issue, error) {
	return nil, nil
}

func (m *mockGH) GetIssue(context.Context, string, string, int) (*gh.Issue, error) {
	return nil, nil
}

func (m *mockGH) CreateIssue(context.Context, string, string, string, string) (*gh.Issue, error) {
	return nil, nil
}

func (m *mockGH) ListIssueComments(context.Context, string, string, int) ([]*gh.IssueComment, error) {
	return nil, nil
}

func (m *mockGH) ListIssueCommentsIfChanged(context.Context, string, string, int) ([]*gh.IssueComment, error) {
	return nil, nil
}

func (m *mockGH) ListReviews(context.Context, string, string, int) ([]*gh.PullRequestReview, error) {
	return nil, nil
}

func (m *mockGH) ListPullRequestReviewThreads(context.Context, string, string, int) ([]platformgithub.PullRequestReviewThread, error) {
	return nil, nil
}

func (m *mockGH) ListCommits(context.Context, string, string, int) ([]*gh.RepositoryCommit, error) {
	return nil, nil
}

func (m *mockGH) ListPullRequestTimelineEvents(context.Context, string, string, int) ([]platformgithub.PullRequestTimelineEvent, error) {
	return nil, nil
}

func (m *mockGH) ListForcePushEvents(context.Context, string, string, int) ([]platformgithub.ForcePushEvent, error) {
	return nil, nil
}

func (m *mockGH) GetCombinedStatus(context.Context, string, string, string) (*gh.CombinedStatus, error) {
	return nil, nil
}

func (m *mockGH) ListCheckRunsForRef(context.Context, string, string, string) ([]*gh.CheckRun, error) {
	return nil, nil
}

func (m *mockGH) ListAllWorkflowRunsForHeadSHA(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
	return nil, nil
}

func (m *mockGH) GetRequiredChecks(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
	return platformgithub.RequiredChecks{}, nil
}

func (m *mockGH) ListWorkflowRunsForHeadSHA(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
	return nil, nil
}

func (m *mockGH) ApproveWorkflowRun(context.Context, string, string, int64) error {
	return nil
}

func (m *mockGH) CreateIssueComment(context.Context, string, string, int, string) (*gh.IssueComment, error) {
	return nil, nil
}

func (m *mockGH) EditIssueComment(context.Context, string, string, int64, string) (*gh.IssueComment, error) {
	return nil, nil
}

func (m *mockGH) DeleteIssueComment(context.Context, string, string, int64) error {
	return nil
}

func (m *mockGH) CreatePullRequestReviewCommentReply(
	context.Context, string, string, int, string, int64,
) (*gh.PullRequestComment, error) {
	return nil, nil
}

func (m *mockGH) ListNotifications(ctx context.Context, opts ghclient.NotificationListOptions) ([]ghclient.NotificationThread, bool, error) {
	if m.listNotificationsFn != nil {
		threads, more, err := m.listNotificationsFn(ctx, opts)
		out := slices.Clone(threads)
		for i, thread := range out {
			if thread.RepoKey.IsZero() {
				out[i].RepoKey = platform.RepositoryIDKey(testutil.FixtureRepoID(thread.RepoOwner, thread.RepoName))
			}
		}
		return out, more, err
	}
	return nil, false, nil
}

func (m *mockGH) GetNotificationThread(ctx context.Context, threadID string) (ghclient.NotificationThread, error) {
	if m.getNotificationThreadFn != nil {
		return m.getNotificationThreadFn(ctx, threadID)
	}
	return ghclient.NotificationThread{}, nil
}

func (m *mockGH) MarkNotificationThreadRead(ctx context.Context, threadID string) error {
	if m.markNotificationReadFn != nil {
		return m.markNotificationReadFn(ctx, threadID)
	}
	return nil
}

func (m *mockGH) GetRepository(
	ctx context.Context, owner, repo string,
) (*gh.Repository, error) {
	var (
		repository *gh.Repository
		err        error
	)
	if m.getRepositoryFn != nil {
		repository, err = m.getRepositoryFn(ctx, owner, repo)
	} else {
		repository = &gh.Repository{
			ID:       new(testutil.FixtureRepoID(owner, repo)),
			Name:     &repo,
			Owner:    &gh.User{Login: &owner},
			Archived: new(bool),
		}
	}
	if err == nil && repository.GetID() != 0 {
		m.servedRoutesMu.Lock()
		if m.servedRoutes == nil {
			m.servedRoutes = map[int64]mockGHRoute{}
		}
		m.servedRoutes[repository.GetID()] = mockGHRoute{owner: owner, name: repo}
		m.servedRoutesMu.Unlock()
	}
	return repository, err
}

type mockGHRoute struct {
	owner string
	name  string
}

// GetRepositoryByID answers by-ID lookups for repositories this mock has
// already served by route, or for fixture routes whose FixtureRepoID is id,
// re-reading the route so getRepositoryFn stays the single source of
// repository state.
func (m *mockGH) GetRepositoryByID(
	ctx context.Context, owner, _ string, id int64,
) (*gh.Repository, error) {
	if m.getRepositoryByIDFn != nil {
		return m.getRepositoryByIDFn(ctx, owner, id)
	}
	m.servedRoutesMu.Lock()
	route, ok := m.servedRoutes[id]
	m.servedRoutesMu.Unlock()
	if !ok {
		return nil, &gh.ErrorResponse{
			Response: &http.Response{
				StatusCode: http.StatusNotFound,
				Request:    &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/repositories"}},
			},
			Message: "Not Found",
		}
	}
	return m.GetRepository(ctx, route.owner, route.name)
}

func (m *mockGH) CreateReview(context.Context, string, string, int, string, string) (*gh.PullRequestReview, error) {
	return nil, nil
}

func (m *mockGH) CreateReviewWithComments(
	ctx context.Context,
	owner, repo string,
	number int,
	event string,
	body string,
	commitID string,
	comments []*gh.DraftReviewComment,
) (*gh.PullRequestReview, error) {
	if m.createReviewWithCommentsFn != nil {
		return m.createReviewWithCommentsFn(ctx, owner, repo, number, event, body, commitID, comments)
	}
	return nil, nil
}

func (m *mockGH) ApplyReviewSuggestions(
	_ context.Context,
	_ string,
	_ string,
	_ int,
	input platform.ApplyReviewSuggestionsInput,
) (*platform.AppliedReviewSuggestions, error) {
	return nil, nil
}

func (m *mockGH) MarkPullRequestReadyForReview(context.Context, string, string, int) (*gh.PullRequest, error) {
	return nil, nil
}

func (m *mockGH) ConvertPullRequestToDraft(context.Context, string, string, int) (*gh.PullRequest, error) {
	return nil, nil
}

func (m *mockGH) DismissReview(ctx context.Context, owner, repo string, number int, reviewID int64, message string) (*gh.PullRequestReview, error) {
	if m.dismissReviewFn != nil {
		return m.dismissReviewFn(ctx, owner, repo, number, reviewID, message)
	}
	return nil, nil
}

func (m *mockGH) MergePullRequestSync(ctx context.Context, owner, repo string, number int, commitTitle, commitMessage, method, expectedHeadSHA string) (*gh.PullRequestMergeResult, error) {
	return m.MergePullRequest(ctx, owner, repo, number, commitTitle, commitMessage, method, expectedHeadSHA, false)
}

func (m *mockGH) MergePullRequest(ctx context.Context, owner, repo string, number int, commitTitle, commitMessage, method, expectedHeadSHA string, _ bool) (*gh.PullRequestMergeResult, error) {
	if m.mergePullRequestFn != nil {
		return m.mergePullRequestFn(ctx, owner, repo, number, commitTitle, commitMessage, method, expectedHeadSHA)
	}
	return nil, nil
}

func (m *mockGH) EditPullRequest(context.Context, string, string, int, platformgithub.EditPullRequestOpts) (*gh.PullRequest, error) {
	return nil, nil
}

func (m *mockGH) EditIssue(context.Context, string, string, int, string) (*gh.Issue, error) {
	return nil, nil
}

func (m *mockGH) EditIssueContent(context.Context, string, string, int, *string, *string) (*gh.Issue, error) {
	return nil, nil
}

func (m *mockGH) ListPullRequestsPage(context.Context, string, string, string, int) ([]*gh.PullRequest, bool, error) {
	return nil, false, nil
}

func (m *mockGH) ListIssuesPage(context.Context, string, string, string, int, time.Time) ([]*gh.Issue, bool, error) {
	return nil, false, nil
}
func (m *mockGH) InvalidateListETagsForRepo(string, string, ...string) {}
