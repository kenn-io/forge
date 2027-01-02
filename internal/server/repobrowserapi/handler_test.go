package repobrowserapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/repobrowserapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	"golang.org/x/sync/semaphore"
)

var repoBrowserTestSlots = semaphore.NewWeighted(2)

func acquireRepoBrowserTestSlot(t *testing.T) {
	t.Helper()
	t.Parallel()
	require.NoError(t, repoBrowserTestSlots.Acquire(t.Context(), 1))
	t.Cleanup(func() { repoBrowserTestSlots.Release(1) })
}

func TestRepoBrowserRefsUsesRepoPathIdentity(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _ := setupRepoBrowserServer(t, "gitlab", "gitlab.example.com", "group/subgroup/project")

	rr := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/host/gitlab.example.com/repo/gitlab/group/project/browser/refs?repo_path="+url.QueryEscape("group/subgroup/project"),
	)

	require.Equal(http.StatusOK, rr.Code)
	var body repobrowserapi.RepoBrowserRefsResponse
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal("gitlab", body.Repo.Provider)
	assert.Equal("gitlab.example.com", body.Repo.PlatformHost)
	assert.Equal("group/subgroup/project", body.Repo.RepoPath)
	assert.Equal("main", body.DefaultRef.Name)
	assert.Equal(gitclone.RepoBrowserRefBranch, body.DefaultRef.Type)
}

func TestRepoBrowserRefsUsesProviderRouteWhenRepoPathMissing(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _ := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")

	rr := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/refs",
	)

	require.Equal(http.StatusOK, rr.Code)
	var body repobrowserapi.RepoBrowserRefsResponse
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal("github", body.Repo.Provider)
	assert.Equal("github.com", body.Repo.PlatformHost)
	assert.Equal("acme/widgets", body.Repo.RepoPath)
	assert.Equal("main", body.DefaultRef.Name)

	canonical := repoBrowserRequest(t, srv, http.MethodGet, "/api/v1/repo/github/acme/widgets")
	require.Equal(http.StatusOK, canonical.Code, canonical.Body.String())
	var canonicalBody struct {
		Capabilities httpapi.ProviderCapabilitiesResponse `json:"capabilities"`
	}
	require.NoError(json.Unmarshal(canonical.Body.Bytes(), &canonicalBody))
	assert.Equal(canonicalBody.Capabilities, body.Repo.Capabilities)
}

func TestRepoBrowserRefsReportsTruncationForLargeRefSets(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	const refLimit = 5
	srv, work, clones := setupRepoBrowserServerWithClones(t, "github", "github.com", "acme/widgets")
	clones.SetRepoBrowserRefLimitForTesting(refLimit)
	remote := filepath.Join(filepath.Dir(work), "remote.git")
	mainSHA := testGitSHA(t, work, "main")
	for i := range refLimit + 1 {
		serverRepoBrowserGit(t, remote, "update-ref", fmt.Sprintf("refs/heads/branch-%04d", i), mainSHA)
	}

	rr := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/refs",
	)

	require.Equal(http.StatusOK, rr.Code)
	var body repobrowserapi.RepoBrowserRefsResponse
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &body))
	assert.True(body.Truncated)
	assert.Len(body.Refs, refLimit)
	assert.Equal("main", body.DefaultRef.Name)
	assert.Equal(mainSHA, body.DefaultRef.SHA)
}

func TestRepoBrowserCloneCacheSeparatesProvidersWithSameHostAndPath(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	githubRemote, githubWork := setupServerRepoBrowserGitRepo(t)
	gitlabRemote, gitlabWork := setupServerRepoBrowserGitRepo(t)
	require.NoError(os.WriteFile(filepath.Join(githubWork, "README.md"), []byte("github repo\n"), 0o644))
	serverRepoBrowserGit(t, githubWork, "add", ".")
	serverRepoBrowserGit(t, githubWork, "commit", "-m", "github content")
	serverRepoBrowserGit(t, githubWork, "push", "origin", "main")
	require.NoError(os.WriteFile(filepath.Join(gitlabWork, "README.md"), []byte("gitlab repo\n"), 0o644))
	serverRepoBrowserGit(t, gitlabWork, "add", ".")
	serverRepoBrowserGit(t, gitlabWork, "commit", "-m", "gitlab content")
	serverRepoBrowserGit(t, gitlabWork, "push", "origin", "main")

	for _, repo := range []struct {
		provider string
		cloneURL string
	}{
		{provider: "github", cloneURL: githubRemote},
		{provider: "gitlab", cloneURL: gitlabRemote},
	} {
		repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
			Platform:     repo.provider,
			PlatformHost: "git.example.com",
			Owner:        "acme",
			Name:         "widgets",
			RepoPath:     "acme/widgets",
		})
		require.NoError(err)
		require.NoError(database.UpdateRepoProviderObservation(
			t.Context(),
			repoID,
			db.RepoProviderMetadata{
				WebURL:        "https://git.example.com/acme/widgets",
				CloneURL:      repo.cloneURL,
				DefaultBranch: "main",
			}, nil, nil,
		))
	}
	clones := gitclone.New(filepath.Join(t.TempDir(), "clones"), nil)
	syncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := server.New(database, syncer, nil, "/", nil, server.ServerOptions{Clones: clones})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(srv.Shutdown(ctx))
	})

	githubBlob := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/host/git.example.com/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md",
	)
	require.Equal(http.StatusOK, githubBlob.Code)
	var githubBody repobrowserapi.RepoBrowserBlobResponse
	require.NoError(json.Unmarshal(githubBlob.Body.Bytes(), &githubBody))
	assert.Equal("github repo\n", githubBody.Blob.Content)

	gitlabBlob := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/host/git.example.com/repo/gitlab/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md",
	)
	require.Equal(http.StatusOK, gitlabBlob.Code)
	var gitlabBody repobrowserapi.RepoBrowserBlobResponse
	require.NoError(json.Unmarshal(gitlabBlob.Body.Bytes(), &gitlabBody))
	assert.Equal("gitlab repo\n", gitlabBody.Blob.Content)
}

