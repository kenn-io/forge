package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

type localEmbeddingDeps struct {
	endpoint func(context.Context, embedlocal.Options) (string, error)
	install  func(context.Context, embedlocal.InstallOptions) (embedlocal.Installation, error)
}

func defaultLocalEmbeddingDeps() localEmbeddingDeps {
	return localEmbeddingDeps{embedlocal.Endpoint, embedlocal.Install}
}

func (d localEmbeddingDeps) resolve(ctx context.Context, builtin bool, model string, confirm func(context.Context, int64) (bool, error), progress func(downloaded, total int64)) (string, error) {
	opts := embedlocal.Options{SkipOllama: builtin, Model: model}
	if model == "" {
		endpoint, err := d.endpoint(ctx, opts)
		if !errors.Is(err, embedlocal.ErrNotFound) {
			return endpoint, err
		}
	}
	dir, err := embedlocal.DefaultDir()
	if err != nil {
		return "", err
	}
	installation, err := d.install(ctx, embedlocal.InstallOptions{DataDir: dir, Model: model, Confirm: confirm, Progress: progress})
	if err != nil {
		return "", err
	}
	opts.DataDir, opts.Executable = installation.DataDir, installation.Executable
	return d.endpoint(ctx, opts)
}

func newEmbeddingsCommand(stdin io.Reader, stdout, stderr io.Writer, deps localEmbeddingDeps) *cobra.Command {
	root := &cobra.Command{Use: "embeddings", Short: "Configure semantic search"}
	var path string
	var yes bool
	var serverURL, model string
	var dimensions int
	local := &cobra.Command{Use: "local", Short: "Set up local embeddings", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		namedServer := cmd.Flags().Changed("embedding-server")
		var serverRecipe embedconfig.Embedder
		if namedServer {
			serverRecipe = config.ServerEmbeddingRecipe(serverURL, model, dimensions)
			if err := serverRecipe.Validate(); err != nil {
				return fmt.Errorf("invalid embedding server: %w", err)
			}
		}
		// Create a fresh config only after setup succeeds.
		cfg, err := config.Load(path)
		fresh := errors.Is(err, os.ErrNotExist)
		if err != nil && !fresh {
			return err
		}
		if fresh {
			cfg = &config.Config{}
		}
		switching := strings.TrimSpace(cfg.Embeddings.BaseURL) != "" || cfg.LocalEmbeddings == "auto"
		recipe := cfg.Embeddings
		local := cfg.LocalEmbeddings
		rebuild := switching && !config.LocalEmbeddingCompatible(recipe)
		if namedServer {
			recipe, local, switching = serverRecipe, "", true
		} else {
			if !recipe.Enabled() {
				if _, listed, _ := embedlocal.ServerFor(sharedServerApp); listed {
					switching, rebuild = true, true
				}
			}
			if rebuild || !cfg.Embeddings.Enabled() {
				recipe = config.DefaultLocalEmbeddingRecipe()
			}
			if local == "" {
				local = "auto"
			}
			if switching {
				recipe.BaseURL = ""
				recipe.APIKey = embedconfig.Embedder{}.APIKey
				rebuild = rebuild || recipe.InputTypeMode != ""
				recipe.InputTypeMode = ""
				local = "builtin"
				var upgraded bool
				recipe, upgraded = config.UpgradeStockLocalEmbeddingRecipe(recipe)
				rebuild = rebuild || upgraded
			}
		}
		confirmed := false
		confirm := func(_ context.Context, size int64) (bool, error) {
			if namedServer {
				if _, err := fmt.Fprintf(stderr, "Switching to %s at %s may rebuild the semantic index.\n", serverRecipe.Model, serverRecipe.BaseURL); err != nil {
					return false, err
				}
			} else if rebuild {
				if _, err := fmt.Fprintln(stderr, "Switching to the built-in server will rebuild the semantic index."); err != nil {
					return false, err
				}
			} else if strings.TrimSpace(cfg.Embeddings.BaseURL) != "" {
				if _, err := fmt.Fprintln(stderr, "Switching to the built-in server keeps the semantic index."); err != nil {
					return false, err
				}
			}
			if size > 0 {
				if _, err := fmt.Fprintf(stderr, "Download approximately %d MB.\n", size/1_000_000); err != nil {
					return false, err
				}
			}
			if yes {
				confirmed = true
				return true, nil
			}
			if !isTerminal(stdin) {
				return false, errors.New("non-interactive setup requires --yes")
			}
			ok, err := confirmFleetSetup(stdin, stderr)
			confirmed = ok
			return ok, err
		}
		// A switch and any download share one confirmation.
		var endpoint string
		if !namedServer {
			endpoint, err = deps.resolve(cmd.Context(), local == "builtin", config.LocalEmbeddingModel(recipe), confirm, nil)
			if err != nil {
				return err
			}
		}
		if switching && !confirmed {
			ok, err := confirm(cmd.Context(), 0)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("setup canceled")
			}
		}
		if fresh {
			if err := config.EnsureDefault(path); err != nil {
				return err
			}
		}
		cfg, err = config.Load(path)
		if err != nil {
			return err
		}
		cfg.Embeddings, cfg.LocalEmbeddings = recipe, local
		cfg.SearchByMeaningOff = false
		if err := cfg.Save(path); err != nil {
			return err
		}
		if !namedServer {
			if err := config.RecordLocalEmbeddingChoice(endpoint); err != nil {
				fmt.Fprintf(stderr, "Warning: search by meaning choice write reported an error: %v\n", err)
			}
		}
		_, err = fmt.Fprintf(stdout, "Local embeddings configured. If Forge runs as a service, restart it through your service manager. Otherwise run%s:\n  %s\n", commandHintShell, commandHint(cmd, []string{"kenn-forge", "daemon", "restart"}, "config"))
		return err
	}}
	local.Flags().StringVar(&path, "config", config.DefaultConfigPath(), "path to config file")
	local.Flags().BoolVar(&yes, "yes", false, "accept setup and downloads")
	local.Flags().StringVar(&serverURL, "embedding-server", "", "embedding server URL")
	local.Flags().StringVar(&model, "embedding-model", "", "embedding model name")
	local.Flags().IntVar(&dimensions, "embedding-dimensions", 0, "embedding dimensions")
	local.MarkFlagsRequiredTogether("embedding-server", "embedding-model", "embedding-dimensions")
	root.AddCommand(local)
	return root
}
