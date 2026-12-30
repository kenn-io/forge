package gitclone

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/tokenauth"
)

func TestCredentialRoutesAdmitOnlyExplicitAnonymousAccess(t *testing.T) {
	const host = "tangled.org"
	manager := func(candidates ...tokenauth.Candidate) *Manager {
		return New(t.TempDir(), HostSources{host: tokenauth.NewManagedSource(
			tokenauth.Descriptor{Key: tokenauth.Key{Platform: "tangled", Host: host}, Candidates: candidates}, tokenauth.Options{},
		)})
	}
	anonymous := manager(tokenauth.Candidate{Kind: tokenauth.SourceKindAnonymous})
	require.NoError(t, anonymous.RequireCredentialRoute(t.Context(), "tangled", host, "owner.example", "widgets"))
	require.NoError(t, anonymous.RequireReadCredentialRoute(t.Context(), "tangled", host, "owner.example", "widgets"))

	_, _, err := anonymous.PushCredential(t.Context(), "tangled", host, "owner.example", "widgets")
	require.ErrorIs(t, err, ErrCredentialUnavailable, "anonymous access holds nothing to push with")

	unset := manager(tokenauth.Candidate{Kind: tokenauth.SourceKindEnv, EnvName: "FORGE_TEST_UNSET_TOKEN"})
	require.ErrorIs(t, unset.RequireCredentialRoute(t.Context(), "tangled", host, "owner.example", "widgets"), ErrCredentialUnavailable)
	require.ErrorIs(t, unset.RequireReadCredentialRoute(t.Context(), "tangled", host, "owner.example", "widgets"), ErrCredentialUnavailable)
	require.ErrorIs(t, New(t.TempDir(), nil).RequireCredentialRoute(t.Context(), "tangled", host, "owner.example", "widgets"), ErrCredentialUnavailable)
}
