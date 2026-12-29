package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonclient"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

type localEmbeddingDeps struct {
	intelMac bool
	endpoint func(context.Context, embedlocal.Options) (string, error)
	install  func(context.Context, embedlocal.InstallOptions) (embedlocal.Installation, error)
}

func (d localEmbeddingDeps) useOllama(recipe embedconfig.Embedder) bool {
	return d.intelMac && recipe.Model == embedlocal.TextModel && (recipe.BaseURL == "" || config.DefaultOllamaURL(recipe.BaseURL))
}

func defaultLocalEmbeddingDeps() localEmbeddingDeps {
	return localEmbeddingDeps{intelMac: !config.GraniteServed(), endpoint: embedlocal.Endpoint, install: embedlocal.Install}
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
		} else if deps.useOllama(recipe) {
			local, switching = "auto", false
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
				if deps.intelMac {
					local = "auto"
				} else {
					local = "builtin"
				}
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
			if !namedServer || yes {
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
		// Report a switch even when the model is already installed.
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
		return applyEmbeddings(cmd.Context(), path, stdout)
	}}
	local.Flags().StringVar(&path, "config", config.DefaultConfigPath(), "path to config file")
	local.Flags().BoolVar(&yes, "yes", false, "accept the selected embedding server")
	local.Flags().StringVar(&serverURL, "embedding-server", "", "embedding server URL")
	local.Flags().StringVar(&model, "embedding-model", "", "embedding model name")
	local.Flags().IntVar(&dimensions, "embedding-dimensions", 0, "embedding dimensions")
	local.MarkFlagsRequiredTogether("embedding-server", "embedding-model", "embedding-dimensions")
	root.AddCommand(local)
	return root
}

func applyEmbeddings(ctx context.Context, path string, stdout io.Writer) error {
	daemon, err := daemonclient.Discover(path, 10*time.Second)
	if errors.Is(err, daemonclient.ErrNotRunning) || (err == nil && !daemon.MatchesConfig(path)) {
		return reportPendingEmbeddings(ctx, path, stdout)
	}
	if err != nil {
		return err
	}
	return turnOnEmbeddings(ctx, daemon, stdout)
}

func turnOnEmbeddings(ctx context.Context, daemon daemonclient.Client, stdout io.Writer) error {
	client, err := apiclient.NewWithHTTPClient(daemon.BaseURL, daemon.Client)
	if err != nil {
		return err
	}
	result, err := client.HTTP.TurnOnSearchByMeaningWithResponse(ctx, &generated.TurnOnSearchByMeaningRequestOptions{Body: &generated.TurnOnSearchByMeaningBody{}})
	const failure = "embedding settings saved, but search by meaning didn't turn on: %s"
	if err != nil {
		detail := err.Error()
		if result != nil {
			if result.Error != nil && result.Error.Detail != nil && *result.Error.Detail != "" {
				detail = *result.Error.Detail
			}
			if result.StatusCode == http.StatusConflict {
				detail += " Restart Forge to apply the settings."
			}
		}
		return fmt.Errorf(failure, detail)
	}
	status := result.JSON200
	switch status.State {
	case "on":
		_, err = fmt.Fprintln(stdout, "Local embeddings configured.")
	case "downloading", "restart":
		_, err = fmt.Fprintln(stdout, "Embedding settings saved. Forge is applying them. If setup fails, choose Try again in Settings.")
	default:
		detail := "check Forge's log"
		if status.ErrorData != nil && *status.ErrorData != "" {
			detail = *status.ErrorData
		}
		return fmt.Errorf(failure, detail)
	}
	return err
}

func reportPendingEmbeddings(ctx context.Context, path string, stdout io.Writer) error {
	lifecycle := daemonLifecycle{deps: defaultDaemonLifecycleDeps()}
	store, err := lifecycle.deps.store()
	if err != nil {
		return fmt.Errorf("embedding settings saved, but couldn't locate Forge: %w", err)
	}
	running, err := lifecycle.identifiedRuntimeForConfig(ctx, "embeddings local", store, path)
	if err != nil {
		return fmt.Errorf("embedding settings saved, but couldn't locate Forge: %w", err)
	}
	if running != nil {
		return fmt.Errorf("embedding settings saved, but data_dir changed. Forge is still using %q. Restart Forge to apply the changes", running.DataDir)
	}
	_, err = fmt.Fprintln(stdout, "Local embeddings configured. Forge will use them when it starts.")
	return err
}
