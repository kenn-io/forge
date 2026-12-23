package db

import (
	"flag"
	"os"
	"testing"
)

// TestMain runs one test at a time and overrides -parallel. The pure Go SQLite library takes one process-wide lock for every memory
// allocation, so parallel tests here spend their time waiting for each other:
// four at a time use twice the CPU of one and finish no sooner.
func TestMain(m *testing.M) {
	flag.Parse()
	if err := flag.Set("test.parallel", "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
