package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/kit/daemon"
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

func TestResolveSemanticCustomizedNomicRequiresConsent(t *testing.T) {
	installed := false
	deps := localEmbeddingDeps{
		endpoint: func(context.Context, embedlocal.Options) (string, error) {
			if !installed {
				return "", embedlocal.ErrNotFound
			}
			return "http://127.0.0.1:1234/v1", nil
		},
		install: func(_ context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
			assert.Equal(t, "nomic-embed-text", opts.Model)
			assert.Nil(t, opts.Confirm)
			installed = true
			return embedlocal.Installation{}, nil
		},
	}
	_, _, err := deps.resolveSemantic(t.Context(), true, "nomic-embed-text")
	require.NoError(t, err)
	assert.True(t, installed)
}

func TestSearchByMeaningOptionsUseSelectedModel(t *testing.T) {
	if config.DefaultLocalEmbeddingRecipe().Model != embedlocal.Granite30MModel {
		t.Skip("Granite is unavailable on Intel Macs")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	_, selection, err := openSemanticSearch(t.Context(), &config.Config{}, nil, localEmbeddingDeps{})
	require.NoError(t, err)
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
	_, err = options.Inspect(t.Context(), false)
	require.NoError(t, err)
	_, err = options.Install(t.Context(), false, nil, nil)
	require.NoError(t, err)
	assert.True(t, inspected)
	assert.True(t, installed)
}

func TestOldEmbeddingServerExplainsHowToStart(t *testing.T) {
	dir := t.TempDir()
	mux := http.NewServeMux()
	mux.Handle("/api/ping", daemon.NewPingHandler(daemon.PingHandlerOptions{Service: embedlocal.Service, Version: "1"}))
	old := httptest.NewServer(mux)
	t.Cleanup(old.Close)
	ep, err := daemon.ParseEndpoint(old.URL, daemon.ParseEndpointOptions{TCPPolicy: daemon.RequireLoopback})
	require.NoError(t, err)
	store := daemon.RuntimeStore{Dir: dir, Prefix: embedlocal.Service}
	_, err = store.Write(daemon.NewRuntimeRecord(embedlocal.Service, "1", ep))
	require.NoError(t, err)
	release, err := store.AcquireOwnerLock(t.Context())
	require.NoError(t, err)
	defer release()
	executable, err := os.Executable()
	require.NoError(t, err)
	_, err = embedlocal.Endpoint(t.Context(), embedlocal.Options{DataDir: dir, Executable: executable, SkipOllama: true, Model: embedlocal.Granite30MModel})
	require.ErrorContains(t, err, "stop it so protocol")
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
