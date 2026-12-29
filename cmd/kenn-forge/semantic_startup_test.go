package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/embedfake"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

func TestNamedServerSwitchStartupStatus(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, config.EnsureDefault(path))
	cfg, err := config.Load(path)
	require.NoError(t, err)
	cfg.DataDir = t.TempDir()
	cfg.Embeddings = config.ServerEmbeddingRecipe("http://127.0.0.1:1234/v1", "old-model", 2)
	require.NoError(t, cfg.Save(path))
	named := embedfake.New(t, "cache")
	cmd := newEmbeddingsCommand(nil, io.Discard, io.Discard, localEmbeddingDeps{})
	cmd.SetArgs([]string{"local", "--config", path, "--embedding-server", named.Embedder("new-model").BaseURL, "--embedding-model", "new-model", "--embedding-dimensions", "2", "--yes"})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	cfg, err = config.Load(path)
	require.NoError(t, err)
	database := dbtest.Open(t)
	indexer, selection, err := openSemanticSearch(t.Context(), cfg, database, localEmbeddingDeps{})
	require.NoError(t, err)
	require.NotNil(t, indexer)
	live := semantic.NewLive(t.Context(), indexer, false)
	t.Cleanup(func() { assert.NoError(t, live.Close()) })
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": &serverfake.MockGH{}}, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := servertest.New(t, database, syncer, nil, "/", cfg, server.ServerOptions{SemanticSearch: live, SearchByMeaning: &server.SearchByMeaningOptions{Selection: selection}, HostCheckAllowLoopbackAnyPort: true})
	rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings/search-by-meaning", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var status server.SearchByMeaningStatus
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&status))
	assert.Equal(t, server.SearchByMeaningStatus{State: "on", Model: "new-model"}, status)
}

