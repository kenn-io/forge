package runtimelock

import (
	"io/fs"
	"os"

	"go.kenn.io/kit/safefileio"
)

const openNonblock = 0

// Ownership is part of the ACL check in isPrivateFile.
func ownedByTrustedUser(fs.FileInfo) bool { return true }

func isPrivateFile(file *os.File, _ fs.FileInfo) bool {
	return safefileio.ValidatePrivateCurrentUserFile(file) == nil
}
