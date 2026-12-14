package gitclone

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/tokenauth"
)

func TestPushCredentialWithoutTokenIsUnavailable(t *testing.T) {
	_, _, err := New(t.TempDir(), nil).PushCredential(t.Context(), "github", "github.com", "acme", "widget")
	require.ErrorIs(t, err, ErrCredentialUnavailable)
}

func TestPushCredentialRereadsRotatedToken(t *testing.T) {
	require := require.New(t)
	current := "first"
	source := tokenauth.NewManagedSource(tokenauth.Descriptor{
		Key: tokenauth.Key{Platform: "github", Host: "github.com"},
		Candidates: []tokenauth.Candidate{
			{Kind: tokenauth.SourceKindGitHubCLI, Host: "github.com"},
		},
	}, tokenauth.Options{GitHubCLI: func(context.Context, string) (string, error) {
		return current, nil
	}})
	cached, err := source.Token(t.Context())
	require.NoError(err)
	require.Equal("first", cached)
	current = "second"

	mgr := New(t.TempDir(), HostSources{"github.com": source})
	_, password, err := mgr.PushCredential(t.Context(), "github", "github.com", "acme", "widget")
	require.NoError(err)
	assert.Equal(t, "second", password)
}
