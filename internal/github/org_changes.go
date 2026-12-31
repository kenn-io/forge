package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/shurcooL/githubv4"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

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
		count := 0
		nodes, err := fetchAllPages(ctx, func(ctx context.Context, cursor *string) ([]orgSearchNode, platformgithub.GraphQLPageInfo, error) {
			var q struct {
				Search struct {
					IssueCount int
					Nodes      []orgSearchNode
					PageInfo   platformgithub.GraphQLPageInfo
				} `graphql:"search(query:$query,type:ISSUE,first:100,after:$cursor)"`
			}
			if err := g.client.Query(ctx, &q, map[string]any{"query": githubv4.String(search), "cursor": (*githubv4.String)(cursor)}); err != nil {
				return nil, platformgithub.GraphQLPageInfo{}, err
			}
			count = max(count, q.Search.IssueCount)
			nodes := slices.DeleteFunc(q.Search.Nodes, func(node orgSearchNode) bool {
				return node.Issue.Repository.DatabaseID == 0
			})
			return nodes, q.Search.PageInfo, nil
		})
		if err != nil {
			return nil, err
		}
		if len(nodes) < min(count, 1000) {
			return nil, fmt.Errorf("GitHub returned %d of %d search results", len(nodes), count)
		}
		var oldest time.Time
		for _, node := range nodes {
			item := node.Issue // The decoder fills both fragments.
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
			if node.PushedAt.Before(since.Truncate(time.Second)) {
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
	ref RepoRef
	row db.Repo
}

type githubOwner struct{ host, owner string }

func ownerOf(r RepoRef) githubOwner {
	return githubOwner{repoHost(r), canonicalRepoOwner(r.Owner)}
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

// splitUnchanged keeps configured order for changed and explicitly requested
// repositories.
func (s *Syncer) splitUnchanged(ctx context.Context, counts githubOwnerCounts, repos, priority, bypass []RepoRef, admitted func(string, RepoRef) bool) (read, quiet []RepoRef, lists [][]orgCandidate, picked int, runErr error) {
	type groupKey struct {
		githubOwner
		bucket     string
		credential string
	}
	groups := make(map[groupKey][]RepoRef)
	for _, r := range repos {
		if !counts.usesOrgChanges(r) {
			continue
		}
		bucket, err := s.bucketKeyForRepo(r, false)
		if err != nil || !admitted(bucket, r) {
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
		}
		groups[key] = append(groups[key], r)
	}
	if len(groups) == 0 {
		return repos, nil, nil, 0, nil
	}
	stored, err := s.db.ListRepos(ctx)
	if err != nil {
		slog.Warn("list repositories for organization sync failed", "err", err)
		return repos, nil, nil, 0, nil
	}
	rows := make(map[platform.RepositoryIdentity]db.Repo, len(stored))
	for _, row := range stored {
		rows[platform.RepositoryIdentity{Provider: row.Platform, PlatformHost: row.PlatformHost, Key: row.Key}] = row
	}
	empty, err := s.db.EmptyUnreadRepos(ctx)
	if err != nil {
		slog.Warn("list repositories for organization sync failed", "err", err)
		return repos, nil, nil, 0, nil
	}
	var first []RepoRef
	skip := make(map[RepoRef]bool)
	for _, group := range groups {
		at := s.nowUTC()
		since := at
		var candidates, fresh []orgCandidate
		for _, r := range group {
			row := rows[r.Identity()]
			if empty[row.ID] && (!repoMatchesAnyIntent(r, priority) || !repoMatchesAnyIntent(r, bypass)) {
				fresh = append(fresh, orgCandidate{r, row})
				continue
			}
			if row.LastSyncCompletedAt == nil || row.LastSyncError != "" || repoMatchesAnyIntent(r, priority) || repoMatchesAnyIntent(r, bypass) {
				continue
			}
			if row.LastSyncStartedAt != nil {
				if row.LastSyncCompletedAt.Before(*row.LastSyncStartedAt) {
					continue
				}
				// Spread daily reads over 12 hours for repositories added together.
				due := dailyRefetchInterval - time.Duration(row.ID%720)*time.Minute
				if at.Sub(*row.LastSyncStartedAt) >= due {
					continue
				}
			}
			if row.LastSyncCompletedAt.Before(since) {
				since = *row.LastSyncCompletedAt
			}
			candidates = append(candidates, orgCandidate{r, row})
		}
		var changes map[int64]time.Time
		var queryErr error
		// Allow an extra hour for late indexing. Never advance past the
		// start of the search: items can move between pages while we read.
		if len(candidates) > 0 {
			repo := group[0]
			queryCtx := WithEssentialSyncBudget(WithSyncSpendKind(ctx, SyncSpendDiscovery))
			fetcher := s.fetcherForContext(queryCtx, repo)
			if fetcher == nil || !s.graphQLReadAllowed(queryCtx, repo, fetcher) {
				queryErr = errors.New("GitHub GraphQL unavailable or out of quota")
			} else {
				changes, queryErr = fetcher.fetchOrgChanges(queryCtx, repo.Owner, since.Add(-s.interval-time.Hour))
			}
			if queryErr != nil {
				slog.Warn("check organization changes failed", "owner", repo.Owner, "err", queryErr)
			}
		}
		// Put first reads behind changes and spread them over a day.
		share := (time.Duration(len(group))*s.interval + dailyRefetchInterval - 1) / dailyRefetchInterval
		if budget, ok := s.BudgetForRepo(group[0]); ok {
			snapshot := budget.Snapshot()
			elapsed := time.Hour - snapshot.ResetAt.Sub(s.nowUTC())
			if time.Duration(snapshot.Spent)*time.Hour >= time.Duration(snapshot.BackgroundLimit)*elapsed {
				share = 0
			}
		}
		var ids []int64
		for _, c := range candidates {
			id, _ := c.ref.Key.ID()
			var cutoff time.Time
			if c.row.LastSyncStartedAt == nil {
				if queryErr != nil {
					// Individual reads cover failed checks except for listed repositories.
					runErr = fmt.Errorf("check changes for %s: %w", c.ref.Owner, queryErr)
				}
				cutoff = c.row.CreatedAt.Add(-s.interval)
			} else {
				if queryErr != nil {
					continue
				}
				// GitHub and the local clock can disagree about which happened first.
				cutoff = c.row.LastSyncStartedAt.Add(-s.interval)
			}
			if queryErr == nil && !changes[id].Before(cutoff.Truncate(time.Second)) {
				continue
			}
			skip[c.ref] = true
			if c.row.LastSyncStartedAt == nil && share > 0 {
				first = append(first, c.ref)
				share--
				continue
			}
			quiet = append(quiet, c.ref)
			if queryErr == nil {
				ids = append(ids, c.row.ID)
			}
		}
		if len(fresh) > 100 {
			for _, c := range fresh {
				skip[c.ref] = true
			}
			for share > 0 && len(fresh) > 0 {
				first = append(first, fresh[0].ref)
				fresh = fresh[1:]
				share--
			}
			if len(fresh) > 0 {
				lists = append(lists, fresh)
			}
		}
		if err := s.db.MarkReposCurrent(ctx, ids, at); err != nil {
			slog.Warn("mark unchanged repositories current failed", "err", err)
		}
	}
	for _, r := range repos {
		if !skip[r] {
			read = append(read, r)
		}
	}
	return append(read, first...), quiet, lists, len(first), runErr
}
