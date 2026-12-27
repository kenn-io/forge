package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonclient"
	"go.kenn.io/forge/internal/daemonruntime"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
	"go.kenn.io/kit/secretref"
)

func TestLocalEmbeddingsSetup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(t.TempDir(), "config.toml")
	installed := false
	deps := localEmbeddingDeps{endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
		assert.False(t, opts.SkipOllama)
		if !installed {
			return "", embedlocal.ErrNotFound
		}
		return "http://127.0.0.1:1234/v1", nil
	}, install: func(ctx context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
		assert.Equal(t, config.LocalEmbeddingModel(config.DefaultLocalEmbeddingRecipe()), opts.Model)
		installed = true
		if opts.Model == embedlocal.Granite30MModel {
			require.NotNil(t, opts.Confirm)
			approved, err := opts.Confirm(ctx, 100)
			require.NoError(t, err)
			assert.True(t, approved)
		}
		return embedlocal.Installation{}, nil
	}}
	var stdout bytes.Buffer
	cmd := newEmbeddingsCommand(strings.NewReader(""), &stdout, &bytes.Buffer{}, deps)
	cmd.SetArgs([]string{"local", "--config", path})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	if config.LocalEmbeddingModel(config.DefaultLocalEmbeddingRecipe()) == embedlocal.Granite30MModel {
		assert.True(t, installed)
	}
	assert.Contains(t, stdout.String(), "when it starts")
	cfg, err := config.Load(path)
	require.NoError(t, err)
	recorded, err := embedlocal.ChoiceRecorded()
	require.NoError(t, err)
	assert.True(t, recorded)
	assert.Equal(t, "auto", cfg.LocalEmbeddings)
	assert.Equal(t, config.DefaultLocalEmbeddingRecipe(), cfg.Embeddings)
	t.Run("Ollama", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		path := filepath.Join(t.TempDir(), "config.toml")
		deps := localEmbeddingDeps{endpoint: func(context.Context, embedlocal.Options) (string, error) {
			return "http://127.0.0.1:11434/v1", nil
		}, install: fakeLocalEmbeddingInstall}
		cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, deps)
		cmd.SetArgs([]string{"local", "--config", path})
		require.NoError(t, cmd.ExecuteContext(t.Context()))
		recorded, err := embedlocal.ChoiceRecorded()
		require.NoError(t, err)
		assert.False(t, recorded)
	})
	t.Run("write failure", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		require.NoError(t, os.WriteFile(filepath.Join(home, ".kenn"), []byte("block"), 0o600))
		path := filepath.Join(t.TempDir(), "config.toml")
		deps := localEmbeddingDeps{endpoint: func(context.Context, embedlocal.Options) (string, error) { return "http://127.0.0.1:1234/v1", nil }, install: fakeLocalEmbeddingInstall}
		var stderr bytes.Buffer
		cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &stderr, deps)
		cmd.SetArgs([]string{"local", "--config", path})
		require.NoError(t, cmd.ExecuteContext(t.Context()))
		assert.Contains(t, stderr.String(), "search by meaning choice write reported an error")
	})
}

func TestLocalEmbeddingsSwitchPreservesSelectionDuringConcurrentEdit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, compatible := range []bool{true, false} {
		t.Run(strconv.FormatBool(compatible), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(t, config.EnsureDefault(path))
			initial, err := config.Load(path)
			require.NoError(t, err)
			initial.Embeddings = embedconfig.Embedder{BaseURL: "http://127.0.0.1:1234/v1", Model: " nomic-embed-text:latest ", Dims: 512, RequestDimensions: true, FingerprintSalt: "  ", DocumentPrefix: "custom: "}
			if !compatible {
				initial.Embeddings.Model = "other"
			}
			require.NoError(t, initial.Save(path))
			deps := localEmbeddingDeps{endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
				assert.True(t, opts.SkipOllama)
				current, err := config.Load(path)
				require.NoError(t, err)
				current.Port = 9999
				if compatible {
					current.Embeddings.Model = "other"
				} else {
					current.Embeddings.Model = "nomic-embed-text"
				}
				require.NoError(t, current.Save(path))
				return "http://127.0.0.1:1235/v1", nil
			}, install: fakeLocalEmbeddingInstall}
			var output bytes.Buffer
			cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &output, deps)
			cmd.SetArgs([]string{"local", "--config", path})
			require.NoError(t, cmd.ExecuteContext(t.Context()))
			cfg, err := config.Load(path)
			require.NoError(t, err)
			assert.Equal(t, 9999, cfg.Port)
			assert.Equal(t, "builtin", cfg.LocalEmbeddings)
			assert.Empty(t, cfg.Embeddings.BaseURL)
			if compatible {
				assert.Contains(t, output.String(), "keeps the semantic index")
				expected := initial.Embeddings
				expected.BaseURL = ""
				assert.Equal(t, expected, cfg.Embeddings)
			} else {
				assert.Equal(t, config.DefaultLocalEmbeddingRecipe(), cfg.Embeddings)
			}
		})
	}
}

