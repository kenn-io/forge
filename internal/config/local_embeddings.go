package config

import (
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

func DefaultLocalEmbeddingRecipe() embedconfig.Embedder {
	return embedconfig.Embedder{Model: embedlocal.TextModel, Dims: 768, DocumentPrefix: "search_document: ", QueryPrefix: "search_query: "}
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
