package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/kit/daemon"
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
			endpoint, builtin, err := deps.resolveSemantic(t.Context(), tc.forced, "", nil)
			require.NoError(t, err)
			assert.Equal(t, tc.preferred, endpoint)
			assert.Equal(t, tc.wantBuiltin, builtin)
		})
	}
}

func TestResolveSemanticInstallConsent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, tc := range []struct {
		name, model string
		approved    bool
	}{
		{"default index", "", true},
		{"default query", "", false},
		{"Granite query", embedlocal.Granite30MModel, false},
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
					approved, err := opts.Confirm(ctx, 100)
					if err != nil {
						return embedlocal.Installation{}, err
					}
					installed = approved
					return embedlocal.Installation{}, nil
				},
			}
			var confirm semantic.Confirm
			if tc.approved {
				confirm = func(context.Context, int64) (bool, error) { return true, nil }
			}
			_, _, err := deps.resolveSemantic(t.Context(), true, tc.model, confirm)
			if !tc.approved {
				require.ErrorIs(t, err, semantic.ErrModelPending)
				assert.False(t, installed)
				return
			}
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
	options := searchByMeaningOptions(selection, deps, func(_ context.Context, opts embedlocal.Options) (embedlocal.Status, error) {
		inspected = true
		assert.Equal(t, embedlocal.Granite30MModel, opts.Model)
		return embedlocal.Status{}, nil
	})
	_, err := options.Inspect(t.Context(), false)
	require.NoError(t, err)
	_, err = options.Install(t.Context(), false, nil, nil)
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
	endpoint, builtin, err := deps.resolveSemantic(t.Context(), false, "", nil)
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
	_, _, err := deps.resolveSemantic(ctx, false, "", nil)
	require.ErrorIs(t, err, context.Canceled)
}

func TestResolveSemanticWhileAnotherInstallerDownloads(t *testing.T) {
	if !config.GraniteServed() {
		t.Skip("no built-in bundle")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir, err := embedlocal.DefaultDir()
	require.NoError(t, err)
	// The shared lock is already held before a staging directory exists.
	release, err := (daemon.RuntimeStore{Dir: dir, Prefix: "kit-embed-install"}).AcquireStartLock(t.Context())
	require.NoError(t, err)
	t.Cleanup(release)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	deps := defaultLocalEmbeddingDeps()
	_, _, err = deps.resolveSemantic(ctx, true, embedlocal.Granite30MModel, nil)
	require.ErrorIs(t, err, semantic.ErrModelPending)
}

func TestSemanticStartupIntelMacOllama(t *testing.T) {
	recipe := embedconfig.Embedder{BaseURL: "http://LOCALHOST:11434/v1/", Model: embedlocal.TextModel, Dims: 768}
	cfg := &config.Config{DataDir: t.TempDir(), LocalEmbeddings: "builtin", Embeddings: recipe}
	deps := localEmbeddingDeps{intelMac: true, endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
		assert.False(t, opts.SkipOllama)
		return "", embedlocal.ErrNotFound
	}, install: func(context.Context, embedlocal.InstallOptions) (embedlocal.Installation, error) {
		return embedlocal.Installation{}, errors.New("unsupported bundle")
	}}
	index, selection, err := openSemanticSearch(t.Context(), cfg, dbtest.Open(t), deps)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, index.Close()) })
	assert.True(t, selection.Local)
	assert.False(t, selection.Builtin)
	require.ErrorIs(t, index.Refresh(t.Context()), semantic.ErrOllamaModelMissing)
	assert.Equal(t, recipe, cfg.Embeddings)
}

func TestTurnOnIntelMacUsesOllama(t *testing.T) {
	cfg := &config.Config{SearchByMeaningOff: true, LocalEmbeddings: "builtin", Embeddings: embedconfig.Embedder{Model: embedlocal.TextModel, Dims: 768}}
	deps := localEmbeddingDeps{intelMac: true}
	_, selection, err := openSemanticSearch(t.Context(), cfg, nil, deps)
	require.NoError(t, err)
	assert.False(t, selection.Selected)
	assert.False(t, selection.Builtin)
}
