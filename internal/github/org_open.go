package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

type orgOpenNode struct {
	Typename string `graphql:"__typename"`
	Issue    struct {
		platformgithub.GraphQLIssueFields
		Repository struct {
			DatabaseID int64 `graphql:"databaseId"`
		}
	} `graphql:"... on Issue"`
	PullRequest struct {
		platformgithub.GraphQLPRFields
		Repository struct {
			DatabaseID int64 `graphql:"databaseId"`
		}
	} `graphql:"... on PullRequest"`
}

type orgOpenSearch struct {
	Search struct {
		IssueCount int
		Nodes      []orgOpenNode
		PageInfo   platformgithub.GraphQLPageInfo
	} `graphql:"search(query:$query,type:ISSUE,first:50,after:$cursor)"`
}

type tooManyItemsError int

func (e tooManyItemsError) Error() string {
	return fmt.Sprintf("GitHub search exceeds batch limit: %d items", e)
}

func (g *GraphQLFetcher) fetchItems(ctx context.Context, owner string, names []string, filter string, limit int) ([]orgOpenNode, error) {
	ctx = tokenauth.WithGitHubOwner(ctx, owner)
	base := "repo:" + owner + "/" + strings.Join(names, " repo:"+owner+"/") + " " + filter + " sort:created-desc"
	search := base
	var until time.Time
	var cursor *string
	var items []orgOpenNode
	expected := -1
	seen := make(map[string]bool)
	for {
		var q orgOpenSearch
		if err := g.client.Query(ctx, &q, map[string]any{"query": githubv4.String(search), "cursor": (*githubv4.String)(cursor)}); err != nil {
			return nil, err
		}
		page := q.Search
		if expected < 0 {
			expected = page.IssueCount
			if limit > 0 && expected > limit {
				return nil, tooManyItemsError(expected)
			}
		}
		if (cursor == nil || page.PageInfo.HasNextPage) && len(page.Nodes) < min(page.IssueCount, 50) {
			return nil, fmt.Errorf("GitHub returned %d of %d items", len(page.Nodes), page.IssueCount)
		}
		for _, n := range page.Nodes {
			// Both fragments receive the shared fields.
			if n.Issue.ID == "" || n.Issue.Repository.DatabaseID == 0 {
				return nil, errors.New("unidentified GitHub search result")
			}
			if !seen[n.Issue.ID] {
				items = append(items, n)
				seen[n.Issue.ID] = true
			}
		}
		if page.IssueCount <= 50 || cursor != nil && !page.PageInfo.HasNextPage {
			if filter != "is:open" && len(items) < expected {
				return nil, fmt.Errorf("GitHub returned %d distinct items of %d", len(items), expected)
			}
			return items, nil
		}
		// Repeat the boundary second so closing an earlier item cannot shift the next page.
		// A full page within one second cannot move that boundary, so follow its cursor.
		oldest := page.Nodes[len(page.Nodes)-1].Issue.CreatedAt
		switch {
		case !oldest.IsZero() && (until.IsZero() || oldest.Before(until)):
			until, cursor = oldest, nil
			search = base + " created:<=" + until.UTC().Format(time.RFC3339)
		case page.PageInfo.HasNextPage && (cursor == nil || *cursor != page.PageInfo.EndCursor):
			cursor = &page.PageInfo.EndCursor
		default:
			return nil, errors.New("GitHub search window did not advance")
		}
	}
}

func (s *Syncer) listOpenItems(ctx context.Context, state *runState, groups [][]orgCandidate) map[int64]bool {
	covered := make(map[int64]bool)
	var mu sync.Mutex
	ctx = WithEssentialSyncBudget(WithSyncSpendKind(ctx, SyncSpendDiscovery))
	deadline := s.nowUTC().Add(s.interval)
	var stopped sync.Map
	var reads errgroup.Group
	reads.SetLimit(max(1, int(s.parallelism.Load())))
	for _, group := range groups {
		bucket, _ := s.bucketKeyForRepo(group[0].ref, false)
		for batch := range slices.Chunk(group, 50) {
			reads.Go(func() error {
				if _, stop := stopped.Load(bucket); stop || ctx.Err() != nil || !s.nowUTC().Before(deadline) {
					return nil
				}
				repo := batch[0].ref
				ids, err := s.listOpenBatch(ctx, batch)
				if err == nil {
					mu.Lock()
					for _, id := range ids {
						covered[id] = true
					}
					mu.Unlock()
				} else {
					s.recordRunError(state, repo, err, fmt.Sprintf("list open items for %s/%s: %v", repo.Owner, repo.Name, err))
					if errors.Is(err, platform.ErrRateLimited) || errors.Is(err, platform.ErrSyncBudgetExhausted) {
						stopped.Store(bucket, true)
					}
				}
				return nil
			})
		}
	}
	_ = reads.Wait()
	return covered
}

