package github

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	platformgithub "go.kenn.io/forge/platform/github"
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

func TestABulkRollupKeepsARequiredCheckItDoesNotList(t *testing.T) {
	missing := &db.CICheck{Name: "gate", Status: "expected", Required: true, Origin: "required_rule"}
	tests := []struct {
		name, stored, wantStatus string
		empty                    bool // the rollup lists no check at all
		want                     *db.CICheck
	}{
		{"running", `{"name":"gate","status":"in_progress","app":"ci","required":true}`, "pending", false, missing},
		{"failed", `{"name":"gate","status":"completed","conclusion":"failure","app":"ci","required":true}`, "pending", false, missing},
		{"missing from an empty rollup", `{"name":"gate","status":"queued","app":"ci","required":true}`, "pending", true, missing},
		{"running twice", `{"name":"gate","status":"queued","required":true},{"name":"gate","status":"queued","required":true}`, "pending", false, missing},
		{"optional", `{"name":"gate","status":"in_progress","app":"ci"}`, "success", false, nil},
		{"passed", `{"name":"gate","status":"completed","conclusion":"success","required":true}`, "success", false, nil},
		// A check that passed must not turn a commit without checks green.
		{"passed and missing from an empty rollup", `{"name":"gate","status":"completed","conclusion":"success","required":true}`, "", true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &retarget{}
			f.syncer, f.repo, f.repoID = seedBlockingChecksMR(t, &mockClient{}, "["+tt.stored+"]")

			f.bulkSync(t, "release/1.x", 13, func(bulk *BulkPR) {
				if tt.empty {
					bulk.CheckRuns = nil
				}
			})

			mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
			assert.Equal(t, tt.wantStatus, mr.CIStatus)
			if tt.want == nil {
				assert.NotContains(t, checks, "gate")
				return
			}
			assert.Equal(t, *tt.want, checks["gate"])
			assert.Equal(t, 1, strings.Count(mr.CIChecksJSON, `"gate"`))
			assert.True(t, f.detailDue(t), "a direct read is owed")

			f.bulkSync(t, "release/1.x", 14, func(bulk *BulkPR) {
				bulk.CheckRuns = append(bulk.CheckRuns, ciCheckRun(3, "gate", "completed", "success"))
			})
			assert.Equal(t, "success", f.row(t).CIStatus, "it clears once the rollup lists the check again")
		})
	}
}

// The requirement may be gone instead, and then one direct read clears it.
func TestADirectReadClearsAKeptCheckThatIsNoLongerRequired(t *testing.T) {
	f := &retarget{}
	f.syncer, f.repo, f.repoID = seedBlockingChecksMR(t, &mockClient{checkRuns: passingBuildRun()},
		`[{"name":"gate","status":"in_progress","app":"ci","required":true}]`)
	f.bulkSync(t, "release/1.x", 13, nil)
	require.Equal(t, "pending", f.row(t).CIStatus)

	f.unchangedDetail(t)

	assert.Equal(t, "success", f.row(t).CIStatus)
	assert.False(t, f.detailDue(t))
}

