package config

import (
	"fmt"
	"runtime"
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
		{"endpoint", "auto", stock + "base_url = \"http://127.0.0.1:11434/v1\"\n", false},
		{"prefix", "builtin", "model = \"nomic-embed-text\"\ndims = 768\ndocument_prefix = \"custom\"\nquery_prefix = \"search_query: \"\n", false},
		{"width", "builtin", "model = \"nomic-embed-text\"\ndims = 512\nrequest_dimensions = true\n", false},
		{"alias", "builtin", "model = \"nomic-embed-text:latest\"\ndims = 768\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := fmt.Sprintf("local_embeddings = %q\n[embeddings]\n%s", tc.mode, tc.recipe)
			if tc.mode == "" {
				cfg, err := decodeConfig("", []byte("[embeddings]\n"+tc.recipe), Overrides{})
				require.NoError(t, err)
				assert.Equal(t, stockNomicRecipe, cfg.Embeddings)
				return
			}
			cfg, saved := roundTripConfigString(t, content)
			if tc.upgrade && (runtime.GOOS != "darwin" || runtime.GOARCH != "amd64") {
				assert.Equal(t, DefaultLocalEmbeddingRecipe(), cfg.Embeddings)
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