func TestSemanticStartup(t *testing.T) {
	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(t.Context(), database, db.GitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(t, err)
	now := time.Now().UTC()
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 301, Number: 2, URL: "https://github.com/acme/widget/pull/2", Title: "Cache is slow", Author: "user-a", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	require.NoError(t, err)

	topics := make([]string, 767)
	for i := range topics {
		topics[i] = "unused"
	}
	topics[0] = "cache"
	endpoint := embedfake.New(t, topics...)
	deps := localEmbeddingDeps{endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
		assert.True(t, opts.SkipOllama)
		return endpoint.Embedder("nomic-embed-text").BaseURL, nil
	}}

	t.Run("no choice", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		indexer, selection, err := openSemanticSearch(t.Context(), &config.Config{DataDir: t.TempDir()}, database, localEmbeddingDeps{})
		require.NoError(t, err)
		assert.Nil(t, indexer)
		assert.False(t, selection.Selected)
	})
	t.Run("recorded choice", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		require.NoError(t, embedlocal.RecordChoice())
		topics := make([]string, config.DefaultLocalEmbeddingRecipe().Dims-1)
		topics[0] = "cache"
		endpoint := embedfake.New(t, topics...)
		deps := localEmbeddingDeps{endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
			assert.Equal(t, config.LocalEmbeddingModel(config.DefaultLocalEmbeddingRecipe()), opts.Model)
			return endpoint.Embedder("").BaseURL, nil
		}, install: fakeLocalEmbeddingInstall}
		indexer, selection, err := openSemanticSearch(t.Context(), &config.Config{DataDir: t.TempDir(), SyncInterval: "1h"}, database, deps)
		require.NoError(t, err)
		require.NotNil(t, indexer)
		assert.Equal(t, server.SearchByMeaningSelection{Selected: true, Local: true, Builtin: true, Model: config.LocalEmbeddingModel(config.DefaultLocalEmbeddingRecipe()), Name: config.DefaultLocalEmbeddingRecipe().Model}, selection)
		defer func() { assert.NoError(t, indexer.Close()) }()
		require.NoError(t, indexer.Refresh(t.Context()))
		assert.Contains(t, endpoint.Inputs(), config.DefaultLocalEmbeddingRecipe().DocumentPrefix+"Cache is slow")
		assert.Equal(t, config.DefaultLocalEmbeddingRecipe().Model, endpoint.LastModel())
	})
	t.Run("named server", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		dataDir := t.TempDir()
		named := embedfake.New(t, "cache")
		recipe := named.Embedder("org-model")
		require.NoError(t, embedlocal.RecordServer(t.Context(), embedlocal.Server{URL: recipe.BaseURL, Model: recipe.Model, Dimensions: recipe.Dims, Apps: []string{"other-app", "kenn-forge"}}))
		indexer, selection, err := openSemanticSearch(t.Context(), &config.Config{DataDir: dataDir, SyncInterval: "1h"}, database, localEmbeddingDeps{})
		require.NoError(t, err)
		require.NotNil(t, indexer)
		assert.Equal(t, server.SearchByMeaningSelection{Selected: true, Name: "org-model"}, selection)
		require.NoError(t, indexer.Refresh(t.Context()))
		assert.Contains(t, named.Inputs(), "Cache is slow")
		assert.Equal(t, "org-model", named.LastModel())
		assert.Equal(t, "document", named.LastInputType())
		item := db.RepoItemNumber{RepoID: repoID, Number: 2}
		_, err = semantic.Rank(t.Context(), indexer, "cache", "pr", []db.RepoItemNumber{item}, func(row db.RepoItemNumber) db.RepoItemNumber { return row }, 0, 0)
		require.NoError(t, err)
		assert.Equal(t, "query", named.LastInputType())
		require.NoError(t, indexer.Close())

		named.ResetInputs()
		recipe = named.Embedder("new-model")
		current, listed, err := embedlocal.ServerFor(sharedServerApp)
		require.NoError(t, err)
		require.True(t, listed)
		require.NoError(t, embedlocal.RecordServer(t.Context(), embedlocal.Server{URL: recipe.BaseURL, Model: recipe.Model, Dimensions: recipe.Dims, Apps: []string{"kenn-forge"}, Revision: current.Revision}))
		indexer, _, err = openSemanticSearch(t.Context(), &config.Config{DataDir: dataDir, SyncInterval: "1h"}, database, localEmbeddingDeps{})
		require.NoError(t, err)
		require.NoError(t, indexer.Refresh(t.Context()))
		assert.Contains(t, named.Inputs(), "Cache is slow")
		assert.Equal(t, "new-model", named.LastModel())
		require.NoError(t, indexer.Close())

		named.ResetInputs()
		indexer, _, err = openSemanticSearch(t.Context(), &config.Config{DataDir: dataDir, SyncInterval: "1h"}, database, localEmbeddingDeps{})
		require.NoError(t, err)
		defer func() { assert.NoError(t, indexer.Close()) }()
		require.NoError(t, indexer.Refresh(t.Context()))
		assert.Empty(t, named.Inputs())
	})
	t.Run("named server prefixes", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		named := embedfake.New(t, "cache")
		recipe := named.Embedder(embedlocal.Nemotron35Embed8BModel)
		require.NoError(t, embedlocal.RecordServer(t.Context(), embedlocal.Server{URL: recipe.BaseURL, Model: recipe.Model, Dimensions: recipe.Dims, Apps: []string{sharedServerApp}}))
		indexer, _, err := openSemanticSearch(t.Context(), &config.Config{DataDir: t.TempDir(), SyncInterval: "1h"}, database, localEmbeddingDeps{})
		require.NoError(t, err)
		require.NotNil(t, indexer)
		t.Cleanup(func() { assert.NoError(t, indexer.Close()) })
		require.NoError(t, indexer.Refresh(t.Context()))
		assert.Contains(t, named.Inputs(), "passage: Cache is slow")
		item := db.RepoItemNumber{RepoID: repoID, Number: 2}
		_, err = semantic.Rank(t.Context(), indexer, "cache", "pr", []db.RepoItemNumber{item}, func(row db.RepoItemNumber) db.RepoItemNumber { return row }, 0, 0)
		require.NoError(t, err)
		assert.Contains(t, named.Inputs(), "query: cache")
	})
	t.Run("unreadable named server", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		require.NoError(t, embedlocal.RecordChoice())
		dir, err := embedlocal.DefaultDir()
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "search-by-meaning-server.json"), []byte(`{"url":"http://127.0.0.1:4600/v1","model":"org-model","dimensions":2,"apps":["kenn-forge"],"policy":"newer"}`), 0o600))
		indexer, _, err := openSemanticSearch(t.Context(), &config.Config{DataDir: t.TempDir()}, database, deps)
		require.ErrorContains(t, err, "read shared embedding server")
		assert.Nil(t, indexer)
	})
	t.Run("named server for other apps", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		named := embedfake.New(t, "cache")
		recipe := named.Embedder("org-model")
		require.NoError(t, embedlocal.RecordServer(t.Context(), embedlocal.Server{URL: recipe.BaseURL, Model: recipe.Model, Dimensions: recipe.Dims, Apps: []string{"other-app"}}))
		indexer, _, err := openSemanticSearch(t.Context(), &config.Config{DataDir: t.TempDir()}, database, localEmbeddingDeps{})
		require.NoError(t, err)
		assert.Nil(t, indexer)
	})
	t.Run("own provider over named server", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		named := embedfake.New(t, "cache")
		recipe := named.Embedder("org-model")
		require.NoError(t, embedlocal.RecordServer(t.Context(), embedlocal.Server{URL: recipe.BaseURL, Model: recipe.Model, Dimensions: recipe.Dims, Apps: []string{sharedServerApp}}))
		own := embedfake.New(t, "cache")
		indexer, _, err := openSemanticSearch(t.Context(), &config.Config{DataDir: t.TempDir(), Embeddings: own.Embedder("custom-model")}, database, localEmbeddingDeps{})
		require.NoError(t, err)
		require.NotNil(t, indexer)
		defer func() { assert.NoError(t, indexer.Close()) }()
		require.NoError(t, indexer.Refresh(t.Context()))
		assert.Equal(t, "custom-model", own.LastModel())
		assert.Empty(t, named.Inputs())
	})
	t.Run("configured endpoint", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		require.NoError(t, os.WriteFile(filepath.Join(home, ".kenn"), []byte("block"), 0o600))
		endpoint := embedfake.New(t, "cache")
		indexer, _, err := openSemanticSearch(t.Context(), &config.Config{DataDir: t.TempDir(), Embeddings: endpoint.Embedder("custom-model")}, database, localEmbeddingDeps{})
		require.NoError(t, err)
		require.NotNil(t, indexer)
		defer func() { assert.NoError(t, indexer.Close()) }()
		require.NoError(t, indexer.Refresh(t.Context()))
		assert.Equal(t, "custom-model", endpoint.LastModel())
	})
	t.Run("saved built-in", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		cfg := &config.Config{DataDir: t.TempDir(), LocalEmbeddings: "builtin", Embeddings: embedconfig.Embedder{Model: "nomic-embed-text", Dims: 768}}
		indexer, _, err := openSemanticSearch(t.Context(), cfg, database, deps)
		require.NoError(t, err)
		require.NotNil(t, indexer)
		defer func() { assert.NoError(t, indexer.Close()) }()
		before := len(endpoint.Inputs())
		require.NoError(t, indexer.Refresh(t.Context()))
		inputs := endpoint.Inputs()
		require.Greater(t, len(inputs), before)
		assert.Contains(t, inputs[before:], "Cache is slow")
		assert.Equal(t, "nomic-embed-text", endpoint.LastModel())
		recorded, err := embedlocal.ChoiceRecorded()
		require.NoError(t, err)
		assert.False(t, recorded)
	})
}

