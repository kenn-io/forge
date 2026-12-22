package github

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

const blockingChecksHead = "abc123def456"

// seedBlockingChecksMR stores an open PR targeting a release branch and returns
// a syncer over mock.
func seedBlockingChecksMR(t *testing.T, mock *mockClient, checksJSON string) (*Syncer, RepoRef, int64) {
	t.Helper()
	d := openTestDB(t)
	repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com"}
	repoID, err := reposeed.Seed(t.Context(), d, verifiedGitHubRepoIdentity("github.com", "owner", "repo"))
	require.NoError(t, err)
	now := time.Date(2026, 4, 28, 12, 0, 0, 0, time.UTC)
	_, err = d.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 1000, Number: 1,
		URL: "https://github.com/owner/repo/pull/1", Title: "test PR", Author: "alice",
		State: "open", HeadBranch: "feature", BaseBranch: "release/1.x",
		PlatformHeadSHA: blockingChecksHead, CIStatus: "success", CIChecksJSON: checksJSON, CIObservedAt: &now, MergeableState: "clean",
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(t, err)
	syncer := NewSyncer(map[string]Client{"github.com": mock}, d, nil, []RepoRef{repo}, time.Minute, nil, nil)
	return syncer, repo, repoID
}

func passingBuildRun() []*gh.CheckRun {
	return []*gh.CheckRun{{
		ID: new(int64(1)), Name: new("build"), Status: new("completed"), Conclusion: new("success"),
		CheckSuite: &gh.CheckSuite{ID: new(int64(100))},
	}}
}

func storedCIChecks(t *testing.T, d *db.DB, repoID int64) (*db.MergeRequest, map[string]db.CICheck) {
	t.Helper()
	mr, err := d.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(t, err)
	require.NotNil(t, mr)
	var checks []db.CICheck
	require.NoError(t, json.Unmarshal([]byte(mr.CIChecksJSON), &checks))
	byName := make(map[string]db.CICheck, len(checks))
	for _, check := range checks {
		byName[check.Name] = check
	}
	return mr, byName
}

func TestCIRefreshListsRequiredCheckThatNeverReported(t *testing.T) {
	assert := assert.New(t)
	var askedBranch string
	mock := &mockClient{
		checkRuns: passingBuildRun(),
		getRequiredChecksFn: func(_ context.Context, _, _, branch string) (platformgithub.RequiredChecks, error) {
			askedBranch = branch
			return platformgithub.RequiredChecks{Contexts: []string{"build", "deploy-gate"}}, nil
		},
	}
	syncer, repo, repoID := seedBlockingChecksMR(t, mock, "")

	warnings, err := syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	assert.Empty(warnings)
	assert.Equal("release/1.x", askedBranch, "requirements come from the PR's base branch")
	mr, checks := storedCIChecks(t, syncer.db, repoID)
	assert.Equal("pending", mr.CIStatus)
	assert.True(mr.CIHadPending)
	assert.Equal(db.CICheck{Name: "deploy-gate", Status: "expected", Required: true, Origin: "required_rule"}, checks["deploy-gate"])
	assert.True(checks["build"].Required)
	assert.Empty(checks["build"].Origin)
}

func TestCIRefreshListsRunThatFailedBeforeCreatingAnyCheck(t *testing.T) {
	assert := assert.New(t)
	var askedHead string
	mock := &mockClient{
		checkRuns: passingBuildRun(),
		listAllWorkflowRunsFn: func(_ context.Context, _, _, head string) ([]*gh.WorkflowRun, error) {
			askedHead = head
			return []*gh.WorkflowRun{{
				ID: new(int64(9)), WorkflowID: new(int64(2)), CheckSuiteID: new(int64(200)),
				Name: new("Gate"), Path: new(".github/workflows/gate.yml"), Event: new("pull_request_target"),
				Status: new("completed"), Conclusion: new("startup_failure"),
				HTMLURL: new("https://github.com/owner/repo/actions/runs/9"),
			}}, nil
		},
	}
	syncer, repo, repoID := seedBlockingChecksMR(t, mock, "")

	_, err := syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	assert.Equal(blockingChecksHead, askedHead)
	mr, checks := storedCIChecks(t, syncer.db, repoID)
	assert.Equal("failure", mr.CIStatus)
	assert.Equal(db.CICheck{
		Name: "Gate", Status: "completed", Conclusion: "startup_failure",
		URL: "https://github.com/owner/repo/actions/runs/9", App: "GitHub Actions", Origin: "workflow_run",
	}, checks["Gate"])
}

func TestCIRefreshStaysGreenWhenEveryRequiredCheckPassed(t *testing.T) {
	assert := assert.New(t)
	mock := &mockClient{
		checkRuns: passingBuildRun(),
		getRequiredChecksFn: func(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
			return platformgithub.RequiredChecks{Contexts: []string{"build"}}, nil
		},
	}
	syncer, repo, repoID := seedBlockingChecksMR(t, mock, "")

	_, err := syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	mr, checks := storedCIChecks(t, syncer.db, repoID)
	assert.Equal("success", mr.CIStatus)
	assert.False(mr.CIHadPending)
	assert.Len(checks, 1)
	assert.True(checks["build"].Required)
}

func TestCIRefreshKeepsLastKnownChecksWhenABlockingSourceFails(t *testing.T) {
	const stored = `[{"name":"deploy-gate","status":"expected","required":true,"origin":"required_rule"}]`
	transient := errors.New("connection reset")
	tests := []struct {
		name string
		mock *mockClient
	}{
		{"required checks read", &mockClient{
			checkRuns: passingBuildRun(),
			getRequiredChecksFn: func(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
				return platformgithub.RequiredChecks{}, transient
			},
		}},
		{"workflow runs read", &mockClient{
			checkRuns: passingBuildRun(),
			listAllWorkflowRunsFn: func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
				return nil, transient
			},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			syncer, repo, repoID := seedBlockingChecksMR(t, tt.mock, stored)

			warnings, err := syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)

			require.NoError(t, err)
			assert.Equal(t, []string{ciRefreshWarning}, warnings)
			mr, err := syncer.db.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
			require.NoError(t, err)
			assert.JSONEq(t, stored, mr.CIChecksJSON)
		})
	}
}

func TestCIRefreshStillUpdatesWhenWorkflowRunsAreRefused(t *testing.T) {
	assert := assert.New(t)
	mock := &mockClient{
		checkRuns: passingBuildRun(),
		listAllWorkflowRunsFn: func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
			return nil, &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden}, Message: "Resource not accessible by integration"}
		},
		getRequiredChecksFn: func(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
			return platformgithub.RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}}, nil
		},
	}
	syncer, repo, repoID := seedBlockingChecksMR(t, mock, "")

	warnings, err := syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	assert.Empty(warnings)
	mr, checks := storedCIChecks(t, syncer.db, repoID)
	assert.Equal("success", mr.CIStatus, "a refused list does not prove the required workflow never ran")
	assert.Contains(checks, "build")
	assert.NotContains(checks, ".github/workflows/gate.yml")
}

