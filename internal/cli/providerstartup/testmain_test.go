package providerstartup

import (
	"os"
	"testing"

	"go.kenn.io/forge/internal/testutil/gitsafe"
)

func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "kenn-forge-providerstartup-test-")
	if err != nil {
		panic(err)
	}
	if err := gitsafe.PinGoDirectories(); err != nil {
		panic(err)
	}
	for _, name := range []string{"HOME", "USERPROFILE", "KENN_FORGE_HOME"} {
		if err := os.Setenv(name, home); err != nil {
			panic(err)
		}
	}
	code := gitsafe.RunIsolatedMain(m)
	if err := os.RemoveAll(home); err != nil {
		panic(err)
	}
	os.Exit(code)
}
