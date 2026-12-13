package runtimelock

import (
	"encoding/binary"
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// grantACL adds a named-user entry under an empty mask, which keeps mode 0600.
// It writes the kernel's xattr format so the test needs no setfacl.
func grantACL(t *testing.T, path string) {
	t.Helper()
	const noID = ^uint32(0)
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, entry := range []struct {
		tag, perm uint16
		id        uint32
	}{
		{0x01, 6, noID},                    // owner
		{0x02, 4, uint32(os.Getuid()) + 1}, // named user
		{0x04, 0, noID},                    // group
		{0x10, 0, noID},                    // mask
		{0x20, 0, noID},                    // other
	} {
		acl = binary.LittleEndian.AppendUint16(acl, entry.tag)
		acl = binary.LittleEndian.AppendUint16(acl, entry.perm)
		acl = binary.LittleEndian.AppendUint32(acl, entry.id)
	}
	err := unix.Setxattr(path, "system.posix_acl_access", acl, 0)
	if errors.Is(err, unix.ENOTSUP) {
		t.Skip("the temp file system does not support POSIX ACLs")
	}
	require.NoError(t, err)
}