func TestUnchangedParentRechecksAStoredFailedRun(t *testing.T) {
	assert := assert.New(t)
	stored := `[{"name":"Gate","status":"completed","conclusion":"startup_failure","origin":"workflow_run"}]`
	syncer, repo, repoID := seedBlockingChecksMR(t, &mockClient{checkRuns: passingBuildRun()}, stored)
	mr, err := syncer.db.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(t, err)
	require.False(t, mr.CIHadPending)

	_, err = syncer.markUnchangedMRDetailFetched(t.Context(), repo, repoID, 1, mr, 0)

	require.NoError(t, err)
	fresh, checks := storedCIChecks(t, syncer.db, repoID)
	assert.Equal("success", fresh.CIStatus, "a same-head rerun clears the failure without a page visit")
	assert.NotContains(checks, "Gate")
}

func bulkRollupPR(now time.Time, headSHA string) *BulkPR {
	pr := buildOpenPRWithSHA(1, now, headSHA)
	pr.Base.Ref = new("release/1.x")
	return &BulkPR{
		PR:               pr,
		Comments:         []*gh.IssueComment{},
		CommentsComplete: true, ReviewsComplete: true, CommitsComplete: true, CIComplete: true,
		CheckRuns: []*gh.CheckRun{{Name: new("build"), Status: new("completed"), Conclusion: new("success")}},
	}
}

func TestBulkRollupKeepsBlockingEntriesForTheSameHead(t *testing.T) {
	assert := assert.New(t)
	stored := `[
		{"name":"build","status":"completed","conclusion":"success","required":true},
		{"name":"deploy-gate","status":"expected","required":true,"origin":"required_rule"},
		{"name":"Gate","status":"completed","conclusion":"startup_failure","origin":"workflow_run"}
	]`
	syncer, repo, repoID := seedBlockingChecksMR(t, &mockClient{}, stored)
	now := time.Date(2026, 4, 28, 13, 0, 0, 0, time.UTC)

	err := syncer.syncOpenMRFromBulk(t.Context(), repo, repoID,
		snapshotRevisions(t, syncer.db, repoID, db.ArchiveItemTypeMergeRequest), now,
		bulkRollupPR(now, blockingChecksHead), false)

	require.NoError(t, err)
	mr, checks := storedCIChecks(t, syncer.db, repoID)
	assert.Equal("failure", mr.CIStatus, "the rollup's green checks must not hide the failed run")
	assert.Equal("expected", checks["deploy-gate"].Status)
	assert.Equal("startup_failure", checks["Gate"].Conclusion)
	assert.True(checks["build"].Required)
}

func TestBulkRollupReplacesAMissingEntryOnceTheCheckReports(t *testing.T) {
	assert := assert.New(t)
	stored := `[{"name":"build","status":"expected","required":true,"origin":"required_rule"}]`
	syncer, repo, repoID := seedBlockingChecksMR(t, &mockClient{}, stored)
	now := time.Date(2026, 4, 28, 13, 0, 0, 0, time.UTC)

	err := syncer.syncOpenMRFromBulk(t.Context(), repo, repoID,
		snapshotRevisions(t, syncer.db, repoID, db.ArchiveItemTypeMergeRequest), now,
		bulkRollupPR(now, blockingChecksHead), false)

	require.NoError(t, err)
	mr, checks := storedCIChecks(t, syncer.db, repoID)
	assert.Equal("success", mr.CIStatus)
	assert.Equal(db.CICheck{Name: "build", Status: "completed", Conclusion: "success", Required: true}, checks["build"])
}

func TestBulkRollupDropsBlockingEntriesWhenTheHeadMoved(t *testing.T) {
	assert := assert.New(t)
	stored := `[{"name":"deploy-gate","status":"expected","required":true,"origin":"required_rule"}]`
	syncer, repo, repoID := seedBlockingChecksMR(t, &mockClient{}, stored)
	now := time.Date(2026, 4, 28, 13, 0, 0, 0, time.UTC)

	err := syncer.syncOpenMRFromBulk(t.Context(), repo, repoID,
		snapshotRevisions(t, syncer.db, repoID, db.ArchiveItemTypeMergeRequest), now,
		bulkRollupPR(now, "fedcba987654"), false)

	require.NoError(t, err)
	_, checks := storedCIChecks(t, syncer.db, repoID)
	assert.NotContains(checks, "deploy-gate")
	assert.Contains(checks, "build")
}

func TestCIRefreshListsEveryBlockingSourceTogether(t *testing.T) {
	assert := assert.New(t)
	mock := &mockClient{
		checkRuns: passingBuildRun(),
		getRequiredChecksFn: func(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
			return platformgithub.RequiredChecks{Contexts: []string{"build", "deploy-gate"}}, nil
		},
		listAllWorkflowRunsFn: func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
			return []*gh.WorkflowRun{{
				ID: new(int64(9)), WorkflowID: new(int64(2)), CheckSuiteID: new(int64(200)),
				Name: new("Gate"), Path: new(".github/workflows/gate.yml"), Event: new("pull_request_target"),
				Status: new("completed"), Conclusion: new("startup_failure"),
			}}, nil
		},
	}
	syncer, repo, repoID := seedBlockingChecksMR(t, mock, "")

	_, err := syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	mr, checks := storedCIChecks(t, syncer.db, repoID)
	assert.Equal("failure", mr.CIStatus, "a failed run outranks a check that has not reported")
	assert.True(mr.CIHadPending)
	assert.Equal(db.CICheck{Name: "deploy-gate", Status: "expected", Required: true, Origin: "required_rule"}, checks["deploy-gate"])
	assert.Equal("workflow_run", checks["Gate"].Origin)
	assert.True(checks["build"].Required)
}

func TestCIRefreshSkipsBranchRulesForAMergedPR(t *testing.T) {
	assert := assert.New(t)
	askedRules := false
	mock := &mockClient{
		checkRuns: passingBuildRun(),
		getRequiredChecksFn: func(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
			askedRules = true
			return platformgithub.RequiredChecks{Contexts: []string{"build", "deploy-gate"}}, nil
		},
	}
	syncer, repo, repoID := seedBlockingChecksMR(t, mock, "")
	mr, err := syncer.db.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(t, err)
	mr.State = db.MergeRequestStateMerged
	_, err = syncer.db.UpsertMergeRequest(t.Context(), mr)
	require.NoError(t, err)

	_, err = syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	assert.False(askedRules, "today's rules say nothing about what a merged PR needed")
	refreshed, checks := storedCIChecks(t, syncer.db, repoID)
	assert.Equal("success", refreshed.CIStatus)
	assert.NotContains(checks, "deploy-gate")
	assert.Contains(checks, "build")
}

func TestBulkRollupKeepsAFailedRunWhenAJobSharesItsName(t *testing.T) {
	assert := assert.New(t)
	stored := `[{"name":"build","status":"completed","conclusion":"startup_failure","origin":"workflow_run"}]`
	syncer, repo, repoID := seedBlockingChecksMR(t, &mockClient{}, stored)
	now := time.Date(2026, 4, 28, 13, 0, 0, 0, time.UTC)

	err := syncer.syncOpenMRFromBulk(t.Context(), repo, repoID,
		snapshotRevisions(t, syncer.db, repoID, db.ArchiveItemTypeMergeRequest), now,
		bulkRollupPR(now, blockingChecksHead), false)

	require.NoError(t, err)
	mr, err := syncer.db.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(t, err)
	assert.Equal("failure", mr.CIStatus, "a passing job of another workflow does not clear the failed run")
	var checks []db.CICheck
	require.NoError(t, json.Unmarshal([]byte(mr.CIChecksJSON), &checks))
	assert.ElementsMatch([]db.CICheck{
		{Name: "build", Status: "completed", Conclusion: "success"},
		{Name: "build", Status: "completed", Conclusion: "startup_failure", Origin: "workflow_run"},
	}, checks)
}

