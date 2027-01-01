package github

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	platformgitlab "go.kenn.io/forge/platform/gitlab"
)

func setupGitLabForkRemoteFixture(t *testing.T) (remote, work, baseSHA, forkHead1, forkHead2 string) {
	t.Helper()
	require := require.New(t)

	fixture := gitfixture.NewRepository(t, true)
	remote, work = fixture.Remote, fixture.Dir
	baseSHA = syncActivityCommitAndPush(t, work, "base.txt", "base\n", "base commit", "main")

	// Create a fork-style commit and push it only to GitLab's per-MR ref,
	// never to refs/heads/* on the target remote.
	run := func(args ...string) string {
		out, err := gitsafe.Runner().Output(t.Context(), work, args...)
		require.NoError(err, "git %v failed: %s", args, string(out))
		return strings.TrimSpace(string(out))
	}

	run("checkout", "-b", "fork-feature", baseSHA)
	require.NoError(os.WriteFile(filepath.Join(work, "fork.txt"), []byte("from fork v1\n"), 0o600))
	run("add", "fork.txt")
	run("commit", "-m", "fork change v1")
	forkHead1 = run("rev-parse", "HEAD")
	run("push", "origin", forkHead1+":refs/merge-requests/7/head")

	// Create a divergent second head from baseSHA so the later force-push
	// exercises a true non-fast-forward update of refs/merge-requests/7/head.
	run("checkout", "-b", "fork-feature-v2", baseSHA)
	require.NoError(os.WriteFile(filepath.Join(work, "fork.txt"), []byte("from fork v2\n"), 0o600))
	run("add", "fork.txt")
	run("commit", "-m", "fork change v2")
	forkHead2 = run("rev-parse", "HEAD")
	run("checkout", "main")
	return remote, work, baseSHA, forkHead1, forkHead2
}

