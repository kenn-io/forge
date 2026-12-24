package pullapi

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
)

func TestDeferredMergeLogsProviderDetails(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))

	repo := db.Repo{}
	failure := deferredMergeProblem(repo, errors.New("GET /pulls/42: permission denied"))
	handler := Handler{now: time.Now}
	handler.publishDeferredMergeFailure(repo, 42, "head", failure)
	require.Contains(t, output.String(), "GET /pulls/42: permission denied")
}

func TestDeferredMergeFailureTextKeepsMessageOnOneLine(t *testing.T) {
	failure := httpapi.WithProviderDetails(
		httpapi.MutationOutcomeUnknown("GitHub refused the merge: not mergeable\n\nreview required", "github", "github.com"),
		errors.New("PUT /pulls/42/merge: 405"),
	)
	message, details := deferredMergeFailureText(failure)
	require.Equal(t, "GitHub refused the merge: not mergeable review required", message)
	require.Equal(t, fmt.Sprintf("%s\nError code: %d\nPUT /pulls/42/merge: 405", message, failure.Status), details)
}

func TestDecodeCIChecks(t *testing.T) {
	require := require.New(t)

	none, err := decodeCIChecks("")
	require.NoError(err)
	require.Nil(none, "empty json yields no checks")

	blank, err := decodeCIChecks("   ")
	require.NoError(err)
	require.Nil(blank, "whitespace-only json yields no checks")

	checks, err := decodeCIChecks(
		`[{"name":"build","status":"completed","conclusion":"success",` +
			`"url":"https://ci/1","app":"GitHub Actions"}]`,
	)
	require.NoError(err)
	require.Len(checks, 1)
	require.Equal("build", checks[0].Name)
	require.Equal("completed", checks[0].Status)
	require.Equal("success", checks[0].Conclusion)
	require.Equal("https://ci/1", checks[0].URL)
	require.Equal("GitHub Actions", checks[0].App)

	_, err = decodeCIChecks("not json")
	require.Error(err, "malformed json is an error the caller decides how to handle")
}

func TestPendingDeferredMergeCheckKeysCapturesOnlyPendingChecks(t *testing.T) {
	checksJSON := mustDeferredMergeChecksJSON(t, []db.CICheck{
		{App: "GitHub Actions", Name: "unit", Status: "in_progress"},
		{App: "Buildkite", Name: "integration", Status: "queued"},
		{App: "GitHub Actions", Name: "lint", Status: "completed", Conclusion: "success"},
	})

	keys, err := pendingDeferredMergeCheckKeys(checksJSON)
	require.NoError(t, err)
	require.Equal(t, []deferredMergeCheckKey{
		{App: "GitHub Actions", Name: "unit"},
		{App: "Buildkite", Name: "integration"},
	}, keys)
}

func TestDeferredMergeReleasesOnceAMissingRequiredCheckReportsAndPasses(t *testing.T) {
	queued := mustDeferredMergeChecksJSON(t, []db.CICheck{
		{App: "GitHub Actions", Name: "build", Status: "completed", Conclusion: "success"},
		{Name: "deploy-gate", Status: "expected", Required: true, Origin: "required_rule"},
		{App: "GitHub Actions", Name: "Gate", Status: "queued", Required: true, Origin: "workflow_run"},
	})
	keys, err := pendingDeferredMergeCheckKeys(queued)
	require.NoError(t, err)

	state, err := deferredMergeCheckState("pending", keys, queued)
	require.NoError(t, err)
	require.Equal(t, "pending", state, "the merge waits while the requirement is listed as missing")

	reported := mustDeferredMergeChecksJSON(t, []db.CICheck{
		{App: "GitHub Actions", Name: "build", Status: "completed", Conclusion: "success"},
		{App: "Deploy App", Name: "deploy-gate", Status: "completed", Conclusion: "success", Required: true},
		{App: "GitHub Actions", Name: "gate-job", Status: "completed", Conclusion: "success"},
	})
	state, err = deferredMergeCheckState("success", keys, reported)
	require.NoError(t, err)
	require.Equal(t, "passed", state)
}

