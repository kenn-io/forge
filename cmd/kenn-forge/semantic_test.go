package main

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

func TestResolveSemanticEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name             string
		forced           bool
		preferred, local string
		wantBuiltin      bool
	}{
		{"automatic builtin", false, "http://127.0.0.1:1234/v1", "http://127.0.0.1:1234/v1", true},
		{"automatic ollama", false, "http://127.0.0.1:11434/v1", "http://127.0.0.1:1234/v1", false},
		{"forced builtin", true, "http://127.0.0.1:1234/v1", "http://127.0.0.1:1234/v1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := localEmbeddingDeps{endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
				if opts.SkipOllama {
					return tc.local, nil
				}
				return tc.preferred, nil
			}}
			endpoint, builtin, err := deps.resolveSemantic(t.Context(), tc.forced, "")
			require.NoError(t, err)
			assert.Equal(t, tc.preferred, endpoint)
			assert.Equal(t, tc.wantBuiltin, builtin)
		})
	}
}

func TestResolveSemanticInstallConsent(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		approved    bool
	}{
		{"default model", "", false},
		{"Granite", embedlocal.Granite30MModel, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installed := false
			deps := localEmbeddingDeps{
				endpoint: func(context.Context, embedlocal.Options) (string, error) {
					if !installed {
						return "", embedlocal.ErrNotFound
					}
					return "http://127.0.0.1:1234/v1", nil
				},
				install: func(ctx context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
					assert.Equal(t, tc.model, opts.Model)
					if tc.approved {
						require.NotNil(t, opts.Confirm)
						approved, err := opts.Confirm(ctx, 100)
						require.NoError(t, err)
						assert.True(t, approved)
					} else {
						assert.Nil(t, opts.Confirm)
					}
					installed = true
					return embedlocal.Installation{}, nil
				},
			}
			_, _, err := deps.resolveSemantic(t.Context(), true, tc.model)
			require.NoError(t, err)
			assert.True(t, installed)
		})
	}
}

func TestSearchByMeaningOptionsUseSelectedModel(t *testing.T) {
	selection := server.SearchByMeaningSelection{Model: embedlocal.Granite30MModel}
	installed := false
	deps := localEmbeddingDeps{
		endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
			assert.Equal(t, embedlocal.Granite30MModel, opts.Model)
			if !installed {
				return "", embedlocal.ErrNotFound
			}
			return "http://127.0.0.1:1234/v1", nil
		},
		install: func(_ context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
			assert.Equal(t, embedlocal.Granite30MModel, opts.Model)
			installed = true
			return embedlocal.Installation{}, nil
		},
	}
	inspected := false
	options := searchByMeaningOptions(nil, deps, func(_ context.Context, opts embedlocal.Options) (embedlocal.Status, error) {
		inspected = true
		assert.Equal(t, embedlocal.Granite30MModel, opts.Model)
		return embedlocal.Status{}, nil
	})
	_, err := options.Inspect(t.Context(), selection)
	require.NoError(t, err)
	_, err = options.Install(t.Context(), selection, nil, nil)
	require.NoError(t, err)
	assert.True(t, inspected)
	assert.True(t, installed)
}

func TestResolveSemanticIgnoresBuiltinDiscoveryFailure(t *testing.T) {
	deps := localEmbeddingDeps{endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
		if opts.SkipOllama {
			return "", errors.New("built-in server unreachable")
		}
		return "http://127.0.0.1:11434/v1", nil
	}}
	endpoint, builtin, err := deps.resolveSemantic(t.Context(), false, "")
	require.NoError(t, err)
	assert.Equal(t, "http://127.0.0.1:11434/v1", endpoint)
	assert.False(t, builtin)
}

func TestResolveSemanticPropagatesProbeCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	deps := localEmbeddingDeps{endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
		if opts.SkipOllama {
			cancel()
			return "", context.Canceled
		}
		return "http://127.0.0.1:11434/v1", nil
	}}
	_, _, err := deps.resolveSemantic(ctx, false, "")
	require.ErrorIs(t, err, context.Canceled)
}

func TestSemanticStartupIntelMacOllama(t *testing.T) {
	deps := localEmbeddingDeps{intelMac: true, endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
		assert.False(t, opts.SkipOllama)
		return "", embedlocal.ErrNotFound
	}, install: func(context.Context, embedlocal.InstallOptions) (embedlocal.Installation, error) {
		return embedlocal.Installation{}, errors.New("unsupported bundle")
	}}
	for _, tc := range []struct {
		name, url string
		off       bool
	}{
		{"on", "http://LOCALHOST:11434/v1/", false},
		{"off", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recipe := embedconfig.Embedder{BaseURL: tc.url, Model: embedlocal.TextModel, Dims: 768}
			cfg := &config.Config{DataDir: t.TempDir(), SearchByMeaningOff: tc.off, LocalEmbeddings: "builtin", Embeddings: recipe}
			index, selection, err := openSemanticSearch(t.Context(), cfg, dbtest.Open(t), deps)
			require.NoError(t, err)
			assert.False(t, selection.Builtin)
			if tc.off {
				assert.False(t, selection.Selected)
				return
			}
			t.Cleanup(func() { require.NoError(t, index.Close()) })
			assert.True(t, selection.Local)
			item := db.RepoItemNumber{RepoID: 1, Number: 1}
			_, err = semantic.Rank(t.Context(), index, "cache", "pr", []db.RepoItemNumber{item}, func(row db.RepoItemNumber) db.RepoItemNumber { return row }, 0, 0)
			require.ErrorIs(t, err, semantic.ErrOllamaModelMissing)
		})
	}
}
