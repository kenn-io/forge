//go:build unix && !darwin && !linux

package runtimelock

import "os"

// hasAccessACL is false where ACLs cannot be read, leaving mode bits as the
// only check.
func hasAccessACL(*os.File) bool { return false }
