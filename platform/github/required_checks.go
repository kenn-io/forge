package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/platform"
)

// RequiredChecks lists what a branch's rules require before a merge.
type RequiredChecks struct {
	// Contexts are check run names or commit status contexts.
	Contexts []string
	// WorkflowPaths are workflow files that must run on the pull request. A
	// path repeats once for each repository whose file of that path is required.
	WorkflowPaths []string
}

// ActionsAppName is the app GitHub reports for every GitHub Actions check.
const ActionsAppName = "GitHub Actions"

// GetRequiredChecks reads both places GitHub can require checks: active
// rulesets at any level, and classic branch protection. A credential that may
// not read a source leaves its requirements unknown, and the provider's merge
// state still reports the block.
func (c *Client) GetRequiredChecks(ctx context.Context, owner, repo, branch string) (RequiredChecks, error) {
	var required RequiredChecks
	type workflowFile struct {
		repositoryID int64
		path         string
	}
	workflows := make(map[workflowFile]bool)
	pages, err := collectPages(ctx, func(pageOpts *gh.ListOptions) ([]*gh.BranchRules, *gh.Response, error) {
		page, resp, err := c.gh.Repositories.ListRulesForBranch(ctx, owner, repo, branch, pageOpts)
		if err != nil {
			return nil, resp, fmt.Errorf("listing rules for %s/%s branch %s: %w", owner, repo, branch, err)
		}
		return []*gh.BranchRules{page}, resp, nil
	}, c.trackRate)
	if err != nil && !IsAccessRefusal(err) {
		return RequiredChecks{}, err
	}
	for _, page := range pages {
		for _, rule := range page.RequiredStatusChecks {
			for _, check := range rule.Parameters.RequiredStatusChecks {
				required.Contexts = append(required.Contexts, check.Context)
			}
		}
		for _, rule := range page.Workflows {
			for _, workflow := range rule.Parameters.Workflows {
				file := workflowFile{repositoryID: workflow.GetRepositoryID(), path: workflow.Path}
				if !workflows[file] {
					workflows[file] = true
					required.WorkflowPaths = append(required.WorkflowPaths, workflow.Path)
				}
			}
		}
	}

	protection, err := c.getBranchRequiredStatusChecks(ctx, owner, repo, branch)
	if err != nil && !IsAccessRefusal(err) {
		return RequiredChecks{}, err
	}
	if protection != nil {
		if protection.Contexts != nil {
			required.Contexts = append(required.Contexts, *protection.Contexts...)
		}
		if protection.Checks != nil {
			for _, check := range *protection.Checks {
				required.Contexts = append(required.Contexts, check.Context)
			}
		}
	}

	slices.Sort(required.Contexts)
	required.Contexts = slices.Compact(required.Contexts)
	slices.Sort(required.WorkflowPaths)
	return required, nil
}

// getBranchRequiredStatusChecks reads the protection summary from the branch
// endpoint, which needs only read access; the protection endpoint needs admin.
// It goes through Do because go-github's GetBranch skips error classification.
func (c *Client) getBranchRequiredStatusChecks(
	ctx context.Context, owner, repo, branch string,
) (*gh.RequiredStatusChecks, error) {
	req, err := c.gh.NewRequest(
		ctx, http.MethodGet,
		fmt.Sprintf("repos/%s/%s/branches/%s", owner, repo, url.PathEscape(branch)),
		nil,
	)
	if err != nil {
		return nil, fmt.Errorf("building branch request for %s/%s branch %s: %w", owner, repo, branch, err)
	}
	var result gh.Branch
	resp, err := c.gh.Do(req, &result)
	c.trackRate(resp)
	if err != nil {
		return nil, fmt.Errorf("getting %s/%s branch %s: %w", owner, repo, branch, err)
	}
	if result.Protection == nil {
		return nil, nil
	}
	return result.Protection.RequiredStatusChecks, nil
}

// IsAccessRefusal reports whether GitHub refused a read for this credential,
// as opposed to failing it, so the caller can treat the data as unknown.
func IsAccessRefusal(err error) bool {
	response, ok := errors.AsType[*gh.ErrorResponse](err)
	return ok && response.Response != nil &&
		(response.Response.StatusCode == http.StatusForbidden || response.Response.StatusCode == http.StatusNotFound)
}

