package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

// sharedServerApp is the name a shared embedding server lists to let Forge use it.
const sharedServerApp = "kenn-forge"

func searchByMeaningOptions(selection server.SearchByMeaningSelection, deps localEmbeddingDeps, inspect func(context.Context, embedlocal.Options) (embedlocal.Status, error)) *server.SearchByMeaningOptions {
	return &server.SearchByMeaningOptions{
		Selection: selection,
		Inspect: func(ctx context.Context, skipOllama bool) (embedlocal.Status, error) {
			return inspect(ctx, embedlocal.Options{SkipOllama: skipOllama, Model: selection.Model})
		},
		Install: func(ctx context.Context, builtin bool, confirm func(context.Context, int64) (bool, error), progress func(int64, int64)) (string, error) {
			return deps.resolve(ctx, builtin, selection.Model, confirm, progress)
		},
	}
}

// openSemanticSearch opens the embedding index for the configured endpoint,
// and reports which model startup selected, even when the index fails to open.
// The caller closes the index after the indexer and every search have stopped.
func openSemanticSearch(ctx context.Context, cfg *config.Config, database *db.DB, deps localEmbeddingDeps) (*semantic.Indexer, server.SearchByMeaningSelection, error) {
	recipe := cfg.Embeddings
	selection := server.SearchByMeaningSelection{Builtin: cfg.LocalEmbeddings == "builtin", Model: config.LocalEmbeddingModel(recipe)}
	if !recipe.Enabled() {
		named, listed, err := embedlocal.ServerFor(sharedServerApp)
		if err != nil {
			return nil, selection, fmt.Errorf("read shared embedding server: %w", err)
		}
		if listed {
			recipe = embedconfig.Embedder{BaseURL: named.URL, Model: named.Model, Dims: named.Dimensions, InputTypeMode: string(embedconfig.InputTypeRetrieval)}
		} else {
			recorded, err := embedlocal.ChoiceRecorded()
			if err != nil {
				return nil, selection, fmt.Errorf("read search by meaning choice: %w", err)
			}
			if !recorded {
				return nil, selection, nil
			}
			recipe = config.DefaultLocalEmbeddingRecipe()
			selection.Builtin = true
		}
	}
	if cfg.SearchByMeaningOff {
		// A local model's files may be gone, so Turn on checks and installs it.
		selection.Selected = strings.TrimSpace(recipe.BaseURL) != ""
		return nil, selection, nil
	}
	selection.Model = config.LocalEmbeddingModel(recipe)
	selection.Selected = true
	builtin := selection.Builtin
	var resolve func(context.Context) (string, bool, error)
	if strings.TrimSpace(recipe.BaseURL) == "" {
		selection.Local = true
		recipe = config.LocalEmbeddingRecipe(recipe)
		resolve = func(ctx context.Context) (string, bool, error) {
			return deps.resolveSemantic(ctx, builtin, selection.Model)
		}
	}
	encoder, err := semantic.NewEncoder(recipe, resolve)
	if err != nil {
		return nil, selection, err
	}
	indexer, err := semantic.Open(ctx, filepath.Join(cfg.DataDir, semantic.SidecarFile), encoder, database, cfg.SyncDuration())
	return indexer, selection, err
}

func (d localEmbeddingDeps) resolveSemantic(ctx context.Context, builtin bool, model string) (string, bool, error) {
	var confirm func(context.Context, int64) (bool, error)
	if model == embedlocal.Granite30MModel {
		confirm = func(context.Context, int64) (bool, error) { return true, nil }
	}
	endpoint, err := d.endpoint(ctx, embedlocal.Options{SkipOllama: builtin, Model: model})
	if errors.Is(err, embedlocal.ErrNotFound) {
		endpoint, err = d.resolve(ctx, builtin, model, confirm, nil)
	}
	if err != nil {
		return "", false, discoveryError(ctx, err)
	}
	if builtin {
		return endpoint, true, nil
	}
	local, err := d.endpoint(ctx, embedlocal.Options{SkipOllama: true, Model: model})
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	return endpoint, err == nil && endpoint == local, nil
}

// discoveryError keeps a canceled or timed-out request from reading as a
// missing model; only a discovery failure on a live request does.
func discoveryError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("local embeddings: %w: %w", semantic.ErrModelUnavailable, err)
}
