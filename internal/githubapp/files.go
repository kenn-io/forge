package githubapp

import (
	"crypto/rsa"
	"fmt"

	"go.kenn.io/forge/githubapp"
	"go.kenn.io/forge/internal/secretfile"
	"go.kenn.io/kit/secretref"
)

// LoadPrivateKey is application-owned secret access, outside the App primitives.
func LoadPrivateKey(ref secretref.Ref) (*rsa.PrivateKey, error) {
	secret, err := secretfile.ReadRef(ref)
	if err != nil {
		return nil, fmt.Errorf("reading app private key: %w", err)
	}
	return githubapp.ParsePrivateKey([]byte(secret.Value))
}
