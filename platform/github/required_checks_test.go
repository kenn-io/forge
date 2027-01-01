package github

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func requiredChecksClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := newEnterpriseGHClient(server.Client(), server.URL+"/", server.URL+"/")
	require.NoError(t, err)
	return &Client{gh: client, rateTracker: &workflowRateObserver{}}
}

// The payloads follow live responses from both endpoints: a ruleset requiring a
// context and a workflow, and a protection summary in its enabled shape.
func TestGetRequiredChecksCombinesRulesetsAndBranchProtection(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	client := requiredChecksClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v3/repos/acme/widgets/rules/branches/release%2F1.x":
			_, _ = w.Write([]byte(`[
				{"type":"workflows","ruleset_source":"acme","ruleset_source_type":"Organization","ruleset_id":1,
				 "parameters":{"do_not_enforce_on_create":false,"workflows":[{"path":".github/workflows/gate.yml","ref":"refs/tags/v1","repository_id":7}]}},
				{"type":"required_status_checks","ruleset_source":"acme/widgets","ruleset_source_type":"Repository","ruleset_id":2,
				 "parameters":{"do_not_enforce_on_create":false,"strict_required_status_checks_policy":false,
				  "required_status_checks":[{"context":"deploy-gate","integration_id":42},{"context":"shared"}]}}
			]`))
		case "/api/v3/repos/acme/widgets/branches/release%2F1.x":
			_, _ = w.Write([]byte(`{"name":"release/1.x","protected":true,"protection":{"enabled":true,
				"required_status_checks":{"enforcement_level":"non_admins","contexts":["build","shared"],
				"checks":[{"context":"build","app_id":null},{"context":"shared","app_id":null}]}}}`))
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	})

	required, err := client.GetRequiredChecks(t.Context(), "acme", "widgets", "release/1.x")

	require.NoError(err)
	assert.Equal([]string{"build", "deploy-gate", "shared"}, required.Contexts)
	assert.Equal([]string{".github/workflows/gate.yml"}, required.WorkflowPaths)
	assert.True(required.RulesetsComplete)
	assert.False(required.ProtectionComplete, "protected branch summary without required_linear_history leaves linear history unknown")
	assert.False(required.ForbidMergeCommit)
	assert.False(required.ForbidSquashMerge)
	assert.False(required.ForbidRebaseMerge)
}