func TestLocalEmbeddingsSwitchFromNamedGraniteServer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, config.EnsureDefault(path))
	cfg, err := config.Load(path)
	require.NoError(t, err)
	cfg.Embeddings = config.ServerEmbeddingRecipe("http://127.0.0.1:4600/v1", embedlocal.Granite30MModel, 384)
	require.NoError(t, cfg.Save(path))
	deps := localEmbeddingDeps{
		endpoint: func(context.Context, embedlocal.Options) (string, error) { return "http://127.0.0.1:1234/v1", nil },
		install:  fakeLocalEmbeddingInstall,
	}
	var output bytes.Buffer
	cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &output, deps)
	cmd.SetArgs([]string{"local", "--config", path})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	cfg, err = config.Load(path)
	require.NoError(t, err)
	assert.Empty(t, cfg.Embeddings.InputTypeMode)
	assert.Contains(t, output.String(), "will rebuild the semantic index")
	assert.NotContains(t, output.String(), "keeps the semantic index")
}

func TestLocalEmbeddingsDownloadFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "[embeddings]\nbase_url = \"http://127.0.0.1:1234/v1\"\nmodel = \"other\"\ndims = 768\n"
	require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
	var output bytes.Buffer
	deps := localEmbeddingDeps{endpoint: func(context.Context, embedlocal.Options) (string, error) { return "", embedlocal.ErrNotFound }, install: func(ctx context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
		_, err := opts.Confirm(ctx, 12_345_000)
		if err != nil {
			return embedlocal.Installation{}, err
		}
		return embedlocal.Installation{}, errors.New("download failed")
	}}
	cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &output, deps)
	cmd.SetArgs([]string{"local", "--config", path})
	err := cmd.ExecuteContext(t.Context())
	require.ErrorContains(t, err, "download failed")
	assert.Contains(t, output.String(), "12 MB")
	saved, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, original, string(saved))
}

func TestLocalEmbeddingsRerun(t *testing.T) {
	for _, mode := range []string{"auto", "builtin"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			path := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(t, config.EnsureDefault(path))
			cfg, err := config.Load(path)
			require.NoError(t, err)
			cfg.LocalEmbeddings = mode
			cfg.Embeddings = embedconfig.Embedder{Model: "nomic-embed-text", Dims: 768, DocumentPrefix: "custom: "}
			cfg.SearchByMeaningOff = true
			require.NoError(t, cfg.Save(path))
			deps := localEmbeddingDeps{endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
				assert.True(t, opts.SkipOllama)
				return "http://127.0.0.1:1234/v1", nil
			}, install: fakeLocalEmbeddingInstall}
			var output bytes.Buffer
			cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &output, deps)
			args := []string{"local", "--config", path}
			cmd.SetArgs(args)
			require.NoError(t, cmd.ExecuteContext(t.Context()))
			cfg, err = config.Load(path)
			require.NoError(t, err)
			if mode == "builtin" {
				recorded, err := embedlocal.ChoiceRecorded()
				require.NoError(t, err)
				assert.True(t, recorded)
			}
			assert.False(t, cfg.SearchByMeaningOff)
			assert.Equal(t, "builtin", cfg.LocalEmbeddings)
			assert.Equal(t, "custom: ", cfg.Embeddings.DocumentPrefix)
			if mode == "auto" {
				assert.NotContains(t, output.String(), "keeps the semantic index")
			}
		})
	}
}

