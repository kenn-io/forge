package github

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	platformgithub "go.kenn.io/forge/platform/github"
)

// actionsJob is the only job of one GitHub Actions run as both APIs report it:
// a check run in the check suite of its workflow run.
type actionsJob struct {
	id, suite, workflow int64
	event, name         string
	status              string
	conclusion          string
}

func (j actionsJob) checkStatus() string {
	if j.status != "" {
		return j.status
	}
	return "completed"
}

func (j actionsJob) url() string {
	return fmt.Sprintf("https://github.com/owner/repo/actions/runs/%d/job/%d", j.suite+1, j.id)
}

func restClientFor(jobs []actionsJob, refuseWorkflowRuns bool) *mockClient {
	mock := &mockClient{}
	runs := map[int64]*gh.WorkflowRun{}
	for _, job := range jobs {
		status := job.checkStatus()
		mock.checkRuns = append(mock.checkRuns, &gh.CheckRun{
			ID: new(job.id), Name: new(job.name), Status: new(status), Conclusion: new(job.conclusion),
			HTMLURL: new(job.url()), App: &gh.App{Name: new("GitHub Actions")},
			CheckSuite: &gh.CheckSuite{ID: new(job.suite)},
		})
		runs[job.suite] = &gh.WorkflowRun{
			ID: new(job.suite + 1), WorkflowID: new(job.workflow), CheckSuiteID: new(job.suite), Event: new(job.event),
			Status: new(status), Conclusion: new(job.conclusion),
		}
	}
	mock.listAllWorkflowRunsFn = func(context.Context, string, string, string) ([]*gh.WorkflowRun, error) {
		if refuseWorkflowRuns {
			return nil, &gh.ErrorResponse{
				Response: &http.Response{StatusCode: http.StatusForbidden}, Message: "Resource not accessible by integration",
			}
		}
		list := make([]*gh.WorkflowRun, 0, len(runs))
		for _, run := range runs {
			list = append(list, run)
		}
		return list, nil
	}
	return mock
}

func checkContextNodes(jobs []actionsJob, workflowRuns bool) string {
	nodes := make([]string, 0, len(jobs))
	for _, job := range jobs {
		conclusion := "null"
		if job.conclusion != "" {
			conclusion = strconv.Quote(strings.ToUpper(job.conclusion))
		}
		suite := fmt.Sprintf(`"databaseId":%d,"createdAt":"2026-04-28T12:00:00Z","app":{"name":"GitHub Actions"}`, job.suite)
		if workflowRuns {
			suite += fmt.Sprintf(`,"conclusion":%s,"workflowRun":{"databaseId":%d,"event":%q,"workflow":{"databaseId":%d}}`,
				conclusion, job.suite+1, job.event, job.workflow)
		}
		nodes = append(nodes, fmt.Sprintf(
			`{"__typename":"CheckRun","databaseId":%d,"name":%q,"status":%q,"conclusion":%s,"detailsUrl":%q,"checkSuite":{%s}}`,
			job.id, job.name, strings.ToUpper(job.checkStatus()), conclusion, job.url(), suite))
	}
	return strings.Join(nodes, ",")
}

// bulkFetcher serves one open pull request whose rollup holds jobs. For the
// repository named refused, asking for workflow runs fails the whole query, as
// it does on GitHub for a credential without Actions read access. asked records
// whether each query asked for workflow runs.
func bulkFetcher(t *testing.T, jobs []actionsJob, refused string) (fetcher *GraphQLFetcher, asked *[]bool) {
	t.Helper()
	asked = &[]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Query     string
			Variables struct {
				Name         string
				WorkflowRuns bool
			}
		}
		if err := json.Unmarshal(body, &request, json.MatchCaseInsensitiveNames(true)); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		*asked = append(*asked, request.Variables.WorkflowRuns)
		w.Header().Set("Content-Type", "application/json")
		if request.Variables.WorkflowRuns && refused != "" && request.Variables.Name == refused {
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`))
			return
		}
		node := graphQLPRNode(blockingChecksHead, "MERGEABLE", "", fmt.Sprintf(
			`{"contexts":{"nodes":[%s],"pageInfo":{"hasNextPage":false}}}`,
			checkContextNodes(jobs, request.Variables.WorkflowRuns)))
		if strings.Contains(request.Query, "nodes(ids:") {
			_, _ = fmt.Fprintf(w, `{"data":{"nodes":[%s]}}`, node)
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequests":{"totalCount":1,"nodes":[%s],`+
			`"pageInfo":{"hasNextPage":false,"endCursor":""}}}}}`, node)
	}))
	t.Cleanup(srv.Close)
	return NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(srv.URL, srv.Client()), nil), asked
}

