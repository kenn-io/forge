package runtimelock

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// hasAccessACL reports whether file has an access ACL, or that could not be
// ruled out. It mirrors the check in safefileio, which also requires mode 0600
// and so would refuse read-only tokens.
func hasAccessACL(file *os.File) bool {
	for _, attribute := range []string{
		"system.posix_acl_access",
		"system.nfs4_acl",
		"system.cifs_acl",
	} {
		_, err := unix.Fgetxattr(int(file.Fd()), attribute, nil)
		if !errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.ENOTSUP) {
			return true
		}
	}
	return false
}