func TestRepoBrowserBlobReturnsTypedLargeAndBinaryStates(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")
	require.NoError(os.WriteFile(filepath.Join(work, "large.txt"), make([]byte, gitclone.RepoBrowserBlobSizeLimit+1), 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "bin.dat"), []byte{0, 1, 2, 3}, 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit", "-m", "blob states")
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	large := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=large.txt",
	)
	require.Equal(http.StatusOK, large.Code)
	var largeBody repobrowserapi.RepoBrowserBlobResponse
	require.NoError(json.Unmarshal(large.Body.Bytes(), &largeBody))
	assert.True(largeBody.Blob.TooLarge)
	assert.False(largeBody.Blob.Binary)
	assert.Empty(largeBody.Blob.Content)

	binary := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=bin.dat",
	)
	require.Equal(http.StatusOK, binary.Code)
	var binaryBody repobrowserapi.RepoBrowserBlobResponse
	require.NoError(json.Unmarshal(binary.Body.Bytes(), &binaryBody))
	assert.True(binaryBody.Blob.Binary)
	assert.False(binaryBody.Blob.TooLarge)
	assert.Empty(binaryBody.Blob.Content)
}

func TestRepoBrowserBlobDecodesNonUTF8AndDetectsGitLFS(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")

	latin1 := []byte{0x47, 0x72, 0xfc, 0xdf, 0x65, 0x0a}
	lfsPointer := "version https://git-lfs.github.com/spec/v1\n" +
		"oid sha256:4d7a214614ab2935c943f9e0ff69d22eadbb8f32b1258daaa5e2ca24d17e2393\n" +
		"size 2048\n"
	require.NoError(os.WriteFile(filepath.Join(work, "latin1.txt"), latin1, 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "screen.png"), []byte(lfsPointer), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit", "-m", "latin1 and lfs")
	serverRepoBrowserGit(t, work, "push", "origin", "main")
	headSHA := testGitSHA(t, work, "HEAD")

	latinRes := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=latin1.txt",
	)
	require.Equal(http.StatusOK, latinRes.Code)
	var latinBody repobrowserapi.RepoBrowserBlobResponse
	require.NoError(json.Unmarshal(latinRes.Body.Bytes(), &latinBody))
	assert.False(latinBody.Blob.Binary)
	assert.Equal("windows-1252", latinBody.Blob.Encoding)
	assert.Equal("Grüße\n", latinBody.Blob.Content)

	lfsBlobRes := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=screen.png",
	)
	require.Equal(http.StatusOK, lfsBlobRes.Code)
	var lfsBlobBody repobrowserapi.RepoBrowserBlobResponse
	require.NoError(json.Unmarshal(lfsBlobRes.Body.Bytes(), &lfsBlobBody))
	assert.True(lfsBlobBody.Blob.GitLFS)
	assert.Equal("text/plain; charset=utf-8", lfsBlobBody.Blob.MediaType)

	lfsAssetRes := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/asset?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha="+headSHA+"&path=screen.png",
	)
	assert.Equal(http.StatusUnsupportedMediaType, lfsAssetRes.Code)
	assert.Contains(lfsAssetRes.Body.String(), `"git_lfs"`)
}

func TestRepoBrowserHistoryPaginatesWithHasMoreAndOffset(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")

	gitfixture.AppendFileCommits(t, work, "main", "changelog.txt", gitclone.RepoBrowserHistoryLimit+3)
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	page1Res := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=changelog.txt",
	)
	require.Equal(http.StatusOK, page1Res.Code)
	var page1 repobrowserapi.RepoBrowserHistoryResponse
	require.NoError(json.Unmarshal(page1Res.Body.Bytes(), &page1))
	assert.True(page1.HasMore)
	require.Len(page1.Commits, gitclone.RepoBrowserHistoryLimit)

	page2Res := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha="+page1.Ref.SHA+"&path=changelog.txt&offset=50",
	)
	require.Equal(http.StatusOK, page2Res.Code)
	var page2 repobrowserapi.RepoBrowserHistoryResponse
	require.NoError(json.Unmarshal(page2Res.Body.Bytes(), &page2))
	assert.False(page2.HasMore)
	require.Len(page2.Commits, 3)
}

