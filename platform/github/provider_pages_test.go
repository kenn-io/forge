package github

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestLegacyArchiveCursorAfterRename(t *testing.T) {
	// This is the JSON saved by the previous cursor encoder.
	const saved = `{"mode":"historical_issues","host":"github.example.com","owner":"old-owner","repo":"old-name","page":3,"after":"next-page"}`
	ref := platform.RepoRef{Host: "github.example.com", Owner: "new-owner", Name: "new-name"}
	cursor, err := decodeGitHubArchiveCursor(base64.RawURLEncoding.EncodeToString([]byte(saved)), ref, "historical_issues", time.Time{})
	require.NoError(t, err)
	assert.Equal(t, 3, cursor.Page)
	assert.Equal(t, "next-page", cursor.After)
}