// A same-head rerun changes neither the parent nor the pending state, so a
// stored failed run must keep a quiet PR due for the detail refresh that clears it.
func TestDetailQueueKeepsAStoredFailedRunDue(t *testing.T) {
	stored := `[{"name":"Gate","status":"completed","conclusion":"startup_failure","origin":"workflow_run"}]`
	syncer, _, repoID := seedBlockingChecksMR(t, &mockClient{}, stored)
	mr, err := syncer.db.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(t, err)
	marked, err := syncer.db.MarkMergeRequestDetailFetchedSnapshot(t.Context(), mr.ID, mr.SnapshotRevision, false, nil)
	require.NoError(t, err)
	require.True(t, marked)

	queue := BuildQueue(syncer.buildDetailQueueItems(t.Context(), syncer.TrackedRepos()), time.Now())

	require.Len(t, queue, 1)
	assert.Equal(t, 1, queue[0].Number)
}

// A concurrency group cancelled the first run of CI on the head before its
// matrix expanded; the second run passed. GitHub still lists the first run's
// cancelled jobs, which must not turn the pull request red.
func TestCIRefreshDropsJobsOfACancelledRunThatALaterRunReplaced(t *testing.T) {
	assert := assert.New(t)
	ciRun := func(id, suiteID int64, conclusion string) *gh.WorkflowRun {
		return &gh.WorkflowRun{
			ID: new(id), WorkflowID: new(int64(7)), CheckSuiteID: new(suiteID),
			Name: new("CI"), Path: new(".github/workflows/ci.yml"), Event: new("pull_request"),
			Status: new("completed"), Conclusion: new(conclusion),
		}
	}
	job := func(id, suiteID int64, name, conclusion string) *gh.CheckRun {
		return &gh.CheckRun{
			ID: new(id), Name: new(name), Status: new("completed"), Conclusion: new(conclusion),
			CheckSuite: &gh.CheckSuite{ID: new(suiteID)},
		}
	}
	mock := &mockClient{
		checkRuns: []*gh.CheckRun{
			job(1, 100, "test (${{ matrix.os }})", "cancelled"),
			job(2, 200, "test (linux)", "success"),
			job(3, 300, "lint", "failure"),
		},
	}
	workflowRuns := []*gh.WorkflowRun{
		ciRun(11, 100, "cancelled"),
		ciRun(12, 200, "success"),
		{
			ID: new(int64(13)), WorkflowID: new(int64(8)), CheckSuiteID: new(int64(300)),
			Name: new("Lint"), Path: new(".github/workflows/lint.yml"), Event: new("pull_request"),
			Status: new("completed"), Conclusion: new("failure"),
		},
	}
	mock.listAllWorkflowRunsFn = func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
		return workflowRuns, nil
	}
	syncer, repo, repoID := seedBlockingChecksMR(t, mock, "")

	_, err := syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	mr, checks := storedCIChecks(t, syncer.db, repoID)
	assert.NotContains(checks, "test (${{ matrix.os }})")
	assert.Equal("success", checks["test (linux)"].Conclusion)
	assert.Equal("failure", checks["lint"].Conclusion, "a failure on the head still counts")
	assert.Equal("failure", mr.CIStatus)

	// Without the lint failure, the head is green.
	mock.checkRuns, workflowRuns = mock.checkRuns[:2], workflowRuns[:2]
	_, err = syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	mr, checks = storedCIChecks(t, syncer.db, repoID)
	assert.Equal("success", mr.CIStatus)
	assert.Len(checks, 1)
}

// retarget is an open pull request on release/1.x whose CI a direct read has
// observed. The build passes, gate never reports, and only the branches in gated
// require it. Its detail was fetched well before any test runs.
type retarget struct {
	mock    *mockClient
	clock   time.Time // when a CI read is requested
	syncer  *Syncer
	repo    RepoRef
	repoID  int64
	reads   int   // direct CI reads
	readErr error // fails the check-run request
	ruleErr error // fails the rules request
	runsErr error // fails the workflow run request
	runs    []*gh.WorkflowRun
	// extraRuns are check runs beside the passing build.
	extraRuns []*gh.CheckRun
	onRead    func() // runs during the check-run request
	onRules   func() // runs during the rules request
	onUser    func() // runs while a sync that has read the stored row resolves the author
}

var retargetDetailFetchedAt = time.Date(2026, 4, 28, 12, 30, 0, 0, time.UTC)

func newRetarget(t *testing.T, gated map[string]bool) *retarget {
	t.Helper()
	f := &retarget{}
	mock := &mockClient{
		listAllWorkflowRunsFn: func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
			return f.runs, f.runsErr
		},
		getUserFn: func(_ context.Context, login string) (*gh.User, error) {
			if f.onUser != nil {
				f.onUser()
			}
			return &gh.User{Login: &login}, nil
		},
		listCheckRunsForRefFn: func(context.Context, string, string, string) ([]*gh.CheckRun, error) {
			f.reads++
			if f.onRead != nil {
				f.onRead()
			}
			return append(passingBuildRun(), f.extraRuns...), f.readErr
		},
		getRequiredChecksFn: func(_ context.Context, _, _, branch string) (platformgithub.RequiredChecks, error) {
			if f.onRules != nil {
				f.onRules()
			}
			if f.ruleErr != nil {
				return platformgithub.RequiredChecks{}, f.ruleErr
			}
			if gated[branch] {
				return platformgithub.RequiredChecks{Contexts: []string{"build", "gate"}}, nil
			}
			return platformgithub.RequiredChecks{Contexts: []string{"build"}}, nil
		},
	}
	f.mock = mock
	f.syncer, f.repo, f.repoID = seedBlockingChecksMR(t, mock, "")
	f.clock = time.Date(2026, 4, 28, 12, 1, 0, 0, time.UTC)
	f.syncer.now = func() time.Time { return f.clock }
	_, err := f.syncer.RefreshMRCIStatusOnProvider(t.Context(), f.repo, f.repoID, 1, blockingChecksHead)
	require.NoError(t, err)
	mr := f.row(t)
	mr.DetailFetchedAt = &retargetDetailFetchedAt
	_, err = f.syncer.db.UpsertMergeRequest(t.Context(), mr)
	require.NoError(t, err)
	f.reads = 0
	return f
}

func (f *retarget) row(t *testing.T) *db.MergeRequest {
	t.Helper()
	mr, err := f.syncer.db.GetMergeRequestByRepoIDAndNumber(t.Context(), f.repoID, 1)
	require.NoError(t, err)
	require.NotNil(t, mr)
	return mr
}

