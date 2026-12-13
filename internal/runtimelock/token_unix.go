//go:build unix

package runtimelock

import (
	"io/fs"
	"os"
	"syscall"
)

// openNonblock keeps opening a FIFO with no writer from blocking.
const openNonblock = syscall.O_NONBLOCK

func ownedByTrustedUser(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (stat.Uid == 0 || int(stat.Uid) == os.Geteuid())
}

func isPrivateFile(file *os.File, info fs.FileInfo) bool {
	return info.Mode().Perm()&0o077 == 0 && !hasAccessACL(file)
}
