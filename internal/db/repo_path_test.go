package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRepoPath(t *testing.T) {
	assert.Equal(t, "site", RepoPath("", "site"))
	assert.Equal(t, "acme/site", RepoPath("acme", "site"))
}
