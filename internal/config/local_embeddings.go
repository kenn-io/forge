package config

import (
	"runtime"
	"strings"

	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

func DefaultLocalEmbeddingRecipe() embedconfig.Embedder {
	if !GraniteServed() {
		return stockNomicRecipe
	}
	info, _ := embedlocal.TextInfoFor(embedlocal.Granite30MModel)
	return embedconfig.Embedder{Model: info.Name, Dims: info.Dimensions}
}

func ServerEmbeddingRecipe(url, model string, dims int) embedconfig.Embedder {
	e := embedconfig.Embedder{BaseURL: url, Model: model, Dims: dims, InputTypeMode: string(embedconfig.InputTypeRetrieval)}
	if info, ok := embedlocal.TextInfoFor(model); ok {
		e.QueryPrefix, e.DocumentPrefix = info.QueryPrefix, info.DocumentPrefix
	}
	return e
}

var stockNomicRecipe = embedconfig.Embedder{Model: embedlocal.TextModel, Dims: 768, DocumentPrefix: "search_document: ", QueryPrefix: "search_query: "}

func GraniteServed() bool { return runtime.GOOS != "darwin" || runtime.GOARCH != "amd64" }

func DefaultOllamaURL(raw string) bool {
	url, err := embedconfig.CanonicalEndpoint(raw, false)
	if err != nil {
		return false
	}
	return url == "http://127.0.0.1:11434/v1" || url == "http://localhost:11434/v1"
}

func upgradeStockNomic(c *Config) {
	original := c.Embeddings
	recipe := original
	ollama := DefaultOllamaURL(recipe.BaseURL)
	if ollama {
		recipe.BaseURL = ""
	} else if c.LocalEmbeddings != "builtin" && c.LocalEmbeddings != "auto" {
		return
	}
	if upgraded, ok := UpgradeStockLocalEmbeddingRecipe(recipe); ok {
		c.originalEmbeddings, c.originalLocalEmbeddings = &original, c.LocalEmbeddings
		c.Embeddings = upgraded
		if ollama {
			c.LocalEmbeddings = "builtin"
		}
	}
}

// UpgradeStockLocalEmbeddingRecipe upgrades an unchanged local Nomic recipe.
func UpgradeStockLocalEmbeddingRecipe(e embedconfig.Embedder) (embedconfig.Embedder, bool) {
	if GraniteServed() && e == stockNomicRecipe {
		return DefaultLocalEmbeddingRecipe(), true
	}
	return e, false
}

// LocalEmbeddingModel selects the model for local discovery and installation.
func LocalEmbeddingModel(e embedconfig.Embedder) string {
	if !e.Enabled() {
		e = DefaultLocalEmbeddingRecipe()
	}
	if strings.TrimSpace(e.Model) == embedlocal.Granite30MModel {
		return embedlocal.Granite30MModel
	}
	return ""
}

// LocalEmbeddingRecipe supplies a temporary URL for an endpointless recipe.
func LocalEmbeddingRecipe(e embedconfig.Embedder) embedconfig.Embedder {
	e.BaseURL = "http://127.0.0.1:1/v1"
	return e
}

// LocalEmbeddingCompatible reports whether the built-in server can serve the recipe.
func LocalEmbeddingCompatible(e embedconfig.Embedder) bool {
	parts, err := LocalEmbeddingRecipe(e).Parts()
	if err != nil {
		return false
	}
	m := parts.Model
	if m.Name == embedlocal.Granite30MModel {
		return m.Revision == "" && m.Dimensions == 384
	}
	return (m.Name == embedlocal.TextModel || m.Name == "nomic-embed-text:latest" || m.Name == "nomic-embed-text:v1.5") && m.Revision == "" && m.Dimensions <= 768 && (m.Dimensions == 768 || m.RequestDimensions)
}

// RecordLocalEmbeddingChoice records, for other apps that share the built-in
// model, that search by meaning is on, unless endpoint is Ollama. Kit discovers Ollama at a fixed
// URL; its built-in server uses a dynamic port.
func RecordLocalEmbeddingChoice(endpoint string) error {
	if endpoint == "http://127.0.0.1:11434/v1" {
		return nil
	}
	return embedlocal.RecordChoice()
}