// WithBlockingChecks adds the entries a commit's check runs and statuses
// cannot show: required checks that never reported, and failed workflow runs
// that created no check run. It also marks reported checks that are required.
//
// checkRuns are the raw runs behind checks, which link a workflow run to its
// check suite. Matching a required context by name alone is enough here: Forge
// lists the requirement, and GitHub still enforces which app must report it.
func WithBlockingChecks(
	checks []platform.CICheck,
	checkRuns []*gh.CheckRun,
	required RequiredChecks,
	workflowRuns []*gh.WorkflowRun,
) []platform.CICheck {
	reported := make(map[string]bool, len(checks))
	for i := range checks {
		reported[checks[i].Name] = true
		checks[i].Required = slices.Contains(required.Contexts, checks[i].Name)
	}
	for _, context := range required.Contexts {
		if !reported[context] {
			checks = append(checks, platform.CICheck{
				Name:     context,
				Status:   platform.CICheckStatusExpected,
				Required: true,
				Origin:   platform.CICheckOriginRequiredRule,
			})
		}
	}

	suitesWithChecks := make(map[int64]bool, len(checkRuns))
	for _, run := range checkRuns {
		suitesWithChecks[run.GetCheckSuite().GetID()] = true
	}
	ran := make(map[string]map[int64]bool, len(workflowRuns))
	for _, run := range latestWorkflowRuns(workflowRuns) {
		path := requiredWorkflowPath(run.GetPath(), required.WorkflowPaths)
		if ran[path] == nil {
			ran[path] = make(map[int64]bool)
		}
		ran[path][run.GetWorkflowID()] = true
		runRequired := slices.Contains(required.WorkflowPaths, path)
		blocking := workflowRunFailed(run) || (runRequired && workflowRunUnresolved(run))
		if run.GetCheckSuiteID() == 0 || suitesWithChecks[run.GetCheckSuiteID()] || !blocking {
			continue
		}
		name := run.GetName()
		if name == "" {
			name = run.GetPath()
		}
		checks = append(checks, platform.CICheck{
			PlatformID: run.GetID(),
			Name:       name,
			Status:     run.GetStatus(),
			Conclusion: run.GetConclusion(),
			URL:        run.GetHTMLURL(),
			App:        ActionsAppName,
			Required:   runRequired,
			Origin:     platform.CICheckOriginWorkflowRun,
		})
	}
	// A run's path does not name the repository that defines its workflow, but
	// workflows of different repositories have different IDs. Each workflow that
	// ran therefore satisfies one of the repositories that require its path.
	outstanding := make(map[string]int, len(required.WorkflowPaths))
	for _, path := range required.WorkflowPaths {
		outstanding[path]++
		if outstanding[path] > len(ran[path]) {
			checks = append(checks, platform.CICheck{
				Name:     path,
				Status:   platform.CICheckStatusExpected,
				App:      ActionsAppName,
				Required: true,
				Origin:   platform.CICheckOriginRequiredRule,
			})
		}
	}

	sortCIChecksByName(checks)
	return checks
}

// workflowFilePath reduces a run's full workflow path, such as
// "octo-org/.github/.github/workflows/gate.yml@release@v1", to the file path a
// rule names, ".github/workflows/gate.yml". The ref follows the file's .yml or
// .yaml extension and may itself contain "@". The optional prefix is exactly
// the defining repository's owner and name.
func workflowFilePath(fullPath string) string {
	fullPath = trimWorkflowRepository(fullPath)
	cut := -1
	for _, extension := range []string{".yml@", ".yaml@"} {
		if end := strings.Index(fullPath, extension); end >= 0 && (cut < 0 || end+len(extension)-1 < cut) {
			cut = end + len(extension) - 1
		}
	}
	if cut >= 0 {
		fullPath = fullPath[:cut]
	}
	return fullPath
}

// requiredWorkflowPath names the rule a run's full workflow path satisfies. A
// file name may itself contain ".yml@", so a rule's whole path is matched
// before workflowFilePath guesses where the ref starts; the longest matching
// rule wins.
func requiredWorkflowPath(fullPath string, rules []string) string {
	trimmed := trimWorkflowRepository(fullPath)
	match := ""
	for _, rule := range rules {
		if (trimmed == rule || strings.HasPrefix(trimmed, rule+"@")) && len(rule) > len(match) {
			match = rule
		}
	}
	if match == "" {
		return workflowFilePath(fullPath)
	}
	return match
}