// Two repositories can require a workflow of the same path, and each entry counts.
func TestABulkRollupKeepsEachMissingWorkflowOfOnePath(t *testing.T) {
	const gate = `{"name":".github/workflows/gate.yml","status":"expected","app":"GitHub Actions","required":true,"origin":"required_rule"}`
	f := &retarget{}
	f.syncer, f.repo, f.repoID = seedBlockingChecksMR(t, &mockClient{}, "["+gate+","+gate+"]")

	f.bulkSync(t, "release/1.x", 13, nil)

	var checks []db.CICheck
	require.NoError(t, json.Unmarshal([]byte(f.row(t).CIChecksJSON), &checks))
	assert.Len(t, checks, 3)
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

// Every page of an index sync carries the time of the first page's request, so a
// direct read between two pages looks newer than a page that was read after it.
func TestALaterPageStoresItsFailureAfterADirectRead(t *testing.T) {
	f := newRetarget(t, nil)
	f.syncer.SetClock(func() time.Time { return time.Date(2026, 4, 28, 13, 30, 0, 0, time.UTC) })
	f.directRead(t)

	f.bulkSync(t, "release/1.x", 13, func(bulk *BulkPR) { bulk.CheckRuns[0].Conclusion = new("failure") })

	assert.Equal(t, "failure", f.row(t).CIStatus)
}

func TestARefusedStatusReadDoesNotSettleOutstandingRules(t *testing.T) {
	for name, move := range map[string]func(*testing.T, *retarget){
		"base change": func(t *testing.T, f *retarget) { t.Helper(); f.listSync(t, 14) },
		"reopen": func(t *testing.T, f *retarget) {
			t.Helper()
			for _, state := range []db.MergeRequestState{db.MergeRequestStateClosed, db.MergeRequestStateOpen} {
				row := f.row(t)
				row.State = state
				_, _, accepted, err := f.syncer.CommitMergeRequestParentSnapshot(t.Context(), f.repo, row)
				require.NoError(t, err)
				require.True(t, accepted)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRetarget(t, nil)
			move(t, f)
			f.mock.ciStatusErr = accessRefusal()

			f.directRead(t)

			assert.Equal(t, "pending", f.row(t).CIStatus)
			assert.Nil(t, f.row(t).CIObservedAt)
			assert.True(t, f.detailDue(t))
		})
	}
}

type partialReadKey struct{}

// stalledStatusClient fails the status read of one refresh, once release closes.
type stalledStatusClient struct {
	*mockClient
	reached, release chan struct{}
}

func (c *stalledStatusClient) GetCombinedStatus(ctx context.Context, owner, repo, ref string) (*gh.CombinedStatus, error) {
	if ctx.Value(partialReadKey{}) == nil {
		return c.mockClient.GetCombinedStatus(ctx, owner, repo, ref)
	}
	close(c.reached)
	<-c.release
	return nil, errors.New("connection reset")
}

func TestANewerSuccessIsStoredAfterAnOlderPartialFailure(t *testing.T) {
	client := &stalledStatusClient{mockClient: &mockClient{}, reached: make(chan struct{}), release: make(chan struct{})}
	client.listCheckRunsForRefFn = func(ctx context.Context, _, _, _ string) ([]*gh.CheckRun, error) {
		conclusion := "success"
		if ctx.Value(partialReadKey{}) != nil {
			conclusion = "failure"
		}
		return []*gh.CheckRun{ciCheckRun(1, "build", "completed", conclusion)}, nil
	}
	f := &retarget{}
	f.syncer, f.repo, f.repoID = seedBlockingChecksMR(t, client.mockClient, "")
	f.syncer = NewSyncer(map[string]Client{"github.com": client}, f.syncer.db, nil, []RepoRef{f.repo}, time.Minute, nil, nil)
	olderDone := make(chan error, 1)
	client.getRequiredChecksFn = func(ctx context.Context, _, _, _ string) (platformgithub.RequiredChecks, error) {
		if ctx.Value(partialReadKey{}) != nil {
			return platformgithub.RequiredChecks{}, nil
		}
		// The newer read is under way when the older one stores what it has.
		close(client.release)
		return platformgithub.RequiredChecks{}, <-olderDone
	}
	go func() {
		ctx := context.WithValue(t.Context(), partialReadKey{}, true)
		_, err := f.syncer.RefreshMRCIStatusOnProvider(ctx, f.repo, f.repoID, 1, blockingChecksHead)
		olderDone <- err
	}()
	<-client.reached

	f.directRead(t)

	mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
	assert.Equal(t, "success", mr.CIStatus)
	assert.Equal(t, "success", checks["build"].Conclusion)
}

// With the rulesets refused, a requirement that branch protection dropped is gone.
func TestARemovedRequirementClearsWhileOneRuleSourceIsRefused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/rules/branches/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"name":"release/1.x","protection":{"required_status_checks":{"contexts":["build"],"checks":[]}}}`))
	}))
	t.Cleanup(server.Close)
	rules, err := platformgithub.NewClient(platformgithub.ClientConfig{
		Read: server.Client(), Write: server.Client(), Notifications: server.Client(), Clock: time.Now,
		APIBase: server.URL + "/", UploadBase: server.URL + "/",
	})
	require.NoError(t, err)
	f := &retarget{}
	f.syncer, f.repo, f.repoID = seedBlockingChecksMR(t,
		&mockClient{checkRuns: passingBuildRun(), getRequiredChecksFn: rules.GetRequiredChecks},
		`[{"name":"gate","status":"expected","required":true,"origin":"required_rule"}]`)

	f.directRead(t)

	mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
	assert.Equal(t, "success", mr.CIStatus)
	assert.NotContains(t, checks, "gate")
	assert.False(t, f.detailDue(t))
}

func TestTheSameAnswerTwiceStoresTheSameCI(t *testing.T) {
	for name, tt := range map[string]struct {
		runsErr    error
		wantStatus string
	}{
		"workflow runs listed":  {nil, "pending"},
		"workflow runs refused": {accessRefusal(), "success"},
	} {
		t.Run(name, func(t *testing.T) {
			required := platformgithub.RequiredChecks{
				Contexts: []string{"build"}, WorkflowPaths: []string{".github/workflows/gate.yml"},
			}
			f := &retarget{}
			f.syncer, f.repo, f.repoID = seedBlockingChecksMR(t, &mockClient{
				checkRuns: passingBuildRun(),
				getRequiredChecksFn: func(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
					return required, nil
				},
				listAllWorkflowRunsFn: func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
					return nil, tt.runsErr
				},
			}, "")

			f.directRead(t)
			first := f.row(t)
			f.directRead(t)

			assert.Equal(t, tt.wantStatus, first.CIStatus)
			assert.Equal(t, first.CIStatus, f.row(t).CIStatus)
			assert.JSONEq(t, first.CIChecksJSON, f.row(t).CIChecksJSON)
		})
	}
}
