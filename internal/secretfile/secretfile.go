// Package secretfile reads configured secrets through kit's checks.
package secretfile

import (
	"strings"

	"go.kenn.io/kit/secretref"
)

// Read resolves the secret in the file at path, as ReadRef does.
func Read(path string) (secretref.Secret, error) {
	return ReadRef(secretref.Ref{File: path})
}

// ReadRef resolves a secret from a file or a systemd credential. It refuses a
// path with surrounding whitespace, which secretref would trim and so read a
// different file. Errors omit the path.
func ReadRef(ref secretref.Ref) (secretref.Secret, error) {
	if strings.TrimSpace(ref.File) != ref.File {
		return secretref.Secret{}, &secretref.SourceError{
			Source: "file", Reason: "file selector has surrounding whitespace",
		}
	}
	return ref.Resolve()
}
