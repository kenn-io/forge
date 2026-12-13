package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/embedfake"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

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
		indexer, selection, err := openSemanticSearch(t.Context(), &config.Config{DataDir: t.TempDir(), SyncInterval: "1h"}, database, deps)
		require.NoError(t, err)
		require.NotNil(t, indexer)
		assert.Equal(t, server.SearchByMeaningSelection{Selected: true, Local: true, Builtin: true}, selection)
		defer func() { assert.NoError(t, indexer.Close()) }()
		require.NoError(t, indexer.Refresh(t.Context()))
		assert.Contains(t, endpoint.Inputs(), "search_document: Cache is slow")
		assert.Equal(t, "nomic-embed-text", endpoint.LastModel())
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
		assert.Equal(t, server.SearchByMeaningSelection{Selected: true}, selection)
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
		cfg := &config.Config{DataDir: t.TempDir(), Embeddings: endpoint.Embedder("custom-model")}
		indexer, _, err := openSemanticSearch(t.Context(), cfg, database, localEmbeddingDeps{})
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
		{name: "nothing to return to"},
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
			recorded, err := embedlocal.ChoiceRecorded()
			require.NoError(t, err)
			assert.Equal(t, tt.recorded, recorded)
		})
	}
}

// Turn on, then Turn off, stays off on every later start and leaves the shared
// choice for other apps. If the model files are removed meanwhile, Turn on
// downloads them before asking for a restart.
func TestSearchByMeaningTurnOffStaysOffAcrossStarts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, config.EnsureDefault(path))
	database := dbtest.Open(t)
	const endpoint = "http://127.0.0.1:43210/v1"
	const modelSize = 295_000_000
	var missing, installed int64

	// start runs one Forge from the saved config. It returns a request to its
	// search by meaning setting and a stop.
	start := func() (func(method string, body any) server.SearchByMeaningStatus, func()) {
		cfg, err := config.Load(path)
		require.NoError(t, err)
		cfg.DataDir = t.TempDir()
		indexer, selection, err := openSemanticSearch(t.Context(), cfg, database, localEmbeddingDeps{})
		require.NoError(t, err)
		srv := server.NewWithConfig(database, nil, nil, nil, cfg, path, server.ServerOptions{
			HostCheckAllowLoopbackAnyPort: true,
			SemanticSearch:                indexer,
			SearchByMeaning: &server.SearchByMeaningOptions{
				Selection: selection,
				Inspect: func(context.Context, bool) (embedlocal.Status, error) {
					return embedlocal.Status{DownloadBytes: missing}, nil
				},
				Install: func(ctx context.Context, _ bool, confirm func(context.Context, int64) (bool, error), _ func(int64, int64)) (string, error) {
					if missing > 0 {
						if ok, err := confirm(ctx, missing); err != nil || !ok {
							return "", errors.New("download declined")
						}
						installed, missing = missing, 0
					}
					return endpoint, nil
				},
			},
		})
		request := func(method string, body any) server.SearchByMeaningStatus {
			rr := testutil.DoJSON(t, srv, method, "/api/v1/settings/search-by-meaning", body)
			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			var status server.SearchByMeaningStatus
			require.NoError(t, json.NewDecoder(rr.Body).Decode(&status))
			return status
		}
		return request, func() {
			serverfake.GracefulShutdown(t, srv)
			if indexer != nil {
				require.NoError(t, indexer.Close())
			}
		}
	}

	request, stop := start()
	request(http.MethodPost, map[string]int64{"shown_bytes": 0})
	require.Eventually(t, func() bool {
		return request(http.MethodGet, nil).State == "restart"
	}, 5*time.Second, 10*time.Millisecond)
	stop()

	request, stop = start()
	assert.Equal(t, "on", request(http.MethodGet, nil).State)
	assert.Equal(t, "restart", request(http.MethodDelete, nil).State)
	stop()

	for range 2 {
		request, stop = start()
		assert.Equal(t, "off", request(http.MethodGet, nil).State)
		stop()
		recorded, err := embedlocal.ChoiceRecorded()
		require.NoError(t, err)
		assert.True(t, recorded)
	}

	missing = modelSize
	request, stop = start()
	defer stop()
	assert.Equal(t, server.SearchByMeaningStatus{State: "off", DownloadBytes: modelSize}, request(http.MethodGet, nil))
	request(http.MethodPost, map[string]int64{"shown_bytes": modelSize})
	require.Eventually(t, func() bool {
		return request(http.MethodGet, nil).State == "restart"
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, int64(modelSize), installed)
}

func TestResolveSemanticCanceledDiscoveryIsNotModelUnavailable(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	deps := localEmbeddingDeps{endpoint: func(ctx context.Context, _ embedlocal.Options) (string, error) {
		return "", ctx.Err()
	}}
	_, _, err := deps.resolveSemantic(ctx, true)
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, semantic.ErrModelUnavailable)
}
