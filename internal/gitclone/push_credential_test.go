package gitclone

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPushCredentialWithoutTokenIsUnavailable(t *testing.T) {
	_, _, err := New(t.TempDir(), nil).PushCredential(t.Context(), "github", "github.com", "acme", "widget")
	require.ErrorIs(t, err, ErrCredentialUnavailable)
}
