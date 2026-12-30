//go:build (linux && !android && (amd64 || arm64)) || (darwin && !ios && arm64) || (windows && (amd64 || arm64))

package github

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
	"hegel.dev/go/hegel"
)

type checkSuiteHistory struct {
	App, Name string
	Retries   int
	Result    string
}

func TestLatestCheckAttempts(t *testing.T) {
	suite := hegel.Composite(func(tc hegel.TestCase) checkSuiteHistory {
		return checkSuiteHistory{
			App:     hegel.Draw(tc, hegel.SampledFrom([]string{"actions", "buildkite"})),
			Name:    hegel.Draw(tc, hegel.SampledFrom([]string{"build", "test"})),
			Retries: hegel.Draw(tc, hegel.Integers(0, 3)),
			Result:  hegel.Draw(tc, hegel.SampledFrom([]string{"success", "queued", "cancelled", "failure"})),
		}
	})
	hegel.Test(t, func(ht *hegel.T) {
		suites := hegel.Draw(ht, hegel.Lists(suite).MinSize(1).MaxSize(12))
		seed := hegel.Draw(ht, hegel.Integers[uint64](0, 255))
		checkLatestAttempts(ht, suites, seed)
	})
}

// Suites arrive in creation order. All first attempts are created before
// any retries, so an old suite can get the largest run ID. The last
// suite for each app and name tells us the answer before we mix the runs.
func checkLatestAttempts(t require.TestingT, suites []checkSuiteHistory, seed uint64) {
	type result struct {
		ID                 int64
		Status, Conclusion string
	}
	rng := rand.New(rand.NewPCG(seed, 0))
	var runs []*gh.CheckRun
	want := make(map[[2]string]result)
	for i, suite := range suites {
		for attempt := 0; attempt <= suite.Retries; attempt++ {
			id := int64(attempt*len(suites) + i + 1)
			status, conclusion := "completed", "failure"
			if attempt == suite.Retries {
				conclusion = suite.Result
				if conclusion == "queued" {
					status, conclusion = "queued", ""
				}
				want[[2]string{suite.App, suite.Name}] = result{id, status, conclusion}
			}
			run := &gh.CheckRun{
				ID: &id, Name: &suite.Name, App: &gh.App{Name: &suite.App},
				CheckSuite: &gh.CheckSuite{ID: new(int64(i + 1))},
				Status:     &status, Conclusion: &conclusion,
			}
			if status == "completed" {
				run.StartedAt = &gh.Timestamp{Time: time.Unix(id, 0)}
			}
			runs = append(runs, run)
		}
	}

	overall := "success"
	for _, r := range want {
		if r.Status == "queued" {
			overall = "pending"
		} else if r.Conclusion != "success" {
			overall = "failure"
			break
		}
	}

	rng.Shuffle(len(runs), func(i, j int) { runs[i], runs[j] = runs[j], runs[i] })
	for range 2 {
		checks := NormalizeCIChecks(platform.RepoRef{}, runs, nil, nil)
		got := make(map[[2]string]result)
		for _, check := range checks {
			got[[2]string{check.App, check.Name}] = result{check.PlatformID, check.Status, check.Conclusion}
		}
		require.Len(t, checks, len(want))
		require.Equal(t, want, got)
		require.Equal(t, overall, DeriveOverallCIStatus(checks, nil))
		slices.Reverse(runs)
	}
}
