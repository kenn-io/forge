package reposeed

import (
	"cmp"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"

	"go.kenn.io/forge/platform"
)

// GitHubRepo records an observed GitHub repository and returns its row ID.
func GitHubRepo(
	t *testing.T, d *db.DB,
	host, owner, name string,
) int64 {
	t.Helper()
	identity := db.GitHubRepoIdentity(host, owner, name)
	identity.Key = platform.RepositoryIDKey(GitHubRepoID(owner, name))
	id, err := Seed(
		t.Context(), d, identity,
	)
	require.NoError(t, err)
	return id
}

// GitHubRepoID is the provider repository ID GitHubRepo assigns to owner/name.
func GitHubRepoID(owner, name string) int64 {
	return SyntheticID(db.GitHubRepoIdentity("github.com", owner, name))
}

// PullRequest adds an open pull request from the repository itself.
func PullRequest(
	t *testing.T, d *db.DB,
	repoID int64, number int, headBranch string,
) {
	t.Helper()
	repo, err := d.GetRepoByID(t.Context(), repoID)
	require.NoError(t, err)
	require.NotNil(t, repo)
	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	mr := &db.MergeRequest{
		RepoID:           repoID,
		PlatformID:       repoID*10000 + int64(number),
		Number:           number,
		Title:            "Test PR",
		Author:           "author",
		State:            "open",
		HeadBranch:       headBranch,
		HeadRepoCloneURL: "https://" + repo.PlatformHost + "/" + repo.Owner + "/" + repo.Name + ".git",
		BaseBranch:       "main",
		CreatedAt:        now,
		UpdatedAt:        now,
		LastActivityAt:   now,
	}
	_, err = d.UpsertMergeRequest(t.Context(), mr)
	require.NoError(t, err)
}

// PullRequestFrom adds an open pull request whose head is in cloneURL.
func PullRequestFrom(
	t *testing.T, d *db.DB,
	repoID int64, number int,
	headBranch, cloneURL string,
) {
	t.Helper()
	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	mr := &db.MergeRequest{
		RepoID:           repoID,
		PlatformID:       repoID*10000 + int64(number),
		Number:           number,
		Title:            "PR with head repo",
		Author:           "contributor",
		State:            "open",
		HeadBranch:       headBranch,
		BaseBranch:       "main",
		HeadRepoCloneURL: cloneURL,
		CreatedAt:        now,
		UpdatedAt:        now,
		LastActivityAt:   now,
	}
	_, err := d.UpsertMergeRequest(t.Context(), mr)
	require.NoError(t, err)
}

func PullLaunchSpec(
	ws *db.Workspace, headRepoKind, headRepoCloneURL string,
) *db.WorkspaceLaunchSpec {
	issuedAt := time.Now().UTC()
	return &db.WorkspaceLaunchSpec{
		Version: db.WorkspaceLaunchSpecVersion,
		Repository: db.WorkspaceLaunchRepository{
			Provider: ws.Platform, PlatformHost: ws.PlatformHost,
			Key: platform.RepositoryIDKey(1023), Owner: cmp.Or(ws.RepoOwner, "acme"),
			Name: cmp.Or(ws.RepoName, "widget"),
			CloneURL: "https://" + ws.PlatformHost + "/" +
				cmp.Or(ws.RepoOwner, "acme") + "/" +
				cmp.Or(ws.RepoName, "widget") + ".git",
			DefaultBranch: "main",
		},
		ItemType: ws.ItemType, ItemNumber: ws.ItemNumber,
		ItemKey: strconv.Itoa(ws.ItemNumber), GitHeadRef: ws.GitHeadRef,
		Pull: &db.WorkspaceLaunchPull{
			HeadBranch: ws.GitHeadRef, HeadRepoKind: headRepoKind,
			HeadRepoCloneURL: headRepoCloneURL, SnapshotRevision: 1,
		},
		SourceVisible: true, IssuedAt: issuedAt,
		SourceVisibleUntil: issuedAt.Add(db.WorkspaceLaunchSpecVisibilityLease),
	}
}

// Issue adds an open issue.
func Issue(
	t *testing.T, d *db.DB,
	repoID int64, number int, title string,
) {
	t.Helper()
	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	_, err := d.UpsertIssue(t.Context(), &db.Issue{
		RepoID:         repoID,
		PlatformID:     repoID*10000 + int64(number),
		Number:         number,
		URL:            "https://github.com/acme/widget/issues/" + strconv.Itoa(number),
		Title:          title,
		Author:         "author",
		State:          "open",
		CreatedAt:      now,
		UpdatedAt:      now,
		LastActivityAt: now,
	})
	require.NoError(t, err)
}