// bulkSync applies a complete bulk read of the pull request on base, after edit.
func (f *retarget) bulkSync(t *testing.T, base string, hour int, edit func(*BulkPR)) {
	t.Helper()
	now := time.Date(2026, 4, 28, hour, 0, 0, 0, time.UTC)
	f.clock = now.Add(time.Minute) // a direct read follows the bulk request
	bulk := bulkRollupPR(now, blockingChecksHead)
	bulk.PR.Base.Ref = &base
	bulk.ReviewThreadsComplete, bulk.TimelineComplete = true, true
	if edit != nil {
		edit(bulk)
	}
	require.NoError(t, f.syncer.syncOpenMRFromBulk(t.Context(), f.repo, f.repoID,
		snapshotRevisions(t, f.syncer.db, f.repoID, db.ArchiveItemTypeMergeRequest), now, bulk, false))
}

// listSync stores the pull request on main from a list read, which has no CI.
func (f *retarget) listSync(t *testing.T, hour int) {
	t.Helper()
	now := time.Date(2026, 4, 28, hour, 0, 0, 0, time.UTC)
	pr := buildOpenPRWithSHA(1, now, blockingChecksHead)
	if f.onUser != nil {
		pr.User = &gh.User{Login: new("alice")}
	}
	listed, err := platformgithub.NormalizePullRequest(platformRepoRef(f.repo), pr)
	require.NoError(t, err)
	require.NoError(t, f.syncer.indexUpsertMergeRequest(t.Context(), f.repo, f.repoID, listed, now, false))
}

func (f *retarget) unchangedDetail(t *testing.T) {
	t.Helper()
	_, err := f.syncer.markUnchangedMRDetailFetched(t.Context(), f.repo, f.repoID, 1, f.row(t), 0)
	require.NoError(t, err)
}

// detailDue reports whether the detail queue would read the pull request now,
// even right after a detail fetch.
func (f *retarget) detailDue(t *testing.T) bool {
	t.Helper()
	items := f.syncer.buildDetailQueueItems(t.Context(), f.syncer.TrackedRepos())
	require.Len(t, items, 1)
	items[0].DetailFetchedAt = new(time.Now())
	items[0].MergeabilityPending = false
	return len(BuildQueue(items, time.Now())) == 1
}

func TestBulkSyncAppliesTheNewBaseBranchRulesAfterARetarget(t *testing.T) {
	build := db.CICheck{Name: "build", Status: "completed", Conclusion: "success", Required: true}
	gate := db.CICheck{Name: "gate", Status: "expected", Required: true, Origin: "required_rule"}
	tests := []struct {
		name       string
		gated      map[string]bool
		head       string
		wantStatus string
		want       map[string]db.CICheck
	}{
		{
			name: "the new base requires a check that never reported", gated: map[string]bool{"main": true},
			head: blockingChecksHead, wantStatus: "pending", want: map[string]db.CICheck{"build": build, "gate": gate},
		},
		{
			name: "only the old base required it", gated: map[string]bool{"release/1.x": true},
			head: blockingChecksHead, wantStatus: "success", want: map[string]db.CICheck{"build": build},
		},
		{
			name: "a push arrived with the retarget", gated: map[string]bool{"main": true},
			head: "fedcba987654", wantStatus: "pending", want: map[string]db.CICheck{"build": build, "gate": gate},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			f := newRetarget(t, tt.gated)
			setHead := func(bulk *BulkPR) { bulk.PR.Head.SHA = &tt.head }

			f.bulkSync(t, "release/1.x", 13, nil)
			assert.Zero(f.reads, "an unchanged base needs no direct read")
			for _, hour := range []int{14, 15} {
				f.bulkSync(t, "main", hour, setHead)

				mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
				assert.Equal(tt.wantStatus, mr.CIStatus)
				assert.Equal(tt.want, checks)
			}
			assert.Equal(1, f.reads, "a retarget costs one direct read")
		})
	}
}

// The new base's rules stay unknown until a direct read succeeds. Until then CI
// is pending, whatever the old base's result was and whatever syncs in between.
func TestARetargetStaysPendingUntilTheNewRulesAreRead(t *testing.T) {
	unreachable := errors.New("connection reset")
	tests := []struct {
		name string
		sync func(*testing.T, *retarget)
	}{
		{"list read", func(t *testing.T, f *retarget) { t.Helper(); f.listSync(t, 14) }},
		{"bulk read whose direct read fails", func(t *testing.T, f *retarget) {
			t.Helper()
			f.readErr = unreachable
			f.bulkSync(t, "main", 14, nil)
			f.bulkSync(t, "main", 15, nil)
		}},
		{"bulk read without all checks", func(t *testing.T, f *retarget) {
			t.Helper()
			f.bulkSync(t, "main", 14, func(bulk *BulkPR) { bulk.CIComplete = false })
		}},
		{"bulk read without all comments whose direct read fails", func(t *testing.T, f *retarget) {
			t.Helper()
			f.readErr = unreachable
			f.bulkSync(t, "main", 14, func(bulk *BulkPR) { bulk.CommentsComplete = false })
		}},
		{"push and retarget whose direct read fails", func(t *testing.T, f *retarget) {
			t.Helper()
			f.readErr = unreachable
			f.bulkSync(t, "main", 14, func(bulk *BulkPR) { bulk.PR.Head.SHA = new("fedcba987654") })
			f.bulkSync(t, "main", 15, nil)
		}},
		{"unchanged detail read whose direct read fails", func(t *testing.T, f *retarget) {
			t.Helper()
			f.listSync(t, 14)
			f.readErr = unreachable
			f.unchangedDetail(t)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			f := newRetarget(t, map[string]bool{"main": true})
			require.Equal(t, "success", f.row(t).CIStatus)

			tt.sync(t, f)

			mr := f.row(t)
			assert.Equal("main", mr.BaseBranch)
			assert.Equal("pending", mr.CIStatus)
			assert.True(mr.CIRulesUnread)
			if mr.DetailFetchedAt != nil {
				assert.Equal(retargetDetailFetchedAt, *mr.DetailFetchedAt, "the detail is not fetched while CI is outstanding")
			}
			assert.True(f.detailDue(t))

			f.readErr, f.reads = nil, 0
			f.bulkSync(t, "main", 16, nil)

			mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
			assert.Equal("pending", mr.CIStatus)
			assert.False(mr.CIRulesUnread)
			assert.Contains(checks, "gate", "a complete bulk read never stands in for the rules")
			assert.Equal(1, f.reads)
		})
	}
}

func TestUnchangedDetailReadSettlesARetarget(t *testing.T) {
	assert := assert.New(t)
	f := newRetarget(t, nil)
	f.listSync(t, 14)

	f.unchangedDetail(t)

	mr := f.row(t)
	assert.Equal("success", mr.CIStatus)
	assert.False(mr.CIRulesUnread)
	assert.True(mr.DetailFetchedAt.After(retargetDetailFetchedAt))
	assert.Equal(1, f.reads)
	assert.False(f.detailDue(t))

	f.unchangedDetail(t)
	assert.Equal(1, f.reads, "a settled pull request needs no further read")
}

