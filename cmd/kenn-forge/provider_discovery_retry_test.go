package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
)

func TestRetryDeferredProviderDiscoveryDoesNotResolveHealthyHosts(t *testing.T) {
	database := dbtest.Open(t)
	tracker := ghclient.NewPlatformRateTracker(database, "forgejo", "paused.example", "host", "rest")
	tracker.UpdateFromRate(platform.Rate{ThrottleUntil: time.Now().Add(150 * time.Millisecond)})
	paused := &atomicDiscoveryReader{
		mainTestRepositoryReader: mainTestRepositoryReader{kind: platform.KindForgejo, host: "paused.example"},
		listed: []platform.Repository{
			{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "paused.example", Owner: "acme", Name: "one", Key: platform.RepositoryIDKey(1)}},
			{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "paused.example", Owner: "acme", Name: "two", Key: platform.RepositoryIDKey(2)}},
		},
	}
	healthy := &atomicDiscoveryReader{
		mainTestRepositoryReader: mainTestRepositoryReader{kind: platform.KindGitea, host: "healthy.example"},
		listed: []platform.Repository{
			{Ref: platform.RepoRef{Platform: platform.KindGitea, Host: "healthy.example", Owner: "acme", Name: "three", Key: platform.RepositoryIDKey(3)}},
			{Ref: platform.RepoRef{Platform: platform.KindGitea, Host: "healthy.example", Owner: "acme", Name: "four", Key: platform.RepositoryIDKey(4)}},
		},
	}
	cfg := &config.Config{Host: "127.0.0.1", Port: 8091, Repos: []config.Repo{
		{Platform: "forgejo", PlatformHost: "paused.example", Owner: "acme", Name: "*"},
		{Platform: "gitea", PlatformHost: "healthy.example", Owner: "acme", Name: "*"},
	}}
	bucket := ghclient.RateBucketKey("forgejo", "paused.example", "host")
	syncer := ghclient.NewSyncerWithRegistry(
		mustProviderRegistry(t, nil, paused, healthy), database, nil, nil,
		time.Hour, map[string]*ghclient.RateTracker{bucket: tracker}, nil,
	)
	t.Cleanup(syncer.Stop)
	srv := server.New(database, syncer, nil, "/", cfg, server.ServerOptions{})
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.Background())) })
	loops := newBackgroundLoopHandle(t.Context())
	t.Cleanup(func() { require.NoError(t, loops.Stop(context.Background())) })

	require.NoError(t, initializeProviderRepositories(t.Context(), srv, syncer, database, nil, loops))
	require.Equal(t, int32(1), healthy.lists.Load())
	require.Eventually(t, func() bool { return len(syncer.TrackedRepos()) == 4 }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, int32(1), healthy.lists.Load(), "recovering one host must not query the other host")
}
