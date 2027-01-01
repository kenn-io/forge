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

// RequiredChecks lists what a branch's rules require before a merge, along
// with any merge-method restrictions enforced on that branch.
type RequiredChecks struct {
	// Contexts are check run names or commit status contexts.
	Contexts []string
	// WorkflowPaths are workflow files that must run on the pull request. A path
	// appears once for each repository whose file of that path is required.
	WorkflowPaths []string
	// RulesetsComplete is true when GitHub branch rulesets were readable
	// (not refused), making ForbidSquashMerge and ForbidRebaseMerge
	// authoritative.
	RulesetsComplete bool
	// ProtectionComplete is true when classic branch protection was readable
	// (not refused). Together with RulesetsComplete, this makes
	// ForbidMergeCommit authoritative as well.
	ProtectionComplete bool
	ForbidMergeCommit  bool
	ForbidSquashMerge  bool
	ForbidRebaseMerge  bool
}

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
	if err == nil {
		required.RulesetsComplete = true
	}
	for _, page := range pages {
		for _, rule := range page.RequiredStatusChecks {
			for _, check := range rule.Parameters.RequiredStatusChecks {
				required.Contexts = append(required.Contexts, check.Context)
			}
		}
		for _, rule := range page.Workflows {
			for _, workflow := range rule.Parameters.Workflows {
				workflows[workflowFile{workflow.GetRepositoryID(), workflow.Path}] = true
			}
		}
		if len(page.RequiredLinearHistory) > 0 {
			required.ForbidMergeCommit = true
		}
		for _, rule := range page.PullRequest {
			allowed := rule.Parameters.AllowedMergeMethods
			if len(allowed) == 0 {
				continue
			}
			var allowsMerge, allowsSquash, allowsRebase bool
			for _, method := range allowed {
				switch strings.ToLower(string(method)) {
				case string(gh.PullRequestMergeMethodMerge):
					allowsMerge = true
				case string(gh.PullRequestMergeMethodSquash):
					allowsSquash = true
				case string(gh.PullRequestMergeMethodRebase):
					allowsRebase = true
				}
			}
			if !allowsMerge {
				required.ForbidMergeCommit = true
			}
			if !allowsSquash {
				required.ForbidSquashMerge = true
			}
			if !allowsRebase {
				required.ForbidRebaseMerge = true
			}
		}
	}
	for workflow := range workflows {
		required.WorkflowPaths = append(required.WorkflowPaths, workflow.path)
	}

	protection, linearHistoryKnown, err := c.getBranchProtection(ctx, owner, repo, branch)
	if err != nil && !IsAccessRefusal(err) {
		return RequiredChecks{}, err
	}
	if err == nil && linearHistoryKnown {
		required.ProtectionComplete = true
	}
	if protection != nil {
		if checks := protection.RequiredStatusChecks; checks != nil {
			if checks.Contexts != nil {
				required.Contexts = append(required.Contexts, *checks.Contexts...)
			}
			if checks.Checks != nil {
				for _, check := range *checks.Checks {
					required.Contexts = append(required.Contexts, check.Context)
				}
			}
		}
		if protection.GetRequireLinearHistory().GetEnabled() {
			required.ForbidMergeCommit = true
		}
	}

	slices.Sort(required.Contexts)
	required.Contexts = slices.Compact(required.Contexts)
	slices.Sort(required.WorkflowPaths)
	return required, nil
}

// getBranchProtection reads the protection summary from the branch endpoint,
// which needs only read access; the protection endpoint needs admin.
// It goes through Do because go-github's GetBranch skips error classification.
// linearHistoryKnown is true only when the branch is unprotected or the
// response explicitly includes required_linear_history; GitHub's branch summary
// omits that field for credentials without full protection visibility.
func (c *Client) getBranchProtection(
	ctx context.Context, owner, repo, branch string,
) (*gh.Protection, bool, error) {
	req, err := c.gh.NewRequest(
		ctx, http.MethodGet,
		fmt.Sprintf("repos/%s/%s/branches/%s", owner, repo, url.PathEscape(branch)),
		nil,
	)
	if err != nil {
		return nil, false, fmt.Errorf("building branch request for %s/%s branch %s: %w", owner, repo, branch, err)
	}
	var result gh.Branch
	resp, err := c.gh.Do(req, &result)
	c.trackRate(resp)
	if err != nil {
		return nil, false, fmt.Errorf("getting %s/%s branch %s: %w", owner, repo, branch, err)
	}
	linearHistoryKnown := !result.GetProtected() ||
		(result.Protection != nil && result.Protection.RequireLinearHistory != nil)
	return result.Protection, linearHistoryKnown, nil
}

// IsAccessRefusal reports whether GitHub refused a read for this credential,
// as opposed to failing it, so the caller can treat the data as unknown.
func IsAccessRefusal(err error) bool {
	response, ok := errors.AsType[*gh.ErrorResponse](err)
	return ok && response.Response != nil &&
		(response.Response.StatusCode == http.StatusForbidden || response.Response.StatusCode == http.StatusNotFound)
}