func TestDeferredMergeCheckStateRequiresCapturedChecksToPass(t *testing.T) {
	keys := []deferredMergeCheckKey{
		{App: "GitHub Actions", Name: "unit"},
		{App: "Buildkite", Name: "integration"},
	}

	tests := []struct {
		name            string
		aggregateStatus string
		checks          []db.CICheck
		want            string
	}{
		{
			name:            "missing captured check stays pending",
			aggregateStatus: "success",
			checks: []db.CICheck{{
				App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success",
			}},
			want: "pending",
		},
		{
			name:            "in progress captured check stays pending",
			aggregateStatus: "pending",
			checks: []db.CICheck{
				{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
				{App: "Buildkite", Name: "integration", Status: "in_progress"},
			},
			want: "pending",
		},
		{
			name:            "captured checks pass with aggregate success",
			aggregateStatus: "success",
			checks: []db.CICheck{
				{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
				{App: "Buildkite", Name: "integration", Status: "completed", Conclusion: "skipped"},
			},
			want: "passed",
		},
		{
			name: "captured failure blocks merge",
			checks: []db.CICheck{
				{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
				{App: "Buildkite", Name: "integration", Status: "completed", Conclusion: "failure"},
			},
			want: "failed",
		},
		{
			name: "non captured failure blocks merge",
			checks: []db.CICheck{
				{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
				{App: "Buildkite", Name: "integration", Status: "completed", Conclusion: "success"},
				{App: "GitHub Actions", Name: "security", Status: "completed", Conclusion: "failure"},
			},
			want: "failed",
		},
		{
			name:            "non captured pending keeps waiting",
			aggregateStatus: "pending",
			checks: []db.CICheck{
				{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
				{App: "Buildkite", Name: "integration", Status: "completed", Conclusion: "success"},
				{App: "GitHub Actions", Name: "deploy", Status: "in_progress"},
			},
			want: "pending",
		},
		{
			name: "unknown aggregate blocks passing rows",
			checks: []db.CICheck{
				{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
				{App: "Buildkite", Name: "integration", Status: "completed", Conclusion: "success"},
			},
			want: "unknown",
		},
		{
			name:            "aggregate pending keeps passing rows pending",
			aggregateStatus: "pending",
			checks: []db.CICheck{
				{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
				{App: "Buildkite", Name: "integration", Status: "completed", Conclusion: "success"},
			},
			want: "pending",
		},
		{
			name:            "aggregate failure blocks passing rows",
			aggregateStatus: "failure",
			checks: []db.CICheck{
				{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
				{App: "Buildkite", Name: "integration", Status: "completed", Conclusion: "success"},
			},
			want: "failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := deferredMergeCheckState(
				tt.aggregateStatus,
				keys,
				mustDeferredMergeChecksJSON(t, tt.checks),
			)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestDeferredMergeCheckStateDetailEmptyAppFallbackAndMissingCapturedFlag(t *testing.T) {
	require := require.New(t)

	// GraphQL check runs can omit checkSuite.app while REST populates it;
	// an empty App at queue time matches a unique refreshed check by Name.
	state, missingOnly, err := deferredMergeCheckStateDetail(
		"success",
		[]deferredMergeCheckKey{{App: "", Name: "unit"}},
		mustDeferredMergeChecksJSON(t, []db.CICheck{
			{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
		}),
	)
	require.NoError(err)
	require.Equal("passed", state)
	require.False(missingOnly)

	// When two checks share the name, an empty App does not guess between them.
	state, missingOnly, err = deferredMergeCheckStateDetail(
		"success",
		[]deferredMergeCheckKey{{App: "", Name: "unit"}},
		mustDeferredMergeChecksJSON(t, []db.CICheck{
			{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
			{App: "Buildkite", Name: "unit", Status: "completed", Conclusion: "success"},
		}),
	)
	require.NoError(err)
	require.Equal("pending", state)
	require.True(missingOnly)

	// One refreshed check cannot satisfy two captured checks: when the
	// captured name also has an app-identified check, the empty-App capture
	// does not fall back to the refreshed check that the other one matches.
	state, missingOnly, err = deferredMergeCheckStateDetail(
		"success",
		[]deferredMergeCheckKey{
			{App: "", Name: "unit"},
			{App: "GitHub Actions", Name: "unit"},
		},
		mustDeferredMergeChecksJSON(t, []db.CICheck{
			{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
		}),
	)
	require.NoError(err)
	require.Equal("pending", state)
	require.True(missingOnly)

	// A refreshed check missing App must never satisfy checks captured with a
	// non-empty App (otherwise one empty-App pass could satisfy same-named
	// checks from different apps).
	state, missingOnly, err = deferredMergeCheckStateDetail(
		"success",
		[]deferredMergeCheckKey{
			{App: "GitHub Actions", Name: "unit"},
			{App: "Buildkite", Name: "unit"},
		},
		mustDeferredMergeChecksJSON(t, []db.CICheck{
			{App: "", Name: "unit", Status: "completed", Conclusion: "success"},
		}),
	)
	require.NoError(err)
	require.Equal("pending", state)
	require.True(missingOnly)

	// A captured check that vanished while aggregate CI is passed and no
	// current check is pending reports missingCapturedOnly=true.
	state, missingOnly, err = deferredMergeCheckStateDetail(
		"success",
		[]deferredMergeCheckKey{{App: "GitHub Actions", Name: "replaced-matrix"}},
		mustDeferredMergeChecksJSON(t, []db.CICheck{
			{App: "GitHub Actions", Name: "unit", Status: "completed", Conclusion: "success"},
		}),
	)
	require.NoError(err)
	require.Equal("pending", state)
	require.True(missingOnly)

	// While another check is still actively running, missingCapturedOnly stays false.
	state, missingOnly, err = deferredMergeCheckStateDetail(
		"pending",
		[]deferredMergeCheckKey{{App: "GitHub Actions", Name: "replaced-matrix"}},
		mustDeferredMergeChecksJSON(t, []db.CICheck{
			{App: "GitHub Actions", Name: "unit", Status: "in_progress"},
		}),
	)
	require.NoError(err)
	require.Equal("pending", state)
	require.False(missingOnly)
}

func TestClearDeferredMergeInFlightKeepsNewerHandle(t *testing.T) {
	require := require.New(t)
	handler := New(Deps{})
	key := "gitlab:gitlab.example.com:group/project#7"

	stale, marked := handler.markDeferredMergeInFlight(key, db.RepoItemNumber{})
	require.True(marked)
	// Terminal paths clear the key before broadcasting, so a new deferred
	// merge can be queued before the old worker goroutine runs its deferred
	// cleanup for the same key.
	handler.clearDeferredMergeInFlight(key, stale)
	current, marked := handler.markDeferredMergeInFlight(key, db.RepoItemNumber{})
	require.True(marked)

	// The old worker's deferred cleanup must not delete the newer handle;
	// otherwise the active deferred merge becomes untracked and a duplicate
	// can be queued.
	handler.clearDeferredMergeInFlight(key, stale)
	handler.deferredMergeMu.Lock()
	got := handler.deferredMergeInFlight[key]
	handler.deferredMergeMu.Unlock()
	require.Same(current, got)

	handler.clearDeferredMergeInFlight(key, current)
	handler.deferredMergeMu.Lock()
	require.Empty(handler.deferredMergeInFlight)
	handler.deferredMergeMu.Unlock()
}

func TestSpokePreparationTracksDeferredMergeUntilClearOrSupersede(t *testing.T) {
	require := require.New(t)
	gate := providerplane.NewProviderWriteGate(dbtest.Open(t), true)
	handler := New(Deps{ProviderWriteGate: gate})
	key := "github:github.com:acme/widget#7"

	release, err := gate.BeginDeferredMerge(t.Context())
	require.NoError(err)
	handle, marked := handler.markDeferredMergeInFlight(key, db.RepoItemNumber{}, release)
	require.True(marked)
	status, err := gate.Status(t.Context())
	require.NoError(err)
	require.Equal(1, status.ActiveDeferredMerges)
	handler.clearDeferredMergeInFlight(key, handle)
	status, err = gate.Status(t.Context())
	require.NoError(err)
	require.Zero(status.ActiveDeferredMerges)

	release, err = gate.BeginDeferredMerge(t.Context())
	require.NoError(err)
	_, marked = handler.markDeferredMergeInFlight(key, db.RepoItemNumber{}, release)
	require.True(marked)
	handler.supersedeDeferredMerge(key)
	status, err = gate.Status(t.Context())
	require.NoError(err)
	require.Zero(status.ActiveDeferredMerges)
}

// TestDeferredMergeNextStepFollowsTheStateMachine covers the reachable inputs
// of the deferred merge worker table in context/deferred-merge.md. Rules and
// the queue are read only once CI passes, and the queue only when the rules
// are not clear.
func TestDeferredMergeNextStepFollowsTheStateMachine(t *testing.T) {
	const (
		clean      = ghclient.MergeRulesClear
		blocked    = ghclient.MergeRulesBlocked
		bypassable = ghclient.MergeRulesBlockedBypassable
		unknown    = ""
	)
	type row struct {
		ci      string
		rules   string
		queue   bool
		consent bool
		want    deferredMergeStep
	}
	var rows []row
	for _, consent := range []bool{false, true} {
		rows = append(rows,
			row{"pending", unknown, false, consent, deferredMergeWaitForCI},
			row{"failed", unknown, false, consent, deferredMergeFailCI},
			row{"unknown", unknown, false, consent, deferredMergeFailCIUnavailable},
			row{"passed", clean, false, consent, deferredMergeMerge},
			row{"passed", blocked, true, consent, deferredMergeMerge},
			row{"passed", bypassable, true, consent, deferredMergeMerge},
			row{"passed", unknown, true, consent, deferredMergeMerge},
			row{"passed", unknown, false, consent, deferredMergeRetryRules},
		)
	}
	rows = append(rows,
		row{"passed", blocked, false, false, deferredMergeFailNeedsBypass},
		row{"passed", blocked, false, true, deferredMergeMerge},
		row{"passed", bypassable, false, false, deferredMergeFailNeedsBypass},
		row{"passed", bypassable, false, true, deferredMergeMerge},
	)
	for _, r := range rows {
		got := deferredMergeNextStep(r.ci, r.rules, r.queue, r.consent)
		require.Equal(t, r.want, got,
			"ci=%s rules=%q queue=%t consent=%t", r.ci, r.rules, r.queue, r.consent)
	}
}