func TestGetRequiredChecksReadsBranchMergeMethodRules(t *testing.T) {
	t.Run("ruleset allowed_merge_methods restricts to squash", func(t *testing.T) {
		assert := assert.New(t)
		client := requiredChecksClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v3/repos/acme/widgets/rules/branches/dev" {
				_, _ = w.Write([]byte(`[
					{"type":"pull_request","ruleset_id":1,"parameters":{"allowed_merge_methods":["squash"]}}
				]`))
				return
			}
			_, _ = w.Write([]byte(`{"name":"dev"}`))
		})

		required, err := client.GetRequiredChecks(t.Context(), "acme", "widgets", "dev")
		require.NoError(t, err)
		assert.True(required.RulesetsComplete)
		assert.True(required.ProtectionComplete)
		assert.True(required.ForbidMergeCommit)
		assert.False(required.ForbidSquashMerge)
		assert.True(required.ForbidRebaseMerge)
	})

	t.Run("multiple pull_request rules intersect allowed_merge_methods", func(t *testing.T) {
		assert := assert.New(t)
		client := requiredChecksClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v3/repos/acme/widgets/rules/branches/dev" {
				_, _ = w.Write([]byte(`[
					{"type":"pull_request","ruleset_id":1,"parameters":{"allowed_merge_methods":["merge","squash"]}},
					{"type":"pull_request","ruleset_id":2,"parameters":{"allowed_merge_methods":["squash","rebase"]}}
				]`))
				return
			}
			_, _ = w.Write([]byte(`{"name":"dev"}`))
		})

		required, err := client.GetRequiredChecks(t.Context(), "acme", "widgets", "dev")
		require.NoError(t, err)
		assert.True(required.ForbidMergeCommit)
		assert.False(required.ForbidSquashMerge)
		assert.True(required.ForbidRebaseMerge)
	})

	t.Run("required_linear_history ruleset forbids merge commits", func(t *testing.T) {
		assert := assert.New(t)
		client := requiredChecksClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v3/repos/acme/widgets/rules/branches/main" {
				_, _ = w.Write([]byte(`[{"type":"required_linear_history","ruleset_id":1}]`))
				return
			}
			_, _ = w.Write([]byte(`{"name":"main"}`))
		})

		required, err := client.GetRequiredChecks(t.Context(), "acme", "widgets", "main")
		require.NoError(t, err)
		assert.True(required.RulesetsComplete)
		assert.True(required.ProtectionComplete)
		assert.True(required.ForbidMergeCommit)
		assert.False(required.ForbidSquashMerge)
		assert.False(required.ForbidRebaseMerge)
	})

	t.Run("classic branch protection linear history forbids merge commits", func(t *testing.T) {
		assert := assert.New(t)
		client := requiredChecksClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v3/repos/acme/widgets/rules/branches/main" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"name":"main","protected":true,"protection":{"required_linear_history":{"enabled":true}}}`))
		})

		required, err := client.GetRequiredChecks(t.Context(), "acme", "widgets", "main")
		require.NoError(t, err)
		assert.False(required.RulesetsComplete, "refused rulesets must not claim complete rulesets")
		assert.True(required.ProtectionComplete)
		assert.True(required.ForbidMergeCommit)
		assert.False(required.ForbidSquashMerge)
		assert.False(required.ForbidRebaseMerge)
	})

	t.Run("readable rulesets with refused classic branch protection leaves protection incomplete", func(t *testing.T) {
		assert := assert.New(t)
		client := requiredChecksClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v3/repos/acme/widgets/rules/branches/main" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			w.WriteHeader(http.StatusForbidden)
		})

		required, err := client.GetRequiredChecks(t.Context(), "acme", "widgets", "main")
		require.NoError(t, err)
		assert.True(required.RulesetsComplete)
		assert.False(required.ProtectionComplete, "refused branch protection must not claim complete linear-history observation")
		assert.False(required.ForbidMergeCommit)
	})

	t.Run("protected branch summary omitting required_linear_history leaves protection incomplete", func(t *testing.T) {
		assert := assert.New(t)
		client := requiredChecksClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v3/repos/acme/widgets/rules/branches/main" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`{"name":"main","protected":true,"protection":{"enabled":true}}`))
		})

		required, err := client.GetRequiredChecks(t.Context(), "acme", "widgets", "main")
		require.NoError(t, err)
		assert.True(required.RulesetsComplete)
		assert.False(required.ProtectionComplete)
		assert.False(required.ForbidMergeCommit)
	})
}

// Rulesets can require files of one path from several repositories, and several
// rulesets can require the same file.
func TestGetRequiredChecksCountsAWorkflowOncePerDefiningRepository(t *testing.T) {
	client := requiredChecksClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/repos/acme/widgets/rules/branches/main" {
			_, _ = w.Write([]byte(`{"name":"main"}`))
			return
		}
		_, _ = w.Write([]byte(`[
			{"type":"workflows","ruleset_id":1,"parameters":{"workflows":[
				{"path":".github/workflows/gate.yml","ref":"refs/heads/main","repository_id":7},
				{"path":".github/workflows/gate.yml","ref":"refs/heads/main","repository_id":8}]}},
			{"type":"workflows","ruleset_id":2,"parameters":{"workflows":[
				{"path":".github/workflows/gate.yml","ref":"refs/heads/main","repository_id":7}]}}
		]`))
	})

	required, err := client.GetRequiredChecks(t.Context(), "acme", "widgets", "main")

	require.NoError(t, err)
	assert.Equal(t, []string{".github/workflows/gate.yml", ".github/workflows/gate.yml"}, required.WorkflowPaths)
}

func TestGetRequiredChecksTreatsARefusedSourceAsUnknown(t *testing.T) {
	require := require.New(t)
	client := requiredChecksClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/repos/acme/widgets/rules/branches/main" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"name":"main","protection":{"required_status_checks":{"contexts":["build"],"checks":[]}}}`))
	})

	required, err := client.GetRequiredChecks(t.Context(), "acme", "widgets", "main")

	require.NoError(err)
	assert.Equal(t, []string{"build"}, required.Contexts)
}