type checkRow struct{ Name, Conclusion string }

func storedCheckRows(t *testing.T, d *db.DB, repoID int64) (string, []checkRow) {
	t.Helper()
	mr, err := d.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(t, err)
	require.NotNil(t, mr)
	var checks []db.CICheck
	require.NoError(t, json.Unmarshal([]byte(mr.CIChecksJSON), &checks))
	rows := make([]checkRow, 0, len(checks))
	for _, check := range checks {
		rows = append(rows, checkRow{check.Name, check.Conclusion})
	}
	return mr.CIStatus, rows
}

// Both CI reads must reach the same answer for the same commit: a later run
// replaces an earlier one only within a workflow and trigger.
func TestCIReadsAgreeOnWhichJobsAreCurrent(t *testing.T) {
	tests := []struct {
		name       string
		jobs       []actionsJob
		refused    bool
		wantStatus string
		want       []checkRow
	}{
		{
			name: "two workflows with the same job name both count",
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "failure"},
				{id: 2, suite: 200, workflow: 8, event: "pull_request", name: "test", conclusion: "success"},
			},
			wantStatus: "failure",
			want:       []checkRow{{"test", "failure"}, {"test", "success"}},
		},
		{
			name: "one workflow with two triggers counts twice",
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "failure"},
				{id: 2, suite: 200, workflow: 7, event: "push", name: "test", conclusion: "success"},
			},
			wantStatus: "failure",
			want:       []checkRow{{"test", "failure"}, {"test", "success"}},
		},
		{
			name: "a later run of the same workflow and trigger replaces the failure",
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "push", name: "test", conclusion: "failure"},
				{id: 2, suite: 200, workflow: 7, event: "push", name: "test", conclusion: "success"},
			},
			wantStatus: "success",
			want:       []checkRow{{"test", "success"}},
		},
		{
			name: "a rerun in the same suite replaces the failure",
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "failure"},
				{id: 2, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "success"},
			},
			wantStatus: "success",
			want:       []checkRow{{"test", "success"}},
		},
		{
			name: "a rerun of an earlier run does not replace the newest run",
			jobs: []actionsJob{
				{id: 4, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "success"},
				{id: 3, suite: 200, workflow: 7, event: "pull_request", name: "test", conclusion: "cancelled"},
			},
			wantStatus: "failure",
			want:       []checkRow{{"test", "cancelled"}},
		},
		{
			name: "a run cancelled before its matrix expanded is replaced under another job name",
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test (${{ matrix.os }})", conclusion: "cancelled"},
				{id: 2, suite: 200, workflow: 7, event: "pull_request", name: "test (linux)", conclusion: "success"},
			},
			wantStatus: "success",
			want:       []checkRow{{"test (linux)", "success"}},
		},
		{
			name: "a cancelled run does not hide the failure of the run before it",
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "failure"},
				{id: 2, suite: 200, workflow: 7, event: "pull_request", name: "test", conclusion: "cancelled"},
				{id: 3, suite: 300, workflow: 7, event: "pull_request", name: "lint", conclusion: "success"},
			},
			wantStatus: "failure",
			want:       []checkRow{{"lint", "success"}, {"test", "failure"}},
		},
		{
			name: "a completed job without a conclusion is still running",
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: ""},
				{id: 2, suite: 200, workflow: 8, event: "pull_request", name: "lint", conclusion: "success"},
			},
			wantStatus: "pending",
			want:       []checkRow{{"lint", "success"}, {"test", ""}},
		},
		{
			name:    "without workflow access an older failure may belong to another workflow",
			refused: true,
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "failure"},
				{id: 2, suite: 200, workflow: 8, event: "pull_request", name: "test", conclusion: "success"},
			},
			wantStatus: "failure",
			want:       []checkRow{{"test", "failure"}, {"test", "success"}},
		},
		{
			name:    "without workflow access an older running job stays visible next to a newer pass",
			refused: true,
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: ""},
				{id: 2, suite: 200, workflow: 8, event: "pull_request", name: "test", conclusion: "success"},
			},
			wantStatus: "pending",
			want:       []checkRow{{"test", ""}, {"test", "success"}},
		},
		{
			name:    "without workflow access an older failure stays visible in reversed response order",
			refused: true,
			jobs: []actionsJob{
				{id: 2, suite: 200, workflow: 8, event: "pull_request", name: "test", conclusion: "success"},
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "failure"},
			},
			wantStatus: "failure",
			want:       []checkRow{{"test", "failure"}, {"test", "success"}},
		},
		{
			name:    "without workflow access an older queued or in-progress job stays visible next to a newer pass",
			refused: true,
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", status: "queued"},
				{id: 2, suite: 150, workflow: 8, event: "pull_request", name: "test", status: "in_progress"},
				{id: 3, suite: 200, workflow: 9, event: "pull_request", name: "test", conclusion: "success"},
			},
			wantStatus: "pending",
			want:       []checkRow{{"test", ""}, {"test", ""}, {"test", "success"}},
		},
		{
			name:    "without workflow access a newer suite still replaces what passed or was cancelled",
			refused: true,
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "cancelled"},
				{id: 2, suite: 200, workflow: 7, event: "pull_request", name: "test", conclusion: "success"},
				{id: 3, suite: 300, workflow: 7, event: "pull_request", name: "test", conclusion: "success"},
			},
			wantStatus: "success",
			want:       []checkRow{{"test", "success"}},
		},
		{
			name:    "without workflow access a rerun in the same suite replaces the failure",
			refused: true,
			jobs: []actionsJob{
				{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "failure"},
				{id: 2, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "success"},
			},
			wantStatus: "success",
			want:       []checkRow{{"test", "success"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Run("REST", func(t *testing.T) {
				syncer, repo, repoID := seedBlockingChecksMR(t, restClientFor(tt.jobs, tt.refused), "")

				warnings, err := syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)

				require.NoError(t, err)
				assert.Empty(t, warnings)
				status, rows := storedCheckRows(t, syncer.db, repoID)
				assert.Equal(t, tt.wantStatus, status)
				assert.ElementsMatch(t, tt.want, rows)
			})
			t.Run("GraphQL", func(t *testing.T) {
				syncer, repo, repoID := seedBlockingChecksMR(t, &mockClient{}, "")
				refused := ""
				if tt.refused {
					refused = "repo"
				}
				fetcher, _ := bulkFetcher(t, tt.jobs, refused)
				result, err := fetcher.FetchRepoPRs(t.Context(), "owner", "repo", false)
				require.NoError(t, err)
				require.Len(t, result.PullRequests, 1)
				result.PullRequests[0].PR.Base.Ref = new("release/1.x")

				err = syncer.syncOpenMRFromBulk(t.Context(), repo, repoID,
					snapshotRevisions(t, syncer.db, repoID, db.ArchiveItemTypeMergeRequest), time.Now(),
					&result.PullRequests[0], false)

				require.NoError(t, err)
				status, rows := storedCheckRows(t, syncer.db, repoID)
				assert.Equal(t, tt.wantStatus, status)
				assert.ElementsMatch(t, tt.want, rows)
			})
		})
	}
}