func TestRepoBrowserBranchRefReportsStaleRequestedSHA(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")
	oldSHA := testGitSHA(t, work, "main")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Test\n\nUpdated\n"), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit", "-m", "move main")
	currentSHA := testGitSHA(t, work, "main")
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	tree := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/tree?ref_type=branch&ref_name=main&ref_sha="+url.QueryEscape(oldSHA),
	)

	require.Equal(http.StatusOK, tree.Code)
	var body repobrowserapi.RepoBrowserTreeResponse
	require.NoError(json.Unmarshal(tree.Body.Bytes(), &body))
	assert.Equal(gitclone.RepoBrowserRefBranch, body.Ref.Type)
	assert.Equal("main", body.Ref.Name)
	assert.Equal(currentSHA, body.Ref.SHA)
	assert.Equal(oldSHA, body.Ref.RequestedSHA)
	assert.True(body.Ref.Stale)
}

func TestRepoBrowserReadsStayPinnedAfterBranchAdvances(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work, clones := setupRepoBrowserServerWithClones(t, "github", "github.com", "acme/widgets")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Selected\n"), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit",
		"--date=2026-06-01T12:00:00Z",
		"-m", "selected readme",
		"-m", "Selected body.",
	)
	selectedSHA := testGitSHA(t, work, "HEAD")
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	tree := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main",
	)
	require.Equal(http.StatusOK, tree.Code)
	var treeBody repobrowserapi.RepoBrowserTreeResponse
	require.NoError(json.Unmarshal(tree.Body.Bytes(), &treeBody))
	require.Equal(selectedSHA, treeBody.Ref.SHA)

	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Advanced\n"), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit",
		"--date=2026-06-02T12:00:00Z",
		"-m", "advanced readme",
	)
	advancedSHA := testGitSHA(t, work, "HEAD")
	serverRepoBrowserGit(t, work, "push", "origin", "main")
	clones.RefreshRepoBrowserClones(t.Context())

	branchBlob := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md",
	)
	require.Equal(http.StatusOK, branchBlob.Code)
	var branchBlobBody repobrowserapi.RepoBrowserBlobResponse
	require.NoError(json.Unmarshal(branchBlob.Body.Bytes(), &branchBlobBody))
	assert.Equal(advancedSHA, branchBlobBody.Ref.SHA)
	assert.Equal("# Advanced\n", branchBlobBody.Blob.Content)

	pinnedBlob := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha="+url.QueryEscape(selectedSHA)+"&path=README.md",
	)
	require.Equal(http.StatusOK, pinnedBlob.Code)
	var pinnedBlobBody repobrowserapi.RepoBrowserBlobResponse
	require.NoError(json.Unmarshal(pinnedBlob.Body.Bytes(), &pinnedBlobBody))
	assert.Equal(selectedSHA, pinnedBlobBody.Ref.SHA)
	assert.Equal("# Selected\n", pinnedBlobBody.Blob.Content)

	lastChanged := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/last-changed?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha="+url.QueryEscape(selectedSHA)+"&path=README.md",
	)
	require.Equal(http.StatusOK, lastChanged.Code)
	var lastChangedBody repobrowserapi.RepoBrowserLastChangedResponse
	require.NoError(json.Unmarshal(lastChanged.Body.Bytes(), &lastChangedBody))
	assert.Equal(selectedSHA, lastChangedBody.Commits["README.md"].SHA)
	assert.Equal("selected readme", lastChangedBody.Commits["README.md"].Subject)

	history := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha="+url.QueryEscape(selectedSHA)+"&path=README.md",
	)
	require.Equal(http.StatusOK, history.Code)
	var historyBody repobrowserapi.RepoBrowserHistoryResponse
	require.NoError(json.Unmarshal(history.Body.Bytes(), &historyBody))
	require.NotEmpty(historyBody.Commits)
	assert.Equal(selectedSHA, historyBody.Commits[0].SHA)
	assert.Equal("selected readme", historyBody.Commits[0].Subject)

	commitDetail := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/commit?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha="+url.QueryEscape(selectedSHA)+"&path=README.md&sha="+url.QueryEscape(selectedSHA),
	)
	require.Equal(http.StatusOK, commitDetail.Code)
	var commitBody repobrowserapi.RepoBrowserCommitResponse
	require.NoError(json.Unmarshal(commitDetail.Body.Bytes(), &commitBody))
	assert.Equal(selectedSHA, commitBody.Commit.SHA)
	assert.Equal("Selected body.", commitBody.Commit.Body)
}

func TestRepoBrowserStaleInitialRefCanRecoverThroughValidRef(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")
	mainSHA := testGitSHA(t, work, "main")

	refs := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/refs?repo_path=acme%2Fwidgets",
	)
	require.Equal(http.StatusOK, refs.Code)
	var refsBody repobrowserapi.RepoBrowserRefsResponse
	require.NoError(json.Unmarshal(refs.Body.Bytes(), &refsBody))
	assert.Equal("main", refsBody.DefaultRef.Name)
	assert.Equal(mainSHA, refsBody.DefaultRef.SHA)

	stale := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=deleted&ref_sha="+url.QueryEscape(mainSHA),
	)
	require.Equal(http.StatusNotFound, stale.Code)
	assert.Contains(stale.Body.String(), "not_found")

	recovered := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&ref_sha="+url.QueryEscape(mainSHA),
	)
	require.Equal(http.StatusOK, recovered.Code)
	var recoveredBody repobrowserapi.RepoBrowserTreeResponse
	require.NoError(json.Unmarshal(recovered.Body.Bytes(), &recoveredBody))
	assert.Equal(mainSHA, recoveredBody.Ref.SHA)
	assert.Contains(repoBrowserEntryPaths(recoveredBody.Entries), "README.md")
}

