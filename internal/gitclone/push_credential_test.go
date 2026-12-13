package gitclone

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPushCredentialUsernameFollowsProvider(t *testing.T) {
	for _, tt := range []struct{ platform, host, token, username, password string }{
		{"github", "github.com", "secret", "x-access-token", "secret"},
		{"gitea", "gitea.test", "secret", "x-access-token", "secret"},
		{"bitbucket", "bitbucket.org", "secret", "x-token-auth", "secret"},
		{"bitbucket", "bitbucket.org", "a@b.test:secret", "x-bitbucket-api-token-auth", "secret"},
		{"bitbucket", "bitbucket.test", "dev:secret", "dev", "secret"},
	} {
		username, password := basicAuthCredential(tt.platform, tt.host, tt.token)

		assert.Equal(t, tt.username, username, "%s %s", tt.platform, tt.host)
		assert.Equal(t, tt.password, password, "%s %s", tt.platform, tt.host)
	}
	_, _, err := New(t.TempDir(), nil).PushCredential(t.Context(), "github", "github.com", "acme", "widget")
	require.ErrorIs(t, err, ErrCredentialUnavailable)
}