// trimWorkflowRepository drops the defining repository's owner and name from a
// full workflow path. Neither can contain "/" or "@".
func trimWorkflowRepository(fullPath string) string {
	if !strings.HasPrefix(fullPath, ".github/") {
		if parts := strings.SplitN(fullPath, "/", 3); len(parts) == 3 {
			return parts[2]
		}
	}
	return fullPath
}

// workflowTrigger is what a later run must share with an earlier one to replace
// it. Runs of one workflow for push and for pull_request test different commits
// and are both current.
type workflowTrigger struct {
	workflowID int64
	event      string
}

func triggerOf(run *gh.WorkflowRun) workflowTrigger {
	return workflowTrigger{workflowID: run.GetWorkflowID(), event: run.GetEvent()}
}

// latestWorkflowRuns keeps the newest run of each workflow and trigger, so a
// failure that a later run replaced no longer counts. Run IDs grow over time.
func latestWorkflowRuns(runs []*gh.WorkflowRun) []*gh.WorkflowRun {
	latest := make(map[workflowTrigger]*gh.WorkflowRun, len(runs))
	order := make([]workflowTrigger, 0, len(runs))
	for _, run := range runs {
		key := triggerOf(run)
		current, ok := latest[key]
		if !ok {
			order = append(order, key)
		}
		if !ok || run.GetID() > current.GetID() {
			latest[key] = run
		}
	}
	out := make([]*gh.WorkflowRun, 0, len(order))
	for _, key := range order {
		out = append(out, latest[key])
	}
	return out
}

// WithoutReplacedRuns drops the check runs that a later run of the same
// workflow and trigger replaced on the same commit: a job that the later run
// also reported, and every job of a cancelled run. GitHub still lists both. A
// run cancelled before its matrix expanded leaves job names such as
// "test (${{ matrix.os }})" that the later run never reports, so they would
// otherwise read as current failures. Any other job of a failed run stays,
// because its failure may still apply, and so does every check outside
// workflowRuns.
func WithoutReplacedRuns(checkRuns []*gh.CheckRun, workflowRuns []*gh.WorkflowRun) []*gh.CheckRun {
	triggers := make(map[int64]workflowTrigger, len(workflowRuns))
	latest := make(map[int64]bool, len(workflowRuns))
	for _, run := range latestWorkflowRuns(workflowRuns) {
		latest[run.GetID()] = true
	}
	cancelled := make(map[int64]bool)
	for _, run := range workflowRuns {
		if run.GetCheckSuiteID() == 0 {
			continue
		}
		triggers[run.GetCheckSuiteID()] = triggerOf(run)
		if !latest[run.GetID()] && run.GetConclusion() == "cancelled" {
			cancelled[run.GetCheckSuiteID()] = true
		}
	}
	type job struct {
		trigger workflowTrigger
		name    string
	}
	newestSuite := make(map[job]int64, len(checkRuns))
	for _, run := range checkRuns {
		suite := run.GetCheckSuite().GetID()
		if trigger, ok := triggers[suite]; ok {
			key := job{trigger: trigger, name: run.GetName()}
			newestSuite[key] = max(newestSuite[key], suite)
		}
	}
	return slices.DeleteFunc(slices.Clone(checkRuns), func(run *gh.CheckRun) bool {
		suite := run.GetCheckSuite().GetID()
		trigger, ok := triggers[suite]
		return cancelled[suite] || (ok && suite < newestSuite[job{trigger: trigger, name: run.GetName()}])
	})
}

// workflowRunFailed leaves out cancelled runs: GitHub cancels queued runs for
// concurrency groups before they create jobs, which is not a failure.
func workflowRunFailed(run *gh.WorkflowRun) bool {
	switch run.GetConclusion() {
	case "failure", "startup_failure", "timed_out":
		return true
	}
	return false
}

// workflowRunUnresolved reports that a run has not satisfied a rule requiring
// its workflow: it is still queued or running, or it ended without passing.
func workflowRunUnresolved(run *gh.WorkflowRun) bool {
	if run.GetStatus() != "completed" {
		return true
	}
	switch run.GetConclusion() {
	case "success", "neutral", "skipped":
		return false
	}
	return true
}
