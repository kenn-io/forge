package config

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

func TestUpgradeStockNomic(t *testing.T) {
	stock := "model = \"nomic-embed-text\"\ndims = 768\ndocument_prefix = \"search_document: \"\nquery_prefix = \"search_query: \"\n"
	for _, tc := range []struct {
		name, mode, recipe string
		upgrade            bool
	}{
		{"builtin", "builtin", stock, true},
		{"auto", "auto", stock, true},
		{"no local mode", "", stock, false},
		{"Ollama without local mode", "", stock + "base_url = \"http://localhost:11434/v1\"\n", true},
		{"endpoint", "auto", stock + "base_url = \"http://127.0.0.1:11434/v1\"\n", true},
		{"localhost", "auto", stock + "base_url = \"http://localhost:11434/v1\"\n", true},
		{"canonical localhost", "auto", stock + "base_url = \"http://LOCALHOST:11434/v1/\"\n", true},
		{"custom port", "auto", stock + "base_url = \"http://localhost:11435/v1\"\n", false},
		{"custom prefix", "auto", strings.Replace(stock, "search_query", "custom", 1) + "base_url = \"http://localhost:11434/v1\"\n", false},
		{"prefix", "builtin", "model = \"nomic-embed-text\"\ndims = 768\ndocument_prefix = \"custom\"\nquery_prefix = \"search_query: \"\n", false},
		{"width", "builtin", "model = \"nomic-embed-text\"\ndims = 512\nrequest_dimensions = true\n", false},
		{"alias", "builtin", "model = \"nomic-embed-text:latest\"\ndims = 768\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := fmt.Sprintf("local_embeddings = %q\n[embeddings]\n%s", tc.mode, tc.recipe)
			if tc.mode == "" && !tc.upgrade {
				cfg, err := decodeConfig("", []byte("[embeddings]\n"+tc.recipe), Overrides{})
				require.NoError(t, err)
				assert.Equal(t, stockNomicRecipe, cfg.Embeddings)
				return
			}
			if tc.mode == "" {
				content = "# keep\n[embeddings]\n" + tc.recipe
			}
			path := writeConfig(t, content)
			cfg, err := Load(path)
			require.NoError(t, err)
			require.NoError(t, cfg.Save(path))
			saved, err := Load(path)
			require.NoError(t, err)
			if tc.upgrade && GraniteServed() {
				assert.Equal(t, DefaultLocalEmbeddingRecipe(), cfg.Embeddings)
				if tc.mode == "" {
					assert.Equal(t, "builtin", cfg.LocalEmbeddings)
					data, err := os.ReadFile(path)
					require.NoError(t, err)
					assert.NotContains(t, string(data), "11434")
					assert.Contains(t, string(data), "# keep")
					assert.Contains(t, string(data), "builtin")
				}
			} else {
				assert.NotEqual(t, embedlocal.Granite30MModel, cfg.Embeddings.Model)
			}
			assert.Equal(t, cfg.Embeddings, saved.Embeddings)
		})
	}
}

func TestLocalEmbeddingModelTrimsWhitespace(t *testing.T) {
	assert.Equal(t, embedlocal.Granite30MModel, LocalEmbeddingModel(embedconfig.Embedder{Model: "  " + embedlocal.Granite30MModel + "  ", Dims: 384}))
}

func TestLocalEmbeddingCompatibility(t *testing.T) {
	granite := DefaultLocalEmbeddingRecipe()
	granite.Model, granite.Dims = embedlocal.Granite30MModel, 384
	assert.True(t, LocalEmbeddingCompatible(granite))
	granite.Dims = 512
	assert.False(t, LocalEmbeddingCompatible(granite))
	assert.True(t, LocalEmbeddingCompatible(stockNomicRecipe))
}

func TestServerEmbeddingRecipe(t *testing.T) {
	for _, tt := range []struct{ model, query, document string }{
		{embedlocal.TextModel, "search_query: ", "search_document: "},
		{"nomic-embed-text:v1.5", "search_query: ", "search_document: "},
		{embedlocal.Nemotron35Embed8BModel, "query: ", "passage: "},
		{embedlocal.Granite30MModel, "", ""},
		{"unknown-model", "", ""},
	} {
		t.Run(tt.model, func(t *testing.T) {
			recipe := ServerEmbeddingRecipe("http://127.0.0.1:4600/v1", tt.model, 384)
			assert.Equal(t, embedconfig.Embedder{BaseURL: "http://127.0.0.1:4600/v1", Model: tt.model, Dims: 384, InputTypeMode: string(embedconfig.InputTypeRetrieval), QueryPrefix: tt.query, DocumentPrefix: tt.document}, recipe)
		})
	}
}
