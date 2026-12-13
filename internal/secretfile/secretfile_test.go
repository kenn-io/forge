package secretfile

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/secrettest"
	"go.kenn.io/kit/atomicfile"
)

func TestReadRejectsSurroundingWhitespace(t *testing.T) {
	require := require.New(t)
	path := filepath.Join(secrettest.Dir(t), "key")
	require.NoError(atomicfile.WriteFile(path, []byte("value\n"), atomicfile.WithPrivate()))

	secret, err := Read(path)
	require.NoError(err)
	assert.Equal(t, "value", secret.Value)

	for _, selector := range []string{path + " ", " " + path, path + "\n"} {
		_, err = Read(selector)
		require.ErrorContains(err, "surrounding whitespace")
		assert.NotContains(t, err.Error(), path)
	}
}