// A credential without Actions read access must keep its bulk reads, and one
// repository's refusal must not cost another repository its workflow runs.
func TestBulkReadStopsAskingOnlyTheRepositoryThatRefusedWorkflowRuns(t *testing.T) {
	fetcher, asked := bulkFetcher(t, nil, "private")
	read := func(result *RepoBulkResult, err error) {
		t.Helper()
		require.NoError(t, err)
		require.Len(t, result.PullRequests, 1)
	}

	read(fetcher.FetchRepoPRs(t.Context(), "owner", "private", false))
	read(fetcher.FetchRepoPRs(t.Context(), "owner", "public", false))
	read(fetcher.FetchRepoPRsByID(t.Context(), "owner", "public", []string{"PR_1"}, false))
	read(fetcher.FetchRepoPRs(t.Context(), "owner", "private", false))

	assert.Equal(t, []bool{true, false, true, true, false}, *asked)
}

// Once a REST read succeeds with workflow runs after an earlier GraphQL
// refusal, the next bulk refresh asks for workflow runs again so a replaced
// failure is not resurrected on the same commit.
func TestRESTWorkflowRunReadClearsCachedBulkRefusal(t *testing.T) {
	jobs := []actionsJob{
		{id: 1, suite: 100, workflow: 7, event: "pull_request", name: "test", conclusion: "failure"},
		{id: 2, suite: 200, workflow: 7, event: "pull_request", name: "test", conclusion: "success"},
	}
	var refuseBulk bool
	refuseBulk = true
	asked := []bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Query     string
			Variables struct {
				WorkflowRuns bool
			}
		}
		if err := json.Unmarshal(body, &request, json.MatchCaseInsensitiveNames(true)); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(request.Query, "pullRequests(") {
			_, _ = w.Write([]byte(`{"data":{"repository":{"mergeQueue":null}}}`))
			return
		}
		asked = append(asked, request.Variables.WorkflowRuns)
		if request.Variables.WorkflowRuns && refuseBulk {
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`))
			return
		}
		node := graphQLPRNode(blockingChecksHead, "MERGEABLE", "", fmt.Sprintf(
			`{"contexts":{"nodes":[%s],"pageInfo":{"hasNextPage":false}}}`,
			checkContextNodes(jobs, request.Variables.WorkflowRuns)))
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequests":{"totalCount":1,"nodes":[%s],`+
			`"pageInfo":{"hasNextPage":false,"endCursor":""}}}}}`, node)
	}))
	t.Cleanup(srv.Close)

	fetcher := NewGraphQLFetcherWithClient(githubv4.NewEnterpriseClient(srv.URL, srv.Client()), nil)
	syncer, repo, repoID := seedBlockingChecksMR(t, restClientFor(jobs, false), "")
	syncer.SetFetchers(map[string]*GraphQLFetcher{"github.com": fetcher})

	// Initial bulk read gets refused and caches the refusal.
	result, err := fetcher.FetchRepoPRs(t.Context(), "owner", "repo", false)
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 1)
	result.PullRequests[0].PR.Base.Ref = new("release/1.x")
	t0 := time.Date(2026, 4, 28, 12, 0, 0, 0, time.UTC)
	require.NoError(t, syncer.syncOpenMRFromBulk(t.Context(), repo, repoID,
		snapshotRevisions(t, syncer.db, repoID, db.ArchiveItemTypeMergeRequest), t0, &result.PullRequests[0], false))
	status, _ := storedCheckRows(t, syncer.db, repoID)
	assert.Equal(t, "failure", status)

	// Access returns: REST sees workflow runs, collapses the replaced failure to success,
	// and clears the cached GraphQL refusal.
	refuseBulk = false
	syncer.SetClock(func() time.Time { return t0.Add(time.Minute) })
	_, err = syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)
	require.NoError(t, err)
	status, rows := storedCheckRows(t, syncer.db, repoID)
	assert.Equal(t, "success", status)
	assert.Equal(t, []checkRow{{"test", "success"}}, rows)

	// Next bulk refresh asks for workflow runs again and stays green.
	result, err = fetcher.FetchRepoPRs(t.Context(), "owner", "repo", false)
	require.NoError(t, err)
	require.Len(t, result.PullRequests, 1)
	result.PullRequests[0].PR.Base.Ref = new("release/1.x")
	require.NoError(t, syncer.syncOpenMRFromBulk(t.Context(), repo, repoID,
		snapshotRevisions(t, syncer.db, repoID, db.ArchiveItemTypeMergeRequest), t0.Add(2*time.Minute), &result.PullRequests[0], false))
	status, rows = storedCheckRows(t, syncer.db, repoID)
	assert.Equal(t, "success", status)
	assert.Equal(t, []checkRow{{"test", "success"}}, rows)
	assert.Equal(t, []bool{true, false, true}, asked)
}

