package config

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
		{"endpoint", "auto", stock + "base_url = \"http://127.0.0.1:11434/v1\"\n", false},
		{"prefix", "builtin", "model = \"nomic-embed-text\"\ndims = 768\ndocument_prefix = \"custom\"\nquery_prefix = \"search_query: \"\n", false},
		{"width", "builtin", "model = \"nomic-embed-text\"\ndims = 512\nrequest_dimensions = true\n", false},
		{"alias", "builtin", "model = \"nomic-embed-text:latest\"\ndims = 768\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, saved := roundTripConfigString(t, fmt.Sprintf("local_embeddings = %q\n[embeddings]\n%s", tc.mode, tc.recipe))
			if tc.upgrade && graniteServed() {
				assert.Equal(t, DefaultLocalEmbeddingRecipe(), cfg.Embeddings)
			} else {
				assert.NotEqual(t, embedlocal.Granite30MModel, cfg.Embeddings.Model)
			}
			assert.Equal(t, cfg.Embeddings, saved.Embeddings)
		})
	}
	cfg, err := decodeConfig("", []byte("[embeddings]\n"+stock), Overrides{})
	require.NoError(t, err)
	assert.Equal(t, stockNomicRecipe, cfg.Embeddings)
}

func TestLocalEmbeddingCompatibility(t *testing.T) {
	granite := DefaultLocalEmbeddingRecipe()
	granite.Model, granite.Dims = embedlocal.Granite30MModel, 384
	assert.True(t, LocalEmbeddingCompatible(granite))
	granite.Dims = 512
	assert.False(t, LocalEmbeddingCompatible(granite))
	assert.True(t, LocalEmbeddingCompatible(stockNomicRecipe))
}