func TestGitLabForkMergeRequestDiffSyncFetchesMergeRequestHead(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	remote, work, baseSHA, forkHead1, forkHead2 := setupGitLabForkRemoteFixture(t)

	var currentHead atomic.Value
	currentHead.Store(forkHead1)
	const missingSHA = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		head := currentHead.Load().(string)
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/example%2Fproject-a", "/api/v4/projects/42":
			_, _ = fmt.Fprintf(w, `{
				"id": 42, "path": "project-a", "path_with_namespace": "example/project-a",
				"name": "Project A", "default_branch": "main",
				"web_url": "https://gitlab.example.com/example/project-a",
				"http_url_to_repo": %q
			}`, remote)
		case "/api/v4/projects/99":
			// Private fork: inaccessible to the target repo's token.
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"403 Forbidden"}`))
		case "/api/v4/projects/42/merge_requests":
			// GitLab list payloads omit diff_refs; only GetMergeRequest carries them.
			_, _ = fmt.Fprintf(w, `[{
				"id": 7001, "iid": 7, "project_id": 42, "source_project_id": 99,
				"title": "Fork change", "state": "opened",
				"author": {"username": "contributor"},
				"source_branch": "fork-feature", "target_branch": "main",
				"sha": %q,
				"web_url": "https://gitlab.example.com/example/project-a/-/merge_requests/7",
				"created_at": "2026-06-01T00:00:00Z", "updated_at": "2026-06-02T00:00:00Z"
			}]`, head)
		case "/api/v4/projects/42/merge_requests/7":
			_, _ = fmt.Fprintf(w, `{
				"id": 7001, "iid": 7, "project_id": 42, "source_project_id": 99,
				"title": "Fork change", "state": "opened",
				"author": {"username": "contributor"},
				"source_branch": "fork-feature", "target_branch": "main",
				"sha": %q,
				"diff_refs": {"base_sha": %q, "head_sha": %q, "start_sha": %q},
				"web_url": "https://gitlab.example.com/example/project-a/-/merge_requests/7",
				"created_at": "2026-06-01T00:00:00Z", "updated_at": "2026-06-02T00:00:00Z"
			}`, head, baseSHA, head, baseSHA)
		case "/api/v4/projects/42/merge_requests/8":
			// Fork MR whose refs/merge-requests/8/head does not exist on the remote.
			_, _ = fmt.Fprintf(w, `{
				"id": 7002, "iid": 8, "project_id": 42, "source_project_id": 99,
				"title": "Missing ref MR", "state": "opened",
				"author": {"username": "contributor"},
				"source_branch": "gone", "target_branch": "main",
				"sha": %q,
				"diff_refs": {"base_sha": %q, "head_sha": %q, "start_sha": %q},
				"web_url": "https://gitlab.example.com/example/project-a/-/merge_requests/8",
				"created_at": "2026-06-01T00:00:00Z", "updated_at": "2026-06-02T00:00:00Z"
			}`, missingSHA, baseSHA, missingSHA, baseSHA)
		case "/api/v4/projects/42/merge_requests/7/approvals",
			"/api/v4/projects/42/merge_requests/8/approvals":
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(api.Close)

	client, err := platformgitlab.NewClient(
		"gitlab.example.com", newMutableRuntimeAuthTokenSource("token"),
		platformgitlab.WithTransport(http.DefaultTransport),
		platformgitlab.WithBaseURLForTesting(api.URL+"/api/v4"),
		platformgitlab.WithoutRetriesForTesting(),
	)
	require.NoError(err)
	registry, err := platform.NewRegistry(client)
	require.NoError(err)

	repo := RepoRef{
		Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com",
		Owner: "example", Name: "project-a", RepoPath: "example/project-a",
		Key: platform.RepositoryIDKey(42), CloneURL: remote,
	}
	d := openTestDB(t)
	repoID, err := reposeed.Seed(ctx, d, verifiedDBRepoIdentity(platformRepoRef(repo)))
	require.NoError(err)

	clones := gitclone.New(gitfixture.ScratchDir(t), nil)
	t.Cleanup(clones.Wait)
	budgets := map[string]*SyncBudget{
		RateBucketKey("gitlab", "gitlab.example.com", "host"): NewSyncBudget(1000),
	}
	syncer := NewSyncerWithRegistry(registry, d, clones, []RepoRef{repo}, time.Minute, nil, budgets)
	t.Cleanup(syncer.Stop)

	// 1. Background RunOnce (list sync + detail drain) populates diff SHAs on
	// the first cycle even though list payloads omit diff_refs and the fork
	// commit only exists under refs/merge-requests/7/head.
	syncer.RunOnce(ctx)

	mr, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.NotNil(mr)
	assert.Equal(forkHead1, mr.DiffHeadSHA)
	assert.Equal(baseSHA, mr.DiffBaseSHA)
	assert.Equal(baseSHA, mr.MergeBaseSHA)

	cloneCtx := withCloneRepositoryIdentity(ctx, repo)
	diffResult, err := clones.Diff(cloneCtx, "gitlab", "gitlab.example.com", "example", "project-a", mr.MergeBaseSHA, mr.DiffHeadSHA, false)
	require.NoError(err)
	require.Len(diffResult.Files, 1)
	assert.Equal("fork.txt", diffResult.Files[0].Path)
	assert.Contains(diffResult.Files[0].Patch, "from fork v1")

	commits, err := clones.ListCommits(cloneCtx, "gitlab", "gitlab.example.com", "example", "project-a", mr.MergeBaseSHA, mr.DiffHeadSHA)
	require.NoError(err)
	require.Len(commits, 1)
	assert.Equal(forkHead1, commits[0].SHA)

	// Normal fetch refspecs must remain bounded (no wildcard refs/merge-requests/*).
	clonePath, err := clones.ClonePathForContext(cloneCtx, "gitlab", "gitlab.example.com", "example", "project-a")
	require.NoError(err)
	refspecs, err := gitsafe.Runner().Output(ctx, clonePath, "config", "--get-all", "remote.origin.fetch")
	require.NoError(err)
	assert.NotContains(string(refspecs), "refs/merge-requests/")

	// 2. Push a divergent head to refs/merge-requests/7/head AND advance
	// origin/main on the remote. A direct SyncMROnProvider refresh must
	// re-fetch the targeted MR ref without running a redundant full repo fetch
	// when baseSHA is already present in the bare clone.
	newerMain := syncActivityCommitAndPush(t, work, "main2.txt", "main v2\n", "advance main", "main")
	out, err := gitsafe.Runner().Output(ctx, work, "push", "--force", "origin", forkHead2+":refs/merge-requests/7/head")
	require.NoError(err, "push divergent fork head: %s", string(out))
	currentHead.Store(forkHead2)

	require.NoError(syncer.SyncMROnProvider(ctx, platform.KindGitLab, "gitlab.example.com", "example", "project-a", 7))
	mr, err = d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.NotNil(mr)
	assert.Equal(forkHead2, mr.DiffHeadSHA)
	assert.Equal(baseSHA, mr.DiffBaseSHA)
	assert.Equal(baseSHA, mr.MergeBaseSHA)

	diffResult, err = clones.Diff(cloneCtx, "gitlab", "gitlab.example.com", "example", "project-a", mr.MergeBaseSHA, mr.DiffHeadSHA, false)
	require.NoError(err)
	require.Len(diffResult.Files, 1)
	assert.Equal("fork.txt", diffResult.Files[0].Path)
	assert.Contains(diffResult.Files[0].Patch, "from fork v2")

	// origin/main's newer commit was not fetched, confirming no redundant repo fetch ran.
	_, err = clones.ResolveCommit(cloneCtx, "gitlab", "gitlab.example.com", "example", "project-a", newerMain)
	require.Error(err, "missing fork head should fetch only the MR head ref when base is already present")

	// 3. Rebuilt clone store: wiping the bare clone while the DB still holds
	// matching diff SHAs must restore the fork MR head on the next background
	// sync cycle so diff and commit listing keep working.
	require.NoError(os.RemoveAll(clonePath))
	syncer.RunOnce(ctx)
	commits, err = clones.ListCommits(cloneCtx, "gitlab", "gitlab.example.com", "example", "project-a", mr.MergeBaseSHA, mr.DiffHeadSHA)
	require.NoError(err)
	require.Len(commits, 1)
	assert.Equal(forkHead2, commits[0].SHA)

	// 4. When the remote does not expose refs/merge-requests/<N>/head,
	// SyncMROnProvider reports DiffSyncCodeMergeBaseFailed and leaves diff SHAs unset.
	err = syncer.SyncMROnProvider(ctx, platform.KindGitLab, "gitlab.example.com", "example", "project-a", 8)
	var diffErr *DiffSyncError
	require.ErrorAs(err, &diffErr)
	assert.Equal(DiffSyncCodeMergeBaseFailed, diffErr.Code)

	mr8, err := d.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 8)
	require.NoError(err)
	require.NotNil(mr8)
	assert.Empty(mr8.DiffHeadSHA)
	assert.Empty(mr8.MergeBaseSHA)
}