func TestSemanticStartupTurnedOff(t *testing.T) {
	database := dbtest.Open(t)
	configured := embedfake.New(t, "cache").Embedder("custom-model")
	for _, tt := range []struct {
		name                                   string
		recorded, listed, ownModel, localModel bool
	}{
		{name: "shared choice", recorded: true},
		{name: "listed shared server", listed: true},
		{name: "configured model", ownModel: true},
		{name: "configured local model", localModel: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			cfg := &config.Config{DataDir: t.TempDir(), SyncInterval: "1h", SearchByMeaningOff: true}
			if tt.recorded {
				require.NoError(t, embedlocal.RecordChoice())
			}
			if tt.listed {
				require.NoError(t, embedlocal.RecordServer(t.Context(), embedlocal.Server{URL: configured.BaseURL, Model: configured.Model, Dimensions: configured.Dims, Apps: []string{sharedServerApp}}))
			}
			if tt.ownModel {
				cfg.Embeddings = configured
			}
			if tt.localModel {
				cfg.Embeddings = config.DefaultLocalEmbeddingRecipe()
			}

			indexer, selection, err := openSemanticSearch(t.Context(), cfg, database, localEmbeddingDeps{})
			require.NoError(t, err)
			assert.Nil(t, indexer)
			// ownModel and listed have a server address; a recorded choice is local.
			assert.Equal(t, tt.listed || tt.ownModel, selection.Selected)
		})
	}
}

func TestResolveSemanticCanceledDiscoveryIsNotModelUnavailable(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	deps := localEmbeddingDeps{endpoint: func(ctx context.Context, _ embedlocal.Options) (string, error) {
		return "", ctx.Err()
	}}
	_, _, err := deps.resolveSemantic(ctx, true, "")
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, semantic.ErrModelUnavailable)
}

