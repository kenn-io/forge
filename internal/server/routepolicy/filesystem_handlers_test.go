package routepolicy

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestValidateFilesystemRepoExpandsHomePath(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	home := gitfixture.ScratchDir(t)
	t.Setenv("HOME", home)
	gitfixture.Run(t, home, "init", "--initial-branch=main", "repo")

	out, err := (&Handlers{}).ValidateFilesystemRepo(
		t.Context(), &filesystemValidateRepoInput{Path: "~/repo"},
	)
	require.NoError(err)
	assert.Empty(out.Body.Message)
	assert.True(out.Body.IsValid)
	assert.Equal("repo", filepath.Base(out.Body.RootPath))
}
