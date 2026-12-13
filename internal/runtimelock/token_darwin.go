package runtimelock

import (
	"os"
	"runtime"
	"sync"
	"syscall"

	"github.com/ebitengine/purego"
)

// darwinACLExtended is ACL_TYPE_EXTENDED.
const darwinACLExtended = 0x00000100

var loadDarwinACL = sync.OnceValues(func() (api struct{ getFD, free uintptr }, err error) {
	handle, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return api, err
	}
	if api.getFD, err = purego.Dlsym(handle, "acl_get_fd_np"); err != nil {
		return api, err
	}
	api.free, err = purego.Dlsym(handle, "acl_free")
	return api, err
})

// hasAccessACL reports whether file has an extended ACL, or that could not be
// ruled out. It mirrors the check in safefileio, which also requires mode 0600
// and so would refuse read-only tokens.
func hasAccessACL(file *os.File) bool {
	api, err := loadDarwinACL()
	if err != nil {
		return true
	}
	acl, _, errno := purego.SyscallN(api.getFD, file.Fd(), darwinACLExtended)
	runtime.KeepAlive(file)
	if acl == 0 {
		// ENOENT means the file has no extended ACL.
		return syscall.Errno(uint32(errno)) != syscall.ENOENT
	}
	purego.SyscallN(api.free, acl)
	return true
}