func TestGetRequiredChecksFailsOnAServerError(t *testing.T) {
	client := requiredChecksClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})

	_, err := client.GetRequiredChecks(t.Context(), "acme", "widgets", "main")

	require.Error(t, err)
}

func TestWithBlockingChecks(t *testing.T) {
	passing := func() []platform.CICheck {
		return []platform.CICheck{{Name: "build", Status: "completed", Conclusion: "success"}}
	}
	// The external check names no suite, which must not link it to a workflow run
	// that names none either.
	checkRuns := []*gh.CheckRun{
		{Name: new("build"), CheckSuite: &gh.CheckSuite{ID: new(int64(100))}},
		{Name: new("build")},
	}
	workflowRun := func(id, workflowID, suiteID int64, event, name, path, conclusion string) *gh.WorkflowRun {
		return &gh.WorkflowRun{
			ID: &id, WorkflowID: &workflowID, CheckSuiteID: &suiteID, Event: &event,
			Name: &name, Path: &path, Status: new("completed"), Conclusion: &conclusion,
			HTMLURL: new("https://example.test/runs/1"),
		}
	}

	// Live runs name no defining repository; only the workflow URL tells a run that
	// a ruleset enforces from one of the repository's own workflow files.
	workflowAt := func(kind string, run *gh.WorkflowRun) *gh.WorkflowRun {
		run.WorkflowURL = new("https://api.github.com/repos/acme/widgets/actions/" + kind + "/20")
		return run
	}

	type row struct {
		Name, Status, Conclusion, Origin string
		Required                         bool
	}
	tests := []struct {
		name string
		// deploy is the conclusion of a second job in the build's suite, if any.
		deploy string
		// superseded drops the deploy job from the current checks, as a later
		// attempt of it would.
		superseded bool
		required   RequiredChecks
		runs       []*gh.WorkflowRun
		want       []row
	}{
		{
			name:     "required check that never reported",
			required: RequiredChecks{Contexts: []string{"deploy-gate"}},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "deploy-gate", Status: "expected", Origin: "required_rule", Required: true},
			},
		},
		{
			name:     "every required check passing adds nothing",
			required: RequiredChecks{Contexts: []string{"build"}},
			runs:     []*gh.WorkflowRun{workflowRun(1, 10, 100, "pull_request", "CI", ".github/workflows/ci.yml", "success")},
			want:     []row{{Name: "build", Status: "completed", Conclusion: "success", Required: true}},
		},
		{
			name: "run that failed at startup",
			runs: []*gh.WorkflowRun{workflowRun(2, 20, 200, "pull_request_target", "Gate", ".github/workflows/gate.yml", "startup_failure")},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "Gate", Status: "completed", Conclusion: "startup_failure", Origin: "workflow_run"},
			},
		},
		{
			name: "invalid workflow file fails with no check",
			runs: []*gh.WorkflowRun{workflowRun(3, 30, 300, "pull_request", ".github/workflows/bad.yml", ".github/workflows/bad.yml", "failure")},
			want: []row{
				{Name: ".github/workflows/bad.yml", Status: "completed", Conclusion: "failure", Origin: "workflow_run"},
				{Name: "build", Status: "completed", Conclusion: "success"},
			},
		},
		{
			name:   "failed run whose failed job is already listed adds nothing",
			deploy: "failure",
			runs:   []*gh.WorkflowRun{workflowRun(4, 40, 100, "pull_request", "CI", ".github/workflows/ci.yml", "failure")},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "deploy", Status: "completed", Conclusion: "failure"},
			},
		},
		{
			name: "a later run of the same workflow and trigger replaces the failure",
			runs: []*gh.WorkflowRun{
				workflowRun(6, 20, 601, "pull_request", "Gate", ".github/workflows/gate.yml", "success"),
				workflowRun(5, 20, 500, "pull_request", "Gate", ".github/workflows/gate.yml", "startup_failure"),
			},
			want: []row{{Name: "build", Status: "completed", Conclusion: "success"}},
		},
		{
			name: "repeated failures of one workflow list one entry",
			runs: []*gh.WorkflowRun{
				workflowRun(7, 20, 700, "pull_request_target", "Gate", ".github/workflows/gate.yml", "startup_failure"),
				workflowRun(8, 20, 800, "pull_request_target", "Gate", ".github/workflows/gate.yml", "startup_failure"),
			},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "Gate", Status: "completed", Conclusion: "startup_failure", Origin: "workflow_run"},
			},
		},
		{
			name: "cancelled run is not a failure",
			runs: []*gh.WorkflowRun{workflowRun(9, 20, 900, "pull_request", "Gate", ".github/workflows/gate.yml", "cancelled")},
			want: []row{{Name: "build", Status: "completed", Conclusion: "success"}},
		},
		{
			name:     "required workflow with no run",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			want: []row{
				{Name: ".github/workflows/gate.yml", Status: "expected", Origin: "required_rule", Required: true},
				{Name: "build", Status: "completed", Conclusion: "success"},
			},
		},
		{
			name:     "required workflow that failed at startup is required",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			runs:     []*gh.WorkflowRun{workflowRun(10, 20, 1000, "pull_request", "Gate", ".github/workflows/gate.yml", "startup_failure")},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "Gate", Status: "completed", Conclusion: "startup_failure", Origin: "workflow_run", Required: true},
			},
		},
		{
			name:     "cancelled required workflow is listed as failed",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			runs:     []*gh.WorkflowRun{workflowRun(12, 20, 1200, "pull_request", "Gate", ".github/workflows/gate.yml", "cancelled")},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "Gate", Status: "completed", Conclusion: "cancelled", Origin: "workflow_run", Required: true},
			},
		},
		{
			name:     "queued required workflow is listed as pending",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			runs: []*gh.WorkflowRun{{
				ID: new(int64(13)), WorkflowID: new(int64(20)), CheckSuiteID: new(int64(1300)), Event: new("pull_request"),
				Name: new("Gate"), Path: new(".github/workflows/gate.yml"), Status: new("queued"),
			}},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "Gate", Status: "queued", Origin: "workflow_run", Required: true},
			},
		},
		{
			name:     "queued required workflow without a suite ID is listed as pending",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			runs: []*gh.WorkflowRun{{
				ID: new(int64(13)), WorkflowID: new(int64(20)), Event: new("pull_request"),
				Name: new("Gate"), Path: new(".github/workflows/gate.yml"), Status: new("queued"),
			}},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "Gate", Status: "queued", Origin: "workflow_run", Required: true},
			},
		},
		{
			name:     "required workflow that passed without a suite ID adds nothing",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			runs: []*gh.WorkflowRun{{
				ID: new(int64(13)), WorkflowID: new(int64(20)), Event: new("pull_request"),
				Name: new("Gate"), Path: new(".github/workflows/gate.yml"), Status: new("completed"), Conclusion: new("success"),
			}},
			want: []row{{Name: "build", Status: "completed", Conclusion: "success"}},
		},
		{
			name: "run that failed at startup without a suite ID",
			runs: []*gh.WorkflowRun{{
				ID: new(int64(13)), WorkflowID: new(int64(20)), Event: new("pull_request"),
				Name: new("Gate"), Path: new(".github/workflows/gate.yml"), Status: new("completed"), Conclusion: new("startup_failure"),
			}},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "Gate", Status: "completed", Conclusion: "startup_failure", Origin: "workflow_run"},
			},
		},
		{
			name:     "completed required workflow without a conclusion is still running",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			runs:     []*gh.WorkflowRun{workflowRun(18, 20, 1800, "pull_request", "Gate", ".github/workflows/gate.yml", "")},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "Gate", Status: "in_progress", Origin: "workflow_run", Required: true},
			},
		},
		{
			name:     "required workflow still running after one of its jobs passed is pending",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/ci.yml"}},
			runs: []*gh.WorkflowRun{{
				ID: new(int64(19)), WorkflowID: new(int64(10)), CheckSuiteID: new(int64(100)), Event: new("pull_request"),
				Name: new("CI"), Path: new(".github/workflows/ci.yml"), Status: new("in_progress"),
			}},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "CI", Status: "in_progress", Origin: "workflow_run", Required: true},
			},
		},
		{
			name:     "required workflow cancelled after one of its jobs passed is listed",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/ci.yml"}},
			runs:     []*gh.WorkflowRun{workflowRun(19, 10, 100, "pull_request", "CI", ".github/workflows/ci.yml", "cancelled")},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "CI", Status: "completed", Conclusion: "cancelled", Origin: "workflow_run", Required: true},
			},
		},
		{
			name:     "cancelled required workflow whose cancelled job is listed adds nothing",
			deploy:   "cancelled",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/ci.yml"}},
			runs:     []*gh.WorkflowRun{workflowRun(19, 10, 100, "pull_request", "CI", ".github/workflows/ci.yml", "cancelled")},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "deploy", Status: "completed", Conclusion: "cancelled"},
			},
		},
		{
			name:     "failed required workflow with only passing jobs is listed",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/ci.yml"}},
			runs:     []*gh.WorkflowRun{workflowRun(19, 10, 100, "pull_request", "CI", ".github/workflows/ci.yml", "failure")},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "CI", Status: "completed", Conclusion: "failure", Origin: "workflow_run", Required: true},
			},
		},
		{
			name:       "failed required workflow whose failed job is no longer current is listed",
			deploy:     "failure",
			superseded: true,
			required:   RequiredChecks{WorkflowPaths: []string{".github/workflows/ci.yml"}},
			runs:       []*gh.WorkflowRun{workflowRun(19, 10, 100, "pull_request", "CI", ".github/workflows/ci.yml", "failure")},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "CI", Status: "completed", Conclusion: "failure", Origin: "workflow_run", Required: true},
			},
		},
		{
			name:     "required workflow still running after one of its jobs failed stays listed",
			deploy:   "failure",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/ci.yml"}},
			runs: []*gh.WorkflowRun{{
				ID: new(int64(19)), WorkflowID: new(int64(10)), CheckSuiteID: new(int64(100)), Event: new("pull_request"),
				Name: new("CI"), Path: new(".github/workflows/ci.yml"), Status: new("in_progress"),
			}},
			want: []row{
				{Name: "build", Status: "completed", Conclusion: "success"},
				{Name: "CI", Status: "in_progress", Origin: "workflow_run", Required: true},
				{Name: "deploy", Status: "completed", Conclusion: "failure"},
			},
		},
		{
			name: "queued optional workflow adds nothing",
			runs: []*gh.WorkflowRun{{
				ID: new(int64(14)), WorkflowID: new(int64(20)), CheckSuiteID: new(int64(1400)), Event: new("pull_request"),
				Name: new("Gate"), Path: new(".github/workflows/gate.yml"), Status: new("queued"),
			}},
			want: []row{{Name: "build", Status: "completed", Conclusion: "success"}},
		},
		{
			name:     "required workflow that passed with no check adds nothing",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			runs:     []*gh.WorkflowRun{workflowRun(15, 20, 1500, "pull_request", "Gate", ".github/workflows/gate.yml", "success")},
			want:     []row{{Name: "build", Status: "completed", Conclusion: "success"}},
		},
		{
			name:     "required workflow from another repository adds nothing once it passed",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			runs: []*gh.WorkflowRun{workflowRun(
				16, 20, 1600, "pull_request", "Gate", "octo-org/policy/.github/workflows/gate.yml@refs/heads/main", "success",
			)},
			want: []row{{Name: "build", Status: "completed", Conclusion: "success"}},
		},
		{
			name:     "a run from one repository does not satisfy the same path required from another",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml", ".github/workflows/gate.yml"}},
			runs: []*gh.WorkflowRun{
				workflowAt("required_workflows", workflowRun(20, 20, 2000, "pull_request", "Gate", ".github/workflows/gate.yml", "success")),
				workflowAt("required_workflows", workflowRun(21, 20, 2100, "merge_group", "Gate", ".github/workflows/gate.yml", "success")),
			},
			want: []row{
				{Name: ".github/workflows/gate.yml", Status: "expected", Origin: "required_rule", Required: true},
				{Name: "build", Status: "completed", Conclusion: "success"},
			},
		},
		{
			name:     "the same path required from two repositories adds nothing once both passed",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml", ".github/workflows/gate.yml"}},
			runs: []*gh.WorkflowRun{
				workflowAt("required_workflows", workflowRun(20, 20, 2000, "pull_request", "Gate", ".github/workflows/gate.yml", "success")),
				workflowAt("required_workflows", workflowRun(21, 21, 2100, "pull_request", "Gate", ".github/workflows/gate.yml", "success")),
			},
			want: []row{{Name: "build", Status: "completed", Conclusion: "success"}},
		},
		{
			name:     "the repository's own workflow does not satisfy a rule that requires the same path",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			runs: []*gh.WorkflowRun{
				workflowAt("workflows", workflowRun(22, 22, 2200, "pull_request", "Gate", ".github/workflows/gate.yml", "success")),
			},
			want: []row{
				{Name: ".github/workflows/gate.yml", Status: "expected", Origin: "required_rule", Required: true},
				{Name: "build", Status: "completed", Conclusion: "success"},
			},
		},
		{
			name:     "a run on another server satisfies the rule, because its workflow URL proves nothing",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml"}},
			runs: []*gh.WorkflowRun{func() *gh.WorkflowRun {
				run := workflowRun(23, 23, 2300, "pull_request", "Gate", ".github/workflows/gate.yml", "success")
				run.WorkflowURL = new("https://ghe.example.com/api/v3/repos/acme/widgets/actions/workflows/23")
				return run
			}()},
			want: []row{{Name: "build", Status: "completed", Conclusion: "success"}},
		},
		{
			name:     "required workflow whose file name contains .yml@ adds nothing once it passed",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/gate.yml@v2.yml"}},
			runs: []*gh.WorkflowRun{workflowRun(
				17, 20, 1700, "pull_request", "Gate", ".github/workflows/gate.yml@v2.yml@main", "success",
			)},
			want: []row{{Name: "build", Status: "completed", Conclusion: "success"}},
		},
		{
			name:     "required workflow that ran adds nothing",
			required: RequiredChecks{WorkflowPaths: []string{".github/workflows/ci.yml"}},
			runs:     []*gh.WorkflowRun{workflowRun(11, 10, 100, "pull_request", "CI", ".github/workflows/ci.yml", "success")},
			want:     []row{{Name: "build", Status: "completed", Conclusion: "success"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checks, runs := passing(), checkRuns
			if tt.deploy != "" {
				runs = append(slices.Clone(runs), &gh.CheckRun{
					ID: new(int64(7)), Name: new("deploy"), Status: new("completed"), Conclusion: &tt.deploy,
					CheckSuite: &gh.CheckSuite{ID: new(int64(100))},
				})
				if !tt.superseded {
					checks = append(checks, platform.CICheck{PlatformID: 7, Name: "deploy", Status: "completed", Conclusion: tt.deploy})
				}
			}
			got := WithBlockingChecks(checks, runs, tt.required, tt.runs)
			rows := make([]row, 0, len(got))
			for _, check := range got {
				rows = append(rows, row{check.Name, check.Status, check.Conclusion, check.Origin, check.Required})
			}
			assert.Equal(t, tt.want, rows)
		})
	}
}

