package gitfixture

import (
	"os"
	"syscall"
)

// WriteExecutable writes a script the test then runs. A process that a parallel
// test forks while the script is open for writing would inherit it, and running
// the script would fail with "text file busy".
func WriteExecutable(path string, content []byte) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(path, content, 0o755)
}
