package githubapp

import (
	"crypto/rsa"
	"fmt"

	"go.kenn.io/forge/githubapp"
	"go.kenn.io/kit/secretref"
)

// LoadPrivateKey is application-owned file access, outside the App primitives.
func LoadPrivateKey(path string) (*rsa.PrivateKey, error) {
	secret, err := secretref.Ref{File: path}.Resolve()
	if err != nil {
		return nil, fmt.Errorf("reading app private key: %w", err)
	}
	return githubapp.ParsePrivateKey([]byte(secret.Value))
}