func TestRepoBrowserRejectsRevisionExpressionRefs(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")
	mainSHA := testGitSHA(t, work, "main")
	serverRepoBrowserGit(t, work, "tag", "release", mainSHA)
	serverRepoBrowserGit(t, work, "push", "origin", "refs/tags/release")

	for _, path := range []string{
		"/api/v1/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main~1&path=README.md",
		"/api/v1/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=tag&ref_name=release%5E%7B%7D&path=README.md",
	} {
		rr := repoBrowserRequest(t, srv, http.MethodGet, path)
		assert.Equal(http.StatusNotFound, rr.Code, path)
		assert.Contains(rr.Body.String(), "not_found", path)
	}
}

func TestRepoBrowserTreeAssetLastChangedAndHistory(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")
	require.NoError(os.MkdirAll(filepath.Join(work, "docs"), 0o755))
	image := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	require.NoError(os.WriteFile(filepath.Join(work, "docs", "image.png"), image, 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Test\n\nUpdated\n"), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit",
		"--date=2026-06-01T12:34:56-07:00",
		"-m", "docs asset",
		"-m", "Document asset changes.\n\nKeep preview useful.",
	)
	currentSHA := testGitSHA(t, work, "HEAD")
	serverRepoBrowserGit(t, work, "push", "origin", "main")
	expectedAuthoredAt := time.Date(2026, 6, 1, 19, 34, 56, 0, time.UTC)

	tree := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main",
	)
	require.Equal(http.StatusOK, tree.Code)
	var treeBody repobrowserapi.RepoBrowserTreeResponse
	require.NoError(json.Unmarshal(tree.Body.Bytes(), &treeBody))
	assert.False(treeBody.Truncated)
	assert.Contains(repoBrowserEntryPaths(treeBody.Entries), "docs/image.png")

	asset := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/asset?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha="+url.QueryEscape(currentSHA)+"&path=docs%2Fimage.png",
	)
	require.Equal(http.StatusOK, asset.Code)
	assert.Equal("image/png", asset.Header().Get("Content-Type"))
	assert.Equal("nosniff", asset.Header().Get("X-Content-Type-Options"))
	assert.Equal(image, asset.Body.Bytes())

	lastChanged := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/last-changed?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md&path=docs%2Fimage.png",
	)
	require.Equal(http.StatusOK, lastChanged.Code)
	var lastChangedBody repobrowserapi.RepoBrowserLastChangedResponse
	require.NoError(json.Unmarshal(lastChanged.Body.Bytes(), &lastChangedBody))
	assert.Equal("docs asset", lastChangedBody.Commits["README.md"].Subject)
	assert.Equal("docs asset", lastChangedBody.Commits["docs/image.png"].Subject)
	assert.Equal(expectedAuthoredAt, lastChangedBody.Commits["README.md"].AuthoredAt)
	assert.Equal(expectedAuthoredAt, lastChangedBody.Commits["docs/image.png"].AuthoredAt)

	history := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md",
	)
	require.Equal(http.StatusOK, history.Code)
	var historyBody repobrowserapi.RepoBrowserHistoryResponse
	require.NoError(json.Unmarshal(history.Body.Bytes(), &historyBody))
	require.NotEmpty(historyBody.Commits)
	assert.Equal("docs asset", historyBody.Commits[0].Subject)

	commitDetail := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/commit?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md&sha="+url.QueryEscape(historyBody.Commits[0].SHA),
	)
	require.Equal(http.StatusOK, commitDetail.Code)
	var commitBody repobrowserapi.RepoBrowserCommitResponse
	require.NoError(json.Unmarshal(commitDetail.Body.Bytes(), &commitBody))
	assert.Equal(historyBody.Commits[0].SHA, commitBody.Commit.SHA)
	assert.Equal("Document asset changes.\n\nKeep preview useful.", commitBody.Commit.Body)

	mutableAsset := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/asset?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=docs%2Fimage.png",
	)
	require.Equal(http.StatusBadRequest, mutableAsset.Code)
	assert.Contains(mutableAsset.Body.String(), "mutable_ref_not_allowed")

	missingHistory := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/history?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha="+url.QueryEscape(currentSHA)+"&path=missing.md",
	)
	require.Equal(http.StatusNotFound, missingHistory.Code)
	assert.Contains(missingHistory.Body.String(), "not_found")
}

// A Git path is bytes, so a name can hold bytes that JSON cannot carry. The rest
// of the directory stays readable and no returned path reaches another file.
func TestRepoBrowserTreeReportsTheRepositoryWebURL(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	srv, _, _ := setupRepoBrowserServerWithWebURL(
		t, "gitea", "gitea.example.test:3000", "acme/widgets", "http://gitea.example.test:3000/git/acme/widgets",
	)

	tree := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/host/gitea.example.test:3000/repo/gitea/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main",
	)

	require.Equal(t, http.StatusOK, tree.Code, tree.Body.String())
	var body struct {
		WebURL string `json:"web_url"`
	}
	require.NoError(t, json.Unmarshal(tree.Body.Bytes(), &body))
	assert.Equal(t, "http://gitea.example.test:3000/git/acme/widgets", body.WebURL)
}