func TestLocalEmbeddingsCachedResolution(t *testing.T) {
	for _, tc := range []struct {
		name, model string
	}{
		{"default model", ""},
		{"Granite", embedlocal.Granite30MModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			installed := false
			deps := localEmbeddingDeps{
				endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
					assert.True(t, opts.SkipOllama)
					assert.Equal(t, tc.model, opts.Model)
					calls++
					if !installed {
						return "", embedlocal.ErrNotFound
					}
					assert.True(t, installed)
					assert.Equal(t, "/cache", opts.DataDir)
					assert.Equal(t, "/cache/kennembed", opts.Executable)
					return "http://127.0.0.1:1234/v1", nil
				},
				install: func(_ context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
					assert.Equal(t, tc.model, opts.Model)
					installed = true
					return embedlocal.Installation{DataDir: "/cache", Executable: "/cache/kennembed"}, nil
				},
			}
			endpoint, err := deps.resolve(t.Context(), true, tc.model, nil, nil)
			require.NoError(t, err)
			assert.Equal(t, "http://127.0.0.1:1234/v1", endpoint)
			if tc.model == "" {
				assert.Equal(t, 2, calls)
			} else {
				assert.Equal(t, 1, calls)
			}
		})
	}
}

func TestLocalEmbeddingsInstallNamedModelWithRunningServer(t *testing.T) {
	installs := 0
	deps := localEmbeddingDeps{
		endpoint: func(context.Context, embedlocal.Options) (string, error) {
			return "http://127.0.0.1:1234/v1", nil
		},
		install: func(_ context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
			assert.Equal(t, embedlocal.Granite30MModel, opts.Model)
			installs++
			return embedlocal.Installation{}, nil
		},
	}
	endpoint, err := deps.resolve(t.Context(), true, embedlocal.Granite30MModel, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "http://127.0.0.1:1234/v1", endpoint)
	assert.Equal(t, 1, installs)
}

func TestLocalEmbeddingsReuseRunningGranite(t *testing.T) {
	installs := 0
	deps := localEmbeddingDeps{
		endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
			assert.Equal(t, embedlocal.Granite30MModel, opts.Model)
			assert.True(t, opts.SkipOllama)
			return "http://127.0.0.1:1234/v1", nil
		},
		install: func(context.Context, embedlocal.InstallOptions) (embedlocal.Installation, error) {
			installs++
			return embedlocal.Installation{}, nil
		},
	}
	for range 3 {
		endpoint, builtin, err := deps.resolveSemantic(t.Context(), true, embedlocal.Granite30MModel)
		require.NoError(t, err)
		assert.Equal(t, "http://127.0.0.1:1234/v1", endpoint)
		assert.True(t, builtin)
	}
	assert.Zero(t, installs)
}

func TestLocalEmbeddingsSwitchFromSharedServer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	require.NoError(t, embedlocal.RecordServer(t.Context(), embedlocal.Server{URL: "http://127.0.0.1:4600/v1", Model: "nomic-embed-text", Dimensions: 768, Apps: []string{"kenn-forge"}}))
	path := filepath.Join(t.TempDir(), "config.toml")
	deps := localEmbeddingDeps{endpoint: func(context.Context, embedlocal.Options) (string, error) { return "http://127.0.0.1:1234/v1", nil }, install: fakeLocalEmbeddingInstall}
	var output bytes.Buffer
	cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &output, deps)
	cmd.SetArgs([]string{"local", "--config", path})
	err := cmd.ExecuteContext(t.Context())
	assert.Contains(t, output.String(), "will rebuild the semantic index")
	require.NoError(t, err)
	cfg, err := config.Load(path)
	require.NoError(t, err)
	assert.Equal(t, "builtin", cfg.LocalEmbeddings)
	assert.Equal(t, config.DefaultLocalEmbeddingRecipe(), cfg.Embeddings)
}

func fakeLocalEmbeddingInstall(context.Context, embedlocal.InstallOptions) (embedlocal.Installation, error) {
	return embedlocal.Installation{}, nil
}