// A run's path is GitHub's full workflow path; a rule names the file only.
func TestWorkflowFilePath(t *testing.T) {
	for fullPath, want := range map[string]string{
		".github/workflows/gate.yml":                                  ".github/workflows/gate.yml",
		".github/workflows/gate@v2.yml":                               ".github/workflows/gate@v2.yml",
		".github/workflows/gate.yml@main":                             ".github/workflows/gate.yml",
		"octo-org/policy/.github/workflows/gate.yaml@refs/heads/main": ".github/workflows/gate.yaml",
		".github/workflows/gate.yaml@release.yml@v1":                  ".github/workflows/gate.yaml",
		"octo-org/.github/.github/workflows/gate.yml@release@v1":      ".github/workflows/gate.yml",
	} {
		assert.Equal(t, want, workflowFilePath(fullPath), fullPath)
	}
}

// The cases follow a live commit where a concurrency group cancelled the first
// run of each workflow one second after it started, before its matrix expanded.
func TestWithoutReplacedRuns(t *testing.T) {
	checkRun := func(name string, suiteID int64) *gh.CheckRun {
		return &gh.CheckRun{Name: new(name), CheckSuite: &gh.CheckSuite{ID: new(suiteID)}}
	}
	workflowRun := func(id, workflowID, suiteID int64, event, conclusion string) *gh.WorkflowRun {
		return &gh.WorkflowRun{
			ID: &id, WorkflowID: &workflowID, CheckSuiteID: &suiteID, Event: &event,
			Status: new("completed"), Conclusion: &conclusion,
		}
	}
	commit := []*gh.CheckRun{
		checkRun("e2e (${{ matrix.browser }})", 100),
		checkRun("e2e (chromium)", 200),
		checkRun("external-ci", 0),
	}
	tests := []struct {
		name      string
		checkRuns []*gh.CheckRun // nil means commit
		runs      []*gh.WorkflowRun
		want      []string
	}{
		{
			name: "a cancelled run that a later run replaced",
			runs: []*gh.WorkflowRun{
				workflowRun(1, 10, 100, "pull_request", "cancelled"),
				workflowRun(2, 10, 200, "pull_request", "success"),
			},
			want: []string{"e2e (chromium)", "external-ci"},
		},
		{
			name: "a later run that is still in progress replaces it too",
			runs: []*gh.WorkflowRun{
				workflowRun(1, 10, 100, "pull_request", "cancelled"),
				{
					ID: new(int64(2)), WorkflowID: new(int64(10)), CheckSuiteID: new(int64(200)),
					Event: new("pull_request"), Status: new("in_progress"),
				},
			},
			want: []string{"e2e (chromium)", "external-ci"},
		},
		{
			name: "the latest run stays even when it was cancelled",
			runs: []*gh.WorkflowRun{
				workflowRun(1, 10, 100, "pull_request", "cancelled"),
			},
			want: []string{"e2e (${{ matrix.browser }})", "e2e (chromium)", "external-ci"},
		},
		{
			name: "a failed earlier run stays because its failure may still apply",
			runs: []*gh.WorkflowRun{
				workflowRun(1, 10, 100, "pull_request", "failure"),
				workflowRun(2, 10, 200, "pull_request", "success"),
			},
			want: []string{"e2e (${{ matrix.browser }})", "e2e (chromium)", "external-ci"},
		},
		{
			name:      "a cancelled run does not take an earlier failure of the same job with it",
			checkRuns: []*gh.CheckRun{checkRun("test", 100), checkRun("test", 200), checkRun("lint", 300)},
			runs: []*gh.WorkflowRun{
				workflowRun(1, 10, 100, "pull_request", "failure"),
				workflowRun(2, 10, 200, "pull_request", "cancelled"),
				workflowRun(3, 10, 300, "pull_request", "success"),
			},
			want: []string{"test", "lint"},
		},
		{
			name: "a run of another trigger does not replace it",
			runs: []*gh.WorkflowRun{
				workflowRun(1, 10, 100, "pull_request", "cancelled"),
				workflowRun(2, 10, 200, "push", "success"),
			},
			want: []string{"e2e (${{ matrix.browser }})", "e2e (chromium)", "external-ci"},
		},
		{
			name: "a run of another workflow does not replace it",
			runs: []*gh.WorkflowRun{
				workflowRun(1, 10, 100, "pull_request", "cancelled"),
				workflowRun(2, 11, 200, "pull_request", "success"),
			},
			want: []string{"e2e (${{ matrix.browser }})", "e2e (chromium)", "external-ci"},
		},
		{
			name: "unknown workflow runs leave every check",
			want: []string{"e2e (${{ matrix.browser }})", "e2e (chromium)", "external-ci"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkRuns := tt.checkRuns
			if checkRuns == nil {
				checkRuns = commit
			}
			got := WithoutReplacedRuns(checkRuns, tt.runs)
			names := make([]string, 0, len(got))
			for _, run := range got {
				names = append(names, run.GetName())
			}
			assert.Equal(t, tt.want, names)
		})
	}
}
