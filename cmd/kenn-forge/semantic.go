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

func searchByMeaningOptions(database *db.DB, deps localEmbeddingDeps, inspect func(context.Context, embedlocal.Options) (embedlocal.Status, error)) *server.SearchByMeaningOptions {
	return &server.SearchByMeaningOptions{
		Select: func(cfg *config.Config) (server.SearchByMeaningSelection, error) {
			_, selection, err := selectSemanticSearch(cfg, deps)
			return selection, err
		},
		Open: func(ctx context.Context, cfg *config.Config) (*semantic.Indexer, server.SearchByMeaningSelection, error) {
			return openSemanticSearch(ctx, cfg, database, deps)
		},
		Inspect: func(ctx context.Context, selection server.SearchByMeaningSelection) (embedlocal.Status, error) {
			return inspect(ctx, embedlocal.Options{SkipOllama: selection.Builtin, Model: selection.Model})
		},
		Install: func(ctx context.Context, selection server.SearchByMeaningSelection, confirm func(context.Context, int64) (bool, error), progress func(int64, int64)) (string, error) {
			return deps.resolve(ctx, selection.Builtin, selection.Model, confirm, progress)
		},
	}
}

func selectSemanticSearch(cfg *config.Config, deps localEmbeddingDeps) (embedconfig.Embedder, server.SearchByMeaningSelection, error) {
	recipe := cfg.Embeddings
	selection := server.SearchByMeaningSelection{Builtin: cfg.LocalEmbeddings == "builtin", Model: config.LocalEmbeddingModel(recipe)}
	if !recipe.Enabled() {
		named, listed, err := embedlocal.ServerFor(sharedServerApp)
		if err != nil {
			return recipe, selection, fmt.Errorf("read shared embedding server: %w", err)
		}
		if listed {
			recipe = config.ServerEmbeddingRecipe(named.URL, named.Model, named.Dimensions)
		} else {
			recorded, err := embedlocal.ChoiceRecorded()
			if err != nil {
				return recipe, selection, fmt.Errorf("read search by meaning choice: %w", err)
			}
			if !recorded {
				return recipe, selection, nil
			}
			recipe = config.DefaultLocalEmbeddingRecipe()
			selection.Builtin = true
		}
	}
	ollama := deps.useOllama(recipe)
	if ollama {
		selection.Builtin = false
	}
	selection.Model = config.LocalEmbeddingModel(recipe)
	selection.Name = recipe.Model
	selection.Selected = true
	selection.Local = strings.TrimSpace(recipe.BaseURL) == "" || ollama
	return recipe, selection, nil
}

// openSemanticSearch opens the embedding index for the configured endpoint,
// and reports which model it selected, even when the index fails to open. With
// search by meaning off, it opens nothing and reports what Turn on would use.
func openSemanticSearch(ctx context.Context, cfg *config.Config, database *db.DB, deps localEmbeddingDeps) (*semantic.Indexer, server.SearchByMeaningSelection, error) {
	recipe, selection, err := selectSemanticSearch(cfg, deps)
	if cfg.SearchByMeaningOff {
		selection.Selected = strings.TrimSpace(recipe.BaseURL) != ""
		return nil, selection, nil
	}
	if err != nil || !selection.Selected {
		return nil, selection, err
	}
	var resolve func(context.Context) (string, bool, error)
	if selection.Local {
		recipe = config.LocalEmbeddingRecipe(recipe)
		resolve = func(ctx context.Context) (string, bool, error) {
			return deps.resolveSemantic(ctx, selection.Builtin, selection.Model)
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
	if errors.Is(err, embedlocal.ErrNotFound) && !d.intelMac {
		endpoint, err = d.resolve(ctx, builtin, model, confirm, nil)
	}
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	if err != nil {
		if d.intelMac {
			return "", false, fmt.Errorf("%w: %w", semantic.ErrOllamaModelMissing, err)
		}
		return "", false, fmt.Errorf("local embeddings: %w: %w", semantic.ErrModelUnavailable, err)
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