func TestLocalEmbeddingsSwitchFromNomicEndpoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, tc := range []struct {
		name, prefix string
		stock        bool
	}{
		{"stock", "search_document: ", true},
		{"custom", "custom: ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			initial := embedconfig.Embedder{BaseURL: "http://127.0.0.1:1234/v1", Model: embedlocal.TextModel, Dims: 768, DocumentPrefix: tc.prefix, QueryPrefix: "search_query: "}
			require.NoError(t, config.EnsureDefault(path))
			cfg, err := config.Load(path)
			require.NoError(t, err)
			cfg.Embeddings = initial
			require.NoError(t, cfg.Save(path))
			upgrades := tc.stock && config.DefaultLocalEmbeddingRecipe().Model == embedlocal.Granite30MModel
			expected := initial
			expected.BaseURL = ""
			if upgrades {
				expected = config.DefaultLocalEmbeddingRecipe()
			}
			installed := false
			deps := localEmbeddingDeps{
				endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
					assert.True(t, opts.SkipOllama)
					assert.Equal(t, config.LocalEmbeddingModel(expected), opts.Model)
					if !installed {
						return "", embedlocal.ErrNotFound
					}
					return "http://127.0.0.1:1235/v1", nil
				},
				install: func(ctx context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
					assert.Equal(t, config.LocalEmbeddingModel(expected), opts.Model)
					approved, err := opts.Confirm(ctx, 100)
					require.NoError(t, err)
					assert.True(t, approved)
					installed = true
					return embedlocal.Installation{}, nil
				},
			}
			var output bytes.Buffer
			cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &output, deps)
			cmd.SetArgs([]string{"local", "--config", path})
			require.NoError(t, cmd.ExecuteContext(t.Context()))
			assert.True(t, installed)
			if upgrades {
				assert.Contains(t, output.String(), "will rebuild the semantic index")
			} else {
				assert.Contains(t, output.String(), "keeps the semantic index")
			}
			saved, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Contains(t, string(saved), "model = '"+expected.Model+"'")
			cfg, err = config.Load(path)
			require.NoError(t, err)
			assert.Equal(t, "builtin", cfg.LocalEmbeddings)
			assert.Equal(t, expected, cfg.Embeddings)
		})
	}
}

func TestLocalEmbeddingsMigratesStockNomic(t *testing.T) {
	if config.DefaultLocalEmbeddingRecipe().Model != embedlocal.Granite30MModel {
		t.Skip("Granite is unavailable on Intel Macs")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("local_embeddings = \"auto\"\n[embeddings]\nmodel = \"nomic-embed-text\"\ndims = 768\ndocument_prefix = \"search_document: \"\nquery_prefix = \"search_query: \"\n"), 0o600))
	installed := false
	deps := localEmbeddingDeps{
		endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
			assert.Equal(t, embedlocal.Granite30MModel, opts.Model)
			if !installed {
				return "", embedlocal.ErrNotFound
			}
			return "http://127.0.0.1:1234/v1", nil
		},
		install: func(ctx context.Context, opts embedlocal.InstallOptions) (embedlocal.Installation, error) {
			assert.Equal(t, embedlocal.Granite30MModel, opts.Model)
			require.NotNil(t, opts.Confirm)
			approved, err := opts.Confirm(ctx, 100)
			require.NoError(t, err)
			assert.True(t, approved)
			installed = true
			return embedlocal.Installation{}, nil
		},
	}
	var output bytes.Buffer
	cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &output, deps)
	cmd.SetArgs([]string{"local", "--config", path})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	assert.True(t, installed)
	assert.NotContains(t, output.String(), "semantic index")
	cfg, err := config.Load(path)
	require.NoError(t, err)
	assert.Equal(t, config.DefaultLocalEmbeddingRecipe(), cfg.Embeddings)
}

