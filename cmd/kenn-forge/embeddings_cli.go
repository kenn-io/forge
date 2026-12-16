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
	"go.kenn.io/kit/embedmodel"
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
		serverFlags := 0
		for _, name := range []string{"embedding-server", "embedding-model", "embedding-dimensions"} {
			if cmd.Flags().Changed(name) {
				serverFlags++
			}
		}
		if serverFlags != 0 && serverFlags != 3 {
			return errors.New("--embedding-server, --embedding-model, and --embedding-dimensions must be set together")
		}
		var serverRecipe embedconfig.Embedder
		if serverFlags == 3 {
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
		if serverFlags == 3 {
			action := "will rebuild"
			if sameEmbeddingGeneration(cfg.Embeddings, serverRecipe) {
				action = "keeps"
			}
			if _, err := fmt.Fprintf(stderr, "Switching to %s at %s %s the semantic index.\n", model, serverURL, action); err != nil {
				return err
			}
			if !yes {
				if !isTerminal(stdin) {
					return errors.New("non-interactive setup requires --yes")
				}
				ok, err := confirmFleetSetup(stdin, stderr)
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
			cfg.Embeddings, cfg.LocalEmbeddings, cfg.SearchByMeaningOff = serverRecipe, "", false
			if err := cfg.Save(path); err != nil {
				return err
			}
			_, err = fmt.Fprintf(stdout, "Embeddings configured. If Forge runs as a service, restart it through your service manager. Otherwise run%s:\n  %s\n", commandHintShell, commandHint(cmd, []string{"kenn-forge", "daemon", "restart"}, "config"))
			return err
		}
		switching := strings.TrimSpace(cfg.Embeddings.BaseURL) != "" || cfg.LocalEmbeddings == "auto"
		recipe := cfg.Embeddings
		local := cfg.LocalEmbeddings
		rebuild := switching && !config.LocalEmbeddingCompatible(recipe)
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
			local = "builtin"
			var upgraded bool
			recipe, upgraded = config.UpgradeStockLocalEmbeddingRecipe(recipe)
			rebuild = rebuild || upgraded
		}
		confirmed := false
		confirm := func(_ context.Context, size int64) (bool, error) {
			if rebuild {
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
		endpoint, err := deps.resolve(cmd.Context(), local == "builtin", config.LocalEmbeddingModel(recipe), confirm, nil)
		if err != nil {
			return err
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
		if err := config.RecordLocalEmbeddingChoice(endpoint); err != nil {
			fmt.Fprintf(stderr, "Warning: search by meaning choice write reported an error: %v\n", err)
		}
		_, err = fmt.Fprintf(stdout, "Local embeddings configured. If Forge runs as a service, restart it through your service manager. Otherwise run%s:\n  %s\n", commandHintShell, commandHint(cmd, []string{"kenn-forge", "daemon", "restart"}, "config"))
		return err
	}}
	local.Flags().StringVar(&path, "config", config.DefaultConfigPath(), "path to config file")
	local.Flags().BoolVar(&yes, "yes", false, "accept setup and downloads")
	local.Flags().StringVar(&serverURL, "embedding-server", "", "embedding server URL")
	local.Flags().StringVar(&model, "embedding-model", "", "embedding model name")
	local.Flags().IntVar(&dimensions, "embedding-dimensions", 0, "embedding dimensions")
	root.AddCommand(local)
	return root
}

func sameEmbeddingGeneration(a, b embedconfig.Embedder) bool {
	if strings.TrimSpace(a.BaseURL) == "" {
		a = config.LocalEmbeddingRecipe(a)
	}
	ap, err := a.Parts()
	if err != nil {
		return false
	}
	bp, err := b.Parts()
	if err != nil {
		return false
	}
	ag, err := (embedmodel.Descriptor{Model: ap.Model, Roles: ap.Roles, Deployment: ap.Deployment}).Generation()
	if err != nil {
		return false
	}
	bg, err := (embedmodel.Descriptor{Model: bp.Model, Roles: bp.Roles, Deployment: bp.Deployment}).Generation()
	return err == nil && ag.Fingerprint() == bg.Fingerprint()
}
