package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shurcooL/githubv4"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

const missingRepo = "repository not found"

type orgItem struct {
	UpdatedAt  time.Time
	Repository struct {
		DatabaseID int64 `graphql:"databaseId"`
	}
}

type orgSearchNode struct {
	Issue       orgItem `graphql:"... on Issue"`
	PullRequest orgItem `graphql:"... on PullRequest"`
}

type orgPush struct {
	DatabaseID int64 `graphql:"databaseId"`
	PushedAt   *time.Time
}

func (g *GraphQLFetcher) fetchOrgChanges(ctx context.Context, owner string, since time.Time) (map[int64]time.Time, error) {
	ctx = tokenauth.WithGitHubOwner(ctx, owner)
	changes := make(map[int64]time.Time)
	record := func(id int64, at time.Time) {
		if at.After(changes[id]) {
			changes[id] = at
		}
	}
	start := since.UTC().Format(time.RFC3339)
	window := ">=" + start
	var until time.Time
	for {
		search := "user:" + owner + " updated:" + window + " sort:updated-desc"
		count, seen := 0, 0
		nodes, err := fetchAllPages(ctx, func(ctx context.Context, cursor *string) ([]orgSearchNode, platformgithub.GraphQLPageInfo, error) {
			var q struct {
				Search *struct {
					IssueCount int
					Nodes      []orgSearchNode
					PageInfo   platformgithub.GraphQLPageInfo
				} `graphql:"search(query:$query,type:ISSUE,first:100,after:$cursor)"`
			}
			if err := g.client.Query(ctx, &q, map[string]any{"query": githubv4.String(search), "cursor": (*githubv4.String)(cursor)}); err != nil {
				return nil, platformgithub.GraphQLPageInfo{}, err
			}
			if q.Search == nil {
				return nil, platformgithub.GraphQLPageInfo{}, errors.New("missing GitHub search results")
			}
			count = max(count, q.Search.IssueCount)
			seen += len(q.Search.Nodes)
			if seen >= 1000 {
				q.Search.PageInfo.HasNextPage = false
			}
			return q.Search.Nodes, q.Search.PageInfo, nil
		})
		if err != nil {
			return nil, err
		}
		if len(nodes) < min(count, 1000) {
			return nil, fmt.Errorf("GitHub returned %d of %d search results", len(nodes), count)
		}
		var oldest time.Time
		for _, node := range nodes {
			item := node.Issue
			if item.UpdatedAt.IsZero() {
				item = node.PullRequest
			}
			if item.UpdatedAt.IsZero() || item.Repository.DatabaseID == 0 {
				return nil, errors.New("incomplete GitHub search result")
			}
			record(item.Repository.DatabaseID, item.UpdatedAt)
			if oldest.IsZero() || item.UpdatedAt.Before(oldest) {
				oldest = item.UpdatedAt
			}
		}
		if count <= 1000 {
			break
		}
		// Include the boundary second again: multiple items can share it.
		if !until.IsZero() && !oldest.Before(until) {
			return nil, errors.New("GitHub search window did not advance")
		}
		until = oldest
		window = start + ".." + until.UTC().Format(time.RFC3339)
	}
	_, err := fetchAllPages(ctx, func(ctx context.Context, cursor *string) ([]orgPush, platformgithub.GraphQLPageInfo, error) {
		var q struct {
			RepositoryOwner *struct {
				Repositories struct {
					Nodes    []orgPush
					PageInfo platformgithub.GraphQLPageInfo
				} `graphql:"repositories(first:100,after:$cursor,orderBy:{field:PUSHED_AT,direction:DESC},ownerAffiliations:OWNER)"`
			} `graphql:"repositoryOwner(login:$owner)"`
		}
		if err := g.client.Query(ctx, &q, map[string]any{"owner": githubv4.String(owner), "cursor": (*githubv4.String)(cursor)}); err != nil {
			return nil, platformgithub.GraphQLPageInfo{}, err
		}
		if q.RepositoryOwner == nil {
			return nil, platformgithub.GraphQLPageInfo{}, errors.New("missing GitHub repository owner")
		}
		page := q.RepositoryOwner.Repositories
		for _, node := range page.Nodes {
			if node.PushedAt == nil {
				continue
			}
			if node.PushedAt.Before(since) {
				page.PageInfo.HasNextPage = false
				break
			}
			record(node.DatabaseID, *node.PushedAt)
		}
		return nil, page.PageInfo, nil
	})
	return changes, err
}

type orgCandidate struct {
	ref     RepoRef
	row     db.Repo
	missing bool
	ageFrom time.Time
}

type githubOwner struct{ host, owner string }

func ownerOf(r RepoRef) githubOwner {
	return githubOwner{repoHost(r), strings.ToLower(r.Owner)}
}

type githubOwnerCounts map[githubOwner]int

func countGitHubRepos(repos []RepoRef) githubOwnerCounts {
	counts := make(githubOwnerCounts)
	for _, r := range repos {
		if repoPlatform(r) == platform.KindGitHub {
			counts[ownerOf(r)]++
		}
	}
	return counts
}

func (counts githubOwnerCounts) usesOrgChanges(r RepoRef) bool {
	return repoPlatform(r) == platform.KindGitHub && counts[ownerOf(r)] > 100
}

// Only failures need to recheck the tracked set outside a full pass.
func (s *Syncer) usesOrgChanges(r RepoRef) bool {
	s.reposMu.Lock()
	defer s.reposMu.Unlock()
	return countGitHubRepos(s.repos).usesOrgChanges(r)
}