func TestLocalEmbeddingsNamedServer(t *testing.T) {
	for _, tt := range []struct {
		name    string
		args    []string
		initial embedconfig.Embedder
		local   string
		wantErr string
		message string
	}{
		{name: "switch", args: []string{"--embedding-server", "http://127.0.0.1:4600/v1", "--embedding-model", "new-model", "--embedding-dimensions", "384", "--yes"}, initial: embedconfig.Embedder{BaseURL: "http://127.0.0.1:1234/v1", Model: "old-model", Dims: 768, APIKey: secretref.Ref{Value: "old-secret"}}, message: "Switching to new-model at http://127.0.0.1:4600/v1 may rebuild the semantic index."},
		{name: "switch from builtin", args: []string{"--embedding-server", "http://127.0.0.1:4600/v1", "--embedding-model", "new-model", "--embedding-dimensions", "384", "--yes"}, initial: config.DefaultLocalEmbeddingRecipe(), local: "builtin", message: "Switching to new-model at http://127.0.0.1:4600/v1 may rebuild the semantic index."},
		{name: "partial", args: []string{"--embedding-server", "http://127.0.0.1:4600/v1", "--yes"}, wantErr: "must all be set"},
		{name: "zero dimensions", args: []string{"--embedding-server", "http://127.0.0.1:4600/v1", "--embedding-model", "new-model", "--embedding-dimensions", "0", "--yes"}, wantErr: "positive dims"},
		{name: "invalid URL", args: []string{"--embedding-server", "bad", "--embedding-model", "new-model", "--embedding-dimensions", "384", "--yes"}, wantErr: "invalid embedding server"},
		{name: "no confirmation", args: []string{"--embedding-server", "http://127.0.0.1:4600/v1", "--embedding-model", "new-model", "--embedding-dimensions", "384"}, wantErr: "non-interactive setup requires --yes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(t, config.EnsureDefault(path))
			cfg, err := config.Load(path)
			require.NoError(t, err)
			cfg.Embeddings, cfg.LocalEmbeddings, cfg.SearchByMeaningOff = tt.initial, tt.local, true
			require.NoError(t, cfg.Save(path))
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			var stdout, stderr bytes.Buffer
			cmd := newEmbeddingsCommand(strings.NewReader(""), &stdout, &stderr, localEmbeddingDeps{})
			cmd.SetArgs(append([]string{"local", "--config", path}, tt.args...))
			err = cmd.ExecuteContext(t.Context())
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stderr.String(), tt.message)
			cfg, err = config.Load(path)
			require.NoError(t, err)
			assert.Equal(t, config.ServerEmbeddingRecipe("http://127.0.0.1:4600/v1", "new-model", 384), cfg.Embeddings)
			assert.Empty(t, cfg.LocalEmbeddings)
			assert.False(t, cfg.SearchByMeaningOff)
		})
	}
}

func TestLocalEmbeddingsAfterDataDirChange(t *testing.T) {
	fixture := newDaemonLifecycleFixture(t, forgeProgram(t, programSettings{}))
	t.Setenv("KENN_FORGE_HOME", fixture.store.Dir)
	first := fixture.dataDir("first")
	fixture.writeConfig(first)
	_, stderr, err := fixture.run("start")
	require.NoError(t, err, stderr)
	running := fixture.verifiedRuntime(first)
	fixture.writeConfig(fixture.dataDir("second"))

	cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, localEmbeddingDeps{})
	cmd.SetArgs([]string{"local", "--config", fixture.configPath, "--embedding-server", "http://127.0.0.1:4600/v1", "--embedding-model", "new-model", "--embedding-dimensions", "384", "--yes"})
	err = cmd.ExecuteContext(t.Context())
	require.ErrorContains(t, err, "settings saved")
	require.ErrorContains(t, err, "data_dir")
	assert.Equal(t, running.PID, fixture.verifiedRuntime(first).PID)
	cfg, err := config.Load(fixture.configPath)
	require.NoError(t, err)
	assert.Equal(t, "new-model", cfg.Embeddings.Model)
}

