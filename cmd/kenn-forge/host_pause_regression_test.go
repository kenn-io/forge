package main

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
)

func TestHostPauseBlocksProviderStartup(t *testing.T) {
	for _, kind := range []platform.Kind{platform.KindForgejo, platform.KindGitea} {
		t.Run(string(kind), func(t *testing.T) {
			var calls atomic.Int32
			original := http.DefaultTransport
			http.DefaultTransport = platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"version":"1.26.0"}`)), Request: r}, nil
			})
			defer func() { http.DefaultTransport = original }()
			tracker := github.NewPlatformRateTracker(dbtest.Open(t), string(kind), "forge.example", "host", "rest")
			deadline := time.Now().Add(2 * time.Minute)
			tracker.UpdateFromRate(platform.Rate{ThrottleUntil: deadline})
			_, err := defaultProviderFactories()[string(kind)](t.Context(), providerFactoryInput{
				host: "forge.example", tokenSource: mainTestTokenSource(t, string(kind), "forge.example", "FACTORY_TOKEN", "token"), rateTracker: tracker,
			})
			require.ErrorIs(t, err, platform.ErrRateLimited)
			failure := classifyProviderStartFailure(err, time.Now())
			assert.WithinDuration(t, deadline, nextProviderStartAttempt(time.Now(), failure, 0), time.Second)
			assert.Zero(t, calls.Load())
		})
	}
}

func TestHostPauseBlocksArchiveSeedingAfterDiscovery(t *testing.T) {
	for _, kind := range []platform.Kind{platform.KindForgejo, platform.KindGitea} {
		t.Run(string(kind), func(t *testing.T) {
			var calls atomic.Int32
			original := http.DefaultTransport
			http.DefaultTransport = platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/version") {
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"version":"1.26.0"}`)), Request: r}, nil
				}
				calls.Add(1)
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"120"}}, Body: io.NopCloser(strings.NewReader("rate limited")), Request: r}, nil
			})
			defer func() { http.DefaultTransport = original }()
			database := dbtest.Open(t)
			tracker := github.NewPlatformRateTracker(database, string(kind), "forge.example", "host", "rest")
			built, err := defaultProviderFactories()[string(kind)](t.Context(), providerFactoryInput{
				host: "forge.example", tokenSource: mainTestTokenSource(t, string(kind), "forge.example", "FACTORY_TOKEN", "token"), rateTracker: tracker,
			})
			http.DefaultTransport = original
			require.NoError(t, err)
			registry, err := platform.NewRegistry(built.provider)
			require.NoError(t, err)
			syncer := github.NewSyncerWithRegistry(registry, database, nil, nil, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)
			service, err := archive.NewService(database, registry, syncer, syncer, nil, nil)
			require.NoError(t, err)
			syncer.SetArchiveService(service)
			cfg := &config.Config{Host: "127.0.0.1", Port: 8091, Repos: []config.Repo{{Platform: string(kind), PlatformHost: "forge.example", Owner: "owner", Name: "repo"}}}
			srv := server.New(database, syncer, nil, "/", cfg, server.ServerOptions{})
			resolveStartedProviderHost(t.Context(), srv, syncer, database, kind, "forge.example")
			assert.EqualValues(t, 1, calls.Load())
		})
	}
}

func TestHostPauseBlocksRepositoryDiscovery(t *testing.T) {
	for _, kind := range []platform.Kind{platform.KindForgejo, platform.KindGitea} {
		t.Run(string(kind), func(t *testing.T) {
			var calls atomic.Int32
			original := http.DefaultTransport
			http.DefaultTransport = platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				body := `{"version":"1.26.0"}`
				if !strings.HasSuffix(r.URL.Path, "/version") {
					body = `{"id":1,"name":"repo","owner":{"id":2,"login":"owner"}}`
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			defer func() { http.DefaultTransport = original }()
			tracker := github.NewPlatformRateTracker(dbtest.Open(t), string(kind), "forge.example", "host", "rest")
			budget := github.NewSyncBudget(100)
			built, err := defaultProviderFactories()[string(kind)](t.Context(), providerFactoryInput{
				host: "forge.example", tokenSource: mainTestTokenSource(t, string(kind), "forge.example", "FACTORY_TOKEN", "token"), rateTracker: tracker, budget: budget,
			})
			require.NoError(t, err)
			registry, err := platform.NewRegistry(built.provider)
			require.NoError(t, err)
			tracker.UpdateFromRate(platform.Rate{ThrottleUntil: time.Now().Add(time.Minute)})
			resolveProviderRepos(github.WithSyncBudget(t.Context()), &config.Config{Repos: []config.Repo{{Platform: string(kind), PlatformHost: "forge.example", Owner: "owner", Name: "repo"}}}, registry, nil, nil)
			assert.EqualValues(t, 1, calls.Load())
			assert.Zero(t, budget.Spent())
		})
	}
}

func TestHostPauseRecoveryHonorsResponseDeadline(t *testing.T) {
	for _, kind := range []platform.Kind{platform.KindForgejo, platform.KindGitea} {
		t.Run(string(kind), func(t *testing.T) {
			var responseAt time.Time
			original := http.DefaultTransport
			http.DefaultTransport = platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				responseAt = time.Now()
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"120"}}, Body: io.NopCloser(strings.NewReader("rate limited")), Request: r}, nil
			})
			defer func() { http.DefaultTransport = original }()
			_, err := defaultProviderFactories()[string(kind)](t.Context(), providerFactoryInput{
				host: "forge.example", tokenSource: mainTestTokenSource(t, string(kind), "forge.example", "FACTORY_TOKEN", "token"),
				rateTracker: github.NewPlatformRateTracker(dbtest.Open(t), string(kind), "forge.example", "host", "rest"),
			})
			finishedAt := time.Now()
			require.Error(t, err)
			failure := classifyProviderStartFailure(err, responseAt)
			next := nextProviderStartAttempt(responseAt, failure, 0)
			assert.False(t, next.Before(responseAt.Add(2*time.Minute)))
			assert.False(t, next.After(finishedAt.Add(2*time.Minute)))
		})
	}
}
