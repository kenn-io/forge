package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
)

func ciCheckRun(id int64, name, status, conclusion string) *gh.CheckRun {
	return &gh.CheckRun{
		ID: &id, Name: &name, Status: &status, Conclusion: &conclusion, CheckSuite: &gh.CheckSuite{ID: new(id * 100)},
	}
}

func accessRefusal() error {
	return &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden}, Message: "Resource not accessible"}
}

func (f *retarget) directRead(t *testing.T) {
	t.Helper()
	_, err := f.syncer.RefreshMRCIStatusOnProvider(t.Context(), f.repo, f.repoID, 1, blockingChecksHead)
	require.NoError(t, err)
}

// duringAuthorLookup runs other in the next bulkSync or listSync, between the
// moment it loads the stored row and the moment it writes the row back.
func (f *retarget) duringAuthorLookup(t *testing.T, other func()) {
	t.Helper()
	ran := false
	t.Cleanup(func() { assert.True(t, ran, "the author was looked up") })
	f.author = &gh.User{Login: new("bob")}
	f.mock.getUserFn = func(context.Context, string) (*gh.User, error) {
		f.author, ran = nil, true
		other()
		return &gh.User{Name: new("Bob")}, nil
	}
}

func TestAPullRequestWriteKeepsTheCIStoredMeanwhile(t *testing.T) {
	for _, tt := range []struct {
		name       string
		retargeted bool
		sync       func(*testing.T, *retarget)
	}{
		{"list read after a retarget", true, func(t *testing.T, f *retarget) { t.Helper(); f.listSync(t, 14) }},
		{"bulk read without all checks", false, func(t *testing.T, f *retarget) {
			t.Helper()
			f.bulkSync(t, "release/1.x", 14, func(bulk *BulkPR) { bulk.CIComplete = false })
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRetarget(t, nil)
			f.duringAuthorLookup(t, func() {
				if tt.retargeted {
					f.listSync(t, 14)
				}
				f.extraRuns = []*gh.CheckRun{ciCheckRun(2, "lint", "completed", "failure")}
				f.directRead(t)
				require.Equal(t, "failure", f.row(t).CIStatus)
			})

			tt.sync(t, f)

			assert.Equal(t, "failure", f.row(t).CIStatus)
			assert.Contains(t, f.row(t).CIChecksJSON, "lint")
		})
	}
}

// A bulk read that began while the rules were unread ends with a direct read even
// if another one settled them meanwhile, because its rollup is the older answer.
func TestABulkReadKeepsWhatSettledARetargetMeanwhile(t *testing.T) {
	gated := map[string]bool{"main": true}
	for _, tt := range []struct {
		name             string
		gated            map[string]bool
		found            []*gh.CheckRun
		readErr          error // fails the bulk read's own direct read
		wantStatus, want string
	}{
		{"missing required check", gated, nil, nil, "pending", "gate"},
		{"missing required check and then a refused read", gated, nil, accessRefusal(), "pending", "gate"},
		{"failed job", nil, []*gh.CheckRun{ciCheckRun(2, "lint", "completed", "failure")}, nil, "failure", "lint"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRetarget(t, tt.gated)
			f.listSync(t, 13)
			require.Nil(t, f.row(t).CIObservedAt)
			f.duringAuthorLookup(t, func() {
				f.extraRuns = tt.found
				f.directRead(t)
				f.readErr = tt.readErr
			})

			f.bulkSync(t, "main", 14, nil)

			mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
			assert.Equal(t, tt.wantStatus, mr.CIStatus)
			assert.Contains(t, checks, tt.want)
		})
	}
}

// A rollup may leave out a required check because its requirement is gone. The
// check stays missing until one direct read clears it.
func TestADirectReadClearsAKeptCheckThatIsNoLongerRequired(t *testing.T) {
	f := &retarget{}
	f.syncer, f.repo, f.repoID = seedBlockingChecksMR(t, &mockClient{checkRuns: passingBuildRun()},
		`[{"name":"gate","status":"in_progress","app":"ci","required":true}]`)
	f.bulkSync(t, "release/1.x", 13, nil)
	require.Equal(t, "pending", f.row(t).CIStatus)
	require.True(t, f.detailDue(t), "a direct read is owed")

	f.unchangedDetail(t)

	assert.Equal(t, "success", f.row(t).CIStatus)
	assert.False(t, f.detailDue(t))
}

