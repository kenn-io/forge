//go:build race

package db

// Under the race detector most of the time goes to Go code outside SQLite's
// lock, so tests run side by side: four at a time take less than half as long
// as one, for the same CPU.
const oneTestAtATime = false
