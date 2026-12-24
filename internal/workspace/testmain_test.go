package workspace

import (
	"fmt"
	"os"
	"syscall"
	"testing"

	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/testsignal"
	"go.kenn.io/forge/internal/testutil/testtmux"
)

var privateTmuxOwner *testtmux.Owner

func TestMain(m *testing.M) {
	if code, ok := testtmux.CommandWrapperExitCode(); ok {
		os.Exit(code)
	}
	var err error
	if testtmux.Supported() {
		privateTmuxOwner, err = testtmux.New()
		if err != nil {
			fmt.Fprintf(os.Stderr, "initialize private test tmux owner: %v\n", err)
			os.Exit(1)
		}
	}
	runCleanup, stopSignalCleanup := testsignal.Install(
		func() error {
			if privateTmuxOwner == nil {
				return nil
			}
			return privateTmuxOwner.Cleanup()
		},
		func(cleanupErr error) {
			fmt.Fprintf(os.Stderr, "cleanup private test tmux servers: %v\n", cleanupErr)
		},
	)
	code := gitsafe.RunIsolatedMain(m)
	if cleanupErr := runCleanup(); cleanupErr != nil {
		fmt.Fprintf(os.Stderr, "cleanup private test tmux servers: %v\n", cleanupErr)
		if code == 0 {
			code = 1
		}
	}
	stopSignalCleanup()
	os.Exit(code)
}

// writeExecutable writes a script the test then runs. A process that a parallel
// test forks while the script is open for writing would inherit it, and running
// the script would fail with "text file busy".
func writeExecutable(path string, content []byte) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(path, content, 0o755)
}