// A credential that may not read checks never learns the rules, so the pull
// request keeps the checks it can see instead of waiting for a read.
func TestARetargetSettlesWhenTheCredentialMayNotReadChecks(t *testing.T) {
	bulk := func(t *testing.T, f *retarget, hour int) { t.Helper(); f.bulkSync(t, "main", hour, nil) }
	unchangedDetail := func(t *testing.T, f *retarget, _ int) { t.Helper(); f.unchangedDetail(t) }
	tests := []struct {
		name       string
		gated      map[string]bool
		sync       func(*testing.T, *retarget, int)
		wantStatus string
		wantChecks []string
	}{
		{"bulk", nil, bulk, "success", []string{"build"}},
		{"unchanged detail", nil, unchangedDetail, "success", []string{"build"}},
		{"bulk with a known blocker", map[string]bool{"release/1.x": true}, bulk, "pending", []string{"build", "gate"}},
		{"unchanged detail with a known blocker", map[string]bool{"release/1.x": true}, unchangedDetail, "pending", []string{"build", "gate"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			f := newRetarget(t, tt.gated)
			f.listSync(t, 14)
			f.readErr = &gh.ErrorResponse{
				Response: &http.Response{StatusCode: http.StatusForbidden}, Message: "Resource not accessible by personal access token",
			}

			tt.sync(t, f, 15)

			mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
			assert.Equal(tt.wantStatus, mr.CIStatus)
			assert.ElementsMatch(tt.wantChecks, slices.Collect(maps.Keys(checks)))
			assert.False(mr.CIRulesUnread, "the rules are no longer outstanding")
			assert.True(mr.DetailFetchedAt.After(retargetDetailFetchedAt))
			assert.Equal(tt.wantStatus == "pending", f.detailDue(t), "only pending checks keep the detail due")
			assert.Equal(1, f.reads)

			f.bulkSync(t, "main", 16, nil)
			assert.Equal(tt.wantStatus, f.row(t).CIStatus)
			assert.Equal(1, f.reads, "a refused read is not repeated")
		})
	}
}

// Rules say nothing about a pull request that closed before they were read, but
// they bind it again once it reopens.
func TestARetargetSettlesWhileThePullRequestIsClosed(t *testing.T) {
	assert := assert.New(t)
	f := newRetarget(t, map[string]bool{"main": true})
	f.listSync(t, 14)
	mr := f.row(t)
	require.Equal(t, "pending", mr.CIStatus)
	mr.State = db.MergeRequestStateClosed

	_, _, accepted, err := f.syncer.CommitMergeRequestParentSnapshot(t.Context(), f.repo, mr)

	require.NoError(t, err)
	require.True(t, accepted)
	assert.Equal("success", f.row(t).CIStatus)

	f.bulkSync(t, "main", 15, nil)

	reopened, checks := storedCIChecks(t, f.syncer.db, f.repoID)
	assert.Equal("pending", reopened.CIStatus)
	assert.Contains(checks, "gate")
}

func TestACIReadInFlightDuringARetargetIsDiscarded(t *testing.T) {
	assert := assert.New(t)
	f := newRetarget(t, map[string]bool{"main": true})
	f.onRules = func() {
		f.onRules = nil
		f.listSync(t, 14)
	}

	_, err := f.syncer.RefreshMRCIStatusOnProvider(t.Context(), f.repo, f.repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	mr := f.row(t)
	assert.Equal("main", mr.BaseBranch)
	assert.Equal("pending", mr.CIStatus, "the old base's rules do not answer for the new one")
	assert.True(mr.CIRulesUnread)
}

// A failure on the head holds whatever the new base requires, so it stays
// visible, and the marker still waits for the direct read.
func TestARetargetKeepsAKnownFailureUntilTheRulesAreRead(t *testing.T) {
	assert := assert.New(t)
	lint := &gh.CheckRun{
		ID: new(int64(2)), Name: new("lint"), Status: new("completed"), Conclusion: new("failure"),
		CheckSuite: &gh.CheckSuite{ID: new(int64(200))},
	}
	f := newRetarget(t, map[string]bool{"main": true})
	f.extraRuns = []*gh.CheckRun{lint}
	_, err := f.syncer.RefreshMRCIStatusOnProvider(t.Context(), f.repo, f.repoID, 1, blockingChecksHead)
	require.NoError(t, err)
	require.Equal(t, "failure", f.row(t).CIStatus)

	f.readErr = errors.New("connection reset")
	f.bulkSync(t, "main", 14, nil)

	mr := f.row(t)
	assert.Equal("failure", mr.CIStatus)
	assert.True(mr.CIRulesUnread)
	assert.True(f.detailDue(t))

	// The job passes on a rerun, and only then are the rules read.
	f.readErr, f.reads, lint.Conclusion = nil, 0, new("success")
	f.bulkSync(t, "main", 15, nil)

	mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
	assert.Equal("pending", mr.CIStatus)
	assert.False(mr.CIRulesUnread)
	assert.Contains(checks, "gate")
	assert.Equal(1, f.reads)
}

func TestACIReadStartedWhileClosedIsDiscardedAfterAReopen(t *testing.T) {
	assert := assert.New(t)
	f := newRetarget(t, map[string]bool{"release/1.x": true})
	closed := f.row(t)
	closed.State = db.MergeRequestStateClosed
	_, _, _, err := f.syncer.CommitMergeRequestParentSnapshot(t.Context(), f.repo, closed)
	require.NoError(t, err)
	f.onRead = func() {
		f.onRead = nil
		reopened := f.row(t)
		reopened.State = db.MergeRequestStateOpen
		_, _, _, err := f.syncer.CommitMergeRequestParentSnapshot(t.Context(), f.repo, reopened)
		assert.NoError(err)
	}

	_, err = f.syncer.RefreshMRCIStatusOnProvider(t.Context(), f.repo, f.repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	mr := f.row(t)
	assert.Equal(db.MergeRequestStateOpen, mr.State)
	assert.Equal("pending", mr.CIStatus, "a read of a closed pull request applied no rules")
	assert.True(mr.CIRulesUnread)
}

// The cancelled job already shows why the workflow did not pass, so nothing is
// left for another read to clear.
func TestACancelledRequiredWorkflowWithACancelledJobIsNotReread(t *testing.T) {
	const path = ".github/workflows/gate.yml"
	mock := &mockClient{
		checkRuns: []*gh.CheckRun{{
			ID: new(int64(3)), Name: new("gate"), Status: new("completed"), Conclusion: new("cancelled"),
			CheckSuite: &gh.CheckSuite{ID: new(int64(300))},
		}},
		listAllWorkflowRunsFn: func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
			return []*gh.WorkflowRun{{
				ID: new(int64(30)), WorkflowID: new(int64(4)), CheckSuiteID: new(int64(300)), Event: new("pull_request"),
				Name: new("Gate"), Path: new(path), Status: new("completed"), Conclusion: new("cancelled"),
			}}, nil
		},
		getRequiredChecksFn: func(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
			return platformgithub.RequiredChecks{WorkflowPaths: []string{path}}, nil
		},
	}
	f := &retarget{}
	f.syncer, f.repo, f.repoID = seedBlockingChecksMR(t, mock, "")

	_, err := f.syncer.RefreshMRCIStatusOnProvider(t.Context(), f.repo, f.repoID, 1, blockingChecksHead)

	require.NoError(t, err)
	assert.Equal(t, "failure", f.row(t).CIStatus)
	assert.False(t, f.detailDue(t))
}

// The rules stay unknown while a request of the direct read fails, but the
// reported checks do not: a failure among them must not wait for the rules.
func TestAReportedFailureIsStoredWhileTheDirectReadFails(t *testing.T) {
	bulk := func(t *testing.T, f *retarget, hour int, lint *gh.CheckRun) {
		t.Helper()
		f.bulkSync(t, "main", hour, func(bulk *BulkPR) { bulk.CheckRuns = append(bulk.CheckRuns, lint) })
	}
	unchangedDetail := func(t *testing.T, f *retarget, _ int, _ *gh.CheckRun) {
		t.Helper()
		f.unchangedDetail(t)
	}
	reset := errors.New("connection reset")
	tests := []struct {
		name string
		sync func(*testing.T, *retarget, int, *gh.CheckRun)
		fail func(*retarget, error)
	}{
		{"bulk, rules", bulk, func(f *retarget, err error) { f.ruleErr = err }},
		{"bulk, workflow runs", bulk, func(f *retarget, err error) { f.runsErr = err }},
		{"bulk, check runs", bulk, func(f *retarget, err error) { f.readErr = err }},
		{"bulk, commit statuses", bulk, func(f *retarget, err error) { f.mock.ciStatusErr = err }},
		{"unchanged detail, commit statuses", unchangedDetail, func(f *retarget, err error) { f.mock.ciStatusErr = err }},
		{"unchanged detail, rules", unchangedDetail, func(f *retarget, err error) { f.ruleErr = err }},
		{"unchanged detail, workflow runs", unchangedDetail, func(f *retarget, err error) { f.runsErr = err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sync := tt.sync
			assert := assert.New(t)
			lint := &gh.CheckRun{
				ID: new(int64(2)), Name: new("lint"), Status: new("completed"), Conclusion: new("failure"),
				CheckSuite: &gh.CheckSuite{ID: new(int64(200))},
			}
			f := newRetarget(t, map[string]bool{"main": true})
			f.listSync(t, 14)
			f.extraRuns = []*gh.CheckRun{lint}
			tt.fail(f, reset)

			for _, hour := range []int{15, 16} {
				sync(t, f, hour, lint)

				mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
				assert.Equal("failure", mr.CIStatus)
				assert.Equal("failure", checks["lint"].Conclusion)
				assert.Contains(checks, "build")
				assert.True(mr.CIRulesUnread, "the rules are still outstanding")
				assert.Equal(retargetDetailFetchedAt, *mr.DetailFetchedAt)
				assert.True(f.detailDue(t))
			}

			lint.Conclusion = new("success")
			sync(t, f, 17, lint)
			assert.Equal("failure", f.row(t).CIStatus, "only a complete read clears a failure")

			tt.fail(f, nil)
			sync(t, f, 18, lint)
			mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
			assert.Equal("pending", mr.CIStatus)
			assert.False(mr.CIRulesUnread)
			assert.Contains(checks, "gate")
		})
	}
}

// A sync reads the stored pull request before it writes. Another sync that
// records the new base's rules in between must not lose them.
func TestAnOverlappingSyncKeepsTheNewBaseRules(t *testing.T) {
	bulk := func(t *testing.T, f *retarget) { t.Helper(); f.bulkSync(t, "main", 14, nil) }
	listAndDetail := func(t *testing.T, f *retarget) { t.Helper(); f.listSync(t, 14); f.unchangedDetail(t) }
	tests := []struct {
		name    string
		overlap func(t *testing.T, f *retarget, during func(*testing.T, *retarget))
		during  func(*testing.T, *retarget)
	}{
		{"list around bulk", listAround, bulk},
		{"list around detail", listAround, listAndDetail},
		{"mutation around bulk", mutationAround, bulk},
		{"mutation around detail", mutationAround, listAndDetail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRetarget(t, map[string]bool{"main": true})

			tt.overlap(t, f, tt.during)
			f.requireGated(t)

			for _, hour := range []int{15, 16} {
				f.bulkSync(t, "main", hour, nil)
				f.requireGated(t)
			}
		})
	}
}