// splitUnchanged keeps configured order for changed and explicitly requested
// repositories. Only the daily sweep moves to the back of the worker queue.
func (s *Syncer) splitUnchanged(ctx context.Context, all, repos, priority, bypass []RepoRef, eligible map[string]bool) (read, quiet []RepoRef, runErr error) {
	counts := countGitHubRepos(all)
	type groupKey struct {
		githubOwner
		bucket     string
		credential string
		route      RouteKey
	}
	groups := make(map[groupKey][]RepoRef)
	for _, r := range repos {
		if !counts.usesOrgChanges(r) {
			continue
		}
		bucket, err := s.bucketKeyForRepo(r, false)
		if err != nil || !eligible[bucket] {
			continue
		}
		key := groupKey{githubOwner: ownerOf(r), bucket: bucket}
		// Two tokens can share a quota bucket but see different repositories.
		if router := s.hosts().routers[repoHost(r)]; router != nil {
			route, err := router.RouteForRepo(r.Owner, r.Name)
			if err != nil {
				continue
			}
			key.credential = route.CredentialKey
			if key.credential == "" {
				key.route = route.Key
			}
		}
		groups[key] = append(groups[key], r)
	}
	if len(groups) == 0 {
		return repos, nil, nil
	}
	stored, err := s.db.ListRepos(ctx)
	if err != nil {
		return repos, nil, err
	}
	rows := make(map[platform.RepositoryIdentity]db.Repo, len(stored))
	for _, row := range stored {
		rows[platform.RepositoryIdentity{Provider: row.Platform, PlatformHost: row.PlatformHost, Key: row.Key}] = row
	}
	skip := make(map[RepoRef]bool)
	var daily []RepoRef
	for _, group := range groups {
		at := s.nowUTC()
		var newest, since time.Time
		var candidates []orgCandidate
		for _, r := range group {
			row := rows[r.Identity()]
			if row.LastSyncCompletedAt != nil && row.LastSyncCompletedAt.After(newest) {
				newest = *row.LastSyncCompletedAt
			}
		}
		for _, r := range group {
			row := rows[r.Identity()]
			missing := strings.HasPrefix(row.LastSyncError, missingRepo)
			if repoMatchesAnyIntent(r, priority) || repoMatchesAnyIntent(r, bypass) {
				continue
			}
			if row.LastSyncStartedAt == nil || row.LastSyncCompletedAt == nil || row.LastSyncCompletedAt.Before(*row.LastSyncStartedAt) {
				continue
			}
			ageFrom := *row.LastSyncStartedAt
			if !missing {
				if row.LastSyncError != "" || at.Sub(*row.LastSyncCompletedAt) > dailyRefetchInterval {
					continue
				}
				if since.IsZero() || row.LastSyncCompletedAt.Before(since) {
					since = *row.LastSyncCompletedAt
				}
				if row.IssuesFullReadAt != nil {
					ageFrom = *row.IssuesFullReadAt
				}
			}
			candidates = append(candidates, orgCandidate{r, row, missing, ageFrom})
		}
		var changes map[int64]time.Time
		var queryErr error
		// Replay one interval to catch late indexing. Never advance past the
		// start of the search: items can move between pages while we read.
		if !since.IsZero() {
			repo := group[0]
			queryCtx := WithEssentialSyncBudget(WithSyncSpendKind(ctx, SyncSpendDiscovery))
			fetcher := s.fetcherForContext(queryCtx, repo)
			if fetcher == nil || !s.graphQLReadAllowed(queryCtx, repo, fetcher) {
				queryErr = errors.New("GitHub GraphQL unavailable or out of quota")
			} else {
				changes, queryErr = fetcher.fetchOrgChanges(queryCtx, repo.Owner, since.Add(-s.interval))
			}
			if queryErr != nil {
				runErr = fmt.Errorf("check changes for %s: %w", repo.Owner, queryErr)
				continue
			}
		}
		slices.SortStableFunc(candidates, func(a, b orgCandidate) int { return a.ageFrom.Compare(b.ageFrom) })
		// A full read is only useful after the six-hour incremental window.
		// Cover the remaining hours, including any missed passes during sleep.
		const window = dailyRefetchInterval - issueFullReadInterval
		elapsed := min(max(at.Sub(newest), s.interval), dailyRefetchInterval)
		share := (time.Duration(len(group))*elapsed + window - 1) / window
		var ids []int64
		for _, c := range candidates {
			// GitHub and the local clock can disagree about which happened first.
			id, _ := c.ref.Key.ID()
			if !c.missing && changes[id].After(c.row.LastSyncStartedAt.Add(-time.Minute)) {
				continue
			}
			skip[c.ref] = true
			minimumAge := issueFullReadInterval
			if c.missing {
				minimumAge = dailyRefetchInterval
			}
			if share > 0 && at.Sub(c.ageFrom) >= minimumAge {
				daily = append(daily, c.ref)
				share--
				continue
			}
			quiet = append(quiet, c.ref)
			if !c.missing {
				ids = append(ids, c.row.ID)
			}
		}
		if err := s.db.MarkReposCurrent(ctx, ids, at); err != nil {
			runErr = err
		}
	}
	for _, r := range repos {
		if !skip[r] {
			read = append(read, r)
		}
	}
	return append(read, daily...), quiet, runErr
}
