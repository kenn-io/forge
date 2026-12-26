//go:build !race

package db

// The pure Go SQLite library takes one process-wide lock for every memory
// allocation, so parallel tests here spend their time waiting for each other:
// four at a time use twice the CPU of one and finish no sooner.
const oneTestAtATime = true
