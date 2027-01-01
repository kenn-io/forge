package github

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shurcooL/githubv4"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
	"golang.org/x/sync/errgroup"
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

func (c orgCandidate) lastRead() time.Time {
	if c.row.LastSyncStartedAt == nil {
		return time.Time{}
	}
	return *c.row.LastSyncStartedAt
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

// catalogRepos indexes stored repositories by provider identity.
func (s *Syncer) catalogRepos(ctx context.Context) (map[platform.RepositoryIdentity]db.Repo, error) {
	stored, err := s.db.ListRepos(ctx)
	if err != nil {
		return nil, err
	}
	rows := make(map[platform.RepositoryIdentity]db.Repo, len(stored))
	for _, row := range stored {
		rows[platform.RepositoryIdentity{Provider: row.Platform, PlatformHost: row.PlatformHost, Key: row.Key}] = row
	}
	return rows, nil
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
	rows, err := s.catalogRepos(ctx)
	if err != nil {
		slog.Warn("list repositories for organization sync failed", "err", err)
		return repos, nil, nil, 0, nil
	}
	empty, err := s.db.EmptyUnreadRepos(ctx)
	if err != nil {
		slog.Warn("list repositories for organization sync failed", "err", err)
		return repos, nil, nil, 0, nil
	}
	var first []RepoRef
	planned := make(map[string]int) // reads already scheduled against each quota bucket
	skip, bulk := make(map[RepoRef]bool), countGitHubRepos(priority)
	for key, group := range groups {
		at := s.nowUTC()
		since := at
		var candidates, fresh, unchanged []orgCandidate
		listArchive := func(c orgCandidate) {
			if err := s.db.UpdateRepoSyncStarted(ctx, c.row.ID, at); err != nil {
				runErr = err
				return
			}
			fresh = append(fresh, c)
		}
		for _, r := range group {
			row := rows[r.Identity()]
			if row.ID == 0 {
				continue
			}
			c := orgCandidate{r, row}
			requested, bypassed := repoMatchesAnyIntent(r, priority), repoMatchesAnyIntent(r, bypass)
			if !r.Archived && empty[row.ID] && (!requested || !bypassed && bulk.usesOrgChanges(r)) {
				skip[r] = true
				fresh = append(fresh, c)
				continue
			}
			if requested || bypassed || row.LastSyncCompletedAt == nil || row.LastSyncError != "" ||
				row.LastSyncStartedAt != nil && row.LastSyncStartedAt.After(*row.LastSyncCompletedAt) {
				if r.Archived {
					listArchive(c)
				}
				continue
			}
			if row.LastSyncCompletedAt.Before(since) {
				since = *row.LastSyncCompletedAt
			}
			candidates = append(candidates, c)
		}
		var changes map[int64]time.Time
		var queryErr error
		var fetcher *GraphQLFetcher
		queryCtx := WithEssentialSyncBudget(WithSyncSpendKind(ctx, SyncSpendDiscovery))
		// Allow an extra hour for late indexing. Never advance past the
		// start of the search: items can move between pages while we read.
		if len(candidates) > 0 {
			repo := group[0]
			fetcher, queryErr = s.orgFetcher(queryCtx, repo)
			if queryErr == nil {
				changes, queryErr = fetcher.fetchOrgChanges(queryCtx, repo.Owner, since.Add(-s.interval-time.Hour))
			}
			if queryErr != nil {
				slog.Warn("check organization changes failed", "owner", repo.Owner, "err", queryErr)
				runErr = fmt.Errorf("check changes for %s: %w", repo.Owner, queryErr)
			}
		}
		for _, c := range candidates {
			id, _ := c.ref.Key.ID()
			cutoff := cmp.Or(c.lastRead(), c.row.CreatedAt)
			if queryErr == nil && !changes[id].Before(cutoff.Add(-s.interval).Truncate(time.Second)) {
				if c.ref.Archived {
					s.archivedItems.Delete(c.row.ID)
					listArchive(c)
				}
				continue
			}
			unchanged = append(unchanged, c)
		}
		share := len(unchanged)
		if queryErr == nil {
			share = int((time.Duration(len(group))*s.interval + dailyRefetchInterval - 1) / dailyRefetchInterval)
		}
		var owed map[int64]bool
		if fetcher != nil {
			owed, err = s.checkRepos(queryCtx, fetcher, unchanged, at)
			runErr = errors.Join(runErr, err)
		}
		if budget := s.hosts().budgets[key.bucket]; budget != nil {
			share = min(share, (budget.spare()+13)/14-len(owed)-planned[key.bucket])
		}
		before := len(first)
		fresh = slices.DeleteFunc(fresh, func(c orgCandidate) bool {
			if share <= 0 || c.ref.Archived {
				return false
			}
			first = append(first, c.ref)
			share--
			return true
		})
		var daily []orgCandidate
		var ids []int64
		for _, c := range unchanged {
			if owed[c.row.ID] {
				if c.ref.Archived {
					s.archivedItems.Delete(c.row.ID)
					fresh = append(fresh, c)
				}
				continue
			}
			skip[c.ref] = true
			if queryErr == nil {
				ids = append(ids, c.row.ID)
			}
			if c.ref.Archived {
				continue
			}
			// Spread repositories added together across the second half of a day.
			due := dailyRefetchInterval - time.Duration(c.row.ID%720)*time.Minute
			if share > 0 && (queryErr != nil || at.Sub(c.lastRead()) >= due) {
				daily = append(daily, c)
			} else {
				quiet = append(quiet, c.ref)
			}
		}
		slices.SortStableFunc(daily, func(a, b orgCandidate) int { return a.lastRead().Compare(b.lastRead()) })
		for i, c := range daily {
			if i < share {
				first = append(first, c.ref)
			} else {
				quiet = append(quiet, c.ref)
			}
		}
		planned[key.bucket] += len(owed) + len(first) - before
		if len(fresh) > 0 {
			lists = append(lists, fresh)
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

// Spread checks over six hours. Keep failed entries due, behind older work.
func (s *Syncer) checkRepos(ctx context.Context, g *GraphQLFetcher, candidates []orgCandidate, at time.Time) (map[int64]bool, error) {
	const batchSize = 50
	const period = 6 * time.Hour
	before := at.Add(-12*time.Hour - issueFullReadInterval)
	refs := make(map[int64]orgCandidate, len(candidates))
	ids := make([]int64, 0, len(candidates))
	for _, c := range candidates {
		refs[c.row.ID] = c
		ids = append(ids, c.row.ID)
	}
	batches := (time.Duration(len(ids))*s.interval + batchSize*period - 1) / (batchSize * period)
	due, err := s.db.DueRepoChecks(ctx, ids, before, int(batches)*batchSize)
	if err != nil {
		return nil, err
	}
	owed := make(map[int64]bool)
	var reads errgroup.Group
	reads.SetLimit(max(1, int(s.parallelism.Load())))
	var mu sync.Mutex
	for batch := range slices.Chunk(due, batchSize) {
		reads.Go(func() error {
			checked, changed, failed := s.checkRepoBatch(ctx, g, batch, refs)
			mu.Lock()
			for _, id := range changed {
				owed[id] = true
			}
			mu.Unlock()
			return errors.Join(s.db.MarkReposChecked(ctx, checked, at.Add(-issueFullReadInterval), nil), s.db.MarkReposChecked(ctx, changed, at.Add(-issueFullReadInterval), &at), s.db.MarkReposChecked(ctx, failed, before, nil))
		})
	}
	return owed, reads.Wait()
}

type repoCheckCount struct {
	Total int `json:"totalCount"`
}

type repoCheckAnswer struct {
	ID         int64                         `json:"databaseId"`
	Name       string                        `json:"nameWithOwner"`
	Archived   bool                          `json:"isArchived"`
	Visibility githubv4.RepositoryVisibility `json:"visibility"`
	Issues     repoCheckCount                `json:"issues"`
	PRs        repoCheckCount                `json:"pullRequests"`
	Release    platform.Release              `json:"latestRelease"`
	Releases   struct {
		Nodes []struct {
			PublishedAt time.Time
		}
	} `json:"releases"`
}

// differs reports whether the answer disagrees with what is stored.
func (r repoCheckAnswer) differs(row db.RepoCheck, c orgCandidate, interval time.Duration) bool {
	ref := c.ref
	id, _ := ref.Key.ID()
	if r.ID != id || !strings.EqualFold(r.Name, ref.Owner+"/"+ref.Name) || r.Archived != ref.Archived ||
		c.row.Private != nil && *c.row.Private != (r.Visibility == githubv4.RepositoryVisibilityPrivate) ||
		r.Issues.Total != row.Issues || r.PRs.Total != row.PullRequests {
		return true
	}
	if r.Archived {
		return c.row.Private == nil && r.Visibility == ""
	}
	// A backport or prerelease can appear without moving the latest release.
	since := cmp.Or(c.lastRead(), c.row.CreatedAt).Add(-interval)
	for _, release := range r.Releases.Nodes {
		if release.PublishedAt.After(since) {
			return true
		}
	}
	return row.LatestRelease != nil && r.Release.TagName != *row.LatestRelease
}

func (s *Syncer) checkRepoBatch(ctx context.Context, g *GraphQLFetcher, batch []db.RepoCheck, refs map[int64]orgCandidate) (checked, changed, failed []int64) {
	owner := refs[batch[0].ID].ref.Owner
	var query strings.Builder
	query.WriteString("query {")
	for _, row := range batch {
		fmt.Fprintf(&query, "r%d:repository(owner:%q,name:%q){...summary} ", row.ID, owner, refs[row.ID].ref.Name)
	}
	query.WriteString("} fragment summary on Repository {databaseId nameWithOwner isArchived visibility issues(states:OPEN){totalCount} pullRequests(states:OPEN){totalCount} latestRelease{tagName name url publishedAt} releases(first:10,orderBy:{field:CREATED_AT,direction:DESC}){nodes{publishedAt}}}")
	result, err := g.fetchBatch(tokenauth.WithGitHubOwner(ctx, owner), query.String(), nil)
	missing, unknown := map[string]bool{}, map[string]bool{}
	for _, problem := range result.Errors {
		if len(problem.Path) == 0 {
			err = errors.New(problem.Message)
			break
		}
		alias, _ := problem.Path[0].(string)
		if problem.Type == "NOT_FOUND" && len(problem.Path) == 1 {
			missing[alias] = true
		} else {
			unknown[alias] = true
			slog.Warn("check repository failed", "owner", owner, "path", problem.Path, "err", problem.Message)
		}
	}
	if err != nil {
		slog.Warn("check repository batch failed", "owner", owner, "err", err)
	}
	for _, row := range batch {
		alias := "r" + strconv.FormatInt(row.ID, 10)
		var repo repoCheckAnswer
		switch {
		case err != nil || unknown[alias], !missing[alias] && json.Unmarshal(result.Data[alias], &repo, json.MatchCaseInsensitiveNames(true)) != nil:
			failed = append(failed, row.ID)
		case missing[alias] || repo.differs(row, refs[row.ID], s.interval):
			changed = append(changed, row.ID)
		default:
			var saveErr error
			if repo.Archived && refs[row.ID].row.Private == nil {
				saveErr = s.db.UpdateRepoProviderObservation(ctx, row.ID, db.RepoProviderMetadata{Private: new(repo.Visibility == githubv4.RepositoryVisibilityPrivate)}, nil, nil)
			} else if !repo.Archived && row.LatestRelease == nil && repo.Release.TagName != "" {
				saveErr = s.db.SeedRepoRelease(ctx, row.ID, repoReleaseFromPlatform(repo.Release))
			}
			if saveErr != nil {
				slog.Warn("save listed repository", "repo", repo.Name, "err", saveErr)
				failed = append(failed, row.ID)
				continue
			}
			checked = append(checked, row.ID)
		}
	}
	return
}