func TestSearchByMeaningChoiceAfterStartup(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		off, local, duringInstall bool
	}{
		{name: "new server"},
		{name: "new server during install", duringInstall: true},
		{name: "new server after Turn off", off: true},
		{name: "local model", local: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			path := filepath.Join(home, "config.toml")
			require.NoError(t, os.WriteFile(path, []byte(serverfake.DefaultTestConfigContent), 0o600))
			cfg, err := config.Load(path)
			require.NoError(t, err)
			cfg.DataDir, cfg.SearchByMeaningOff = home, tc.off
			require.NoError(t, cfg.Save(path))
			database := dbtest.Open(t)
			serverfake.SeedPR(t, database, "acme", "widget", 42)
			syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": &serverfake.MockGH{}}, database, nil, serverfake.DefaultTestRepos, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)
			recipe := config.DefaultLocalEmbeddingRecipe()
			topics := make([]string, recipe.Dims-1)
			topics[0] = "test"
			endpoint := embedfake.New(t, topics...)
			deps := localEmbeddingDeps{
				endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
					assert.True(t, tc.local)
					assert.True(t, opts.SkipOllama)
					assert.Equal(t, config.LocalEmbeddingModel(recipe), opts.Model)
					return endpoint.Embedder("").BaseURL, nil
				},
				install: func(_ context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
					assert.True(t, tc.local)
					assert.Equal(t, config.LocalEmbeddingModel(recipe), opts.Model)
					return embedlocal.Installation{}, nil
				},
			}
			options := searchByMeaningOptions(database, deps, func(_ context.Context, opts embedlocal.Options) (embedlocal.Status, error) {
				if tc.local {
					assert.True(t, opts.SkipOllama)
					return embedlocal.Status{}, nil
				}
				return embedlocal.Status{DownloadBytes: 123}, nil
			})
			index, selection, err := options.Open(t.Context(), cfg)
			require.NoError(t, err)
			require.Nil(t, index)
			options.Selection = selection
			live := semantic.NewLive(t.Context(), index, false)
			pickServer := func(ctx context.Context) error {
				return embedlocal.RecordServer(ctx, embedlocal.Server{URL: recipe.BaseURL, Model: recipe.Model, Dimensions: recipe.Dims, Apps: []string{sharedServerApp}})
			}
			if tc.duringInstall {
				options.Install = func(ctx context.Context, _ server.SearchByMeaningSelection, _ func(context.Context, int64) (bool, error), _ func(int64, int64)) (string, error) {
					return "http://127.0.0.1:43210/v1", pickServer(ctx)
				}
			}
			srv := servertest.NewWithConfig(t, database, syncer, nil, nil, cfg, path, server.ServerOptions{SemanticSearch: live, SearchByMeaning: options, HostCheckAllowLoopbackAnyPort: true})
			t.Cleanup(func() { assert.NoError(t, live.Close()) })
			if tc.local {
				require.NoError(t, embedlocal.RecordChoice())
			} else {
				recipe = endpoint.Embedder("picked-server")
				if !tc.duringInstall {
					require.NoError(t, pickServer(t.Context()))
				}
			}
			const route = "/api/v1/settings/search-by-meaning"
			get := func() server.SearchByMeaningStatus {
				rr := testutil.DoJSON(t, srv, http.MethodGet, route, nil)
				require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
				var status server.SearchByMeaningStatus
				require.NoError(t, json.NewDecoder(rr.Body).Decode(&status))
				return status
			}
			before := get()
			require.Equal(t, "off", before.State)
			assert.Equal(t, tc.duringInstall, before.DownloadBytes > 0)
			rr := testutil.DoJSON(t, srv, http.MethodPost, route, map[string]int64{"shown_bytes": before.DownloadBytes})
			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			require.Eventually(t, func() bool {
				if get().State != "on" {
					return false
				}
				result := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/pulls?q=test&semantic=true", nil)
				return result.Code == http.StatusOK && strings.Contains(result.Body.String(), "Test PR #42")
			}, 5*time.Second, 10*time.Millisecond)
			assert.Equal(t, recipe.Model, get().Model)
			assert.Equal(t, recipe.Model, endpoint.LastModel())
			saved, err := config.Load(path)
			require.NoError(t, err)
			assert.False(t, saved.SearchByMeaningOff)
			if tc.local {
				assert.Equal(t, recipe, saved.Embeddings)
				assert.Equal(t, "builtin", saved.LocalEmbeddings)
			} else {
				assert.False(t, saved.Embeddings.Enabled())
				assert.Empty(t, saved.LocalEmbeddings)
				recorded, err := embedlocal.ChoiceRecorded()
				require.NoError(t, err)
				assert.False(t, recorded)
			}
			// A command can write a new endpoint before the config watcher runs.
			next := embedfake.New(t, "test")
			saved.Embeddings = next.Embedder("next-server")
			saved.DataDir = t.TempDir()
			require.NoError(t, saved.Save(path))
			rr = testutil.DoJSON(t, srv, http.MethodPost, route, map[string]int64{"shown_bytes": 0})
			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			require.Equal(t, "on", get().State)
			assert.Equal(t, "next-server", get().Model)
			assert.NoFileExists(t, filepath.Join(saved.DataDir, semantic.SidecarFile))
			require.Eventually(t, func() bool {
				result := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/pulls?q=test&semantic=true", nil)
				return result.Code == http.StatusOK && strings.Contains(result.Body.String(), "Test PR #42")
			}, 5*time.Second, 10*time.Millisecond)
			assert.Equal(t, "next-server", next.LastModel())
		})
	}
}
