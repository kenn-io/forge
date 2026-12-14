package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/embedfake"
	"go.kenn.io/forge/internal/testutil/reposeed"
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
		assert.Equal(t, server.SearchByMeaningSelection{Selected: true, Local: true, Builtin: true, Model: config.LocalEmbeddingModel(config.DefaultLocalEmbeddingRecipe())}, selection)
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
		assert.Equal(t, "nomic-embed-text", endpoint.LastModel())
		recorded, err := embedlocal.ChoiceRecorded()
		require.NoError(t, err)
		assert.False(t, recorded)
	})
}

func TestSemanticStartupMigratesStockNomic(t *testing.T) {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "amd64" {
		t.Skip("Granite is unavailable on Intel Macs")
	}
	for _, mode := range []string{"builtin", "auto"} {
		t.Run(mode, func(t *testing.T) {
			database := dbtest.Open(t)
			repoID, err := reposeed.Seed(t.Context(), database, db.GitHubRepoIdentity("github.com", "acme", "widget"))
			require.NoError(t, err)
			now := time.Now().UTC()
			_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, URL: "https://github.com/acme/widget/pull/1", Title: "Cache issue", Author: "user", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
			require.NoError(t, err)
			dir := t.TempDir()
			nomic := embedfake.New(t, make([]string, 767)...)
			granite := embedfake.New(t, make([]string, 383)...)
			old := embedconfig.Embedder{Model: "nomic-embed-text", Dims: 768, DocumentPrefix: "search_document: ", QueryPrefix: "search_query: "}
			path := filepath.Join(dir, "config.toml")
			require.NoError(t, config.EnsureDefault(path))
			cfg, err := config.Load(path)
			require.NoError(t, err)
			cfg.DataDir, cfg.SyncInterval, cfg.LocalEmbeddings, cfg.Embeddings = dir, "1h", mode, old
			deps := localEmbeddingDeps{endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
				if opts.Model == embedlocal.Granite30MModel {
					return granite.Embedder("").BaseURL, nil
				}
				return nomic.Embedder("").BaseURL, nil
			}, install: fakeLocalEmbeddingInstall}
			indexer, _, err := openSemanticSearch(t.Context(), cfg, database, deps)
			require.NoError(t, err)
			require.NoError(t, indexer.Refresh(t.Context()))
			require.Equal(t, "nomic-embed-text", nomic.LastModel())
			require.NoError(t, indexer.Close())
			sidecar, err := sql.Open("sqlite", filepath.Join(dir, semantic.SidecarFile))
			require.NoError(t, err)
			_, err = sidecar.ExecContext(t.Context(), `INSERT INTO semantic_docs (doc_key, item_key, content, content_revision) VALUES ('obsolete', 'obsolete', 'old model', 1)`)
			require.NoError(t, err)
			require.NoError(t, sidecar.Close())
			require.NoError(t, cfg.Save(path))
			cfg, err = config.Load(path)
			require.NoError(t, err)
			indexer, _, err = openSemanticSearch(t.Context(), cfg, database, deps)
			require.NoError(t, err)
			defer func() { assert.NoError(t, indexer.Close()) }()
			require.NoError(t, indexer.Refresh(t.Context()))
			assert.Equal(t, embedlocal.Granite30MModel, granite.LastModel())
			sidecar, err = sql.Open("sqlite", filepath.Join(dir, semantic.SidecarFile))
			require.NoError(t, err)
			defer func() { assert.NoError(t, sidecar.Close()) }()
			var count int
			require.NoError(t, sidecar.QueryRowContext(t.Context(), `SELECT count(*) FROM semantic_docs WHERE doc_key = 'obsolete'`).Scan(&count))
			assert.Zero(t, count)
			item := db.RepoItemNumber{RepoID: repoID, Number: 1}
			rows, err := semantic.Rank(t.Context(), indexer, "cache", "pr", []db.RepoItemNumber{item}, func(row db.RepoItemNumber) db.RepoItemNumber { return row }, 0, 0)
			require.NoError(t, err)
			assert.Len(t, rows, 1)
		})
	}
}

func TestSemanticStartupRetriesGraniteInstall(t *testing.T) {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "amd64" {
		t.Skip("Granite is unavailable on Intel Macs")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	database := dbtest.Open(t)
	endpoint := embedfake.New(t, make([]string, 383)...)
	repoID, err := reposeed.Seed(t.Context(), database, db.GitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(t, err)
	now := time.Now().UTC()
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, PlatformID: 1, Number: 1, URL: "https://github.com/acme/widget/pull/1", Title: "Cache issue", Author: "user", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	require.NoError(t, err)
	installed, calls := false, 0
	deps := localEmbeddingDeps{
		endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
			assert.Equal(t, embedlocal.Granite30MModel, opts.Model)
			if !installed {
				return "", embedlocal.ErrNotFound
			}
			return endpoint.Embedder("").BaseURL, nil
		},
		install: func(ctx context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
			calls++
			assert.Equal(t, embedlocal.Granite30MModel, opts.Model)
			approved, err := opts.Confirm(ctx, 100)
			require.NoError(t, err)
			require.True(t, approved)
			if calls == 1 {
				return embedlocal.Installation{}, errors.New("download failed")
			}
			installed = true
			return embedlocal.Installation{}, nil
		},
	}
	cfg := &config.Config{DataDir: t.TempDir(), SyncInterval: "1h", LocalEmbeddings: "builtin", Embeddings: config.DefaultLocalEmbeddingRecipe()}
	for i := range 2 {
		indexer, _, err := openSemanticSearch(t.Context(), cfg, database, deps)
		require.NoError(t, err)
		err = indexer.Refresh(t.Context())
		if i == 0 {
			require.Error(t, err)
			assert.Equal(t, 1, calls)
		} else {
			require.NoError(t, err)
			assert.Equal(t, 2, calls)
			item := db.RepoItemNumber{RepoID: repoID, Number: 1}
			rows, err := semantic.Rank(t.Context(), indexer, "cache", "pr", []db.RepoItemNumber{item}, func(row db.RepoItemNumber) db.RepoItemNumber { return row }, 0, 0)
			require.NoError(t, err)
			assert.Len(t, rows, 1)
		}
		require.NoError(t, indexer.Close())
	}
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