func listAround(t *testing.T, f *retarget, during func(*testing.T, *retarget)) {
	t.Helper()
	ran := false
	f.onUser = func() {
		f.onUser = nil
		ran = true
		during(t, f)
		f.requireGated(t)
	}
	f.listSync(t, 14)
	require.True(t, ran)
}

// mutationAround commits what a provider mutation returned, built from the row
// as it was before the mutation.
func mutationAround(t *testing.T, f *retarget, during func(*testing.T, *retarget)) {
	t.Helper()
	before := f.row(t)
	during(t, f)
	f.requireGated(t)
	normalized, err := NormalizePR(f.repoID, buildOpenPRWithSHA(1, time.Date(2026, 4, 28, 14, 0, 0, 0, time.UTC), blockingChecksHead))
	require.NoError(t, err)
	CarryMergeRequestDerivedFields(normalized, before)
	_, _, accepted, err := f.syncer.CommitMergeRequestParentSnapshot(t.Context(), f.repo, normalized)
	require.NoError(t, err)
	require.True(t, accepted)
}

func (f *retarget) requireGated(t *testing.T) {
	t.Helper()
	mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
	require.Equal(t, "main", mr.BaseBranch)
	require.Equal(t, "pending", mr.CIStatus)
	require.False(t, mr.CIRulesUnread)
	require.Contains(t, checks, "gate")
}

// A CI read does not advance the parent, so a bulk read that started earlier
// still writes its rollup. It must build on the requirements stored by then.
func TestABulkRollupKeepsRequirementsReadDuringTheSync(t *testing.T) {
	gated := map[string]bool{}
	f := newRetarget(t, gated)
	f.bulkSync(t, "main", 14, nil)
	require.Equal(t, "success", f.row(t).CIStatus)
	gated["main"] = true // the branch's rules change
	f.syncer.afterMergeRequestParentSnapshotCommit = func() {
		f.syncer.afterMergeRequestParentSnapshotCommit = nil
		_, err := f.syncer.RefreshMRCIStatusOnProvider(t.Context(), f.repo, f.repoID, 1, blockingChecksHead)
		require.NoError(t, err)
		f.requireGated(t)
	}

	f.bulkSync(t, "main", 15, nil)

	f.requireGated(t)
}

func checkRun(id int64, name, status, conclusion string) *gh.CheckRun {
	return &gh.CheckRun{
		ID: &id, Name: &name, Status: &status, Conclusion: &conclusion,
		CheckSuite: &gh.CheckSuite{ID: new(id * 100)},
	}
}

func (f *retarget) refresh(t *testing.T) {
	t.Helper()
	_, err := f.syncer.RefreshMRCIStatusOnProvider(t.Context(), f.repo, f.repoID, 1, blockingChecksHead)
	require.NoError(t, err)
}

