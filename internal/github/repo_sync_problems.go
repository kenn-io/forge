package github

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

// RepoSyncProblem reports a tracked repository whose last attempted sync
// failed. It clears on the repository's next successful sync or removal from
// tracking; passes that skip the repository leave it in place.
type RepoSyncProblem struct {
	Repository string    `json:"repository"`
	Host       string    `json:"host"`
	Error      string    `json:"error"`
	Since      time.Time `json:"since"`
	// TokenOwner names the github.com organization whose token could fix the
	// failure.
	TokenOwner string `json:"token_owner,omitempty"`

	tokenFixable bool
	recheck      bool
}

// repoRecheckError marks a missing repository ID or unsaved settings.
// Either needs a fresh lookup by name before the next notification write.
type repoRecheckError struct{ error }

func (e repoRecheckError) Unwrap() error { return e.error }

func (s *Syncer) needsRepoRecheck(repo RepoRef) bool {
	s.repoSyncMu.Lock()
	defer s.repoSyncMu.Unlock()
	return s.repoSync[gitAccessKey(repo)].recheck
}

func (s *Syncer) clearRepoRecheck(repo RepoRef) {
	s.repoSyncMu.Lock()
	defer s.repoSyncMu.Unlock()
	key := gitAccessKey(repo)
	if problem := s.repoSync[key]; problem.recheck {
		problem.recheck = false
		s.repoSync[key] = problem
	}
}

// recordRepoSync updates the repository's sync health from the result of a
// pass. Budget waits and cancellation say nothing about the repository, so they
// keep its previous health.
func (s *Syncer) recordRepoSync(repo RepoRef, err error) {
	if err != nil && (syncBudgetWait(err) || errors.Is(err, context.Canceled)) {
		return
	}
	// The pass snapshotted the repository before sync could resolve its
	// provider identity, so key the result by the ref tracked now.
	if current, ok := s.currentTrackedRepo(repo); ok {
		repo = current
	}
	key := gitAccessKey(repo)
	routeKey := expandedRepoRouteKey(repo)
	s.repoSyncMu.Lock()
	previous, failing := s.repoSync[key]
	if !failing {
		// A failure recorded before the identity resolved is still route-keyed.
		previous, failing = s.repoSync[routeKey]
	}
	message := ""
	if err != nil {
		message = err.Error()
	}
	_, recheck := errors.AsType[repoRecheckError](err)
	recheck = recheck || previous.recheck
	changed := false
	switch {
	case err == nil && failing:
		delete(s.repoSync, key)
		delete(s.repoSync, routeKey)
		changed = true
	case err != nil && (!failing || previous.Error != message || previous.recheck != recheck):
		if s.repoSync == nil {
			s.repoSync = make(map[string]RepoSyncProblem)
		}
		since := previous.Since
		if !failing {
			since = s.nowUTC()
		}
		delete(s.repoSync, routeKey)
		s.repoSync[key] = RepoSyncProblem{
			Repository:   repo.Owner + "/" + repo.Name,
			Host:         repoHost(repo),
			Error:        message,
			Since:        since,
			tokenFixable: tokenFixable(err),
			recheck:      recheck,
		}
		changed = true
	}
	s.repoSyncMu.Unlock()
	if !changed {
		return
	}
	if err == nil {
		slog.Info("repository sync recovered",
			"repo", repo.Owner+"/"+repo.Name, "host", repoHost(repo))
	}
	s.statusMu.Lock()
	status := *s.Status()
	s.publishStatusLocked(&status)
	s.statusMu.Unlock()
}

// tokenFixable reports whether the organization's own token may clear err: a
// missing route, a 401 (an expired token the user can replace), a 403, or a
// 404 (GitHub's answer for a private repository the token cannot read) may.
// The recorded error stays visible, so a 404 for a deleted repository still
// reads as one beside the link.
func tokenFixable(err error) bool {
	_, missingRoute := errors.AsType[*MissingRouteError](err)
	status := platformgithub.StatusCode(err)
	return missingRoute || errors.Is(err, platform.ErrPermissionDenied) ||
		status == http.StatusForbidden || status == http.StatusUnauthorized ||
		status == http.StatusNotFound
}

// organizationTokenCanServe reports whether an organization token would be
// the credential that reads repo. A repository's own token and a GitHub App
// both come before an organization token, so adding one changes nothing. A
// repository reached through a transfer alias takes its credential from the
// previous owner's route, so a token for the new owner is never picked.
func (s *Syncer) organizationTokenCanServe(repo RepoRef) bool {
	router := s.hosts().routers[repoHost(repo)]
	if router == nil {
		return true
	}
	target, aliased := router.repoCredentialAliasTarget(repo.Owner, repo.Name)
	if aliased && !strings.EqualFold(target.Owner, repo.Owner) {
		return false
	}
	route, err := router.RouteForRepo(repo.Owner, repo.Name)
	if err != nil {
		return true
	}
	if strings.HasPrefix(route.ReadIdentity.Principal, "installation:") {
		return false
	}
	return !route.RepoTokenOverride
}

// moveRepoSyncProblem keeps a failure recorded under the previous route or
// identity when the provider resolves the repository to a new one, so a
// rename does not hide a failure that has not yet recovered.
func (s *Syncer) moveRepoSyncProblem(previous, resolved RepoRef) {
	key := gitAccessKey(resolved)
	s.repoSyncMu.Lock()
	defer s.repoSyncMu.Unlock()
	for _, old := range []string{gitAccessKey(previous), expandedRepoRouteKey(previous)} {
		problem, ok := s.repoSync[old]
		if !ok || old == key {
			continue
		}
		delete(s.repoSync, old)
		if _, current := s.repoSync[key]; !current {
			s.repoSync[key] = problem
		}
	}
}

// repoSyncProblems reconciles failures with the current tracked repositories.
func (s *Syncer) repoSyncProblems() []RepoSyncProblem {
	repos := s.TrackedRepos()
	s.repoSyncMu.Lock()
	defer s.repoSyncMu.Unlock()
	if len(s.repoSync) == 0 {
		return nil
	}
	current := make(map[string]RepoSyncProblem, len(s.repoSync))
	problems := make([]RepoSyncProblem, 0, len(s.repoSync))
	for _, repo := range repos {
		key := gitAccessKey(repo)
		problem, ok := s.repoSync[key]
		if !ok && !repo.Key.IsZero() {
			// Preserve a failure recorded before the provider resolved its ID.
			problem, ok = s.repoSync[expandedRepoRouteKey(repo)]
		}
		if !ok {
			continue
		}
		problem.Repository = repo.Owner + "/" + repo.Name
		problem.Host = repoHost(repo)
		problem.TokenOwner = ""
		if problem.tokenFixable && repoPlatform(repo) == platform.KindGitHub &&
			strings.EqualFold(problem.Host, "github.com") && s.organizationTokenCanServe(repo) {
			problem.TokenOwner = repo.Owner
		}
		current[key] = problem
		problems = append(problems, problem)
	}
	s.repoSync = current
	slices.SortFunc(problems, func(a, b RepoSyncProblem) int {
		return strings.Compare(
			strings.ToLower(a.Host+"/"+a.Repository), strings.ToLower(b.Host+"/"+b.Repository),
		)
	})
	return problems
}
