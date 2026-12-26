//go:build !windows

package localruntime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func terminateSessionProcess(process *os.Process) error {
	if err := syscall.Kill(-process.Pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return process.Signal(syscall.SIGTERM)
	}
	return nil
}

func killSessionProcess(process *os.Process) error {
	// pty.StartWithSize sets Setsid, so the launched process is a
	// session/pgid leader. Send SIGKILL to -pid to reach every
	// descendant in the group; otherwise an agent's detached children
	// would outlive the session. Fall back to single-process kill if
	// the group call fails.
	if err := syscall.Kill(-process.Pid, syscall.SIGKILL); err != nil {
		return process.Kill()
	}
	return nil
}

// reapACPProcess waits for an agent whose connection ended and stops what is
// left of its process group. An agent or its launcher can close stdout before
// it exits, as ssh does while it waits for the remote command's status, so the
// kill holds off until the process exits by itself or ctx ends. Killing it
// first would replace its exit status with SIGKILL.
func reapACPProcess(ctx context.Context, cmd *exec.Cmd) error {
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		_ = killSessionProcess(cmd.Process)
		return err
	case <-ctx.Done():
		_ = killSessionProcess(cmd.Process)
		return <-exited
	}
}

func configureACPProcess(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// fileInode returns a file's inode, which changes when the file is replaced.
func fileInode(info os.FileInfo) uint64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Ino
	}
	return 0
}