func TestLocalEmbeddingsAppliesToRunningForge(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	path := filepath.Join(root, "config.toml")
	require.NoError(t, config.EnsureDefault(path))
	cfg, err := config.Load(path)
	require.NoError(t, err)
	cfg.DataDir = root
	require.NoError(t, cfg.Save(path))
	token, err := runtimelock.EnsureAuthToken(root)
	require.NoError(t, err)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/forge/api/v1/settings/search-by-meaning", r.URL.Path)
		assert.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
		saved, err := config.Load(path)
		if assert.NoError(t, err) {
			assert.True(t, saved.Embeddings.Enabled())
		}
		_, _ = w.Write([]byte(`{"state":"on"}`))
	}))
	t.Cleanup(srv.Close)
	lock, err := runtimelock.Acquire(t.Context(), root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, lock.Release()) })
	canonical, err := daemonruntime.CanonicalConfigPath(path)
	require.NoError(t, err)
	require.NoError(t, lock.WriteMetadata(runtimelock.Metadata{PID: os.Getpid(), ConfigPath: canonical, ListenAddr: strings.TrimPrefix(srv.URL, "http://"), BasePath: "/forge", TokenPath: runtimelock.AuthTokenPath(root)}))
	deps := localEmbeddingDeps{endpoint: func(context.Context, embedlocal.Options) (string, error) { return "http://127.0.0.1:1234/v1", nil }, install: fakeLocalEmbeddingInstall}
	cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, deps)
	cmd.SetArgs([]string{"local", "--config", path})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	assert.Equal(t, int32(1), calls.Load())

	alternate := filepath.Join(root, "alternate.toml")
	require.NoError(t, cfg.Save(alternate))
	var stdout bytes.Buffer
	cmd = newEmbeddingsCommand(strings.NewReader(""), &stdout, &bytes.Buffer{}, deps)
	cmd.SetArgs([]string{"local", "--config", alternate})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	assert.Equal(t, int32(1), calls.Load())
	assert.Contains(t, stdout.String(), "Forge will use them when it starts")
}

func TestLocalEmbeddingsIntelMacRerun(t *testing.T) {
	for _, addr := range []string{"", "http://localhost:11434/v1"} {
		path := filepath.Join(t.TempDir(), "config.toml")
		require.NoError(t, config.EnsureDefault(path))
		cfg, err := config.Load(path)
		require.NoError(t, err)
		cfg.LocalEmbeddings = "auto"
		cfg.Embeddings = embedconfig.Embedder{BaseURL: addr, Model: embedlocal.TextModel, Dims: 768}
		require.NoError(t, cfg.Save(path))
		deps := localEmbeddingDeps{intelMac: true, endpoint: func(_ context.Context, opts embedlocal.Options) (string, error) {
			assert.False(t, opts.SkipOllama)
			return "http://127.0.0.1:11434/v1", nil
		}}
		cmd := newEmbeddingsCommand(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, deps)
		cmd.SetArgs([]string{"local", "--config", path})
		require.NoError(t, cmd.ExecuteContext(t.Context()))
		saved, err := config.Load(path)
		require.NoError(t, err)
		assert.Equal(t, "auto", saved.LocalEmbeddings)
		assert.Equal(t, cfg.Embeddings, saved.Embeddings)
	}
}

func TestTurnOnEmbeddings(t *testing.T) {
	for _, tt := range []struct {
		name          string
		code          int
		body          string
		want, failure string
	}{
		{name: "accepted", code: 200, body: `{"state":"downloading"}`, want: "Forge is applying them. If setup fails, choose Try again in Settings."},
		{name: "failed", code: 200, body: `{"state":"failed","error":"download failed"}`, failure: "download failed"},
		{name: "unavailable", code: 200, body: `{"state":"unavailable"}`, failure: "check Forge's log"},
		{name: "older Forge", code: 200, body: `{"state":"restart"}`, want: "Forge is applying them. If setup fails, choose Try again in Settings."},
		{name: "already on", code: 200, body: `{"state":"on"}`, want: "configured"},
		{name: "older conflict", code: 409, failure: "Restart Forge to apply the settings"},
		{name: "shutting down", code: 503, failure: "cannot turn on"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/api/v1/settings/search-by-meaning", r.URL.Path)
				w.WriteHeader(tt.code)
				if tt.code != 200 {
					_, _ = io.WriteString(w, `{"detail":"cannot turn on"}`)
					return
				}
				_, _ = io.WriteString(w, tt.body)
			}))
			t.Cleanup(srv.Close)
			var stdout bytes.Buffer
			err := turnOnEmbeddings(t.Context(), daemonclient.Client{BaseURL: srv.URL, Client: srv.Client()}, &stdout)
			if tt.failure != "" {
				require.ErrorContains(t, err, "embedding settings saved")
				require.ErrorContains(t, err, tt.failure)
			} else {
				require.NoError(t, err)
				assert.Contains(t, stdout.String(), tt.want)
			}
		})
	}
}