// A read describes CI as it was when it was requested, however late it arrives.
func TestAnOlderReadDoesNotReplaceANewerOne(t *testing.T) {
	newer := func(t *testing.T, f *retarget) {
		t.Helper()
		f.clock = f.clock.Add(time.Minute)
		f.extraRuns = []*gh.CheckRun{checkRun(3, "gate", "in_progress", "")}
		f.refresh(t)
		f.extraRuns = nil
	}
	tests := []struct {
		name string
		run  func(*testing.T, *retarget)
	}{
		{"older bulk read", func(t *testing.T, f *retarget) {
			t.Helper()
			f.syncer.afterMergeRequestParentSnapshotCommit = func() {
				f.syncer.afterMergeRequestParentSnapshotCommit = nil
				newer(t, f)
			}
			f.bulkSync(t, "release/1.x", 13, nil)
		}},
		{"older direct read", func(t *testing.T, f *retarget) {
			t.Helper()
			f.onRules = func() {
				f.onRules = nil
				newer(t, f)
			}
			f.clock = f.clock.Add(time.Minute)
			f.refresh(t)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			f := newRetarget(t, nil)

			tt.run(t, f)

			mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
			assert.Equal("pending", mr.CIStatus)
			assert.Equal("in_progress", checks["gate"].Status)
			assert.True(mr.CIHadPending)
			assert.Equal(f.clock, *mr.CIObservedAt)
		})
	}
}

// The credential never learns the commit statuses, so nothing waits for them,
// but the check runs it could read count.
func TestRefusedCommitStatusesDoNotHideAFailedCheckRun(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			assert := assert.New(t)
			f := newRetarget(t, nil)
			f.listSync(t, 14)
			f.mock.ciStatusErr = &gh.ErrorResponse{Response: &http.Response{StatusCode: code}}
			f.extraRuns = []*gh.CheckRun{checkRun(2, "lint", "completed", "failure")}

			f.unchangedDetail(t)

			mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
			assert.Equal("failure", mr.CIStatus)
			assert.Equal("failure", checks["lint"].Conclusion)
			assert.False(mr.CIRulesUnread, "nothing is left to wait for")
			assert.False(f.detailDue(t))

			f.clock = f.clock.Add(time.Minute)
			f.extraRuns = []*gh.CheckRun{checkRun(2, "lint", "completed", "success")}
			f.refresh(t)
			assert.Equal("success", f.row(t).CIStatus, "a rerun that passed clears the failure")
		})
	}
}

func TestAnOlderRollupDoesNotHideAFailureOfAPartialRead(t *testing.T) {
	assert := assert.New(t)
	f := newRetarget(t, nil)
	f.extraRuns = []*gh.CheckRun{checkRun(2, "lint", "completed", "failure")}
	f.ruleErr = errors.New("connection reset")

	f.bulkSync(t, "main", 14, nil) // the bulk response was sent before lint failed

	mr, checks := storedCIChecks(t, f.syncer.db, f.repoID)
	assert.Equal("failure", mr.CIStatus)
	assert.Contains(checks, "lint")
	assert.True(mr.CIRulesUnread)
}

// What a partial read adds holds only until every source has answered.
func TestACompleteReadClearsWhatPartialReadsAdded(t *testing.T) {
	reset := errors.New("connection reset")
	bulk := func(t *testing.T, f *retarget) {
		t.Helper()
		f.bulkSync(t, "main", 16, func(bulk *BulkPR) { bulk.CheckRuns = append(bulk.CheckRuns, f.extraRuns...) })
	}
	detail := func(t *testing.T, f *retarget) {
		t.Helper()
		f.clock = time.Date(2026, 4, 28, 16, 0, 0, 0, time.UTC)
		f.unchangedDetail(t)
	}
	tests := []struct {
		name string
		next []*gh.CheckRun // beside the passing build
		read func(*testing.T, *retarget)
	}{
		{"the job passed on a rerun, bulk", []*gh.CheckRun{checkRun(4, "lint", "completed", "success")}, bulk},
		{"the job passed on a rerun, detail", []*gh.CheckRun{checkRun(4, "lint", "completed", "success")}, detail},
		{"the job disappeared, bulk", nil, bulk},
		{"the job disappeared, detail", nil, detail},
	}
	for _, bad := range []*gh.CheckRun{checkRun(2, "lint", "completed", "failure"), checkRun(2, "lint", "in_progress", "")} {
		for _, tt := range tests {
			t.Run(tt.name+", was "+bad.GetStatus(), func(t *testing.T) {
				assert := assert.New(t)
				f := newRetarget(t, nil)
				f.listSync(t, 14)
				f.clock = time.Date(2026, 4, 28, 14, 1, 0, 0, time.UTC)
				f.extraRuns = []*gh.CheckRun{bad}
				f.ruleErr = reset
				f.unchangedDetail(t)
				_, checks := storedCIChecks(t, f.syncer.db, f.repoID)
				require.Contains(t, checks, "lint")

				f.extraRuns = tt.next
				f.clock = f.clock.Add(time.Minute)
				f.unchangedDetail(t)
				_, checks = storedCIChecks(t, f.syncer.db, f.repoID)
				assert.Equal(bad.GetStatus(), checks["lint"].Status, "a partial read never improves CI")
				assert.NotEqual("success", f.row(t).CIStatus)

				f.ruleErr = nil
				tt.read(t, f)

				mr := f.row(t)
				assert.Equal("success", mr.CIStatus)
				assert.False(mr.CIRulesUnread)
				assert.False(f.detailDue(t))
			})
		}
	}
}

// The upgrade marks a row whose CI has no observation time as unread.
func TestACompleteReadSettlesARowWithoutAnObservationTime(t *testing.T) {
	assert := assert.New(t)
	f := newRetarget(t, nil)
	mr := f.row(t)
	mr.CIStatus, mr.CIObservedAt, mr.CIRulesUnread = "failure", nil, true
	mr.CIChecksJSON = `[{"name":"lint","status":"completed","conclusion":"failure"}]`
	_, err := f.syncer.db.UpsertMergeRequest(t.Context(), mr)
	require.NoError(t, err)
	require.True(t, f.detailDue(t))

	f.unchangedDetail(t)

	assert.Equal("success", f.row(t).CIStatus)
	assert.False(f.row(t).CIRulesUnread)
	assert.False(f.detailDue(t))
}

// A GitLab detail response carries the pipeline of the head it describes, so a
// new head keeps it when a later request of the same sync fails.
func TestAGitLabSyncKeepsThePipelineOfANewHead(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ref := platform.RepoRef{
		Platform: platform.KindGitLab, Host: "gitlab.example.com", Owner: "acme", Name: "widget",
		RepoPath: "acme/widget", Key: platform.RepositoryIDKey(77),
	}
	repo := RepoRef{Platform: ref.Platform, PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key}
	now := time.Date(2026, 4, 28, 12, 0, 0, 0, time.UTC)
	repoID, err := reposeed.Seed(t.Context(), d, verifiedDBRepoIdentity(ref))
	require.NoError(err)
	_, err = d.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 5, Number: 1, Title: "MR", State: "open", HeadBranch: "feature", BaseBranch: "main",
		PlatformHeadSHA: "old", CIStatus: "pending", CIHadPending: true, CIObservedAt: &now,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	provider := &syncTestReadProvider{
		kind: ref.Platform, host: ref.Host,
		mergeRequests: []platform.MergeRequest{{
			Repo: ref, PlatformID: 5, Number: 1, Title: "MR", State: "open", HeadBranch: "feature", BaseBranch: "main",
			HeadSHA: "new", CIStatus: "failure",
			CreatedAt: now, UpdatedAt: now.Add(time.Minute), LastActivityAt: now.Add(time.Minute),
		}},
		listMRMergeEventsErr: errors.New("discussions unavailable"),
	}
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	syncer := NewSyncerWithRegistry(registry, d, nil, []RepoRef{repo}, time.Minute, nil, nil)

	err = syncer.SyncMROnProvider(t.Context(), ref.Platform, ref.Host, ref.Owner, ref.Name, 1)

	require.ErrorContains(err, "discussions unavailable")
	mr, err := d.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(err)
	assert.Equal("new", mr.PlatformHeadSHA)
	assert.Equal("failure", mr.CIStatus)
	assert.False(mr.CIHadPending, "the old head's pending checks are gone")
}

