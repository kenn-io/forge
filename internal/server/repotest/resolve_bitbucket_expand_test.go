package repotest

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	servertest "go.kenn.io/forge/internal/testutil/servertest"
	"go.kenn.io/forge/platform"
)

// expandFailingBitbucketProvider fails the pull request lookup the way
// Bitbucket does when expanding an abbreviated commit hash returns 404: the
// pull request exists, but no row is saved when the error surfaces.
type expandFailingBitbucketProvider struct {
	*resolveBitbucketProvider
}

func (p *expandFailingBitbucketProvider) GetMergeRequest(
	_ context.Context,
	_ platform.RepoRef,
	number int,
) (platform.MergeRequest, error) {
	return platform.MergeRequest{}, platform.ProviderContract(platform.KindBitbucket, platform.DefaultBitbucketHost, "commit hash", fmt.Errorf("expand commit for pull request %d", number))
}

func TestResolveItem_BitbucketFailedCommitExpansionIsNotAbsentPR(t *testing.T) {
	require := require.New(t)
	ctx := t.Context()
	repoKey := platform.RepositoryUUIDKey(uuid.MustParse("33333333-3333-4333-8333-333333333333"))
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	ref := platform.RepoRef{
		Platform:      platform.KindBitbucket,
		Host:          platform.DefaultBitbucketHost,
		Owner:         "acme",
		Name:          "widgets",
		RepoPath:      "acme/widgets",
		Key:           repoKey,
		DefaultBranch: "main",
		WebURL:        "https://bitbucket.org/acme/widgets",
	}
	provider := &serverfake.ApiTestGitLabProvider{
		Ref: ref,
		MergeRequests: []platform.MergeRequest{{
			Repo: ref, PlatformID: 507, Number: 7, Title: "Bitbucket PR 7", Author: "alice",
			State: "open", HeadBranch: "feat/x", BaseBranch: "main",
			URL:       "https://bitbucket.org/acme/widgets/pull-requests/7",
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		}},
		Issues: []platform.Issue{{
			Repo: ref, PlatformID: 607, Number: 7, Title: "Bitbucket Issue 7", Author: "bob",
			State: "open", URL: "https://bitbucket.org/acme/widgets/issues/7",
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		}},
	}
	registry, err := platform.NewRegistry(&expandFailingBitbucketProvider{
		&resolveBitbucketProvider{ApiTestGitLabProvider: provider},
	})
	require.NoError(err)
	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform:     string(platform.KindBitbucket),
		PlatformHost: platform.DefaultBitbucketHost,
		Owner:        "acme",
		Name:         "widgets",
		Key:          repoKey,
	})
	require.NoError(err)
	syncer := ghclient.NewSyncerWithRegistry(
		registry, database, nil,
		[]ghclient.RepoRef{{
			Platform:     platform.KindBitbucket,
			PlatformHost: platform.DefaultBitbucketHost,
			Owner:        "acme",
			Name:         "widgets",
			RepoPath:     "acme/widgets",
			Key:          repoKey,
		}},
		time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)
	srv := server.New(database, syncer, nil, "/", nil, server.ServerOptions{})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	client := servertest.SetupTestClient(t, srv)

	resp, _ := client.HTTP.ResolveRepoItemWithResponse(ctx, &generated.ResolveRepoItemRequestOptions{
		PathParams: &generated.ResolveRepoItemPath{Provider: "bitbucket", Owner: "acme", Name: "widgets", Number: 7},
	})
	require.NotNil(resp)
	require.NotEqual(http.StatusOK, resp.StatusCode, "a failed lookup must not open issue #7")
	issue, err := database.GetIssueByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.Nil(issue, "a failed pull request lookup must not save the same-numbered issue")
}