func TestRepoBrowserTreeKeepsNamesThatAreNotUTF8(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")
	remote := filepath.Join(filepath.Dir(work), "remote.git")
	// Names that a lossy or escaped spelling of the raw names could reach.
	decoys := "M 100644 inline \"caf\\357\\277\\275.md\"\ndata 6\ndecoy\n" +
		"M 100644 inline caf/xE9.md\ndata 6\ndecoy\n" +
		"M 100644 inline cafxE9.md\ndata 6\ndecoy\n"
	stream := "commit refs/heads/names\ncommitter Alice <alice@example.com> 1767225600 +0000\ndata 5\nnames\n" +
		"M 100644 inline \"caf\\351.md\"\ndata 4\nraw\n" +
		"M 100644 inline \"caf\\350.md\"\ndata 4\nraw\n" +
		"M 100644 inline \"d\\351/guide.md\"\ndata 4\nraw\n" +
		"M 100644 inline \"caf\\303\\251.md\"\ndata 4\nraw\n" +
		"M 100644 inline guide.md\ndata 6\nguide\n" +
		"M 160000 " + strings.Repeat("1", 40) + " vendor\n" +
		"M 160000 " + strings.Repeat("1", 40) + " \"mod\\351\"\n" + decoys
	_, stderr, err := gitsafe.Runner().Run(t.Context(), remote, strings.NewReader(stream), "fast-import", "--quiet")
	require.NoError(err, string(stderr))

	rr := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/tree?ref_type=branch&ref_name=names",
	)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	var tree repobrowserapi.RepoBrowserTreeResponse
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &tree), rr.Body.String())

	types := make(map[string]string, len(tree.Entries))
	for _, entry := range tree.Entries {
		types[entry.Path] = entry.Type
	}
	assert.Equal(map[string]string{
		"caf\x00\\xE9.md":     "unavailable",
		"caf\x00\\xE8.md":     "unavailable",
		"d\x00\\xE9/guide.md": "unavailable",
		"café.md":             "blob",
		"guide.md":            "blob",
		"vendor":              "commit",
		"mod\x00\\xE9":        "unavailable",
		"caf\uFFFD.md":        "blob",
		"caf/xE9.md":          "blob",
		"cafxE9.md":           "blob",
	}, types)
	assert.Len(tree.Entries, 10)

	for _, entry := range tree.Entries {
		for _, read := range []string{"blob", "history"} {
			rr := repoBrowserRequest(t, srv, http.MethodGet,
				"/api/v1/repo/github/acme/widgets/browser/"+read+"?ref_type=branch&ref_name=names&path="+url.QueryEscape(entry.Path),
			)
			if entry.Type != "unavailable" {
				want := map[string]int{"blob": http.StatusOK, "commit": http.StatusNotFound}[entry.Type]
				assert.Equal(want, rr.Code, "%s %q", read, entry.Path)
				continue
			}
			assert.Equal(http.StatusBadRequest, rr.Code, "%s %q: %s", read, entry.Path, rr.Body.String())
			assert.Contains(rr.Body.String(), `"unsafe_path"`)
		}
	}
}

func TestRepoBrowserReadsSHA256Repository(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work, _ := setupRepoBrowserServerWithClones(
		t, "github", "github.com", "acme/widgets", "--object-format=sha256",
	)
	image := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	require.NoError(os.WriteFile(filepath.Join(work, "image.png"), image, 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit", "-m", "add image")
	serverRepoBrowserGit(t, work, "push", "origin", "main")
	mainSHA := testGitSHA(t, work, "main")
	require.Len(mainSHA, 64)

	tree := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/tree?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&ref_sha="+url.QueryEscape(mainSHA),
	)
	require.Equal(http.StatusOK, tree.Code, tree.Body.String())
	var treeBody repobrowserapi.RepoBrowserTreeResponse
	require.NoError(json.Unmarshal(tree.Body.Bytes(), &treeBody))
	assert.Equal(mainSHA, treeBody.Ref.SHA)
	assert.ElementsMatch([]string{"README.md", "image.png"}, repoBrowserEntryPaths(treeBody.Entries))

	blob := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha="+url.QueryEscape(mainSHA)+"&path=README.md",
	)
	require.Equal(http.StatusOK, blob.Code, blob.Body.String())
	var blobBody repobrowserapi.RepoBrowserBlobResponse
	require.NoError(json.Unmarshal(blob.Body.Bytes(), &blobBody))
	assert.Equal("# Test\n", blobBody.Blob.Content)

	asset := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/asset?repo_path=acme%2Fwidgets&ref_type=commit&ref_sha="+url.QueryEscape(mainSHA)+"&path=image.png",
	)
	require.Equal(http.StatusOK, asset.Code, asset.Body.String())
	assert.Equal(image, asset.Body.Bytes())

	commitDetail := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/commit?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=image.png&sha="+url.QueryEscape(mainSHA),
	)
	require.Equal(http.StatusOK, commitDetail.Code, commitDetail.Body.String())
	var commitBody repobrowserapi.RepoBrowserCommitResponse
	require.NoError(json.Unmarshal(commitDetail.Body.Bytes(), &commitBody))
	assert.Equal(mainSHA, commitBody.Commit.SHA)
}

func TestRepoBrowserLastChangedFallsBackPastBatchLogLimit(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")
	readmeSHA := testGitSHA(t, work, "HEAD")

	gitfixture.AppendFileCommits(t, work, "main", "churn.txt", gitclone.RepoBrowserLastChangedLogLimit+1)
	churnSHA := testGitSHA(t, work, "HEAD")
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	rr := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/last-changed?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=README.md&path=churn.txt",
	)

	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	var body repobrowserapi.RepoBrowserLastChangedResponse
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal(readmeSHA, body.Commits["README.md"].SHA)
	assert.Equal(churnSHA, body.Commits["churn.txt"].SHA)
}

