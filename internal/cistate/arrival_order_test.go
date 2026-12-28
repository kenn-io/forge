//go:build (linux && !android && (amd64 || arm64)) || (darwin && !ios && arm64) || (windows && (amd64 || arm64))

package cistate_test

import (
	"encoding/json/v2"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/cistate"
	"go.kenn.io/forge/internal/db"
	"hegel.dev/go/hegel"
)

// Whatever order overlapping reads arrive in, the stored CI is what it would be
// if each had arrived before the next one was asked for. Every read lists a check
// from the moment it first reports, as GitHub does for a commit.
func TestApplyDoesNotDependOnArrivalOrder(t *testing.T) {
	names := []string{"build", "gate", "lint"}
	hegel.Test(t, func(ht *hegel.T) {
		oneIn := func(n int) bool { return hegel.Draw(ht, hegel.Integers(1, n)) == n }
		reportsFrom := make(map[string]int)
		for _, name := range names {
			reportsFrom[name] = hegel.Draw(ht, hegel.Integers(0, 5))
		}
		var reads []cistate.Read
		last := hegel.Draw(ht, hegel.Integers(2, 4))
		for minute := 1; minute <= last; minute++ {
			isFull := hegel.Draw(ht, hegel.Booleans())
			var checks []db.CICheck
			for _, name := range names {
				check := db.CICheck{
					Name: name, Status: "completed",
					Conclusion: hegel.Draw(ht, hegel.SampledFrom([]string{"success", "failure"})),
					Required:   isFull && hegel.Draw(ht, hegel.Booleans()),
				}
				switch {
				case minute < reportsFrom[name] && !check.Required:
					continue
				case minute < reportsFrom[name]:
					check.Status, check.Conclusion, check.Origin = "expected", "", "required_rule"
				case oneIn(3):
					check.Status, check.Conclusion = "in_progress", ""
				}
				checks = append(checks, check)
			}
			if isFull && oneIn(3) {
				checks = append(checks, db.CICheck{Name: "run", Status: "completed", Conclusion: "startup_failure", Origin: "workflow_run"})
			}
			encoded, err := json.Marshal(checks)
			require.NoError(ht, err)
			reads = append(reads, cistate.Read{Status: cistate.Status(checks), ChecksJSON: string(encoded), At: at(minute), Full: isFull})
		}
		want := apply(ht, db.CIState{}, reads...)

		// Drawing zeros keeps the reads in order, so a failure shrinks to the
		// fewest swaps that still cause it.
		arrival := slices.Clone(reads)
		for i := len(arrival) - 1; i > 0; i-- {
			j := i - hegel.Draw(ht, hegel.Integers(0, i))
			arrival[i], arrival[j] = arrival[j], arrival[i]
		}
		got := apply(ht, db.CIState{}, arrival...)

		require.Equal(ht, want.Status, got.Status, "arrival: %v", arrival)
		require.JSONEq(ht, want.ChecksJSON, got.ChecksJSON, "arrival: %v", arrival)
	}, hegel.WithTestCases(400))
}