func refused() error {
	return &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden}}
}

// An app may give its check run its own name, as a commit status always has its
// context for both.
func TestACheckRunNamedLikeItsAppIsNotACommitStatus(t *testing.T) {
	assert := assert.New(t)
	exampleCI := func(conclusion string) []*gh.CheckRun {
		run := checkRun(5, "Example CI", "completed", conclusion)
		run.App = &gh.App{Name: new("Example CI")}
		return []*gh.CheckRun{run}
	}
	f := newRetarget(t, nil)
	f.extraRuns = exampleCI("failure")
	f.refresh(t)
	require.Equal(t, "failure", f.row(t).CIStatus)

	f.clock = f.clock.Add(time.Minute)
	f.mock.ciStatusErr = refused()
	f.extraRuns = exampleCI("success")
	f.refresh(t)

	status, rows := storedCheckRows(t, f.syncer.db, f.repoID)
	assert.Equal("success", status)
	assert.ElementsMatch([]checkRow{{"build", "success"}, {"Example CI", "success"}}, rows)
}

func TestRefusedWorkflowRunsKeepStoredWorkflowEntries(t *testing.T) {
	const path = ".github/workflows/gate.yml"
	failed := []*gh.WorkflowRun{{
		ID: new(int64(9)), WorkflowID: new(int64(2)), CheckSuiteID: new(int64(900)), Event: new("pull_request"),
		Name: new("Gate"), Path: new(path), Status: new("completed"), Conclusion: new("startup_failure"),
	}}
	tests := []struct {
		name       string
		runs       []*gh.WorkflowRun
		required   []string
		wantStatus string
	}{
		{"a run that failed at startup", failed, nil, "failure"},
		{"a required workflow that never ran", nil, []string{path}, "pending"},
		{"nothing known", nil, nil, "success"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			f := newRetarget(t, nil)
			f.mock.getRequiredChecksFn = func(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
				return platformgithub.RequiredChecks{WorkflowPaths: tt.required}, nil
			}
			f.runs = tt.runs
			f.refresh(t)
			_, before := storedCheckRows(t, f.syncer.db, f.repoID)

			f.clock = f.clock.Add(time.Minute)
			f.runs, f.runsErr = nil, refused()
			warnings, err := f.syncer.RefreshMRCIStatusOnProvider(t.Context(), f.repo, f.repoID, 1, blockingChecksHead)

			require.NoError(t, err)
			assert.Empty(warnings, "a credential without Actions access gets no permanent warning")
			status, after := storedCheckRows(t, f.syncer.db, f.repoID)
			assert.Equal(tt.wantStatus, status)
			assert.ElementsMatch(before, after)
		})
	}
}

func TestAReadAfterTheClockWentBackStillCounts(t *testing.T) {
	f := newRetarget(t, nil)
	f.clock = f.clock.Add(6 * time.Hour)
	f.refresh(t)

	f.clock = f.clock.Add(-6 * time.Hour)
	f.extraRuns = []*gh.CheckRun{checkRun(2, "lint", "completed", "failure")}
	f.refresh(t)

	assert.Equal(t, "failure", f.row(t).CIStatus)
	assert.Equal(t, f.clock, *f.row(t).CIObservedAt)
}

// A partial read observes CI too, whether or not it changes anything, so a
// complete read that was requested before it is out of date.
func TestAnOlderCompleteReadDoesNotReplaceANewerPartialOne(t *testing.T) {
	lint := func(conclusion string) []*gh.CheckRun {
		return []*gh.CheckRun{checkRun(2, "lint", "completed", conclusion)}
	}
	tests := []struct {
		name    string
		prepare func(*testing.T, *retarget)
	}{
		{"the rules are unread and the partial read adds a failure", func(t *testing.T, f *retarget) {
			t.Helper()
			f.listSync(t, 14)
		}},
		{"the rules are known and the partial read confirms a failure", func(t *testing.T, f *retarget) {
			t.Helper()
			f.extraRuns = lint("failure")
			f.refresh(t)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			f := newRetarget(t, nil)
			tt.prepare(t, f)
			f.clock = time.Date(2026, 4, 28, 15, 0, 0, 0, time.UTC)
			f.extraRuns = lint("success")
			f.onRules = func() {
				f.onRules = nil
				f.clock = f.clock.Add(time.Minute)
				f.extraRuns, f.ruleErr = lint("failure"), errors.New("connection reset")
				_, err := f.syncer.RefreshMRCIStatusOnProvider(t.Context(), f.repo, f.repoID, 1, blockingChecksHead)
				assert.NoError(err)
				f.extraRuns, f.ruleErr = nil, nil
			}

			f.refresh(t)

			_, checks := storedCIChecks(t, f.syncer.db, f.repoID)
			assert.Equal("failure", f.row(t).CIStatus)
			assert.Equal("failure", checks["lint"].Conclusion)
			assert.Equal(f.clock, *f.row(t).CIObservedAt)
		})
	}
}

// The parent does not change when a job is rerun, so an unchanged detail read
// must still ask for the complete answer that a partial read could not give.
func TestAnUnchangedDetailReadCompletesAPartialReadOfSettledCI(t *testing.T) {
	assert := assert.New(t)
	f := newRetarget(t, nil)
	f.clock = f.clock.Add(time.Minute)
	f.extraRuns = []*gh.CheckRun{checkRun(2, "lint", "completed", "failure")}
	f.ruleErr = errors.New("connection reset")
	f.refresh(t)
	require.Equal(t, "failure", f.row(t).CIStatus)
	assert.True(f.detailDue(t))

	f.clock = f.clock.Add(time.Minute)
	f.extraRuns = []*gh.CheckRun{checkRun(2, "lint", "completed", "success")}
	f.ruleErr = nil
	f.unchangedDetail(t)

	assert.Equal("success", f.row(t).CIStatus)
	assert.False(f.detailDue(t))
}

func TestAReadThatSawNothingIsNotAnObservation(t *testing.T) {
	f := newRetarget(t, nil)
	before := *f.row(t).CIObservedAt
	f.clock = f.clock.Add(time.Hour)
	f.readErr = errors.New("connection reset")

	f.refresh(t)

	assert.Equal(t, before, *f.row(t).CIObservedAt)
}