func TestRepoBrowserAssetRejectsActiveContentTypes(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")
	require.NoError(os.WriteFile(filepath.Join(work, "image.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "page.html"), []byte(`<script>alert(1)</script>`), 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "script.js"), []byte(`alert(1)`), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit", "-m", "active assets")
	currentSHA := testGitSHA(t, work, "HEAD")
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	for _, path := range []string{"image.svg", "page.html", "script.js"} {
		rr := repoBrowserRequest(t, srv, http.MethodGet,
			"/api/v1/repo/github/acme/widgets/browser/asset?ref_type=commit&ref_sha="+url.QueryEscape(currentSHA)+"&path="+url.QueryEscape(path),
		)
		assert.Equal(http.StatusUnsupportedMediaType, rr.Code, path)
		assert.Contains(rr.Body.String(), "unsupported_asset")
	}
}

func TestRepoBrowserAssetOpenAPIResponseIsBinary(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	assert := assert.New(t)
	require := require.New(t)
	doc := server.NewOpenAPI()
	for _, path := range []string{
		"/repo/{provider}/{owner}/{name}/browser/asset",
		"/host/{platform_host}/repo/{provider}/{owner}/{name}/browser/asset",
	} {
		item := doc.Paths[path]
		require.NotNil(item, path)
		require.NotNil(item.Get, path)
		assert.Contains(item.Get.Description, "ref_type=commit", path)
		assert.Contains(item.Get.Description, "mutable_ref_not_allowed", path)
		resp := item.Get.Responses["200"]
		require.NotNil(resp, path)

		assert.Contains(resp.Content, "image/png", path)
		assert.Contains(resp.Content, "image/jpeg", path)
		assert.NotContains(resp.Content, "application/json", path)
		schema := resp.Content["image/png"].Schema
		require.NotNil(schema, path)
		assert.Equal("string", schema.Type, path)
		assert.Equal("binary", schema.Format, path)
	}
}

func TestRepoBrowserCommitRejectsSHAOutsideSelectedFileHistory(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")
	require.NoError(os.WriteFile(filepath.Join(work, "other.txt"), []byte("other\n"), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit",
		"-m", "other file",
		"-m", "Explain the file change.\n\nKeep the body visible.",
	)
	otherSHA := testGitSHA(t, work, "HEAD")
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	rr := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/commit?ref_type=branch&ref_name=main&path=README.md&sha="+url.QueryEscape(otherSHA),
	)

	require.Equal(http.StatusNotFound, rr.Code)
	assert.Contains(rr.Body.String(), "commit_out_of_scope")

	ok := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/commit?ref_type=branch&ref_name=main&path=other.txt&sha="+url.QueryEscape(otherSHA),
	)
	require.Equal(http.StatusOK, ok.Code)
	var body repobrowserapi.RepoBrowserCommitResponse
	require.NoError(json.Unmarshal(ok.Body.Bytes(), &body))
	assert.Equal(otherSHA, body.Commit.SHA)
	assert.Equal("other file", body.Commit.Subject)
	assert.Equal("Explain the file change.\n\nKeep the body visible.", body.Commit.Body)
}

func TestRepoBrowserCommitAcceptsMergeCommitTouchingPathThroughHTTP(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")

	serverRepoBrowserGit(t, work, "checkout", "-b", "feature")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Widgets\n\nFeature\n"), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit", "-m", "feature readme")
	serverRepoBrowserGit(t, work, "checkout", "main")
	require.NoError(os.WriteFile(filepath.Join(work, "main.txt"), []byte("main\n"), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit", "-m", "main work")
	serverRepoBrowserGit(t, work, "merge", "--no-ff", "feature", "-m", "merge feature")
	mergeSHA := testGitSHA(t, work, "HEAD")
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	rr := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/commit?ref_type=branch&ref_name=main&path=README.md&sha="+url.QueryEscape(mergeSHA),
	)

	require.Equal(http.StatusOK, rr.Code)
	var body repobrowserapi.RepoBrowserCommitResponse
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal(mergeSHA, body.Commit.SHA)
	assert.Equal("merge feature", body.Commit.Subject)
}

func TestRepoBrowserCommitRejectsUnknownFullSHA(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _ := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")

	rr := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/commit?ref_type=branch&ref_name=main&path=README.md&sha="+strings.Repeat("a", 40),
	)

	require.Equal(http.StatusNotFound, rr.Code)
	assert.Contains(rr.Body.String(), "not_found")
}

func TestRepoBrowserCommitAcceptsOlderFileHistoryThroughHTTP(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, work := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")
	readmeSHA := testGitSHA(t, work, "HEAD")

	for i := range gitclone.RepoBrowserHistoryLimit + 1 {
		require.NoError(os.WriteFile(
			filepath.Join(work, fmt.Sprintf("later-%02d.txt", i)),
			[]byte("later\n"),
			0o644,
		))
		serverRepoBrowserGit(t, work, "add", ".")
		serverRepoBrowserGit(t, work, "commit", "-m", fmt.Sprintf("later %02d", i))
	}
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	rr := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/commit?ref_type=branch&ref_name=main&path=README.md&sha="+url.QueryEscape(readmeSHA),
	)

	require.Equal(http.StatusOK, rr.Code)
	var body repobrowserapi.RepoBrowserCommitResponse
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal(readmeSHA, body.Commit.SHA)
	assert.Equal("initial", body.Commit.Subject)
}