func (s *Syncer) orgFetcher(ctx context.Context, repo RepoRef) (*GraphQLFetcher, error) {
	fetcher := s.fetcherForContext(ctx, repo)
	if fetcher == nil {
		return nil, errors.New("GitHub GraphQL unavailable")
	}
	if !s.graphQLReadAllowed(ctx, repo, fetcher) {
		return nil, platform.ErrRateLimited
	}
	return fetcher, nil
}

// Only revisit items already open before the listing inserts new ones.
func (s *Syncer) prepareOpenBatch(ctx context.Context, batch []orgCandidate) (time.Time, error) {
	at := batch[0].row.CreatedAt
	for _, c := range batch {
		if c.row.CreatedAt.Before(at) {
			at = c.row.CreatedAt
		}
		if c.ref.Archived {
			if _, err := s.archivedWorklist(ctx, c.row.ID); err != nil {
				return time.Time{}, err
			}
		}
	}
	return at, nil
}

func (s *Syncer) listOpenBatch(ctx context.Context, batch []orgCandidate) ([]int64, error) {
	ids, err := s.searchOpenBatch(ctx, batch)
	if err != nil || len(ids) > 0 {
		return ids, err
	}
	// A replacement answered for an old name. Retry by ID next pass, since
	// search results don't say which of the requested names was reused.
	at := s.nowUTC()
	for _, c := range batch {
		if err := s.db.UpdateRepoSyncStarted(ctx, c.row.ID, at); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (s *Syncer) searchOpenBatch(ctx context.Context, batch []orgCandidate) ([]int64, error) {
	fetcher, err := s.orgFetcher(ctx, batch[0].ref)
	if err != nil {
		return nil, err
	}
	at, err := s.prepareOpenBatch(ctx, batch)
	if err != nil {
		return nil, err
	}
	return s.searchItems(ctx, fetcher, batch, "is:open", 0, at)
}

// A search that includes an unknown repository can still publish known items,
// but cannot establish coverage for the requested repositories.
func (s *Syncer) searchItems(ctx context.Context, fetcher *GraphQLFetcher, batch []orgCandidate, filter string, limit int, at time.Time) ([]int64, error) {
	ids := make(map[int64]int64, len(batch))
	var names []string
	var rows []int64
	for _, c := range batch {
		id, _ := c.ref.Key.ID()
		ids[id] = c.row.ID
		names = append(names, c.ref.Name)
		rows = append(rows, c.row.ID)
	}
	nodes, err := fetcher.fetchItems(ctx, batch[0].ref.Owner, names, filter, limit)
	if err != nil {
		return nil, err
	}
	mergers := make(map[*db.MergeRequest]*db.MREvent)
	var prs []*db.MergeRequest
	var issues []*db.Issue
	for _, n := range nodes {
		repoID, ok := ids[n.Issue.Repository.DatabaseID]
		if !ok {
			rows = nil
			continue
		}
		switch n.Typename {
		case "PullRequest":
			pr := platformgithub.AdaptPR(&platformgithub.GraphQLPR{GraphQLPRFields: n.PullRequest.GraphQLPRFields})
			pr.Additions, pr.Deletions, pr.MergeableState = nil, nil, nil
			mr, err := NormalizePR(repoID, pr)
			if err != nil {
				return nil, err
			}
			prs = append(prs, mr)
			if mr.MergedAt != nil && pr.GetMergedBy() != nil {
				mergers[mr] = NormalizeTimelineEvent(0, platformgithub.PullRequestTimelineEvent{EventType: "merged", Actor: platformgithub.ActorLogin(pr.GetMergedBy()), CreatedAt: *mr.MergedAt})
			}
		case "Issue":
			issue, err := NormalizeIssue(repoID, adaptIssue(&platformgithub.GraphQLIssue{GraphQLIssueFields: n.Issue.GraphQLIssueFields}))
			if err != nil {
				return nil, err
			}
			issues = append(issues, issue)
		}
	}
	var mark []int64
	if !at.IsZero() {
		mark = rows
	}
	err = s.db.InsertNewItems(ctx, mark, at, prs, issues, mergers)
	if err == nil && s.onInitialMRList != nil && len(prs)+len(issues) > 0 {
		s.onInitialMRList()
	}
	return rows, err
}
