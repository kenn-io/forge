package cistate_test

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/cistate"
	"go.kenn.io/forge/internal/db"
)

func at(minute int) time.Time { return time.Date(2026, 4, 28, 12, minute, 0, 0, time.UTC) }

func apply(tb testing.TB, stored db.CIState, reads ...cistate.Read) db.CIState {
	tb.Helper()
	for _, read := range reads {
		var err error
		stored, err = cistate.Apply(stored, read, at(59))
		require.NoError(tb, err)
	}
	return stored
}

const (
	passed  = `{"name":"build","status":"completed","conclusion":"success"}`
	failed  = `{"name":"build","status":"completed","conclusion":"failure"}`
	missing = `{"name":"gate","status":"expected","required":true,"origin":"required_rule"}`
)

func TestApplyOverlappingReads(t *testing.T) {
	full := func(minute int, status, checks string) cistate.Read {
		return cistate.Read{Status: status, ChecksJSON: "[" + checks + "]", At: at(minute), Full: true}
	}
	rollup := func(minute int, checks string) cistate.Read {
		return cistate.Read{ChecksJSON: "[" + checks + "]", At: at(minute)}
	}
	for _, tt := range []struct {
		name       string
		reads      []cistate.Read // in the order they arrive
		wantStatus string
		wantNames  []string
	}{
		{"an older full read does not hide a failure", []cistate.Read{full(2, "failure", failed), full(1, "success", passed)}, "failure", []string{"build"}},
		{"an older rollup does not hide a failure", []cistate.Read{full(2, "failure", failed), rollup(1, passed)}, "failure", []string{"build"}},
		{"an overtaken full read keeps the newer failure", []cistate.Read{rollup(2, failed), full(1, "success", passed)}, "failure", []string{"build"}},
		{"an overtaken full read keeps the newer success", []cistate.Read{rollup(2, passed), full(1, "failure", failed)}, "success", []string{"build"}},
		{"an overtaken full read adds a missing required check", []cistate.Read{rollup(2, passed), full(1, "pending", passed+","+missing)}, "pending", []string{"build", "gate"}},
		{"an overtaken full read drops an old requirement", []cistate.Read{full(1, "pending", passed+","+missing), rollup(3, passed), full(2, "success", passed)}, "success", []string{"build"}},
		{"a newer success replaces a failure", []cistate.Read{full(1, "failure", failed), rollup(2, passed)}, "success", []string{"build"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := apply(t, db.CIState{}, tt.reads...)

			assert.Equal(t, tt.wantStatus, got.Status)
			var checks []db.CICheck
			require.NoError(t, json.Unmarshal([]byte(got.ChecksJSON), &checks))
			var names []string
			for _, check := range checks {
				names = append(names, check.Name)
			}
			assert.Equal(t, tt.wantNames, names)
		})
	}
}

func TestApplyKeepsARequiredCheckThatARollupDoesNotList(t *testing.T) {
	const workflow = `{"name":".github/workflows/gate.yml","status":"expected","app":"GitHub Actions","required":true,"origin":"required_rule"}`
	for _, tt := range []struct {
		name, stored, rollup, wantStatus string
		want                             string // the entries beside the rollup's
	}{
		{"running", `{"name":"gate","status":"in_progress","app":"ci","required":true}`, passed, "pending", missing},
		{"failed", `{"name":"gate","status":"completed","conclusion":"failure","app":"ci","required":true}`, passed, "pending", missing},
		{"missing from an empty rollup", `{"name":"gate","status":"queued","app":"ci","required":true}`, "", "pending", missing},
		{"running twice", `{"name":"gate","status":"queued","required":true},{"name":"gate","status":"queued","required":true}`, passed, "pending", missing},
		{"optional", `{"name":"gate","status":"in_progress","app":"ci"}`, passed, "success", ""},
		{"passed", `{"name":"gate","status":"completed","conclusion":"success","required":true}`, passed, "success", ""},
		// A check that passed must not turn a commit without checks green.
		{"passed and missing from an empty rollup", `{"name":"gate","status":"completed","conclusion":"success","required":true}`, "", "", ""},
		// Two repositories can require a workflow of the same path, and each entry counts.
		{"two workflows of one path", workflow + "," + workflow, "", "pending", workflow + "," + workflow},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stored := db.CIState{Status: "pending", ChecksJSON: "[" + tt.stored + "]", ObservedAt: new(at(1))}

			got := apply(t, stored, cistate.Read{ChecksJSON: "[" + tt.rollup + "]", At: at(2)})

			assert.Equal(t, tt.wantStatus, got.Status)
			var all, want []db.CICheck
			require.NoError(t, json.Unmarshal([]byte("["+strings.Trim(tt.rollup+","+tt.want, ",")+"]"), &want))
			require.NoError(t, json.Unmarshal([]byte(got.ChecksJSON), &all))
			assert.ElementsMatch(t, want, all)

			got = apply(t, got, cistate.Read{ChecksJSON: `[{"name":"gate","status":"completed","conclusion":"success"}]`, At: at(3)})
			if tt.want == missing {
				assert.Equal(t, "success", got.Status, "it clears once the rollup lists the check again")
			}
		})
	}
}

func TestAddFailuresReplacesEntriesOfTheSameName(t *testing.T) {
	stored := db.CIState{Status: "pending", ChecksJSON: "[" + passed + "," + missing + "]"}
	// Two workflows each have a job named gate, and one of them fails.
	const rollup = `[` + passed + `,{"name":"gate","status":"completed","conclusion":"success"},{"name":"gate","status":"completed","conclusion":"failure"}]`

	got, err := cistate.AddFailures(stored, rollup)
	require.NoError(t, err)
	again, err := cistate.AddFailures(got, rollup)
	require.NoError(t, err)

	assert.Equal(t, "failure", got.Status)
	assert.Nil(t, got.ObservedAt)
	assert.Equal(t, got, again)
	var checks []db.CICheck
	require.NoError(t, json.Unmarshal([]byte(got.ChecksJSON), &checks))
	var names []string
	for _, check := range checks {
		names = append(names, check.Name+" "+check.Conclusion)
	}
	assert.ElementsMatch(t, []string{"build success", "gate success", "gate failure"}, names)
}

// After the clock is set back, times stored before that are in the future. They
// must not hold up new reads until the clock catches up.
func TestApplyIgnoresAStoredTimeInTheFuture(t *testing.T) {
	stored := apply(t, db.CIState{}, cistate.Read{Status: "success", ChecksJSON: "[" + passed + "]", At: at(50), Full: true})

	got, err := cistate.Apply(stored, cistate.Read{Status: "failure", ChecksJSON: "[" + failed + "]", At: at(10), Full: true}, at(11))

	require.NoError(t, err)
	assert.Equal(t, "failure", got.Status)
}