func TestRepoBrowserStartupRemovesOldBrowserCaches(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	database := dbtest.Open(t)
	cloneBase := filepath.Join(t.TempDir(), "clones")
	oldRoot := filepath.Join(cloneBase, "repo-browser-0123456789abcdef")
	require.NoError(os.MkdirAll(oldRoot, 0o755))
	clones := gitclone.New(cloneBase, nil)
	syncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := server.New(database, syncer, nil, "/", nil, server.ServerOptions{
		Clones: clones, DisableWorkspaceBackgroundMonitors: true,
	})
	t.Cleanup(func() { gracefulShutdown(t, srv) })
	_, err := os.Stat(oldRoot)
	require.ErrorIs(err, os.ErrNotExist)
}

func TestRepoBrowserStartupRefreshSeedsExistingClone(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	remote, work := setupServerRepoBrowserGitRepo(t)
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widgets"))
	require.NoError(err)
	require.NoError(database.UpdateRepoProviderObservation(
		t.Context(),
		repoID,
		db.RepoProviderMetadata{
			WebURL:        "https://github.com/acme/widgets",
			CloneURL:      remote,
			DefaultBranch: "main",
		}, nil, nil,
	))
	cloneBase := filepath.Join(t.TempDir(), "clones")
	initialClones := gitclone.New(cloneBase, nil)
	initialSyncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(initialSyncer.Stop)
	initialServer := server.New(database, initialSyncer, nil, "/", nil, server.ServerOptions{
		Clones:                             initialClones,
		DisableWorkspaceBackgroundMonitors: true,
	})
	initialRefs := repoBrowserRequest(t, initialServer, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/refs",
	)
	require.Equal(http.StatusOK, initialRefs.Code)
	gracefulShutdown(t, initialServer)

	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Updated\n"), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit", "-m", "update readme")
	updatedSHA := testGitSHA(t, work, "main")
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	restartedClones := gitclone.New(cloneBase, nil)
	restartedSyncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(restartedSyncer.Stop)
	restartedServer := server.New(database, restartedSyncer, nil, "/", nil, server.ServerOptions{Clones: restartedClones})
	t.Cleanup(func() { gracefulShutdown(t, restartedServer) })

	require.Eventually(func() bool {
		rr := repoBrowserRequest(t, restartedServer, http.MethodGet,
			"/api/v1/repo/github/acme/widgets/browser/refs",
		)
		if rr.Code != http.StatusOK {
			return false
		}
		var body repobrowserapi.RepoBrowserRefsResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			return false
		}
		return body.DefaultRef.SHA == updatedSHA
	}, 15*time.Second, 25*time.Millisecond)

	rr := repoBrowserRequest(t, restartedServer, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/blob?ref_type=branch&ref_name=main&path=README.md",
	)
	require.Equal(http.StatusOK, rr.Code)
	var body repobrowserapi.RepoBrowserBlobResponse
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal("# Updated\n", body.Blob.Content)
}

func TestRepoBrowserStartupRefreshHonorsDisabledBackgroundMonitors(t *testing.T) { //nolint:tparallel // subtests restart servers against the same database and managed clone directory.
	require := require.New(t)
	acquireRepoBrowserTestSlot(t)

	database := dbtest.Open(t)
	remote, work := setupServerRepoBrowserGitRepo(t)
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widgets"))
	require.NoError(err)
	require.NoError(database.UpdateRepoProviderObservation(
		t.Context(),
		repoID,
		db.RepoProviderMetadata{
			WebURL:        "https://github.com/acme/widgets",
			CloneURL:      remote,
			DefaultBranch: "main",
		}, nil, nil,
	))
	cloneBase := filepath.Join(t.TempDir(), "clones")
	initialClones := gitclone.New(cloneBase, nil)
	initialSyncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(initialSyncer.Stop)
	initialServer := server.New(database, initialSyncer, nil, "/", nil, server.ServerOptions{
		Clones:                             initialClones,
		DisableWorkspaceBackgroundMonitors: true,
	})
	initialRefs := repoBrowserRequest(t, initialServer, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/refs",
	)
	require.Equal(http.StatusOK, initialRefs.Code)
	gracefulShutdown(t, initialServer)

	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Updated\n"), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit", "-m", "update readme")
	updatedSHA := testGitSHA(t, work, "main")
	serverRepoBrowserGit(t, work, "push", "origin", "main")

	for _, airplaneMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("airplane_mode=%t", airplaneMode), func(t *testing.T) {
			assert := assert.New(t)
			disabledClones := gitclone.New(cloneBase, nil)
			disabledSyncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
			t.Cleanup(disabledSyncer.Stop)
			disabledServer := server.NewWithConfig(database, disabledSyncer, disabledClones, nil,
				&config.Config{AirplaneMode: airplaneMode, Host: "127.0.0.1", Port: 8091, BasePath: "/"}, "", server.ServerOptions{
					DisableWorkspaceBackgroundMonitors: !airplaneMode,
				})
			t.Cleanup(func() { gracefulShutdown(t, disabledServer) })

			assert.Never(func() bool {
				resolved, err := disabledClones.ResolveRepoBrowserRef(t.Context(), gitclone.RepoBrowserRepoRef{
					Provider: "github", Host: "github.com", Owner: "acme", Name: "widgets",
					RepoPath: "acme/widgets", RemoteURL: remote,
				}, gitclone.RepoBrowserRef{Type: gitclone.RepoBrowserRefBranch, Name: "main"})
				return err == nil && resolved.SHA == updatedSHA
			}, 250*time.Millisecond, 25*time.Millisecond)
		})
	}
}

