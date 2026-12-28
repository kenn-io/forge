package repotest

import (
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
)

func TestObserveBitbucketCloudRepositoryKeepsUUIDAcrossRename(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()
	repositoryUUID := uuid.MustParse("11111111-1111-4111-8111-111111111111")
	original, err := d.ObserveRepository(ctx, db.RepoIdentity{
		Platform: "Bitbucket", PlatformHost: "Bitbucket.org",
		Key:   platform.RepositoryUUIDKey(repositoryUUID),
		Owner: "team", Name: "widgets",
	})
	require.NoError(err)
	require.NotNil(original)
	assert.Equal(db.RepositoryLifecycleActive, original.Lifecycle)
	assert.Equal("bitbucket.org", original.Repository.PlatformHost)
	assert.Equal(platform.RepositoryUUIDKey(repositoryUUID), original.Repository.Key)
	active, err := original.ActiveRepo()
	require.NoError(err)
	assert.Equal(platform.RepositoryUUIDKey(repositoryUUID), active.Identity().Key)

	var stored string
	require.NoError(d.ReadDB().QueryRowContext(ctx, `
		SELECT bitbucket_repository_uuid FROM forge_repos WHERE id = ?`,
		original.Repository.ID,
	).Scan(&stored))
	assert.Equal("11111111-1111-4111-8111-111111111111", stored)

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{
		RepoID: original.Repository.ID, PlatformID: 9001, Number: 7,
		Title: "carried over", State: db.MergeRequestStateOpen,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)

	renamed, err := d.ObserveRepository(ctx, db.RepoIdentity{
		Platform: "bitbucket", PlatformHost: "bitbucket.org",
		Key:   platform.RepositoryUUIDKey(repositoryUUID),
		Owner: "new-team", Name: "renamed",
	})
	require.NoError(err)
	assert.Equal(original.Repository.ID, renamed.Repository.ID)
	assert.Equal("new-team/renamed", renamed.Repository.RepoPath)

	mr, err := d.GetMergeRequest(ctx, "bitbucket", "bitbucket.org", "new-team", "renamed", 7)
	require.NoError(err)
	require.NotNil(mr)
	assert.Equal("carried over", mr.Title)

	found, err := d.GetRepositoryByProviderID(ctx, platform.RepositoryIdentity{
		Provider: "bitbucket", PlatformHost: "bitbucket.org",
		Key: platform.RepositoryUUIDKey(repositoryUUID),
	})
	require.NoError(err)
	require.NotNil(found)
	assert.Equal(original.Repository.ID, found.Repository.ID)

	missing, err := d.GetRepositoryByProviderID(ctx, platform.RepositoryIdentity{
		Provider: "bitbucket", PlatformHost: "bitbucket.org",
		Key: platform.RepositoryUUIDKey(uuid.MustParse("22222222-2222-4222-8222-222222222222")),
	})
	require.NoError(err)
	assert.Nil(missing)
}

func TestObserveTangledRepositoryKeepsDIDAcrossRename(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	key, err := platform.ParseRepositoryDID("did:plc:repowidgets")
	require.NoError(err)
	otherKey, err := platform.ParseRepositoryDID("did:plc:repoother")
	require.NoError(err)
	observe := func(key platform.RepositoryKey, name string) *db.RepositoryCatalogEntry {
		t.Helper()
		entry, err := d.ObserveRepository(t.Context(), db.RepoIdentity{
			Platform: "tangled", PlatformHost: "tangled.org", Key: key, Owner: "owner.example", Name: name,
		})
		require.NoError(err)
		return entry
	}

	original := observe(key, "widgets")
	renamed := observe(key, "gadgets")
	replacement := observe(otherKey, "widgets")

	assert.Equal(original.Repository.ID, renamed.Repository.ID)
	assert.Equal("owner.example/gadgets", renamed.Repository.RepoPath)
	assert.Equal(key, renamed.Repository.Key)
	assert.NotEqual(original.Repository.ID, replacement.Repository.ID)
	assert.Equal(otherKey, replacement.Repository.Key)
}

func TestObserveBitbucketCloudUUIDDisplacesRouteOccupant(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()
	firstID := uuid.MustParse("11111111-1111-4111-8111-111111111111")
	secondID := uuid.MustParse("22222222-2222-4222-8222-222222222222")
	first, err := d.ObserveRepository(ctx, db.RepoIdentity{
		Platform: "bitbucket", PlatformHost: "bitbucket.org",
		Key: platform.RepositoryUUIDKey(firstID), Owner: "team", Name: "widgets",
	})
	require.NoError(err)
	second, err := d.ObserveRepository(ctx, db.RepoIdentity{
		Platform: "bitbucket", PlatformHost: "bitbucket.org",
		Key: platform.RepositoryUUIDKey(secondID), Owner: "team", Name: "widgets",
	})
	require.NoError(err)
	assert.NotEqual(first.Repository.ID, second.Repository.ID)

	displaced, err := d.GetRepositoryByProviderID(ctx, platform.RepositoryIdentity{
		Provider: "bitbucket", PlatformHost: "bitbucket.org",
		Key: platform.RepositoryUUIDKey(firstID),
	})
	require.NoError(err)
	require.NotNil(displaced)
	assert.Equal(db.RepositoryLifecycleInactive, displaced.Lifecycle)

	route, err := d.ResolveActiveRepositoryRoute(ctx, db.RepoIdentity{
		Platform: "bitbucket", PlatformHost: "bitbucket.org",
		Owner: "team", Name: "widgets",
	})
	require.NoError(err)
	require.NotNil(route)
	assert.Equal(second.Repository.ID, route.Repository.ID)
	occupant, err := route.ActiveRepo()
	require.NoError(err)
	assert.Equal(platform.RepositoryUUIDKey(secondID), occupant.Identity().Key)
}