// WithBlockingChecks adds the entries a commit's check runs and statuses
// cannot show: required checks that never reported, required workflow runs that
// have not passed, and failed workflow runs whose failure no listed check shows.
// It also marks reported checks that are required.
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

	// Only a listed check shows a failure; a later attempt may have replaced it.
	failedChecks := make(map[int64]bool, len(checks))
	for _, check := range checks {
		if check.Status == "completed" && !conclusionPassed(check.Conclusion) {
			failedChecks[check.PlatformID] = true
		}
	}
	suitesShowingFailure := make(map[int64]bool, len(checkRuns))
	for _, run := range checkRuns {
		// Without a suite ID nothing links a check to its workflow run.
		if suiteID := run.GetCheckSuite().GetID(); suiteID != 0 && failedChecks[run.GetID()] {
			suitesShowingFailure[suiteID] = true
		}
	}
	// GitHub does not say which repository a run's workflow comes from, but gives
	// each repository's file its own workflow ID.
	ran := make(map[string]map[int64]bool, len(required.WorkflowPaths))
	for _, run := range latestWorkflowRuns(workflowRuns) {
		path := requiredWorkflowPath(run.GetPath(), required.WorkflowPaths)
		runRequired := slices.Contains(required.WorkflowPaths, path) && !runsOwnWorkflow(run)
		if runRequired {
			if ran[path] == nil {
				ran[path] = make(map[int64]bool)
			}
			ran[path][run.GetWorkflowID()] = true
		}
		if !workflowRunFailed(run) && (!runRequired || !workflowRunUnresolved(run)) {
			continue
		}
		// A listed check already shows why the run did not pass. A run without a
		// verdict stays listed, because later jobs create their checks only when
		// they start.
		status := statusWithVerdict(run.GetStatus(), run.GetConclusion())
		if status == "completed" && suitesShowingFailure[run.GetCheckSuiteID()] {
			continue
		}
		name := run.GetName()
		if name == "" {
			name = run.GetPath()
		}
		checks = append(checks, platform.CICheck{
			PlatformID: run.GetID(),
			Name:       name,
			Status:     status,
			Conclusion: run.GetConclusion(),
			URL:        run.GetHTMLURL(),
			App:        "GitHub Actions",
			Required:   runRequired,
			Origin:     platform.CICheckOriginWorkflowRun,
		})
	}
	for i, path := range required.WorkflowPaths {
		// Of the entries for one path, as many are met as workflows ran.
		if i-slices.Index(required.WorkflowPaths, path) >= len(ran[path]) {
			checks = append(checks, platform.CICheck{
				Name:     path,
				Status:   platform.CICheckStatusExpected,
				App:      "GitHub Actions",
				Required: true,
				Origin:   platform.CICheckOriginRequiredRule,
			})
		}
	}

	sortCIChecksByName(checks)
	return checks
}

// runsOwnWorkflow reports a run of one of the repository's own workflow files,
// which meets no rule even when its path is the one a rule names. github.com
// gives a run that a ruleset enforces another workflow URL, under
// "/actions/required_workflows/", also in the repository that defines the file.
// GitHub does not document this; it was read from live runs. Other servers may
// not do it, so their runs count as enforced, as does a run without a URL.
func runsOwnWorkflow(run *gh.WorkflowRun) bool {
	url := run.GetWorkflowURL()
	return strings.HasPrefix(url, "https://api.github.com/") && strings.Contains(url, "/actions/workflows/")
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
// it. A workflow's push and pull_request runs test different commits, so both
// are current.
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

// WithoutReplacedRuns drops the check runs of a cancelled workflow run that a
// later run of the same workflow and trigger replaced on the same commit. GitHub
// still lists them, and a run cancelled before its matrix expanded leaves job
// names such as "test (${{ matrix.os }})" that the later run never reports, so
// they would otherwise read as current failures. A failed run stays, because
// its failure may still apply, and so does every check outside such a run.
func WithoutReplacedRuns(checkRuns []*gh.CheckRun, workflowRuns []*gh.WorkflowRun) []*gh.CheckRun {
	latest := make(map[int64]bool, len(workflowRuns))
	for _, run := range latestWorkflowRuns(workflowRuns) {
		latest[run.GetID()] = true
	}
	replaced := make(map[int64]bool)
	for _, run := range workflowRuns {
		if !latest[run.GetID()] && run.GetConclusion() == "cancelled" && run.GetCheckSuiteID() != 0 {
			replaced[run.GetCheckSuiteID()] = true
		}
	}
	if len(replaced) == 0 {
		return checkRuns
	}
	return slices.DeleteFunc(slices.Clone(checkRuns), func(run *gh.CheckRun) bool {
		return replaced[run.GetCheckSuite().GetID()]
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
	return run.GetStatus() != "completed" || !conclusionPassed(run.GetConclusion())
}

func conclusionPassed(conclusion string) bool {
	switch conclusion {
	case "success", "neutral", "skipped":
		return true
	}
	return false
}