func TestRepoBrowserRejectsUnsafePath(t *testing.T) {
	acquireRepoBrowserTestSlot(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _ := setupRepoBrowserServer(t, "github", "github.com", "acme/widgets")

	rr := repoBrowserRequest(t, srv, http.MethodGet,
		"/api/v1/repo/github/acme/widgets/browser/blob?repo_path=acme%2Fwidgets&ref_type=branch&ref_name=main&path=..%2Fsecret.txt",
	)

	require.Equal(http.StatusBadRequest, rr.Code)
	var problem map[string]any
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &problem))
	assert.Contains(rr.Body.String(), "unsafe_path")
}

func repoBrowserEntryPaths(entries []gitclone.RepoBrowserTreeEntry) []string {
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		paths = append(paths, entry.Path)
	}
	return paths
}

func setupRepoBrowserServer(t *testing.T, provider, host, repoPath string) (*server.Server, string) {
	t.Helper()
	srv, work, _ := setupRepoBrowserServerWithClones(t, provider, host, repoPath)
	return srv, work
}

func setupRepoBrowserServerWithClones(
	t *testing.T,
	provider, host, repoPath string,
	initArgs ...string,
) (*server.Server, string, *gitclone.Manager) {
	t.Helper()
	return setupRepoBrowserServerWithWebURL(t, provider, host, repoPath, "https://"+host+"/"+repoPath, initArgs...)
}

func setupRepoBrowserServerWithWebURL(
	t *testing.T,
	provider, host, repoPath, webURL string,
	initArgs ...string,
) (*server.Server, string, *gitclone.Manager) {
	t.Helper()
	database := dbtest.Open(t)
	remote, work := setupServerRepoBrowserGitRepo(t, initArgs...)
	owner, name := splitServerRepoPathForTest(repoPath)
	repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform:     provider,
		PlatformHost: host,
		Owner:        owner,
		Name:         name,
		RepoPath:     repoPath,
	})
	require.NoError(t, err)
	require.NoError(t, database.UpdateRepoProviderObservation(
		t.Context(),
		repoID,
		db.RepoProviderMetadata{
			WebURL:        webURL,
			CloneURL:      remote,
			DefaultBranch: "main",
		}, nil, nil,
	))
	clones := gitclone.New(filepath.Join(t.TempDir(), "clones"), nil)
	syncer := ghclient.NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := server.New(database, syncer, nil, "/", nil, server.ServerOptions{Clones: clones})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(t, srv.Shutdown(ctx))
	})
	return srv, work, clones
}

func verifiedGitHubRepoIdentity(host, owner, name string) db.RepoIdentity {
	identity := db.GitHubRepoIdentity(host, owner, name)
	identity.Key = platform.RepositoryIDKey(reposeed.SyntheticID(identity))
	return identity
}

func setupServerRepoBrowserGitRepo(t *testing.T, initArgs ...string) (remote string, work string) {
	t.Helper()
	dir := gitfixture.ScratchDir(t)
	remote = filepath.Join(dir, "remote.git")
	initCmd := append([]string{"init", "--bare", "--initial-branch=main"}, initArgs...)
	serverRepoBrowserGit(t, dir, append(initCmd, remote)...)
	work = filepath.Join(dir, "work")
	serverRepoBrowserGit(t, dir, "clone", remote, work)
	serverRepoBrowserGit(t, work, "config", "user.email", "alice@example.com")
	serverRepoBrowserGit(t, work, "config", "user.name", "Alice")
	require.NoError(t, os.WriteFile(filepath.Join(work, "README.md"), []byte("# Test\n"), 0o644))
	serverRepoBrowserGit(t, work, "add", ".")
	serverRepoBrowserGit(t, work, "commit", "-m", "initial")
	serverRepoBrowserGit(t, work, "push", "origin", "main")
	return remote, work
}

func serverRepoBrowserGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	runner := gitsafe.Runner().
		WithConfig("init.defaultBranch", "main").
		WithConfig("gc.auto", "0").
		WithConfig("maintenance.auto", "false")
	out, stderr, err := runner.Run(t.Context(), dir, nil, args...)
	require.NoError(t, err, "git %v failed: %s%s", args, out, stderr)
}

func testGitSHA(t *testing.T, dir, ref string) string {
	t.Helper()
	out, err := gitsafe.Runner().Output(t.Context(), dir, "rev-parse", ref)
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

func repoBrowserRequest(t *testing.T, srv *server.Server, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	return rr
}

func gracefulShutdown(t *testing.T, srv *server.Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()
	require.NoError(t, srv.Shutdown(ctx))
}

func splitServerRepoPathForTest(repoPath string) (string, string) {
	for i := len(repoPath) - 1; i >= 0; i-- {
		if repoPath[i] == '/' {
			return repoPath[:i], repoPath[i+1:]
		}
	}
	return "", repoPath
}
