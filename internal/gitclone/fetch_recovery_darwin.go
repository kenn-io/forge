//go:build darwin

package gitclone

import (
	"strings"

	"golang.org/x/sys/unix"
)

// shortProcessName reads the kernel's short process name (p_comm, up to 16
// bytes on macOS) directly from kern.proc.pid. Unlike gopsutil's
// NameWithContext, this does not query kern.procargs2 for names of 15+ bytes,
// which macOS denies for processes owned by other users.
func shortProcessName(pid int32) (string, bool) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
	if err != nil {
		return "", false
	}
	name := unix.ByteSliceToString(k.Proc.P_comm[:])
	if strings.TrimSpace(name) == "" || name == "." {
		return "", false
	}
	return name, true
}