// A direct read knows what a rollup cannot, so a rollup stored while it runs does
// not make its answer obsolete.
func TestADirectReadStoresABlockerAfterALaterRollup(t *testing.T) {
	tests := map[string]struct {
		find       func(*retarget, map[string]bool)
		wantStatus string
		want       string
	}{
		"required check that never reported": {
			func(_ *retarget, gated map[string]bool) { gated["release/1.x"] = true }, "pending", "gate",
		},
		"run that failed without a job": {
			func(f *retarget, _ map[string]bool) {
				f.mock.listAllWorkflowRunsFn = func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
					return []*gh.WorkflowRun{{
						ID: new(int64(9)), WorkflowID: new(int64(2)), CheckSuiteID: new(int64(900)), Name: new("Gate"),
						Path: new(".github/workflows/gate.yml"), Status: new("completed"), Conclusion: new("startup_failure"),
					}}, nil
				}
			}, "failure", "Gate",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			gated := map[string]bool{}
			f := newRetarget(t, gated)
			tt.find(f, gated)
			f.onRules = func() { f.onRules = nil; f.bulkSync(t, "release/1.x", 14, nil) }

			f.directRead(t)

			mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
			assert.Equal(t, tt.wantStatus, mr.CIStatus)
			assert.Contains(t, checks, tt.want)
		})
	}
}

// An index sync starts before a direct read that falls between two of its pages,
// but the later page is still the newer answer.
func TestALaterPageStoresItsFailureAfterADirectRead(t *testing.T) {
	f := newRetarget(t, nil)
	began := time.Date(2026, 4, 28, 13, 30, 0, 0, time.UTC)
	now := began.Add(time.Second)
	f.syncer.SetClock(func() time.Time { return now })
	f.directRead(t)

	now = began.Add(3 * time.Second)
	bulk := bulkRollupPR(began, blockingChecksHead)
	bulk.RequestedAfter = 2 * time.Second
	bulk.CheckRuns[0].Conclusion = new("failure")
	require.NoError(t, f.syncer.syncOpenMRFromBulk(t.Context(), f.repo, f.repoID,
		snapshotRevisions(t, f.syncer.db, f.repoID, db.ArchiveItemTypeMergeRequest), began, bulk, false))

	assert.Equal(t, "failure", f.row(t).CIStatus)
}

func TestAnOlderDirectReadDoesNotReplaceANewerOne(t *testing.T) {
	f := newRetarget(t, nil)
	// The checks of the outer read were listed before lint failed.
	f.onRules = func() {
		f.onRules = nil
		f.extraRuns = []*gh.CheckRun{ciCheckRun(2, "lint", "completed", "failure")}
		f.directRead(t)
	}

	f.directRead(t)

	assert.Equal(t, "failure", f.row(t).CIStatus)
}

// Two refreshes can find the same new head. The second one to store it must not
// clear what the first already knows about that head.
func TestANewHeadKeepsTheCIAnotherRefreshStoredForIt(t *testing.T) {
	f := newRetarget(t, nil)
	next := func(edit func(*BulkPR)) func(*BulkPR) {
		return func(bulk *BulkPR) { bulk.PR.Head.SHA = new("next"); edit(bulk) }
	}
	f.duringAuthorLookup(t, func() {
		f.bulkSync(t, "release/1.x", 14, next(func(bulk *BulkPR) { bulk.CheckRuns[0].Conclusion = new("failure") }))
		require.Equal(t, "failure", f.row(t).CIStatus)
	})

	f.bulkSync(t, "release/1.x", 14, next(func(bulk *BulkPR) { bulk.CIComplete = false }))

	assert.Equal(t, "next", f.row(t).PlatformHeadSHA)
	assert.Equal(t, "failure", f.row(t).CIStatus)
}

func TestANewHeadDropsThePendingChecksOfTheOldOne(t *testing.T) {
	f := newRetarget(t, nil)
	f.extraRuns = []*gh.CheckRun{ciCheckRun(2, "lint", "in_progress", "")}
	f.directRead(t)
	require.True(t, f.row(t).CIHadPending)

	f.bulkSync(t, "release/1.x", 14, func(bulk *BulkPR) { bulk.PR.Head.SHA, bulk.CIComplete = new("next"), false })

	assert.Empty(t, f.row(t).CIStatus)
	assert.False(t, f.row(t).CIHadPending)
}

func TestBulkReadStampsEachPageWithItsOwnRequestTime(t *testing.T) {
	pages := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := `{"nodes":[{"number":1,"state":"OPEN"}],"pageInfo":{"hasNextPage":true,"endCursor":"next"}}`
		if pages++; pages > 1 {
			page = `{"nodes":[{"number":2,"state":"OPEN"}],"pageInfo":{"hasNextPage":false}}`
		}
		_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequests":` + page + `}}}`))
	}))
	t.Cleanup(server.Close)
	fetcher := &GraphQLFetcher{client: githubv4.NewEnterpriseClient(server.URL, server.Client())}

	result, err := fetcher.FetchRepoPRs(t.Context(), "owner", "repo", false)

	require.NoError(t, err)
	require.Len(t, result.PullRequests, 2)
	assert.Greater(t, result.PullRequests[1].RequestedAfter, result.PullRequests[0].RequestedAfter)
}
