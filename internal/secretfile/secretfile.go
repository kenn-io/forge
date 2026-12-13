// Package secretfile reads a configured secret file through kit's checks.
package secretfile

import (
	"strings"

	"go.kenn.io/kit/secretref"
)

// Read resolves the secret in path. It refuses a path with surrounding
// whitespace, which secretref would trim and so read a different file.
// Errors omit the path.
func Read(path string) (secretref.Secret, error) {
	if strings.TrimSpace(path) != path {
		return secretref.Secret{}, &secretref.SourceError{
			Source: "file", Reason: "file selector has surrounding whitespace",
		}
	}
	return secretref.Ref{File: path}.Resolve()
}
