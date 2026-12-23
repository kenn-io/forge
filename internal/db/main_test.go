package db

import (
	"flag"
	"os"
	"testing"
)

// TestMain overrides -parallel when tests are faster one at a time.
func TestMain(m *testing.M) {
	flag.Parse()
	if oneTestAtATime {
		if err := flag.Set("test.parallel", "1"); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}