// A commit status can carry any name, so one named after a missing required
// workflow must not count as that workflow's run.
func TestBulkRollupKeepsAMissingRequiredWorkflowWhenAStatusSharesItsPath(t *testing.T) {
	assert := assert.New(t)
	const gate = ".github/workflows/gate.yml"
	mock := &mockClient{
		checkRuns: passingBuildRun(),
		getRequiredChecksFn: func(context.Context, string, string, string) (platformgithub.RequiredChecks, error) {
			return platformgithub.RequiredChecks{WorkflowPaths: []string{gate}}, nil
		},
	}
	syncer, repo, repoID := seedBlockingChecksMR(t, mock, "")
	_, err := syncer.RefreshMRCIStatusOnProvider(t.Context(), repo, repoID, 1, blockingChecksHead)
	require.NoError(t, err)
	now := time.Date(2026, 4, 28, 13, 0, 0, 0, time.UTC)
	bulk := bulkRollupPR(now, blockingChecksHead)
	bulk.Statuses = []*gh.RepoStatus{{Context: new(gate), State: new("success")}}

	err = syncer.syncOpenMRFromBulk(t.Context(), repo, repoID,
		snapshotRevisions(t, syncer.db, repoID, db.ArchiveItemTypeMergeRequest), syncer.nowUTC(), bulk, false)

	require.NoError(t, err)
	mr, err := syncer.db.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 1)
	require.NoError(t, err)
	assert.Equal("pending", mr.CIStatus)
	var checks []db.CICheck
	require.NoError(t, json.Unmarshal([]byte(mr.CIChecksJSON), &checks))
	assert.ElementsMatch([]db.CICheck{
		{Name: "build", Status: "completed", Conclusion: "success"},
		{Name: gate, Status: "completed", Conclusion: "success", App: gate},
		{Name: gate, Status: "expected", App: "GitHub Actions", Required: true, Origin: "required_rule"},
	}, checks)
}
