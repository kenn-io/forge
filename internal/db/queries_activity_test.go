package db

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestActivitySinceOffsetsMatchUTC(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	cut := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	repo := insertTestRepo(t, d, "acme", "widget")
	insertTestMRWithOptions(t, d, testMR(repo, 1, withMRAuthor("Before"), withMRActivity(cut.Add(-time.Second))))
	insertTestMRWithOptions(t, d, testMR(repo, 2, withMRAuthor("At"), withMRActivity(cut)))
	parent := insertTestMRWithOptions(t, d, testMR(repo, 4, withMRAuthor("Parent"), withMRActivity(cut.Add(-time.Hour))))
	require.NoError(t, d.UpsertMREvents(ctx, []MREvent{{MergeRequestID: parent, EventType: "issue_comment", Author: "Commenter", CreatedAt: cut, DedupeKey: "comment"}}))
	//nolint:forbidigo // Exercise equivalent instants with different offsets.
	for _, zone := range []*time.Location{time.FixedZone("-05:00", -5*60*60), time.FixedZone("+09:00", 9*60*60)} {
		input := cut.In(zone).Format(time.RFC3339)
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			since, err := time.Parse(time.RFC3339, input)
			require.NoError(t, err)
			items, err := d.ListActivity(ctx, ListActivityOpts{Since: &since, Limit: 50})
			require.NoError(t, err)
			var keys []string
			for _, item := range items {
				keys = append(keys, fmt.Sprintf("%s:%d", item.ActivityType, item.ItemNumber))
			}
			assert.ElementsMatch(t, []string{"new_pr:2", "comment:4"}, keys)
			subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{Since: &since, Limit: 50})
			require.NoError(t, err)
			var numbers []int
			for _, subject := range subjects {
				numbers = append(numbers, subject.Subject.Key.ItemNumber)
			}
			assert.ElementsMatch(t, []int{2, 4}, numbers)
			authors, err := d.ListActivityAuthors(ctx, ListActivityAuthorsOpts{Since: &since})
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{"At", "Parent"}, authors)
		})
	}
}

func TestListActivity(t *testing.T) { //nolint:tparallel // later subtests observe activity rows inserted into the shared database by earlier subtests.
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()

	repoA := insertTestRepo(t, d, "alice", "alpha")
	repoB := insertTestRepo(t, d, "bob", "beta")

	prID1 := insertTestMR(t, d, repoA, 1, "Fix bug", base)
	prID2 := insertTestMR(
		t, d, repoB, 2, "Add feature", base.Add(1*time.Minute))
	issueID1 := insertTestIssue(
		t, d, repoA, 10, "Crash on startup", base.Add(2*time.Minute))

	err := d.UpsertMREvents(ctx, []MREvent{
		{
			MergeRequestID: prID1, EventType: "issue_comment", Author: "carol",
			Body:      "Looks good to me",
			CreatedAt: base.Add(3 * time.Minute),
			DedupeKey: "comment-1",
		},
		{
			MergeRequestID: prID2, EventType: "review", Author: "dave",
			Summary:   "APPROVED",
			CreatedAt: base.Add(4 * time.Minute),
			DedupeKey: "review-1",
		},
		{
			MergeRequestID: prID1, EventType: "commit", Author: "alice",
			Summary: "abc123", Body: "fix: handle nil",
			CreatedAt: base.Add(5 * time.Minute),
			DedupeKey: "commit-abc123",
		},
		{
			MergeRequestID: prID1, EventType: "review_comment", Author: "eve",
			Body:      "nit: rename var",
			CreatedAt: base.Add(6 * time.Minute),
			DedupeKey: "review_comment-1",
		},
	})
	require.NoError(t, err)

	err = d.UpsertIssueEvents(ctx, []IssueEvent{
		{
			IssueID: issueID1, EventType: "issue_comment", Author: "frank",
			Body:      "Can reproduce on macOS",
			CreatedAt: base.Add(7 * time.Minute),
			DedupeKey: "icomment-1",
		},
	})
	require.NoError(t, err)

	t.Run("unfiltered returns all types in desc order", func(t *testing.T) {
		assert := assert.New(t)
		items, err := d.ListActivity(
			ctx, ListActivityOpts{Limit: 50})
		require.NoError(t, err)
		require.Len(t, items, 8)
		assert.Equal("comment", items[1].ActivityType)
		assert.Equal("eve", items[1].Author)
		assert.Equal("nit: rename var", items[1].BodyPreview)
		assert.Equal("comment", items[0].ActivityType)
		assert.Equal("issue", items[0].ItemType)
		assert.Equal("commit", items[2].ActivityType)
		assert.Equal("review", items[3].ActivityType)
		assert.Equal("comment", items[4].ActivityType)
		assert.Equal("pr", items[4].ItemType)
		assert.Equal("new_issue", items[5].ActivityType)
		assert.Equal("new_pr", items[6].ActivityType)
		assert.Equal(repoB, items[6].RepoID)
		assert.Equal("github.com", items[6].PlatformHost)
		assert.Equal("bob", items[6].RepoOwner)
		assert.Equal("new_pr", items[7].ActivityType)
		assert.Equal(repoA, items[7].RepoID)
		assert.Equal("alice", items[7].RepoOwner)
	})

	t.Run("search diff comments", func(t *testing.T) {
		items, err := d.ListActivity(ctx, ListActivityOpts{Types: []string{"comment"}, Search: "rename var", Limit: 50})
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, "eve", items[0].Author)
		require.NotNil(t, items[0].ItemLastActivityAt)
		assert.True(t, items[0].ItemLastActivityAt.Equal(base.Add(6*time.Minute)))
	})

	t.Run("repo filter", func(t *testing.T) {
		assert := assert.New(t)
		items, err := d.ListActivity(ctx, ListActivityOpts{
			Repo: "alice/alpha", Limit: 50,
		})
		require.NoError(t, err)
		for _, it := range items {
			assert.Equal("alice", it.RepoOwner)
			assert.Equal("alpha", it.RepoName)
		}
	})

	t.Run("multiple repo filters", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()

		firstRepo := insertTestRepoWithHost(t, d, "alice", "alpha", "github.com")
		secondRepo := insertTestRepoWithHost(t, d, "bob", "beta", "ghe.example.com")
		thirdRepo := insertTestRepoWithHost(t, d, "carol", "gamma", "github.com")
		insertTestMR(t, d, firstRepo, 1, "first", base)
		insertTestMR(t, d, secondRepo, 2, "second", base.Add(time.Hour))
		insertTestMR(t, d, thirdRepo, 3, "third", base.Add(2*time.Hour))

		items, err := d.ListActivity(ctx, ListActivityOpts{
			Repo: "github.com/alice/alpha,ghe.example.com/bob/beta",
			RepoFilters: []RepoFilter{
				{PlatformHost: "github.com", RepoPath: "alice/alpha"},
				{PlatformHost: "ghe.example.com", RepoPath: "bob/beta"},
			},
			Limit: 50,
		})
		require.NoError(err)
		require.Len(items, 2)
		assert.Equal([]string{"bob", "alice"}, []string{
			items[0].RepoOwner,
			items[1].RepoOwner,
		})
	})

	t.Run("allowed repo filters apply before the result limit", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()

		trackedRepo := insertTestRepo(t, d, "alice", "alpha")
		untrackedRepo := insertTestRepo(t, d, "bob", "beta")
		insertTestMRWithOptions(t, d, testMR(
			trackedRepo,
			1,
			withMRAuthor("Reviewer"),
			withMRActivity(base),
		))
		insertTestMRWithOptions(t, d, testMR(
			untrackedRepo,
			2,
			withMRAuthor("Reviewer"),
			withMRActivity(base.Add(time.Minute)),
		))
		insertTestMRWithOptions(t, d, testMR(
			untrackedRepo,
			3,
			withMRAuthor("Reviewer"),
			withMRActivity(base.Add(2*time.Minute)),
		))

		items, err := d.ListActivity(ctx, ListActivityOpts{
			AllowedRepoIDs: []int64{trackedRepo},
			Author:         "Reviewer",
			Limit:          2,
		})
		require.NoError(err)
		require.Len(items, 1)
		assert.Equal("alice", items[0].RepoOwner)
		assert.Equal("alpha", items[0].RepoName)
		assert.Equal(1, items[0].ItemNumber)
	})

	t.Run("provider qualified repo filter", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()

		githubRepo, err := seedTestRepo(ctx, d, RepoIdentity{
			Platform:     "github",
			PlatformHost: "github.com",
			Key:          platform.RepositoryIDKey(1001),
			Owner:        "acme",
			Name:         "widgets",
		})
		require.NoError(err)
		giteaRepo, err := seedTestRepo(ctx, d, RepoIdentity{
			Platform:     "gitea",
			PlatformHost: "github.com",
			Key:          platform.RepositoryIDKey(1002),
			Owner:        "acme",
			Name:         "widgets",
		})
		require.NoError(err)
		insertTestMR(t, d, githubRepo, 1, "github provider", base)
		insertTestMR(t, d, giteaRepo, 2, "gitea provider", base.Add(time.Hour))

		items, err := d.ListActivity(ctx, ListActivityOpts{
			Repo: "gitea|github.com/acme/widgets",
			RepoFilters: []RepoFilter{{
				Platform:     "gitea",
				PlatformHost: "github.com",
				RepoPath:     "acme/widgets",
			}},
			Limit: 50,
		})
		require.NoError(err)
		require.Len(items, 1)
		assert.Equal("gitea", items[0].Platform)
		assert.Equal("github.com", items[0].PlatformHost)
		assert.Equal(2, items[0].ItemNumber)
	})

	t.Run("type filter", func(t *testing.T) {
		assert := assert.New(t)
		items, err := d.ListActivity(ctx, ListActivityOpts{
			Types: []string{"new_pr", "new_issue"},
			Limit: 50,
		})
		require.NoError(t, err)
		require.Len(t, items, 3)
		for _, it := range items {
			assert.Contains([]string{"new_pr", "new_issue"}, it.ActivityType)
		}
	})

	t.Run("item type filter applies before the result limit", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "alice", "alpha")
		prID := insertTestMR(t, d, repoID, 1, "Busy pull request", base)
		require.NoError(d.UpsertMREvents(ctx, []MREvent{{
			MergeRequestID: prID,
			EventType:      "commit",
			Author:         "alice",
			CreatedAt:      base.Add(2 * time.Minute),
			DedupeKey:      "newer-pr-commit",
		}}))
		require.NoError(d.UpsertBranchCommits(ctx, []BranchCommit{
			testBranchCommit(repoID, "main", "repo-sha", "repository commit", base.Add(time.Minute)),
		}))

		items, err := d.ListActivity(ctx, ListActivityOpts{
			Types:     []string{"commit", "default_branch_commit"},
			ItemTypes: []string{"repo"},
			Limit:     1,
		})
		require.NoError(err)
		require.Len(items, 1)
		assert.Equal("default_branch_commit", items[0].ActivityType)
		assert.Equal("repository commit", items[0].BodyPreview)
	})

	t.Run("force push events appear in the activity feed", func(t *testing.T) {
		assert := assert.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "alice", "alpha")
		prID := insertTestMR(t, d, repoID, 1, "Rewrite branch", base)

		err := d.UpsertMREvents(ctx, []MREvent{{
			MergeRequestID: prID,
			EventType:      "force_push",
			Author:         "alice",
			Summary:        "abc1234 -> def5678",
			CreatedAt:      base.Add(5 * time.Minute),
			DedupeKey:      "force-push-abc1234-def5678",
		}})
		require.NoError(t, err)

		items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50})
		require.NoError(t, err)
		require.NotEmpty(t, items)
		assert.Equal("force_push", items[0].ActivityType)
		assert.Equal("alice", items[0].Author)
		assert.Equal("Rewrite branch", items[0].ItemTitle)
	})

	t.Run("search filter", func(t *testing.T) {
		assert := assert.New(t)
		items, err := d.ListActivity(ctx, ListActivityOpts{
			Search: "bug", Limit: 50,
		})
		require.NoError(t, err)
		require.NotEmpty(t, items)
		for _, it := range items {
			assert.Equal("Fix bug", it.ItemTitle)
		}
	})

	t.Run("search matches item numbers", func(t *testing.T) {
		for _, search := range []string{"10", "#10"} {
			t.Run(search, func(t *testing.T) {
				assert := assert.New(t)
				require := require.New(t)
				items, err := d.ListActivity(ctx, ListActivityOpts{
					Search: search, Limit: 50,
				})
				require.NoError(err)
				require.Len(items, 2)
				for _, item := range items {
					assert.Equal("issue", item.ItemType)
					assert.Equal(10, item.ItemNumber)
				}
			})
		}
	})

	t.Run("search matches activity actor and item author", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "example", "activity-authors")
		prID := insertTestMRWithOptions(t, d, testMR(
			repoID,
			1,
			withMRTitle("Refactor cache invalidation"),
			withMRAuthor("item-author-one"),
			withMRActivity(base),
		))
		err := d.UpsertMREvents(ctx, []MREvent{{
			MergeRequestID: prID,
			EventType:      "issue_comment",
			Author:         "commenter-one",
			Body:           "Looks ready",
			CreatedAt:      base.Add(time.Minute),
			DedupeKey:      "comment-author-one",
		}})
		require.NoError(err)

		actorItems, err := d.ListActivity(ctx, ListActivityOpts{
			Search: "COMMENTER-ONE", Limit: 50,
		})
		require.NoError(err)
		require.Len(actorItems, 1)
		assert.Equal("comment", actorItems[0].ActivityType)
		assert.Equal("commenter-one", actorItems[0].Author)

		itemAuthorItems, err := d.ListActivity(ctx, ListActivityOpts{
			Search: "ITEM-AUTHOR-ONE", Limit: 50,
		})
		require.NoError(err)
		require.Len(itemAuthorItems, 2)
		for _, it := range itemAuthorItems {
			assert.Equal("item-author-one", it.ItemAuthor)
		}
	})

	t.Run("author filter matches the PR author instead of child activity actors", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "example", "actor-filter")
		prID := insertTestMRWithOptions(t, d, testMR(
			repoID,
			1,
			withMRAuthor("Alice"),
			withMRActivity(base),
		))
		require.NoError(d.UpsertMREvents(ctx, []MREvent{
			{
				MergeRequestID: prID,
				EventType:      "issue_comment",
				Author:         "Reviewer",
				CreatedAt:      base.Add(2 * time.Minute),
				DedupeKey:      "newer-reviewer-comment",
			},
			{
				MergeRequestID: prID,
				EventType:      "issue_comment",
				Author:         "Another Participant",
				CreatedAt:      base.Add(time.Minute),
				DedupeKey:      "older-participant-comment",
			},
		}))

		items, err := d.ListActivity(ctx, ListActivityOpts{
			Author: "ALICE",
			Limit:  50,
		})
		require.NoError(err)
		require.Len(items, 3)
		for _, item := range items {
			assert.Equal("Alice", item.ItemAuthor)
		}

		commenterItems, err := d.ListActivity(ctx, ListActivityOpts{
			Author: "reviewer",
			Limit:  50,
		})
		require.NoError(err)
		assert.Empty(commenterItems)
	})

	t.Run("limit and before cursor", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		page1, err := d.ListActivity(
			ctx, ListActivityOpts{Limit: 3})
		require.NoError(err)
		require.Len(page1, 3)

		last := page1[2]
		page2, err := d.ListActivity(ctx, ListActivityOpts{
			Limit:          3,
			BeforeTime:     &last.CreatedAt,
			BeforeSource:   last.Source,
			BeforeSourceID: last.SourceID,
		})
		require.NoError(err)
		require.Len(page2, 3)

		seen := make(map[string]bool)
		for _, it := range page1 {
			key := fmt.Sprintf("%s:%d", it.Source, it.SourceID)
			seen[key] = true
		}
		for _, it := range page2 {
			key := fmt.Sprintf("%s:%d", it.Source, it.SourceID)
			assert.False(seen[key], "duplicate across pages: %s", key)
		}
	})

	t.Run("after cursor for polling", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		all, err := d.ListActivity(
			ctx, ListActivityOpts{Limit: 50})
		require.NoError(err)
		newest := all[0]

		err = d.UpsertMREvents(ctx, []MREvent{
			{
				MergeRequestID: prID1, EventType: "issue_comment", Author: "grace",
				Body:      "New comment",
				CreatedAt: base.Add(10 * time.Minute),
				DedupeKey: "comment-new",
			},
		})
		require.NoError(err)

		newItems, err := d.ListActivity(ctx, ListActivityOpts{
			Limit:         50,
			AfterTime:     &newest.CreatedAt,
			AfterSource:   newest.Source,
			AfterSourceID: newest.SourceID,
		})
		require.NoError(err)
		require.Len(newItems, 1)
		assert.Equal("grace", newItems[0].Author)
	})

	t.Run("since time window", func(t *testing.T) {
		assert := assert.New(t)
		since := base.Add(4 * time.Minute)
		items, err := d.ListActivity(ctx, ListActivityOpts{
			Limit: 50,
			Since: &since,
		})
		require.NoError(t, err)
		for _, it := range items {
			assert.Condition(func() bool {
				return !it.CreatedAt.Before(since)
			}, "item %s:%d has created_at %v before since %v", it.Source, it.SourceID, it.CreatedAt, since)
		}
		// base+4m is review, base+5m is commit, base+6m is diff comment, base+7m is issue comment,
		// base+10m is comment-new from after cursor test = 5 items
		assert.Len(items, 5)
	})

	t.Run("includes branch commits and force pushes with stable cursor order", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "alice", "alpha")
		prID := insertTestMR(t, d, repoID, 1, "Review branch", base.Add(-time.Hour))

		require.NoError(d.UpsertMREvents(ctx, []MREvent{{
			MergeRequestID: prID,
			EventType:      "issue_comment",
			Author:         "reviewer",
			Body:           "same timestamp comment",
			CreatedAt:      base,
			DedupeKey:      "same-time-comment",
		}}))
		require.NoError(d.UpsertBranchCommits(ctx, []BranchCommit{
			{
				RepoID:         repoID,
				BranchName:     "main",
				CommitSHA:      "1111111111111111111111111111111111111111",
				AuthorName:     "Alice",
				AuthorEmail:    "alice@example.com",
				AuthoredAt:     base.Add(-time.Minute),
				CommitterName:  "Alice",
				CommitterEmail: "alice@example.com",
				CommittedAt:    base,
				Subject:        "newer branch commit",
			},
			{
				RepoID:         repoID,
				BranchName:     "main",
				CommitSHA:      "2222222222222222222222222222222222222222",
				AuthorName:     "Bob",
				AuthorEmail:    "bob@example.com",
				AuthoredAt:     base.Add(-30 * time.Second),
				CommitterName:  "Bob",
				CommitterEmail: "bob@example.com",
				CommittedAt:    base,
				Subject:        "older branch commit",
			},
		}))
		require.NoError(d.InsertBranchForcePush(ctx, BranchForcePush{
			RepoID:     repoID,
			BranchName: "main",
			BeforeSHA:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			AfterSHA:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			DetectedAt: base,
		}))

		items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 10})
		require.NoError(err)
		require.Len(items, 5)
		assert.Equal([]string{"pre", "bfp", "bc", "bc", "pr"}, activitySources(items))
		assert.Equal([]string{
			"comment",
			"default_branch_force_push",
			"default_branch_commit",
			"default_branch_commit",
			"new_pr",
		}, activityTypes(items))
		assert.Equal("newer branch commit", items[2].BodyPreview)
		assert.Equal("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa -> bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", items[1].BodyPreview)

		page1, err := d.ListActivity(ctx, ListActivityOpts{Limit: 2})
		require.NoError(err)
		require.Len(page1, 2)
		last := page1[1]
		page2, err := d.ListActivity(ctx, ListActivityOpts{
			Limit:          10,
			BeforeTime:     &last.CreatedAt,
			BeforeSource:   last.Source,
			BeforeSourceID: last.SourceID,
		})
		require.NoError(err)
		require.NotEmpty(page2)

		seen := make(map[string]bool)
		for _, item := range page1 {
			seen[activityKey(item)] = true
		}
		for _, item := range page2 {
			assert.False(seen[activityKey(item)], "duplicate across pages: %s", activityKey(item))
		}
	})

	t.Run("repo filters include branch activity only for matching repos", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		firstRepo := insertTestRepoWithHost(t, d, "alice", "alpha", "github.com")
		secondRepo := insertTestRepoWithHost(t, d, "bob", "beta", "ghe.example.com")
		require.NoError(d.UpsertBranchCommits(ctx, []BranchCommit{
			testBranchCommit(firstRepo, "main", "alice-sha", "alice branch work", base),
			testBranchCommit(secondRepo, "main", "bob-sha", "bob branch work", base.Add(time.Minute)),
		}))
		require.NoError(d.InsertBranchForcePush(ctx, BranchForcePush{
			RepoID:     secondRepo,
			BranchName: "main",
			BeforeSHA:  "before-bob",
			AfterSHA:   "after-bob",
			DetectedAt: base.Add(2 * time.Minute),
		}))

		items, err := d.ListActivity(ctx, ListActivityOpts{
			Repo: "ghe.example.com/bob/beta",
			RepoFilters: []RepoFilter{{
				PlatformHost: "ghe.example.com",
				RepoPath:     "bob/beta",
			}},
			Limit: 50,
		})
		require.NoError(err)
		require.Len(items, 2)
		for _, item := range items {
			assert.Equal("ghe.example.com", item.PlatformHost)
			assert.Equal("bob", item.RepoOwner)
			assert.Equal("beta", item.RepoName)
		}
	})

	t.Run("time window uses committed and detected timestamps", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "alice", "alpha")
		require.NoError(d.UpsertBranchCommits(ctx, []BranchCommit{
			testBranchCommit(repoID, "main", "old-commit-sha", "old branch commit", base.Add(-time.Hour)),
			testBranchCommit(repoID, "main", "new-commit-sha", "new branch commit", base.Add(time.Hour)),
		}))
		require.NoError(d.InsertBranchForcePush(ctx, BranchForcePush{
			RepoID:     repoID,
			BranchName: "main",
			BeforeSHA:  "old-before",
			AfterSHA:   "old-after",
			DetectedAt: base.Add(-30 * time.Minute),
		}))
		require.NoError(d.InsertBranchForcePush(ctx, BranchForcePush{
			RepoID:     repoID,
			BranchName: "main",
			BeforeSHA:  "new-before",
			AfterSHA:   "new-after",
			DetectedAt: base.Add(30 * time.Minute),
		}))

		since := base
		items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50, Since: &since})
		require.NoError(err)
		require.Len(items, 2)
		assert.Equal([]string{"default_branch_commit", "default_branch_force_push"}, activityTypes(items))
		assert.Equal([]string{"new branch commit", "new-before -> new-after"}, activityBodies(items))
	})

	t.Run("caps oversized default branch commit metadata in activity projection", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "alice", "alpha")
		require.NoError(insertOversizedBranchCommitRow(ctx, d, repoID, base))

		items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50})
		require.NoError(err)
		require.Len(items, 1)
		assert.Equal("default_branch_commit", items[0].ActivityType)
		assert.Len(items[0].BodyPreview, 200)
		assert.Len(items[0].Author, branchCommitIdentityMaxBytes)
		assert.Len(items[0].AuthorName, branchCommitIdentityMaxBytes)
		assert.Len(items[0].AuthorEmail, branchCommitIdentityMaxBytes)
		assert.Len(items[0].CommitterName, branchCommitIdentityMaxBytes)
		assert.Len(items[0].CommitterEmail, branchCommitIdentityMaxBytes)
	})

	t.Run("search matches branch commit metadata and sha prefixes", func(t *testing.T) {
		tests := []struct {
			name   string
			search string
		}{
			{name: "subject", search: "metadata subject"},
			{name: "branch", search: "release/v1"},
			{name: "commit sha prefix", search: "abc123"},
			{name: "author name", search: "Commit Author"},
			{name: "author email", search: "author@example.com"},
			{name: "committer name", search: "Committer Person"},
			{name: "committer email", search: "committer@example.com"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				require := require.New(t)
				d := openTestDB(t)
				ctx := t.Context()
				base := baseTime()
				repoID := insertTestRepo(t, d, "alice", "alpha")
				require.NoError(d.UpsertBranchCommits(ctx, []BranchCommit{{
					RepoID:         repoID,
					BranchName:     "release/v1",
					CommitSHA:      "abc123def456abc123def456abc123def456abcd",
					AuthorName:     "Commit Author",
					AuthorEmail:    "author@example.com",
					AuthoredAt:     base.Add(-time.Minute),
					CommitterName:  "Committer Person",
					CommitterEmail: "committer@example.com",
					CommittedAt:    base,
					Subject:        "metadata subject",
				}}))

				items, err := d.ListActivity(ctx, ListActivityOpts{
					Search: tc.search,
					Limit:  50,
				})
				require.NoError(err)
				require.Len(items, 1)
				require.Equal("default_branch_commit", items[0].ActivityType)
			})
		}
	})

	t.Run("search matches branch force push metadata and sha prefixes", func(t *testing.T) {
		tests := []struct {
			name   string
			search string
		}{
			{name: "branch", search: "release/v2"},
			{name: "before sha prefix", search: "before123"},
			{name: "after sha prefix", search: "after456"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				require := require.New(t)
				d := openTestDB(t)
				ctx := t.Context()
				base := baseTime()
				repoID := insertTestRepo(t, d, "alice", "alpha")
				require.NoError(d.InsertBranchForcePush(ctx, BranchForcePush{
					RepoID:     repoID,
					BranchName: "release/v2",
					BeforeSHA:  "before123abcdef",
					AfterSHA:   "after456abcdef",
					DetectedAt: base,
				}))

				items, err := d.ListActivity(ctx, ListActivityOpts{
					Search: tc.search,
					Limit:  50,
				})
				require.NoError(err)
				require.Len(items, 1)
				require.Equal("default_branch_force_push", items[0].ActivityType)
			})
		}
	})

	t.Run("type filter can hide default branch activity", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "alice", "alpha")
		insertTestMR(t, d, repoID, 1, "Fix bug", base.Add(time.Minute))
		require.NoError(d.UpsertBranchCommits(ctx, []BranchCommit{
			testBranchCommit(repoID, "main", "branch-sha", "branch work", base.Add(2*time.Minute)),
		}))
		require.NoError(d.InsertBranchForcePush(ctx, BranchForcePush{
			RepoID:     repoID,
			BranchName: "main",
			BeforeSHA:  "before-sha",
			AfterSHA:   "after-sha",
			DetectedAt: base.Add(3 * time.Minute),
		}))

		items, err := d.ListActivity(ctx, ListActivityOpts{
			Types: []string{"new_pr"},
			Limit: 50,
		})
		require.NoError(err)
		require.Len(items, 1)
		assert.Equal("new_pr", items[0].ActivityType)
	})

	_ = prID2
}

func TestListActivityOrdersTiedBranchCommitsByRecency(t *testing.T) {
	t.Parallel()
	base := baseTime()
	// tied returns branch commits that share one commit time, newest first as Git lists them.
	tied := func(repoID, newestOrder int64, shas ...string) []BranchCommit {
		commits := make([]BranchCommit, 0, len(shas))
		for i, sha := range shas {
			commit := testBranchCommit(repoID, "main", sha, sha, base)
			commit.ObservedOrder = newestOrder - int64(i)
			commits = append(commits, commit)
		}
		return commits
	}

	for _, tc := range []struct {
		name string
		// syncs are the batches stored before the first page, oldest sync first.
		syncs [][]string
		// reindex stores the last batch again after every page.
		reindex bool
		// rfc3339 names a commit whose time is stored in that form.
		rfc3339 string
		want    []string
	}{
		{name: "one time in two stored forms", syncs: [][]string{{"v2", "v1", "v0"}}, rfc3339: "v1", want: []string{"v2", "v1", "v0"}},
		{name: "one sync", syncs: [][]string{{"v2", "v1", "v0"}}, want: []string{"v2", "v1", "v0"}},
		{name: "several syncs", syncs: [][]string{{"v1", "v0"}, {"v4", "v3", "v2"}}, want: []string{"v4", "v3", "v2", "v1", "v0"}},
		{name: "history indexed again between pages", syncs: [][]string{{"v2", "v1", "v0"}}, reindex: true, want: []string{"v2", "v1", "v0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			repoID := insertTestRepo(t, d, "alice", "alpha")
			insertTestMR(t, d, repoID, 1, "Same second", base)
			insertTestMR(t, d, repoID, 2, "Older", base.Add(-time.Minute))
			for i, shas := range tc.syncs {
				require.NoError(d.UpsertBranchCommits(ctx, tied(repoID, int64(i+1)*1000, shas...)))
			}
			_, err := d.WriteDB().ExecContext(ctx, `UPDATE forge_branch_commits SET committed_at = ? WHERE commit_sha = ?`,
				base.Format(time.RFC3339), tc.rfc3339)
			require.NoError(err)

			page := ListActivityOpts{Limit: 1}
			var visited []string
			for i := range len(tc.want) + 2 {
				items, err := d.ListActivity(ctx, page)
				require.NoError(err)
				require.Len(items, 1)
				last := items[0]
				if last.Source == "bc" {
					visited = append(visited, last.CommitSHA)
				} else {
					visited = append(visited, last.ItemTitle)
				}
				if tc.reindex {
					require.NoError(d.UpsertBranchCommits(ctx, tied(repoID, int64(i+10)*1000, tc.syncs[len(tc.syncs)-1]...)))
				}
				page.BeforeTime, page.BeforeSource, page.BeforeSourceID = &last.CreatedAt, last.Source, last.SourceID
			}
			// "pr" sorts after "bc", so the tied pull request leads.
			assert.Equal(t, append(append([]string{"Same second"}, tc.want...), "Older"), visited)
			items, err := d.ListActivity(ctx, page)
			require.NoError(err)
			assert.Empty(t, items)
		})
	}
}

func TestListActivityKeepsTiedBranchesWhenAnotherIsIndexedAgain(t *testing.T) {
	t.Parallel()
	base := baseTime()

	for _, tc := range []struct {
		name                    string
		otherRepo               bool
		firstBranch, lastBranch string
	}{
		{name: "two repositories", otherRepo: true, firstBranch: "main", lastBranch: "main"},
		{name: "two branches of one repository", firstBranch: "main", lastBranch: "develop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			lastRepo := insertTestRepo(t, d, "alice", "alpha")
			firstRepo := lastRepo
			if tc.otherRepo {
				firstRepo = insertTestRepo(t, d, "alice", "beta")
			}
			// Each call stores a branch as a later sync does, above every earlier order.
			var order int64
			index := func(repoID int64, branch string, shas ...string) {
				order += 1000
				var commits []BranchCommit
				for i, sha := range shas {
					commit := testBranchCommit(repoID, branch, sha, sha, base)
					commit.ObservedOrder = order - int64(i)
					commits = append(commits, commit)
				}
				require.NoError(d.UpsertBranchCommits(ctx, commits))
			}
			index(lastRepo, tc.lastBranch, "a2", "a1", "a0")
			index(firstRepo, tc.firstBranch, "b1", "b0")

			var visited []string
			page := ListActivityOpts{Limit: 1}
			for {
				items, err := d.ListActivity(ctx, page)
				require.NoError(err)
				if len(items) == 0 {
					break
				}
				last := items[0]
				visited = append(visited, last.CommitSHA)
				require.LessOrEqual(len(visited), 5, "%v", visited)
				page.BeforeTime, page.BeforeSource, page.BeforeSourceID = &last.CreatedAt, last.Source, last.SourceID
				// Index the branch that this page did not come from.
				if strings.HasPrefix(last.CommitSHA, "b") {
					index(lastRepo, tc.lastBranch, "a2", "a1", "a0")
				} else {
					index(firstRepo, tc.firstBranch, "b1", "b0")
				}
			}
			assert.Equal(t, []string{"b1", "b0", "a2", "a1", "a0"}, visited)
		})
	}
}

func TestActivityCursorsBoundTiedBranchCommits(t *testing.T) {
	t.Parallel()
	base := baseTime()

	for _, tc := range []struct {
		name                      string
		deleteCursor              bool
		before, after, atOrBefore []string
	}{
		{name: "stored cursor row", before: []string{"v0"}, after: []string{"v3", "v2"}, atOrBefore: []string{"v1", "v0"}},
		// Retention can delete the row a client holds a cursor for. Its place among
		// tied commits is then unknown, so every tied commit is returned.
		{
			name: "deleted cursor row", deleteCursor: true,
			before: []string{"v3", "v2", "v0"}, after: []string{"v3", "v2", "v0"}, atOrBefore: []string{"v3", "v2", "v0"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			repoID := insertTestRepo(t, d, "alice", "alpha")
			var commits []BranchCommit
			for i, sha := range []string{"v3", "v2", "v1", "v0"} {
				commit := testBranchCommit(repoID, "main", sha, sha, base)
				// Orders come from the local clock, so they are negative when it is before 1970.
				commit.ObservedOrder = -int64(i + 1)
				commits = append(commits, commit)
			}
			require.NoError(d.UpsertBranchCommits(ctx, commits))
			var cursorID int64
			require.NoError(d.ReadDB().QueryRowContext(ctx, `SELECT id FROM forge_branch_commits WHERE commit_sha = 'v1'`).Scan(&cursorID))
			if tc.deleteCursor {
				_, err := d.WriteDB().ExecContext(ctx, `DELETE FROM forge_branch_commits WHERE id = ?`, cursorID)
				require.NoError(err)
			}
			list := func(opts ListActivityOpts) []string {
				opts.Limit = 10
				items, err := d.ListActivity(ctx, opts)
				require.NoError(err)
				var shas []string
				for _, item := range items {
					shas = append(shas, item.CommitSHA)
				}
				return shas
			}

			assert := assert.New(t)
			assert.Equal(tc.before, list(ListActivityOpts{BeforeTime: &base, BeforeSource: "bc", BeforeSourceID: cursorID}))
			assert.Equal(tc.after, list(ListActivityOpts{AfterTime: &base, AfterSource: "bc", AfterSourceID: cursorID}))
			assert.Equal(tc.atOrBefore, list(ListActivityOpts{AtOrBeforeTime: &base, AtOrBeforeSource: "bc", AtOrBeforeSourceID: cursorID}))
		})
	}
}

func TestListActivityAtOrBeforeCursorBeyondUnixNanoRange(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	future := time.Date(2500, time.December, 30, 20, 19, 18, 987654321, time.UTC)
	repoID := insertTestRepo(t, d, "example", "future")
	prID := insertTestMR(t, d, repoID, 1, "Future activity", future.Add(-time.Hour))
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: prID,
		EventType:      "issue_comment",
		Author:         "reviewer",
		Body:           "Cursor boundary",
		CreatedAt:      future,
		DedupeKey:      "future-cursor-boundary",
	}}))

	items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 10})
	require.NoError(err)
	require.NotEmpty(items)
	boundary := items[0]
	createdAt, source, sourceID, err := DecodeCursor(
		EncodeCursor(boundary.CreatedAt, boundary.Source, boundary.SourceID),
	)
	require.NoError(err)

	bounded, err := d.ListActivity(ctx, ListActivityOpts{
		Limit:              10,
		AtOrBeforeTime:     &createdAt,
		AtOrBeforeSource:   source,
		AtOrBeforeSourceID: sourceID,
	})
	require.NoError(err)
	require.NotEmpty(bounded)
	assert.Equal(boundary.Source, bounded[0].Source)
	assert.Equal(boundary.SourceID, bounded[0].SourceID)
}

func TestListActivityVisibilityFiltersApplyBeforeLimit(t *testing.T) {
	t.Parallel()

	t.Run("hide closed merged uses notification subject state and keeps unknown state", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		assert := assert.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "example", "visibility")

		insertTestMRWithOptions(t, d, testMR(repoID, 1,
			withMRState(MergeRequestStateClosed),
			withMRActivity(base.Add(6*time.Minute))))
		insertTestMRWithOptions(t, d, testMR(repoID, 2,
			withMRState(MergeRequestStateMerged),
			withMRActivity(base)))
		insertTestMRWithOptions(t, d, testMR(repoID, 4,
			withMRActivity(base.Add(time.Minute))))

		mergedNumber := 2
		unknownNumber := 3
		openNumber := 4
		require.NoError(d.UpsertNotifications(ctx, []Notification{
			{
				Platform: "github", PlatformHost: "github.com",
				PlatformNotificationID: "ntf-merged-limit",
				RepoOwner:              "example", RepoName: "visibility",
				SubjectType: "PullRequest", SubjectTitle: "Merged notification",
				WebURL:     "https://github.com/example/visibility/pull/2",
				ItemNumber: &mergedNumber, ItemType: "pr", ItemAuthor: "human-author",
				Reason: "mention", Unread: true,
				SourceUpdatedAt: base.Add(5 * time.Minute), SyncedAt: base.Add(5 * time.Minute),
			},
			{
				Platform: "github", PlatformHost: "github.com",
				PlatformNotificationID: "ntf-unknown-limit",
				RepoOwner:              "example", RepoName: "visibility",
				SubjectType: "PullRequest", SubjectTitle: "Unknown notification",
				WebURL:     "https://github.com/example/visibility/pull/3",
				ItemNumber: &unknownNumber, ItemType: "pr", ItemAuthor: "human-author",
				Reason: "mention", Unread: true,
				SourceUpdatedAt: base.Add(4 * time.Minute), SyncedAt: base.Add(4 * time.Minute),
			},
			{
				Platform: "github", PlatformHost: "github.com",
				PlatformNotificationID: "ntf-open-limit",
				RepoOwner:              "example", RepoName: "visibility",
				SubjectType: "PullRequest", SubjectTitle: "Open notification",
				WebURL:     "https://github.com/example/visibility/pull/4",
				ItemNumber: &openNumber, ItemType: "pr", ItemAuthor: "human-author",
				Reason: "mention", Unread: true,
				SourceUpdatedAt: base.Add(3 * time.Minute), SyncedAt: base.Add(3 * time.Minute),
			},
		}))

		items, err := d.ListActivity(ctx, ListActivityOpts{
			HideClosedMerged: true,
			Limit:            2,
		})
		require.NoError(err)
		require.Len(items, 2)
		assert.Equal([]int{3, 4}, []int{items[0].ItemNumber, items[1].ItemNumber})
		assert.Equal([]string{"", "open"}, []string{items[0].SubjectState, items[1].SubjectState})
	})

	t.Run("hide bots tests event actors and parent authors", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		assert := assert.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "example", "actors")

		botParentID := insertTestMRWithOptions(t, d, testMR(repoID, 1,
			withMRAuthor("dependabot[bot]"),
			withMRActivity(base.Add(4*time.Minute))))
		humanParentWithBotEventID := insertTestMRWithOptions(t, d, testMR(repoID, 2,
			withMRAuthor("human-author"),
			withMRActivity(base.Add(2*time.Minute))))
		insertTestMRWithOptions(t, d, testMR(repoID, 3,
			withMRAuthor("human-author"),
			withMRActivity(base.Add(3*time.Minute))))
		require.NoError(d.UpsertMREvents(ctx, []MREvent{
			{
				MergeRequestID: humanParentWithBotEventID,
				EventType:      "issue_comment", Author: "review-bot",
				CreatedAt: base.Add(6 * time.Minute), DedupeKey: "bot-comment",
			},
			{
				MergeRequestID: botParentID,
				EventType:      "issue_comment", Author: "human-reviewer",
				CreatedAt: base.Add(5 * time.Minute), DedupeKey: "human-comment",
			},
		}))

		items, err := d.ListActivity(ctx, ListActivityOpts{HideBots: true, Limit: 2})
		require.NoError(err)
		require.Len(items, 2)
		assert.Equal([]string{"comment", "new_pr"}, activityTypes(items))
		assert.Equal([]int{1, 3}, []int{items[0].ItemNumber, items[1].ItemNumber})
		assert.Equal("human-reviewer", items[0].Author)
		assert.Equal("human-author", items[1].ItemAuthor)
	})

	t.Run("hide drafts drops draft pull request events, notifications, and subjects", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		assert := assert.New(t)
		d := openTestDB(t)
		ctx := t.Context()
		base := baseTime()
		repoID := insertTestRepo(t, d, "example", "drafts")

		draftID := insertTestMRWithOptions(t, d, testMR(repoID, 1,
			withMRDraft(),
			withMRActivity(base.Add(3*time.Minute))))
		insertTestMRWithOptions(t, d, testMR(repoID, 2,
			withMRActivity(base.Add(time.Minute))))
		insertTestIssue(t, d, repoID, 3, "Issue stays visible", base)
		require.NoError(d.UpsertMREvents(ctx, []MREvent{{
			MergeRequestID: draftID,
			EventType:      "issue_comment", Author: "reviewer",
			CreatedAt: base.Add(5 * time.Minute), DedupeKey: "draft-comment",
		}}))
		draftNumber := 1
		unsyncedNumber := 4
		require.NoError(d.UpsertNotifications(ctx, []Notification{
			{
				Platform: "github", PlatformHost: "github.com",
				PlatformNotificationID: "ntf-draft",
				RepoOwner:              "example", RepoName: "drafts",
				SubjectType: "PullRequest", SubjectTitle: "Draft notification",
				WebURL:     "https://github.com/example/drafts/pull/1",
				ItemNumber: &draftNumber, ItemType: "pr", ItemAuthor: "author",
				Reason: "mention", Unread: true,
				SourceUpdatedAt: base.Add(4 * time.Minute), SyncedAt: base.Add(4 * time.Minute),
			},
			{
				Platform: "github", PlatformHost: "github.com",
				PlatformNotificationID: "ntf-unsynced",
				RepoOwner:              "example", RepoName: "drafts",
				SubjectType: "PullRequest", SubjectTitle: "Unsynced notification",
				WebURL:     "https://github.com/example/drafts/pull/4",
				ItemNumber: &unsyncedNumber, ItemType: "pr", ItemAuthor: "author",
				Reason: "mention", Unread: true,
				SourceUpdatedAt: base.Add(2 * time.Minute), SyncedAt: base.Add(2 * time.Minute),
			},
		}))

		items, err := d.ListActivity(ctx, ListActivityOpts{HideDrafts: true, Limit: 3})
		require.NoError(err)
		require.Len(items, 3)
		assert.Equal([]string{"notification", "new_pr", "new_issue"}, activityTypes(items))
		assert.Equal([]int{4, 2, 3}, []int{items[0].ItemNumber, items[1].ItemNumber, items[2].ItemNumber})

		unfiltered, err := d.ListActivity(ctx, ListActivityOpts{Limit: 3})
		require.NoError(err)
		assert.Equal([]string{"comment", "notification", "new_pr"}, activityTypes(unfiltered))

		subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{HideDrafts: true, Limit: 10})
		require.NoError(err)
		subjectNumbers := make([]int, 0, len(subjects))
		for _, subject := range subjects {
			subjectNumbers = append(subjectNumbers, subject.Subject.Key.ItemNumber)
		}
		assert.Equal([]int{2, 3}, subjectNumbers)
	})
}

func TestActivityHideMergeQueued(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "example", "queue-filter")
	for _, item := range []struct {
		number int
		state  string
		draft  bool
		queued bool
	}{
		{1, "open", false, true},
		{2, "open", false, false},
		{3, "open", true, false},
		{4, "closed", false, true},
		{5, "merged", false, true},
	} {
		mr := testMR(repoID, item.number, withMRActivity(now))
		mr.State = MergeRequestState(item.state)
		mr.IsDraft = item.draft
		id := insertTestMRWithOptions(t, d, mr)
		_, err := d.UpsertMergeQueueState(ctx, repoID, MergeQueueState{
			Number: item.number, Queued: item.queued, ObservedAt: now,
		})
		require.NoError(err)
		require.NoError(d.UpsertMREvents(ctx, []MREvent{{
			MergeRequestID: id, EventType: "issue_comment", Author: "reviewer",
			CreatedAt: now.Add(time.Duration(10-item.number) * time.Minute),
			DedupeKey: fmt.Sprintf("queue-filter-%d", item.number),
		}}))
	}
	insertTestIssue(t, d, repoID, 1, "Issue sharing the queued PR number", now)
	number := 1
	require.NoError(d.UpsertNotifications(ctx, []Notification{{
		Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "queue-filter-notification",
		RepoOwner: "example", RepoName: "queue-filter", SubjectType: "PullRequest",
		ItemNumber: &number, ItemType: "pr", Reason: "mention", Unread: true,
		SourceUpdatedAt: now.Add(10 * time.Minute), SyncedAt: now,
	}}))
	// The newest rows belong to the queued PR. Exclude them before applying the limit.
	items, err := d.ListActivity(ctx, ListActivityOpts{HideMergeQueued: true, Limit: 4})
	require.NoError(err)
	require.Len(items, 4)
	for index, item := range items {
		assert.Equal(index+2, item.ItemNumber)
		assert.Equal("comment", item.ActivityType)
	}
	subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{HideMergeQueued: true, Limit: 10})
	require.NoError(err)
	require.Len(subjects, 5)
	for _, subject := range subjects {
		assert.False(subject.Subject.Key.ItemType == "pr" && subject.Subject.Key.ItemNumber == 1)
	}
	metadata, err := d.ListWorkspaceSubjectMetadata(ctx, []WorkspaceSubjectKey{
		{RepoID: repoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 1},
		{RepoID: repoID, ItemType: WorkspaceItemTypeIssue, ItemNumber: 1},
	})
	require.NoError(err)
	assert.True(metadata[WorkspaceSubjectKey{RepoID: repoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 1}].IsMergeQueued)
	assert.False(metadata[WorkspaceSubjectKey{RepoID: repoID, ItemType: WorkspaceItemTypeIssue, ItemNumber: 1}].IsMergeQueued)
	_, err = d.UpsertMergeQueueState(ctx, repoID, MergeQueueState{
		Number: 1, RemovedAt: &now, RemovalReason: "checks_failed", ObservedAt: now,
	})
	require.NoError(err)
	items, err = d.ListActivity(ctx, ListActivityOpts{HideMergeQueued: true, Limit: 1})
	require.NoError(err)
	require.Len(items, 1)
	assert.Equal("notification", items[0].ActivityType)
	assert.Equal(1, items[0].ItemNumber)
}

func TestActivityMergeQueuedCoversAutoMergeAndHeldMerges(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "example", "merging-filter")
	// 1 is queued, 2 has provider auto-merge, 3 is held by this server's worker,
	// 4 has nothing pending, and 5 is closed with auto-merge left on.
	for number := 1; number <= 5; number++ {
		mr := testMR(repoID, number, withMRActivity(now))
		mr.AutoMergeEnabled = number == 2 || number == 5
		if number == 5 {
			mr.State = "closed"
		}
		id := insertTestMRWithOptions(t, d, mr)
		_, err := d.UpsertMergeQueueState(ctx, repoID, MergeQueueState{Number: number, Queued: number == 1, ObservedAt: now})
		require.NoError(err)
		require.NoError(d.UpsertMREvents(ctx, []MREvent{{
			MergeRequestID: id, EventType: "issue_comment", Author: "reviewer",
			CreatedAt: now.Add(time.Duration(10-number) * time.Minute),
			DedupeKey: fmt.Sprintf("merging-filter-%d", number),
		}}))
	}
	held := []RepoItemNumber{{RepoID: repoID, Number: 3}}
	itemNumbers := func(opts ListActivityOpts) []int {
		opts.DeferredMergeItems, opts.Limit = held, 10
		items, err := d.ListActivity(ctx, opts)
		require.NoError(err)
		// A pull request has more than one row; compare which ones appear.
		numbers := []int{}
		for _, item := range items {
			if !slices.Contains(numbers, item.ItemNumber) {
				numbers = append(numbers, item.ItemNumber)
			}
		}
		return numbers
	}
	subjectNumbers := func(opts ListActivitySubjectsOpts) []int {
		opts.DeferredMergeItems, opts.Limit = held, 10
		subjects, err := d.ListActivitySubjects(ctx, opts)
		require.NoError(err)
		numbers := []int{}
		for _, subject := range subjects {
			numbers = append(numbers, subject.Subject.Key.ItemNumber)
		}
		return numbers
	}
	assert.ElementsMatch([]int{1, 2, 3}, itemNumbers(ListActivityOpts{OnlyMergeQueued: true}))
	assert.ElementsMatch([]int{4, 5}, itemNumbers(ListActivityOpts{HideMergeQueued: true}))
	assert.ElementsMatch([]int{1, 2, 3}, subjectNumbers(ListActivitySubjectsOpts{OnlyMergeQueued: true}))
	assert.ElementsMatch([]int{4, 5}, subjectNumbers(ListActivitySubjectsOpts{HideMergeQueued: true}))

	metadata, err := d.ListWorkspaceSubjectMetadata(ctx, []WorkspaceSubjectKey{
		{RepoID: repoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 2},
		{RepoID: repoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 5},
	})
	require.NoError(err)
	assert.True(metadata[WorkspaceSubjectKey{RepoID: repoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 2}].IsMergeQueued)
	assert.False(metadata[WorkspaceSubjectKey{RepoID: repoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 5}].IsMergeQueued)
}

func TestListCollapsedActivityProjection(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	repoID := insertTestRepo(t, d, "alice", "alpha")
	prID := insertTestMR(t, d, repoID, 1, "Fix projection", base)
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: prID,
		EventType:      "issue_comment",
		Author:         "reviewer",
		Body:           "original comment",
		CreatedAt:      base.Add(time.Minute),
		DedupeKey:      "projection-comment",
	}}))
	unsyncedNumber := 2
	require.NoError(d.UpsertNotifications(ctx, []Notification{{
		Platform:               "github",
		PlatformHost:           "github.com",
		PlatformNotificationID: "projection-unsynced",
		RepoOwner:              "alice",
		RepoName:               "alpha",
		SubjectType:            "PullRequest",
		SubjectTitle:           "Unsynced projection",
		WebURL:                 "https://github.com/alice/alpha/pull/2",
		ItemNumber:             &unsyncedNumber,
		ItemType:               "pr",
		ItemAuthor:             "contributor",
		Reason:                 "mention",
		Unread:                 true,
		SourceUpdatedAt:        base.Add(30 * time.Second),
		SyncedAt:               base.Add(30 * time.Second),
	}}))

	projection, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		Limit:        50,
		SubjectLimit: 50,
	})
	require.NoError(err)
	require.Len(projection.DirectRows, 1)
	assert.Equal("notification", projection.DirectRows[0].ActivityType)
	assert.Equal("pr", projection.DirectRows[0].ItemType)
	assert.Equal(2, projection.DirectRows[0].ItemNumber)
	require.Len(projection.Subjects, 1)
	assert.Equal(1, projection.Subjects[0].Subject.Key.ItemNumber)
	assert.Equal(EncodeCursor(base.Add(time.Minute), "pre", 1), projection.EventCursor)
	initialLedgerRevision := projection.Subjects[0].EventLedgerRevision
	assert.NotEmpty(initialLedgerRevision)

	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: prID,
		EventType:      "issue_comment",
		Author:         "late-sync",
		CreatedAt:      base.Add(30 * time.Second),
		DedupeKey:      "projection-backfilled-comment",
	}}))

	refreshed, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		Limit:        50,
		SubjectLimit: 50,
	})
	require.NoError(err)
	require.Len(refreshed.Subjects, 1)
	assert.Equal(projection.Subjects[0].ActivityAt, refreshed.Subjects[0].ActivityAt,
		"an older backfill must not change display recency")
	assert.NotEqual(initialLedgerRevision, refreshed.Subjects[0].EventLedgerRevision,
		"the per-parent ledger revision must detect an older backfill")

	backfilledLedgerRevision := refreshed.Subjects[0].EventLedgerRevision
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: prID,
		EventType:      "issue_comment",
		Author:         "reviewer",
		Body:           "edited comment",
		CreatedAt:      base.Add(time.Minute),
		DedupeKey:      "projection-comment",
	}}))

	edited, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		Limit:        50,
		SubjectLimit: 50,
	})
	require.NoError(err)
	require.Len(edited.Subjects, 1)
	assert.Equal(refreshed.Subjects[0].ActivityAt, edited.Subjects[0].ActivityAt,
		"editing an existing event must not change display recency")
	assert.NotEqual(backfilledLedgerRevision, edited.Subjects[0].EventLedgerRevision,
		"the per-parent ledger revision must detect edits to existing events")

	editedLedgerRevision := edited.Subjects[0].EventLedgerRevision
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: prID,
		EventType:      "issue_comment",
		Author:         "reviewer",
		Body:           "edited comment",
		CreatedAt:      base.Add(time.Minute),
		DedupeKey:      "projection-comment",
	}}))
	unchanged, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		Limit:        50,
		SubjectLimit: 50,
	})
	require.NoError(err)
	require.Len(unchanged.Subjects, 1)
	assert.Equal(editedLedgerRevision, unchanged.Subjects[0].EventLedgerRevision,
		"an unchanged event upsert must not invalidate the thread cache")
}

func TestListCollapsedActivityProjectionRetainsVisibleEventsForBotParents(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	repoID := insertTestRepo(t, d, "example", "actors")
	botParentID := insertTestMRWithOptions(t, d, testMR(repoID, 1,
		withMRAuthor("dependabot[bot]"),
		withMRActivity(base)))
	humanParentID := insertTestMRWithOptions(t, d, testMR(repoID, 2,
		withMRAuthor("human-author"),
		withMRActivity(base)))
	require.NoError(d.UpsertMREvents(ctx, []MREvent{
		{
			MergeRequestID: botParentID,
			EventType:      "issue_comment", Author: "human-reviewer",
			CreatedAt: base.Add(2 * time.Minute), DedupeKey: "human-comment-on-bot-parent",
		},
		{
			MergeRequestID: humanParentID,
			EventType:      "issue_comment", Author: "other-reviewer",
			CreatedAt: base.Add(time.Minute), DedupeKey: "human-comment-on-human-parent",
		},
	}))

	projection, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		HideBots: true, Limit: 50,
		SubjectLimit: 50,
	})
	require.NoError(err)
	require.Len(projection.DirectRows, 1)
	assert.Equal("comment", projection.DirectRows[0].ActivityType)
	assert.Equal(1, projection.DirectRows[0].ItemNumber)
	assert.Equal("human-reviewer", projection.DirectRows[0].Author)
	require.Len(projection.Subjects, 1)
	assert.Equal(2, projection.Subjects[0].Subject.Key.ItemNumber,
		"ordinary human-authored parents must remain collapsed")
}

func TestListCollapsedActivityProjectionIncludesParentsRecentOnlyByNotification(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	since := now.Add(-7 * 24 * time.Hour)
	oldActivity := now.Add(-30 * 24 * time.Hour)
	repoID := insertTestRepo(t, d, "alice", "alpha")
	insertTestMR(t, d, repoID, 7, "Old pull request", oldActivity)
	insertTestIssueWithOptions(t, d, testIssue(repoID, 8,
		withIssueTitle("Old issue"),
		withIssueActivity(oldActivity)))
	pullNumber := 7
	issueNumber := 8
	pullNotificationAt := now.Add(-time.Hour)
	issueNotificationAt := now.Add(-2 * time.Hour)
	require.NoError(d.UpsertNotifications(ctx, []Notification{
		{
			Platform: "github", PlatformHost: "github.com",
			PlatformNotificationID: "recent-old-pull",
			RepoOwner:              "alice", RepoName: "alpha",
			SubjectType: "PullRequest", SubjectTitle: "Old pull request",
			WebURL:     "https://github.com/alice/alpha/pull/7",
			ItemNumber: &pullNumber, ItemType: "pr", ItemAuthor: "contributor",
			Reason: "mention", Unread: true,
			SourceUpdatedAt: pullNotificationAt, SyncedAt: pullNotificationAt,
		},
		{
			Platform: "github", PlatformHost: "github.com",
			PlatformNotificationID: "recent-old-issue",
			RepoOwner:              "alice", RepoName: "alpha",
			SubjectType: "Issue", SubjectTitle: "Old issue",
			WebURL:     "https://github.com/alice/alpha/issues/8",
			ItemNumber: &issueNumber, ItemType: "issue", ItemAuthor: "reporter",
			Reason: "subscribed", Unread: true,
			SourceUpdatedAt: issueNotificationAt, SyncedAt: issueNotificationAt,
		},
	}))

	projection, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		Since: &since, Limit: 50,
		SubjectLimit: 50,
	})
	require.NoError(err)
	assert.Empty(projection.DirectRows, "anchored notifications must collapse into their parent summaries")
	require.Len(projection.Subjects, 2)
	assert.Equal(7, projection.Subjects[0].Subject.Key.ItemNumber)
	assert.Equal(pullNotificationAt, projection.Subjects[0].ActivityAt)
	assert.Equal(8, projection.Subjects[1].Subject.Key.ItemNumber)
	assert.Equal(issueNotificationAt, projection.Subjects[1].ActivityAt)

	withoutNotifications, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		Since: &since, Limit: 50, Types: []string{"comment"},
		SubjectLimit: 50,
	})
	require.NoError(err)
	assert.Empty(withoutNotifications.DirectRows)
	assert.Empty(withoutNotifications.Subjects,
		"hidden notifications must not pull otherwise-old parents into the window")
}

// Each in-window parent below is recent through exactly one recency term at
// the inclusive window edge; each excluded parent misses by a second or has
// only activity the feed does not render. The cursor must follow the same
// event filters as the feed.
func TestListCollapsedActivityProjectionWindowEdgesAndCursor(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	since := now.Add(-7 * 24 * time.Hour)
	old := now.Add(-30 * 24 * time.Hour)
	repoID := insertTestRepo(t, d, "acme", "widget")

	insertTestMRWithOptions(t, d, testMR(repoID, 1, withMRAuthor("ann"), withMRActivity(since)))
	merged := testMR(repoID, 2, withMRAuthor("bob"), withMRState(MergeRequestStateMerged), withMRActivity(old))
	merged.MergedAt = &since
	insertTestMRWithOptions(t, d, merged)
	committedID := insertTestMRWithOptions(t, d, testMR(repoID, 3, withMRAuthor("cy"), withMRActivity(old)))
	staleID := insertTestMRWithOptions(t, d, testMR(repoID, 4, withMRAuthor("dan"), withMRActivity(old)))
	insertTestMRWithOptions(t, d, testMR(repoID, 9, withMRAuthor("ivy"), withMRActivity(old)))
	botParentID := insertTestMRWithOptions(t, d, testMR(repoID, 10, withMRAuthor("renovate[bot]"), withMRActivity(old)))
	require.NoError(d.UpsertMREvents(ctx, []MREvent{
		{MergeRequestID: committedID, EventType: "commit", Author: "cy", CreatedAt: since, DedupeKey: "edge-commit"},
		{MergeRequestID: staleID, EventType: "cross_referenced", Author: "dan", CreatedAt: now.Add(-time.Hour), DedupeKey: "unrendered-xref"},
		{MergeRequestID: staleID, EventType: "issue_comment", Author: "dan", CreatedAt: since.Add(-time.Second), DedupeKey: "early-comment"},
		{MergeRequestID: botParentID, EventType: "issue_comment", Author: "carol", CreatedAt: now.Add(-2 * time.Hour), DedupeKey: "human-on-bot"},
		{MergeRequestID: botParentID, EventType: "issue_comment", Author: "renovate[bot]", CreatedAt: now.Add(-time.Hour), DedupeKey: "bot-on-bot"},
	}))

	closed := testIssue(repoID, 5, withIssueAuthor("eve"), withIssueActivity(old))
	closed.State = "closed"
	closed.ClosedAt = &since
	insertTestIssueWithOptions(t, d, closed)
	commentedID := insertTestIssueWithOptions(t, d, testIssue(repoID, 6, withIssueAuthor("fay"), withIssueActivity(old)))
	staleIssueID := insertTestIssueWithOptions(t, d, testIssue(repoID, 7, withIssueAuthor("gil"), withIssueActivity(old)))
	insertTestIssueWithOptions(t, d, testIssue(repoID, 8, withIssueAuthor("hal"), withIssueActivity(old)))
	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{
		{IssueID: commentedID, EventType: "issue_comment", Author: "fay", CreatedAt: since, DedupeKey: "edge-issue-comment"},
		{IssueID: staleIssueID, EventType: "issue_comment", Author: "gil", CreatedAt: since.Add(-time.Second), DedupeKey: "early-issue-comment"},
		{IssueID: staleIssueID, EventType: "assigned", Author: "gil", CreatedAt: now.Add(-time.Hour), DedupeKey: "unrendered-assign"},
	}))

	notifiedIssue, ownPull := 8, 9
	require.NoError(d.UpsertNotifications(ctx, []Notification{
		{
			Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "edge-mention",
			RepoOwner: "acme", RepoName: "widget", SubjectType: "Issue", SubjectTitle: "Issue 8",
			WebURL: "https://github.com/acme/widget/issues/8", ItemNumber: &notifiedIssue, ItemType: "issue",
			ItemAuthor: "hal", Reason: "mention", Unread: true, SourceUpdatedAt: since, SyncedAt: since,
		},
		{
			Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "own-pull",
			RepoOwner: "acme", RepoName: "widget", SubjectType: "PullRequest", SubjectTitle: "PR 9",
			WebURL: "https://github.com/acme/widget/pull/9", ItemNumber: &ownPull, ItemType: "pr",
			ItemAuthor: "ivy", Reason: "author", Unread: true,
			SourceUpdatedAt: now.Add(-time.Hour), SyncedAt: now.Add(-time.Hour),
		},
	}))

	type subjectRow struct {
		ItemType   string
		Number     int
		ActivityAt time.Time
	}
	subjectRows := func(projection ActivityProjection) []subjectRow {
		rows := make([]subjectRow, 0, len(projection.Subjects))
		for _, subject := range projection.Subjects {
			rows = append(rows, subjectRow{
				subject.Subject.Key.ItemType, subject.Subject.Key.ItemNumber, subject.ActivityAt,
			})
		}
		return rows
	}
	directKeys := func(projection ActivityProjection) []string {
		keys := make([]string, 0, len(projection.DirectRows))
		for _, row := range projection.DirectRows {
			keys = append(keys, fmt.Sprintf("%s:%d", row.Source, row.SourceID))
		}
		return keys
	}
	project := func(opts ListActivityOpts) ActivityProjection {
		opts.Since = &since
		opts.Limit = 50
		projection, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
			ListActivityOpts: opts, SubjectLimit: 50,
		})
		require.NoError(err)
		return projection
	}

	all := project(ListActivityOpts{})
	assert.Equal([]subjectRow{
		{"pr", 10, now.Add(-time.Hour)},
		{"pr", 3, since},
		{"pr", 2, since},
		{"pr", 1, since},
		{"issue", 8, since},
		{"issue", 6, since},
		{"issue", 5, since},
	}, subjectRows(all))
	assert.Empty(directKeys(all), "every in-window event collapses into its parent")
	assert.Equal(EncodeCursor(now.Add(-time.Hour), "pre", 5), all.EventCursor)

	hideBots := project(ListActivityOpts{HideBots: true})
	assert.Equal([]subjectRow{
		{"pr", 3, since},
		{"pr", 2, since},
		{"pr", 1, since},
		{"issue", 8, since},
		{"issue", 6, since},
		{"issue", 5, since},
	}, subjectRows(hideBots))
	assert.Equal([]string{"pre:4"}, directKeys(hideBots),
		"a human event on a hidden bot parent stays direct")
	assert.Equal(EncodeCursor(now.Add(-2*time.Hour), "pre", 4), hideBots.EventCursor,
		"the cursor skips the hidden bot comment")

	commits := project(ListActivityOpts{Types: []string{"commit"}})
	assert.Equal([]subjectRow{
		{"pr", 10, now.Add(-time.Hour)},
		{"pr", 3, since},
		{"pr", 2, since},
		{"pr", 1, since},
		{"issue", 6, since},
		{"issue", 5, since},
	}, subjectRows(commits), "hidden notifications do not date their parent")
	assert.Equal(EncodeCursor(since, "pre", 1), commits.EventCursor)

	none := project(ListActivityOpts{Types: []string{"force_push"}})
	assert.Empty(none.EventCursor)

	authors, err := d.ListActivityAuthors(ctx, ListActivityAuthorsOpts{Since: &since})
	require.NoError(err)
	assert.Equal([]string{"renovate[bot]", "ann", "bob", "cy", "eve", "fay", "hal"}, authors)
}

func TestListCollapsedActivityProjectionDetectsIssueCommentEdit(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	repoID := insertTestRepo(t, d, "alice", "alpha")
	issueID := insertTestIssueWithOptions(t, d, testIssue(repoID, 9,
		withIssueTitle("Fix issue projection"),
		withIssueActivity(base)))
	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{{
		IssueID:   issueID,
		EventType: "issue_comment",
		Author:    "reporter",
		Body:      "original issue comment",
		CreatedAt: base.Add(time.Minute),
		DedupeKey: "projection-issue-comment",
	}}))

	projection, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		Limit:        50,
		SubjectLimit: 50,
	})
	require.NoError(err)
	require.Len(projection.Subjects, 1)
	initialLedgerRevision := projection.Subjects[0].EventLedgerRevision

	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{{
		IssueID:   issueID,
		EventType: "issue_comment",
		Author:    "reporter",
		Body:      "edited issue comment",
		CreatedAt: base.Add(time.Minute),
		DedupeKey: "projection-issue-comment",
	}}))

	edited, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		Limit:        50,
		SubjectLimit: 50,
	})
	require.NoError(err)
	require.Len(edited.Subjects, 1)
	assert.Equal(projection.Subjects[0].ActivityAt, edited.Subjects[0].ActivityAt)
	assert.NotEqual(initialLedgerRevision, edited.Subjects[0].EventLedgerRevision,
		"the issue ledger revision must detect edits to existing comments")
}

func TestListCollapsedActivityProjectionDetectsNonNewestNotificationMutation(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	repoID := insertTestRepo(t, d, "alice", "alpha")
	insertTestMR(t, d, repoID, 7, "Fix notification projection", base)
	number := 7
	older := Notification{
		Platform:               "github",
		PlatformHost:           "github.com",
		PlatformNotificationID: "projection-older-notification",
		RepoOwner:              "alice",
		RepoName:               "alpha",
		SubjectType:            "PullRequest",
		SubjectTitle:           "Original notification",
		WebURL:                 "https://github.com/alice/alpha/pull/7",
		ItemNumber:             &number,
		ItemType:               "pr",
		ItemAuthor:             "contributor",
		Reason:                 "mention",
		Unread:                 true,
		SourceUpdatedAt:        base.Add(time.Minute),
		SyncedAt:               base.Add(time.Minute),
	}
	newer := older
	newer.PlatformNotificationID = "projection-newer-notification"
	newer.SubjectTitle = "Newer notification"
	newer.SourceUpdatedAt = base.Add(4 * time.Minute)
	newer.SyncedAt = base.Add(4 * time.Minute)
	require.NoError(d.UpsertNotifications(ctx, []Notification{older, newer}))

	projection, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		Limit:        50,
		SubjectLimit: 50,
	})
	require.NoError(err)
	require.Len(projection.Subjects, 1)
	initialLedgerRevision := projection.Subjects[0].EventLedgerRevision

	older.SubjectTitle = "Edited notification"
	older.Reason = "review_requested"
	older.SourceUpdatedAt = base.Add(2 * time.Minute)
	older.SyncedAt = base.Add(5 * time.Minute)
	require.NoError(d.UpsertNotifications(ctx, []Notification{older}))

	edited, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		Limit:        50,
		SubjectLimit: 50,
	})
	require.NoError(err)
	require.Len(edited.Subjects, 1)
	assert.NotEqual(initialLedgerRevision, edited.Subjects[0].EventLedgerRevision,
		"the parent revision must detect mutation of a non-newest notification")
}

func insertOversizedBranchCommitRow(
	ctx context.Context,
	d *DB,
	repoID int64,
	committedAt time.Time,
) error {
	_, err := d.rw.ExecContext(ctx, `
		INSERT INTO forge_branch_commits (
		    repo_id, branch_name, commit_sha, author_name, author_email,
		    authored_at, committer_name, committer_email, committed_at,
		    subject
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		repoID,
		"main",
		"oversized-branch-sha",
		strings.Repeat("a", branchCommitIdentityMaxBytes+20),
		strings.Repeat("e", branchCommitIdentityMaxBytes+20),
		committedAt.Add(-time.Minute),
		strings.Repeat("c", branchCommitIdentityMaxBytes+20),
		strings.Repeat("m", branchCommitIdentityMaxBytes+20),
		committedAt,
		strings.Repeat("s", branchCommitSubjectMaxBytes+20),
	)
	return err
}

func TestListActivityItemAuthor(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()

	repoID := insertTestRepo(t, d, "alice", "alpha")
	prID := insertTestMRWithOptions(t, d, testMR(repoID, 1,
		withMRTitle("Fix bug"), withMRActivity(base),
		withMRAuthor("pr-author")))
	issueID := insertTestIssueWithOptions(t, d, testIssue(repoID, 10,
		withIssueTitle("Crash on startup"),
		withIssueActivity(base.Add(time.Minute)),
		withIssueAuthor("issue-author")))

	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: prID,
		EventType:      "issue_comment",
		Author:         "pr-commenter",
		Body:           "looks good",
		CreatedAt:      base.Add(2 * time.Minute),
		DedupeKey:      "pr-comment-1",
	}}))
	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{{
		IssueID:   issueID,
		EventType: "issue_comment",
		Author:    "issue-commenter",
		Body:      "me too",
		CreatedAt: base.Add(3 * time.Minute),
		DedupeKey: "issue-comment-1",
	}}))
	require.NoError(d.UpsertBranchCommits(ctx, []BranchCommit{
		testBranchCommit(repoID, "main",
			"1111111111111111111111111111111111111111",
			"branch commit", base.Add(4*time.Minute)),
	}))

	items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50})
	require.NoError(err)

	// Source uniquely identifies each seeded row: pr=new_pr, issue=new_issue,
	// pre=PR event, ise=issue event, bc=branch commit.
	bySource := make(map[string]ActivityItem, len(items))
	for _, it := range items {
		bySource[it.Source] = it
	}

	prComment := bySource["pre"]
	assert.Equal("comment", prComment.ActivityType)
	assert.Equal("pr-commenter", prComment.Author)
	assert.Equal("pr-author", prComment.ItemAuthor)

	newPR := bySource["pr"]
	assert.Equal("new_pr", newPR.ActivityType)
	assert.Equal("pr-author", newPR.ItemAuthor)

	issueComment := bySource["ise"]
	assert.Equal("comment", issueComment.ActivityType)
	assert.Equal("issue-commenter", issueComment.Author)
	assert.Equal("issue-author", issueComment.ItemAuthor)

	newIssue := bySource["issue"]
	assert.Equal("new_issue", newIssue.ActivityType)
	assert.Equal("issue-author", newIssue.ItemAuthor)

	branchCommit := bySource["bc"]
	assert.Equal("default_branch_commit", branchCommit.ActivityType)
	assert.Empty(branchCommit.ItemAuthor)
}

func TestListActivityCarriesParentRecencyWhenNewerEventsAreFiltered(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()

	repoID := insertTestRepo(t, d, "alice", "alpha")
	// The filtered commit is the newest ledger event and must still define
	// the parent's recency on the visible comment row.
	prActivityAt := base.Add(19 * time.Minute)
	prID := insertTestMRWithOptions(t, d, testMR(repoID, 1, withMRActivity(base)))
	issueActivityAt := base.Add(11 * time.Minute)
	issueID := insertTestIssueWithOptions(t, d, testIssue(repoID, 2, withIssueActivity(base)))

	require.NoError(d.UpsertMREvents(ctx, []MREvent{
		{
			MergeRequestID: prID,
			EventType:      "issue_comment",
			Author:         "reviewer",
			CreatedAt:      base.Add(10 * time.Minute),
			DedupeKey:      "visible-comment",
		},
		{
			MergeRequestID: prID,
			EventType:      "commit",
			Author:         "alice",
			CreatedAt:      base.Add(19 * time.Minute),
			DedupeKey:      "filtered-commit",
		},
	}))
	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{{
		IssueID:   issueID,
		EventType: "issue_comment",
		Author:    "reporter",
		CreatedAt: base.Add(11 * time.Minute),
		DedupeKey: "issue-comment",
	}}))

	items, err := d.ListActivity(ctx, ListActivityOpts{
		Types: []string{"comment"},
		Limit: 50,
	})
	require.NoError(err)
	require.Len(items, 2)

	byType := make(map[string]ActivityItem, len(items))
	for _, item := range items {
		byType[item.ItemType] = item
	}
	require.NotNil(byType["pr"].ItemLastActivityAt)
	assert.Equal(prActivityAt, *byType["pr"].ItemLastActivityAt)
	require.NotNil(byType["issue"].ItemLastActivityAt)
	assert.Equal(issueActivityAt, *byType["issue"].ItemLastActivityAt)
	assert.NotContains(activityTypes(items), "commit")
}

func TestListActivitySubjectsUsesAuthoritativeRecencyForWindowAndLimit(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	since := now.Add(-7 * 24 * time.Hour)

	repoID := insertTestRepo(t, d, "alice", "alpha")
	oldCreatedAt := now.Add(-30 * 24 * time.Hour)
	recentActivityAt := now.Add(-time.Hour)
	recentParent := testMR(repoID, 1,
		withMRTitle("Old pull with recent hidden activity"),
		withMRActivity(oldCreatedAt),
	)
	recentParent.UpdatedAt = recentActivityAt
	recentParent.LastActivityAt = recentActivityAt
	recentParentID := insertTestMRWithOptions(t, d, recentParent)
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: recentParentID,
		EventType:      "issue_comment",
		Author:         "reviewer",
		CreatedAt:      recentActivityAt,
		DedupeKey:      "recent-hidden-comment",
	}}))

	olderActivityAt := now.Add(-2 * time.Hour)
	insertTestMRWithOptions(t, d, testMR(repoID, 2,
		withMRTitle("Newer pull with older activity"),
		withMRActivity(olderActivityAt),
	))

	visibleEvents, err := d.ListActivity(ctx, ListActivityOpts{
		Types:     []string{"commit"},
		ItemTypes: []string{"pr", "repo"},
		Since:     &since,
		Limit:     1,
	})
	require.NoError(err)
	assert.Empty(visibleEvents, "the comment is hidden by the event filter")

	subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{
		ItemTypes: []string{"pr", "repo"},
		Since:     &since,
		Limit:     1,
	})
	require.NoError(err)
	require.Len(subjects, 1)
	assert.Equal(1, subjects[0].Subject.Key.ItemNumber)
	assert.Equal("pr", subjects[0].Subject.Key.ItemType)
	assert.Equal("Old pull with recent hidden activity", subjects[0].Subject.Title)
	assert.Equal(recentActivityAt, subjects[0].ActivityAt)
}

func TestListActivitySubjectsPagesEqualTimestamps(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	firstRepo := insertTestRepo(t, d, "alice", "alpha")
	secondRepo := insertTestRepo(t, d, "alice", "beta")
	now := baseTime().Add(123456789 * time.Nanosecond)
	insertTestMRWithOptions(t, d, testMR(firstRepo, 1, withMRActivity(now)))
	insertTestMRWithOptions(t, d, testMR(secondRepo, 2, withMRActivity(now)))
	insertTestMRWithOptions(t, d, testMR(secondRepo, 3, withMRActivity(now)))
	insertTestIssue(t, d, secondRepo, 4, "Issue", now)
	first, err := d.ListActivitySubjects(t.Context(), ListActivitySubjectsOpts{Limit: 2})
	require.NoError(t, err)
	require.Len(t, first, 2)
	assert.Equal(t, 3, first[0].Subject.Key.ItemNumber)
	assert.Equal(t, 2, first[1].Subject.Key.ItemNumber)
	last := first[1]
	second, err := d.ListActivitySubjects(t.Context(), ListActivitySubjectsOpts{Limit: 2, Before: &ActivitySubjectCursor{
		ActivityAt: last.activityAtRaw, RepoID: last.Subject.Key.RepoID, ItemType: last.Subject.Key.ItemType, ItemNumber: last.Subject.Key.ItemNumber,
	}})
	require.NoError(t, err)
	require.Len(t, second, 2)
	assert.Equal(t, "issue", second[0].Subject.Key.ItemType)
	assert.Equal(t, 4, second[0].Subject.Key.ItemNumber)
	assert.Equal(t, 1, second[1].Subject.Key.ItemNumber)
	last = second[1]
	third, err := d.ListActivitySubjects(t.Context(), ListActivitySubjectsOpts{Limit: 2, Before: &ActivitySubjectCursor{
		ActivityAt: last.activityAtRaw, RepoID: last.Subject.Key.RepoID, ItemType: last.Subject.Key.ItemType, ItemNumber: last.Subject.Key.ItemNumber,
	}})
	require.NoError(t, err)
	assert.Empty(t, third)
}

func TestListActivitySubjectsPagesStoredTimestampEncodings(t *testing.T) {
	t.Parallel()
	for _, stored := range []string{"2024-01-15T12:00:00Z", "2024-01-15T12:00:00.123456789Z", "2024-01-15 12:00:00 +0000 UTC"} {
		t.Run(stored, func(t *testing.T) {
			t.Parallel()
			d := openTestDB(t)
			repo := insertTestRepo(t, d, "alice", "alpha")
			insertTestMRWithOptions(t, d, testMR(repo, 1))
			insertTestMRWithOptions(t, d, testMR(repo, 2))
			_, err := d.WriteDB().ExecContext(t.Context(), `UPDATE forge_merge_requests SET created_at = ? WHERE repo_id = ?`, stored, repo)
			require.NoError(t, err)

			first, err := d.ListActivitySubjects(t.Context(), ListActivitySubjectsOpts{Limit: 1})
			require.NoError(t, err)
			require.Len(t, first, 1)
			assert.Equal(t, 2, first[0].Subject.Key.ItemNumber)
			cursor, err := DecodeActivitySubjectCursor(EncodeActivitySubjectCursor(first[0]))
			require.NoError(t, err)
			second, err := d.ListActivitySubjects(t.Context(), ListActivitySubjectsOpts{Limit: 1, Before: &cursor})
			require.NoError(t, err)
			require.Len(t, second, 1)
			assert.Equal(t, 1, second[0].Subject.Key.ItemNumber)
		})
	}
}

func TestListActivityPagesStoredTimestampEncodings(t *testing.T) {
	t.Parallel()
	const canonical = "2024-01-15 12:00:00 +0000 UTC"
	for _, tc := range []struct {
		name   string
		stored []string // created_at of pull requests 1, 2, ...
		want   []int    // pull requests, newest first
	}{
		{"driver text", []string{canonical, canonical}, []int{2, 1}},
		{"RFC 3339", []string{"2024-01-15T12:00:00Z", "2024-01-15T12:00:00Z"}, []int{2, 1}},
		{"RFC 3339 with nanoseconds", []string{"2024-01-15T12:00:00.123456789Z", "2024-01-15T12:00:00.123456789Z"}, []int{2, 1}},
		{"one instant in every form", []string{
			"2024-01-15T12:00:00Z", canonical, "2024-01-15 12:00:00", "2024-01-15T12:00:00.000Z", canonical,
		}, []int{5, 4, 3, 2, 1}},
		{"one fraction in every form", []string{
			"2024-01-15T12:00:00.500Z", "2024-01-15 12:00:00.5 +0000 UTC", "2024-01-15T12:00:00.5Z", "2024-01-15 12:00:00.500",
		}, []int{4, 3, 2, 1}},
		{"fractions around a whole second", []string{
			"2024-01-15T12:00:00.05Z", canonical, "2024-01-15T12:00:00.5Z", "2024-01-15T12:00:00Z",
			"2024-01-15 12:00:00.123456789 +0000 UTC", "2024-01-15T11:59:59.999Z", "2024-01-15 12:00:01 +0000 UTC",
		}, []int{7, 3, 5, 1, 4, 2, 6}},
		// The feed reads the newest day first, so pages also meet at that cut.
		{"mixed forms a day apart", []string{
			"2024-01-14T12:00:00Z", "2024-01-14 12:00:00 +0000 UTC", "2024-01-14T00:00:00Z", "2024-01-14 23:00:00 +0000 UTC",
			"2024-01-15T12:00:00Z", canonical, "2024-01-15T00:00:00Z", "2024-01-15 10:00:00 +0000 UTC", "2024-01-14 12:00:00",
		}, []int{6, 5, 8, 7, 4, 9, 2, 1, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := openTestDB(t)
			repo := insertTestRepo(t, d, "alice", "alpha")
			for i, stored := range tc.stored {
				insertTestMRWithOptions(t, d, testMR(repo, i+1))
				_, err := d.WriteDB().ExecContext(t.Context(),
					`UPDATE forge_merge_requests SET created_at = ? WHERE repo_id = ? AND number = ?`, stored, repo, i+1)
				require.NoError(t, err)
			}

			since := time.Date(2024, 1, 14, 0, 0, 0, 0, time.UTC)
			for name, base := range map[string]ListActivityOpts{
				"no window":   {},
				"window":      {Since: &since},
				"open window": {Since: &since, HideClosedMerged: true},
			} {
				for limit := 1; limit <= len(tc.stored); limit++ {
					var got []int
					opts := base
					opts.Limit = limit
					for range tc.stored {
						page, err := d.ListActivity(t.Context(), opts)
						require.NoError(t, err)
						if len(page) == 0 {
							break
						}
						for _, item := range page {
							got = append(got, item.ItemNumber)
						}
						last := page[len(page)-1]
						at, source, sourceID, err := DecodeCursor(EncodeCursor(last.CreatedAt, last.Source, last.SourceID))
						require.NoError(t, err)
						opts.BeforeTime, opts.BeforeSource, opts.BeforeSourceID = &at, source, sourceID
					}
					assert.Equal(t, tc.want, got, "page size %d, %s", limit, name)
				}
			}

			all, err := d.ListActivity(t.Context(), ListActivityOpts{})
			require.NoError(t, err)
			for i, item := range all {
				newer, err := d.ListActivity(t.Context(), ListActivityOpts{
					AfterTime: &item.CreatedAt, AfterSource: item.Source, AfterSourceID: item.SourceID,
				})
				require.NoError(t, err)
				assert.Len(t, newer, i, "events after pull request %d", item.ItemNumber)
				upTo, err := d.ListActivity(t.Context(), ListActivityOpts{
					AtOrBeforeTime: &item.CreatedAt, AtOrBeforeSource: item.Source, AtOrBeforeSourceID: item.SourceID,
				})
				require.NoError(t, err)
				assert.Len(t, upTo, len(all)-i, "events up to pull request %d", item.ItemNumber)
			}
		})
	}
}

func TestActivitySubjectCursorValidation(t *testing.T) {
	t.Parallel()
	stamp := time.Date(2024, 1, 2, 3, 4, 5, 123456789, time.UTC)
	subject := ActivitySubject{activityAtRaw: stamp.Format(time.RFC3339Nano), ActivityAt: stamp, Subject: WorkspaceSubjectMetadata{Key: WorkspaceSubjectKey{RepoID: 7, ItemType: "issue", ItemNumber: 9}}}
	cursor, err := DecodeActivitySubjectCursor(EncodeActivitySubjectCursor(subject))
	require.NoError(t, err)
	assert.Equal(t, stamp.Format(time.RFC3339Nano), cursor.ActivityAt)
	assert.Equal(t, int64(7), cursor.RepoID)
	assert.Equal(t, "issue", cursor.ItemType)
	assert.Equal(t, 9, cursor.ItemNumber)
	for _, raw := range []string{"2024-01-15T12:00:00Z|1|pr", "2024-01-15T12:00:00Z|x|pr|1", "2024-01-15T12:00:00Z|1|pr|x"} {
		_, err := DecodeActivitySubjectCursor(base64.RawURLEncoding.EncodeToString([]byte(raw)))
		require.Error(t, err, raw)
	}
	_, err = DecodeActivitySubjectCursor("invalid=")
	require.Error(t, err)
}

func TestListActivitySubjectsSearchAndKeyRestriction(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	repoID := insertTestRepo(t, d, "alice", "alpha")

	firstID := insertTestMRWithOptions(t, d, testMR(repoID, 1,
		withMRTitle("Unrelated parent matched through an event"),
		withMRActivity(now.Add(-time.Hour)),
	))
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{MergeRequestID: firstID, EventType: "issue_comment", Author: "reviewer", Body: "needle", CreatedAt: now, DedupeKey: "match"}}))
	insertTestMRWithOptions(t, d, testMR(repoID, 2,
		withMRTitle("Needle in the parent title"),
		withMRActivity(now.Add(-2*time.Hour)),
	))
	insertTestMRWithOptions(t, d, testMR(repoID, 4, withMRTitle("Unrelated parent without a matching event"), withMRActivity(now.Add(-4*time.Hour))))

	subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{
		Search: "needle", SearchEventOpts: &ListActivityOpts{Search: "needle"}, Limit: 50,
	})
	require.NoError(err)
	require.Len(subjects, 2)
	assert.ElementsMatch([]int{1, 2}, []int{
		subjects[0].Subject.Key.ItemNumber,
		subjects[1].Subject.Key.ItemNumber,
	})

	subjects, err = d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{
		Search: "needle", SearchEventOpts: &ListActivityOpts{Search: "needle"}, Limit: 50,
		Keys: []WorkspaceSubjectKey{{RepoID: repoID, ItemType: "pr", ItemNumber: 1}, {RepoID: repoID, ItemType: "issue", ItemNumber: 2}},
	})
	require.NoError(err)
	require.Len(subjects, 1)
	assert.Equal(1, subjects[0].Subject.Key.ItemNumber)
}

func TestListActivitySearchExcludesNegatedItemAuthor(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	repoID := insertTestRepo(t, d, "example", "negation")
	excludedID := insertTestMRWithOptions(t, d, testMR(repoID, 1,
		withMRTitle("Excluded author's pull"), withMRAuthor("excluded-author"), withMRActivity(base)))
	insertTestMRWithOptions(t, d, testMR(repoID, 2,
		withMRTitle("Kept pull"), withMRAuthor("kept-author"), withMRActivity(base)))
	// A comment by someone else still belongs to the excluded author's pull.
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: excludedID,
		EventType:      "issue_comment",
		Author:         "commenter",
		Body:           "Looks ready",
		CreatedAt:      base.Add(time.Minute),
		DedupeKey:      "negation-comment",
	}}))

	for _, search := range []string{"NOT excluded-author", "!excluded-author"} {
		items, err := d.ListActivity(ctx, ListActivityOpts{Search: search, Limit: 50})
		require.NoError(err)
		require.NotEmpty(items)
		for _, item := range items {
			assert.Equal(2, item.ItemNumber, "search %q", search)
		}
	}
}

func TestListActivitySubjectsExcludesNegatedParentAuthor(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	now := baseTime()
	repoID := insertTestRepo(t, d, "alice", "alpha")
	excludedID := insertTestMRWithOptions(t, d, testMR(repoID, 1,
		withMRTitle("Other work"), withMRAuthor("excluded-author"), withMRActivity(now.Add(-time.Hour))))
	require.NoError(d.UpsertMREvents(t.Context(), []MREvent{{
		MergeRequestID: excludedID, EventType: "issue_comment", Author: "reviewer",
		Body: "needle", CreatedAt: now, DedupeKey: "match",
	}}))
	insertTestMRWithOptions(t, d, testMR(repoID, 2,
		withMRTitle("Needle work"), withMRAuthor("kept-author"), withMRActivity(now.Add(-2*time.Hour))))

	subjects, err := d.ListActivitySubjects(t.Context(), ListActivitySubjectsOpts{
		Search: "needle NOT excluded-author", SearchEventOpts: &ListActivityOpts{Search: "needle"}, Limit: 50,
	})
	require.NoError(err)
	require.Len(subjects, 1)
	assert.Equal(2, subjects[0].Subject.Key.ItemNumber)
}

func testBranchCommit(
	repoID int64,
	branch string,
	sha string,
	subject string,
	committedAt time.Time,
) BranchCommit {
	return BranchCommit{
		RepoID:         repoID,
		BranchName:     branch,
		CommitSHA:      sha,
		AuthorName:     "Test Author",
		AuthorEmail:    "author@example.com",
		AuthoredAt:     committedAt.Add(-time.Minute),
		CommitterName:  "Test Committer",
		CommitterEmail: "committer@example.com",
		CommittedAt:    committedAt,
		Subject:        subject,
	}
}

func activityKey(item ActivityItem) string {
	return fmt.Sprintf("%s:%d", item.Source, item.SourceID)
}

func activitySources(items []ActivityItem) []string {
	sources := make([]string, len(items))
	for i, item := range items {
		sources[i] = item.Source
	}
	return sources
}

func activityTypes(items []ActivityItem) []string {
	types := make([]string, len(items))
	for i, item := range items {
		types[i] = item.ActivityType
	}
	return types
}

func activityBodies(items []ActivityItem) []string {
	bodies := make([]string, len(items))
	for i, item := range items {
		bodies[i] = item.BodyPreview
	}
	return bodies
}

func TestParseDBTime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  time.Time
	}{
		{
			name:  "go time.String format",
			input: "2026-04-09 21:27:11 +0000 UTC",
			want:  time.Date(2026, 4, 9, 21, 27, 11, 0, time.UTC),
		},
		{
			name:  "ISO 8601 UTC",
			input: "2026-04-09T21:27:11Z",
			want:  time.Date(2026, 4, 9, 21, 27, 11, 0, time.UTC),
		},
		{
			name:  "RFC3339 with offset",
			input: "2026-04-09T21:27:11+00:00",
			want:  time.Date(2026, 4, 9, 21, 27, 11, 0, time.UTC),
		},
		{
			name:  "RFC3339Nano",
			input: "2026-04-09T21:27:11.123456Z",
			want:  time.Date(2026, 4, 9, 21, 27, 11, 123456000, time.UTC),
		},
		{
			name:  "local tz with repeated numeric offset",
			input: "2026-04-10 18:48:35 -0400 -0400",
			want:  time.Date(2026, 4, 10, 22, 48, 35, 0, time.UTC),
		},
		{
			name:  "local tz with named zone",
			input: "2026-04-10 18:48:35 -0400 EDT",
			want:  time.Date(2026, 4, 10, 22, 48, 35, 0, time.UTC),
		},
		{
			name:  "bare datetime",
			input: "2026-04-09 21:27:11",
			want:  time.Date(2026, 4, 9, 21, 27, 11, 0, time.UTC),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			got, err := parseDBTime(tc.input)
			require.NoError(t, err)
			assert.True(tc.want.Equal(got),
				"want %v, got %v", tc.want, got)
		})
	}

	t.Run("parsed values use UTC location", func(t *testing.T) {
		t.Parallel()
		assert := assert.New(t)
		got, err := parseDBTime("2026-04-10 18:48:35 -0400 EDT")
		require.NoError(t, err)
		assert.Equal(time.UTC, got.Location())
		assert.Equal(
			time.Date(2026, 4, 10, 22, 48, 35, 0, time.UTC),
			got,
		)
	})

	t.Run("invalid format returns error", func(t *testing.T) {
		t.Parallel()
		assert := assert.New(t)
		_, err := parseDBTime("not-a-date")
		assert.Error(err)
	})
}

func TestUpsertMREventsRewritesLegacyCreatedAtOnConflict(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	repoID := insertTestRepo(t, d, "alice", "alpha")
	prID := insertTestMR(t, d, repoID, 1, "Rewrite timestamps", base)

	_, err := d.WriteDB().ExecContext(ctx, `
		INSERT INTO forge_mr_events
		    (merge_request_id, platform_id, event_type, author, summary, body,
		     metadata_json, created_at, dedupe_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		prID,
		101,
		"issue_comment",
		"reviewer",
		"",
		"legacy row",
		"",
		"2026-04-11 08:00:00 -0400 EDT",
		"comment-legacy",
	)
	require.NoError(err)

	canonical := time.Date(2026, 4, 11, 12, 0, 0, 0, time.UTC)
	err = d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: prID,
		EventType:      "issue_comment",
		Author:         "reviewer",
		Body:           "rewritten",
		CreatedAt:      canonical,
		DedupeKey:      "comment-legacy",
	}})
	require.NoError(err)

	var raw string
	err = d.ReadDB().QueryRowContext(ctx,
		`SELECT created_at FROM forge_mr_events WHERE merge_request_id = ? AND dedupe_key = ?`,
		prID,
		"comment-legacy",
	).Scan(&raw)
	require.NoError(err)
	require.NotContains(raw, "EDT")
	require.NotContains(raw, "-0400")

	events, err := d.ListMREvents(ctx, prID)
	require.NoError(err)
	require.Len(events, 1)
	require.Equal(canonical, events[0].CreatedAt)
}

func TestUpsertMREventsPreservesDirectURLWhenPartialRefreshOmitsIt(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	repoID := insertTestRepo(t, d, "alice", "alpha")
	prID := insertTestMR(t, d, repoID, 1, "Preserve direct URL", base)

	err := d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: prID,
		PlatformID:     new(int64(101)),
		EventType:      "issue_comment",
		Author:         "reviewer",
		Body:           "first",
		CreatedAt:      base,
		DedupeKey:      "comment-direct-url",
		DirectURL:      "https://github.com/alice/alpha/pull/1#issuecomment-101",
	}})
	require.NoError(err)

	err = d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: prID,
		PlatformID:     new(int64(101)),
		EventType:      "issue_comment",
		Author:         "reviewer",
		Body:           "edited",
		CreatedAt:      base.Add(time.Minute),
		DedupeKey:      "comment-direct-url",
	}})
	require.NoError(err)

	events, err := d.ListMREvents(ctx, prID)
	require.NoError(err)
	require.Len(events, 1)
	require.Equal("edited", events[0].Body)
	require.Equal("https://github.com/alice/alpha/pull/1#issuecomment-101", events[0].DirectURL)
}

func TestUpsertIssueEventsRewritesLegacyCreatedAtOnConflict(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	repoID := insertTestRepo(t, d, "alice", "alpha")
	issueID := insertTestIssue(t, d, repoID, 7, "Rewrite timestamps", base)

	_, err := d.WriteDB().ExecContext(ctx, `
		INSERT INTO forge_issue_events
		    (issue_id, platform_id, event_type, author, summary, body,
		     metadata_json, created_at, dedupe_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		issueID,
		202,
		"issue_comment",
		"reporter",
		"",
		"legacy row",
		"",
		"2026-04-11 09:00:00 -0400 EDT",
		"issue-comment-legacy",
	)
	require.NoError(err)

	canonical := time.Date(2026, 4, 11, 13, 0, 0, 0, time.UTC)
	err = d.UpsertIssueEvents(ctx, []IssueEvent{{
		IssueID:   issueID,
		EventType: "issue_comment",
		Author:    "reporter",
		Body:      "rewritten",
		CreatedAt: canonical,
		DedupeKey: "issue-comment-legacy",
	}})
	require.NoError(err)

	var raw string
	err = d.ReadDB().QueryRowContext(ctx,
		`SELECT created_at FROM forge_issue_events WHERE issue_id = ? AND dedupe_key = ?`,
		issueID,
		"issue-comment-legacy",
	).Scan(&raw)
	require.NoError(err)
	require.NotContains(raw, "EDT")
	require.NotContains(raw, "-0400")

	events, err := d.ListIssueEvents(ctx, issueID)
	require.NoError(err)
	require.Len(events, 1)
	require.Equal(canonical, events[0].CreatedAt)
}

func TestUpsertIssueEventsPreservesDirectURLWhenPartialRefreshOmitsIt(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	repoID := insertTestRepo(t, d, "alice", "alpha")
	issueID := insertTestIssue(t, d, repoID, 7, "Preserve issue direct URL", base)

	err := d.UpsertIssueEvents(ctx, []IssueEvent{{
		IssueID:    issueID,
		PlatformID: new(int64(202)),
		EventType:  "issue_comment",
		Author:     "reporter",
		Body:       "first",
		CreatedAt:  base,
		DedupeKey:  "issue-comment-direct-url",
		DirectURL:  "https://github.com/alice/alpha/issues/7#issuecomment-202",
	}})
	require.NoError(err)

	err = d.UpsertIssueEvents(ctx, []IssueEvent{{
		IssueID:    issueID,
		PlatformID: new(int64(202)),
		EventType:  "issue_comment",
		Author:     "reporter",
		Body:       "edited",
		CreatedAt:  base.Add(time.Minute),
		DedupeKey:  "issue-comment-direct-url",
	}})
	require.NoError(err)

	events, err := d.ListIssueEvents(ctx, issueID)
	require.NoError(err)
	require.Len(events, 1)
	require.Equal("edited", events[0].Body)
	require.Equal("https://github.com/alice/alpha/issues/7#issuecomment-202", events[0].DirectURL)
}

func TestListActivityIncludesNotifications(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()

	repoID := insertTestRepo(t, d, "alice", "alpha")
	_ = repoID
	number := 7
	err := d.UpsertNotifications(ctx, []Notification{{
		Platform:               "github",
		PlatformHost:           "github.com",
		PlatformNotificationID: "ntf-1",
		RepoOwner:              "alice",
		RepoName:               "alpha",
		SubjectType:            "PullRequest",
		SubjectTitle:           "Review my change",
		WebURL:                 "https://github.com/alice/alpha/pull/7",
		ItemNumber:             &number,
		ItemType:               "pr",
		ItemAuthor:             "carol",
		Reason:                 "review_requested",
		Unread:                 true,
		SourceUpdatedAt:        base.Add(10 * time.Minute),
		SyncedAt:               base.Add(10 * time.Minute),
	}})
	require.NoError(err)

	items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50})
	require.NoError(err)

	var notif *ActivityItem
	for i := range items {
		if items[i].ActivityType == "notification" {
			notif = &items[i]
			break
		}
	}
	require.NotNil(notif, "notification should appear in the activity feed")
	assert.Equal("ntf", notif.Source)
	assert.Equal("alice", notif.RepoOwner)
	assert.Equal("alpha", notif.RepoName)
	assert.Equal("pr", notif.ItemType)
	assert.Equal(7, notif.ItemNumber)
	assert.Equal("Review my change", notif.ItemTitle)
	assert.Equal("review_requested", notif.BodyPreview)
	assert.Equal("unread", notif.ItemState)
	assert.Equal("https://github.com/alice/alpha/pull/7", notif.ActivityURL)

	// The notification type participates in the type filter like any
	// other activity source.
	filtered, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50, Types: []string{"notification"}})
	require.NoError(err)
	require.Len(filtered, 1)
	assert.Equal("notification", filtered[0].ActivityType)

	// ExcludeNotifications drops them from the union entirely (before
	// the limit), so a disabled feed never lists notification rows.
	excluded, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50, ExcludeNotifications: true})
	require.NoError(err)
	for _, it := range excluded {
		assert.NotEqual("notification", it.ActivityType)
	}
}

func TestListActivityAuthors(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	alphaID := insertTestRepo(t, d, "alice", "alpha")
	betaID := insertTestRepo(t, d, "bob", "beta")

	alphaPRID := insertTestMRWithOptions(t, d, testMR(
		alphaID,
		1,
		withMRAuthor("Alice"),
		withMRActivity(base),
	))
	insertTestIssueWithOptions(t, d, testIssue(
		alphaID,
		2,
		withIssueAuthor("bob"),
		withIssueActivity(base.Add(2*time.Minute)),
	))
	insertTestIssueWithOptions(t, d, testIssue(
		alphaID,
		3,
		withIssueAuthor("Old Actor"),
		withIssueActivity(base.Add(-time.Hour)),
	))
	insertTestMRWithOptions(t, d, testMR(
		betaID,
		1,
		withMRAuthor("Excluded Actor"),
		withMRActivity(base.Add(10*time.Minute)),
	))
	require.NoError(d.UpsertMREvents(ctx, []MREvent{
		{
			MergeRequestID: alphaPRID,
			EventType:      "issue_comment",
			Author:         "Commenter",
			CreatedAt:      base.Add(3 * time.Minute),
			DedupeKey:      "recent-alice-casing",
		},
		{
			MergeRequestID: alphaPRID,
			EventType:      "issue_comment",
			Author:         "",
			CreatedAt:      base.Add(4 * time.Minute),
			DedupeKey:      "empty-actor",
		},
	}))
	commit := testBranchCommit(
		alphaID,
		"main",
		"activity-author-sha",
		"candidate author",
		base.Add(4*time.Minute),
	)
	commit.AuthorName = "Carol"
	require.NoError(d.UpsertBranchCommits(ctx, []BranchCommit{commit}))

	number := 99
	require.NoError(d.UpsertNotifications(ctx, []Notification{
		{
			Platform:               "github",
			PlatformHost:           "github.com",
			PlatformNotificationID: "activity-author-notification",
			RepoOwner:              "alice",
			RepoName:               "alpha",
			SubjectType:            "PullRequest",
			SubjectTitle:           "Review requested",
			WebURL:                 "https://github.com/alice/alpha/pull/99",
			ItemNumber:             &number,
			ItemType:               "pr",
			ItemAuthor:             "Dana",
			Reason:                 "review_requested",
			SourceUpdatedAt:        base.Add(5 * time.Minute),
			SyncedAt:               base.Add(5 * time.Minute),
		},
		{
			Platform:               "github",
			PlatformHost:           "github.com",
			PlatformNotificationID: "activity-author-self-notification",
			RepoOwner:              "alice",
			RepoName:               "alpha",
			SubjectType:            "PullRequest",
			SubjectTitle:           "Own thread",
			WebURL:                 "https://github.com/alice/alpha/pull/99",
			ItemNumber:             &number,
			ItemType:               "pr",
			ItemAuthor:             "Self Actor",
			Reason:                 "author",
			SourceUpdatedAt:        base.Add(6 * time.Minute),
			SyncedAt:               base.Add(6 * time.Minute),
		},
	}))

	repoFilter := RepoFilter{
		Platform:     "github",
		PlatformHost: "github.com",
		RepoOwner:    "alice",
		RepoName:     "alpha",
	}
	since := base.Add(-time.Minute)
	authors, err := d.ListActivityAuthors(ctx, ListActivityAuthorsOpts{
		RepoFilters:    []RepoFilter{repoFilter},
		AllowedRepoIDs: []int64{alphaID},
		NotificationRepoFilters: []NotificationRepoFilter{{
			Platform:     "github",
			PlatformHost: "github.com",
			RepoOwner:    "alice",
			RepoName:     "alpha",
		}},
		Since: &since,
	})
	require.NoError(err)
	require.Equal([]string{"Dana", "Alice", "bob"}, authors)

	authors, err = d.ListActivityAuthors(ctx, ListActivityAuthorsOpts{
		RepoFilters:    []RepoFilter{repoFilter},
		AllowedRepoIDs: []int64{betaID},
		Since:          &since,
	})
	require.NoError(err)
	require.Empty(authors, "explicit repo scope must intersect the allowed repo scope")
}

func TestListActivityAuthorsRankLatestRenderedParentActivity(t *testing.T) { //nolint:tparallel // subtests share the seeded parent-activity database and its statement cache.
	t.Parallel()

	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	repoID := insertTestRepo(t, d, "acme", "widget")
	old := base.Add(-30 * 24 * time.Hour)
	prID := insertTestMRWithOptions(t, d, testMR(repoID, 1, withMRAuthor("alice"), withMRActivity(old)))
	issueID := insertTestIssueWithOptions(t, d, testIssue(repoID, 2, withIssueAuthor("ALICE"), withIssueActivity(old)))
	insertTestMRWithOptions(t, d, testMR(repoID, 3, withMRAuthor("Bob"), withMRActivity(base.Add(time.Minute))))
	quietID := insertTestMRWithOptions(t, d, testMR(repoID, 4, withMRAuthor("Quiet"), withMRActivity(old)))
	require.NoError(t, d.UpsertMREvents(ctx, []MREvent{
		{MergeRequestID: prID, EventType: "issue_comment", Author: "Commenter", CreatedAt: base, DedupeKey: "older-comment"},
		{MergeRequestID: prID, EventType: "review", Author: "Reviewer", CreatedAt: base.Add(2 * time.Minute), DedupeKey: "latest-review"},
		{MergeRequestID: prID, EventType: "labeled", Author: "Labeler", CreatedAt: base.Add(5 * time.Minute), DedupeKey: "hidden-pr-event"},
		{MergeRequestID: quietID, EventType: "labeled", Author: "Labeler", CreatedAt: base.Add(6 * time.Minute), DedupeKey: "quiet-hidden-event"},
	}))
	require.NoError(t, d.UpsertIssueEvents(ctx, []IssueEvent{
		{IssueID: issueID, EventType: "issue_comment", Author: "Commenter", CreatedAt: base.Add(3 * time.Minute), DedupeKey: "latest-comment"},
		{IssueID: issueID, EventType: "labeled", Author: "Labeler", CreatedAt: base.Add(4 * time.Minute), DedupeKey: "hidden-issue-event"},
	}))

	for _, tt := range []struct {
		name  string
		since *time.Time
		want  []string
	}{
		{name: "window", since: new(base), want: []string{"ALICE", "Bob"}},
		{name: "boundary", since: new(base.Add(3 * time.Minute)), want: []string{"ALICE"}},
		{name: "after visible events", since: new(base.Add(4 * time.Minute)), want: []string{}},
		{name: "all history", want: []string{"ALICE", "Bob", "Quiet"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			authors, err := d.ListActivityAuthors(t.Context(), ListActivityAuthorsOpts{Since: tt.since})
			require.NoError(t, err)
			assert.Equal(t, tt.want, authors)
		})
	}
}

func TestListActivityNotificationCarriesSubjectState(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()

	repoID := insertTestRepo(t, d, "alice", "alpha")
	number := 7
	// The notification's linked PR is merged.
	insertTestMRWithOptions(t, d, testMR(repoID, number,
		withMRTitle("Merged change"),
		withMRState(MergeRequestStateMerged),
		withMRActivity(base)))
	require.NoError(d.UpsertNotifications(ctx, []Notification{{
		Platform:               "github",
		PlatformHost:           "github.com",
		PlatformNotificationID: "ntf-merged",
		RepoOwner:              "alice",
		RepoName:               "alpha",
		SubjectType:            "PullRequest",
		SubjectTitle:           "Merged change",
		WebURL:                 "https://github.com/alice/alpha/pull/7",
		ItemNumber:             &number,
		ItemType:               "pr",
		ItemAuthor:             "carol",
		Reason:                 "review_requested",
		Unread:                 true,
		SourceUpdatedAt:        base.Add(10 * time.Minute),
		SyncedAt:               base.Add(10 * time.Minute),
	}}))

	items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50, Types: []string{"notification"}})
	require.NoError(err)
	require.Len(items, 1)
	// item_state still carries the notification's unread/read state; the
	// linked PR's merged state rides in subject_state so the feed can hide
	// closed/merged notifications even with no PR row present.
	assert.Equal("unread", items[0].ItemState)
	assert.Equal("merged", items[0].SubjectState)
}

func TestListActivityNotificationMatchesRepoByIdentity(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	number := 7

	require.NoError(d.UpsertNotifications(ctx, []Notification{{
		Platform:               "github",
		PlatformHost:           "github.com",
		PlatformNotificationID: "ntf-before-repo",
		RepoOwner:              "alice",
		RepoName:               "alpha",
		SubjectType:            "PullRequest",
		SubjectTitle:           "Matched after repo sync",
		WebURL:                 "https://github.com/alice/alpha/pull/7",
		ItemNumber:             &number,
		ItemType:               "pr",
		ItemAuthor:             "carol",
		Reason:                 "mention",
		Unread:                 true,
		SourceUpdatedAt:        base.Add(10 * time.Minute),
		SyncedAt:               base.Add(10 * time.Minute),
	}}))

	repoID := insertTestRepo(t, d, "alice", "alpha")
	insertTestMRWithOptions(t, d, testMR(repoID, number,
		withMRTitle("Matched after repo sync"),
		withMRState(MergeRequestStateMerged),
		withMRActivity(base)))

	items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50, Types: []string{"notification"}})
	require.NoError(err)
	require.Len(items, 1)
	assert.Equal("notification", items[0].ActivityType)
	assert.Equal("alice", items[0].RepoOwner)
	assert.Equal("alpha", items[0].RepoName)
	assert.Equal("merged", items[0].SubjectState)
}

func TestListActivityNotificationRepoFiltersApplyBeforeUnionLimit(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	number := 7

	trackedRepoID := insertTestRepo(t, d, "alice", "alpha")
	removedRepoID := insertTestRepo(t, d, "alice", "removed")
	insertTestMRWithOptions(t, d, testMR(trackedRepoID, number,
		withMRTitle("Tracked notification"),
		withMRActivity(base)))
	insertTestMRWithOptions(t, d, testMR(removedRepoID, number,
		withMRTitle("Removed notification"),
		withMRActivity(base)))
	require.NoError(d.UpsertNotifications(ctx, []Notification{
		{
			Platform:               "github",
			PlatformHost:           "github.com",
			PlatformNotificationID: "ntf-tracked",
			RepoOwner:              "alice",
			RepoName:               "alpha",
			SubjectType:            "PullRequest",
			SubjectTitle:           "Tracked notification",
			WebURL:                 "https://github.com/alice/alpha/pull/7",
			ItemNumber:             &number,
			ItemType:               "pr",
			ItemAuthor:             "carol",
			Reason:                 "mention",
			Unread:                 true,
			SourceUpdatedAt:        base.Add(10 * time.Minute),
			SyncedAt:               base.Add(10 * time.Minute),
		},
		{
			Platform:               "github",
			PlatformHost:           "github.com",
			PlatformNotificationID: "ntf-removed",
			RepoOwner:              "alice",
			RepoName:               "removed",
			SubjectType:            "PullRequest",
			SubjectTitle:           "Removed notification",
			WebURL:                 "https://github.com/alice/removed/pull/7",
			ItemNumber:             &number,
			ItemType:               "pr",
			ItemAuthor:             "carol",
			Reason:                 "mention",
			Unread:                 true,
			SourceUpdatedAt:        base.Add(11 * time.Minute),
			SyncedAt:               base.Add(11 * time.Minute),
		},
	}))

	items, err := d.ListActivity(ctx, ListActivityOpts{
		Limit: 50,
		Types: []string{"notification"},
		NotificationRepoFilters: []NotificationRepoFilter{{
			Platform:     "github",
			PlatformHost: "github.com",
			RepoOwner:    "alice",
			RepoName:     "alpha",
		}},
	})
	require.NoError(err)
	require.Len(items, 1)
	assert.Equal("notification", items[0].ActivityType)
	assert.Equal("alice", items[0].RepoOwner)
	assert.Equal("alpha", items[0].RepoName)
	assert.Equal("Tracked notification", items[0].ItemTitle)

	none, err := d.ListActivity(ctx, ListActivityOpts{
		Limit:                   50,
		Types:                   []string{"notification"},
		NotificationRepoFilters: []NotificationRepoFilter{{}},
	})
	require.NoError(err)
	assert.Empty(none)
}

func TestListActivityNotificationRepoFilterFollowsRename(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()
	number := 7

	_, err := d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	require.NoError(d.UpsertNotifications(ctx, []Notification{{
		Platform:               "github",
		PlatformHost:           "github.com",
		PlatformNotificationID: "ntf-renamed",
		RepoOwner:              "acme",
		RepoName:               "widget",
		SubjectType:            "PullRequest",
		SubjectTitle:           "Renamed notification",
		WebURL:                 "https://github.com/acme/widget/pull/7",
		ItemNumber:             &number,
		ItemType:               "pr",
		ItemAuthor:             "carol",
		Reason:                 "mention",
		Unread:                 true,
		SourceUpdatedAt:        base.Add(10 * time.Minute),
		SyncedAt:               base.Add(10 * time.Minute),
	}}))
	_, err = d.ObserveRepository(ctx, RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "gadget",
	})
	require.NoError(err)

	renamed, err := d.ListActivity(ctx, ListActivityOpts{
		Limit: 50,
		Types: []string{"notification"},
		NotificationRepoFilters: []NotificationRepoFilter{{
			Platform:     "github",
			PlatformHost: "github.com",
			RepoOwner:    "acme",
			RepoName:     "gadget",
		}},
	})
	require.NoError(err)
	require.Len(renamed, 1,
		"linked notification must be filterable by the current route")
	assert.Equal("gadget", renamed[0].RepoName)

	stale, err := d.ListActivity(ctx, ListActivityOpts{
		Limit: 50,
		Types: []string{"notification"},
		NotificationRepoFilters: []NotificationRepoFilter{{
			Platform:     "github",
			PlatformHost: "github.com",
			RepoOwner:    "acme",
			RepoName:     "widget",
		}},
	})
	require.NoError(err)
	assert.Empty(stale,
		"linked notifications must not answer to historical routes")
}

func TestListActivityNotificationUsesLinkedParentMetadata(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		itemType     string
		staleURL     string
		currentURL   string
		insertParent func(t *testing.T, d *DB, repoID int64, number int, url string)
	}{
		{
			name:       "pull request",
			itemType:   "pr",
			staleURL:   "https://github.com/acme/widget/pull/7",
			currentURL: "https://github.com/acme/gadget/pull/7",
			insertParent: func(t *testing.T, d *DB, repoID int64, number int, url string) {
				t.Helper()
				mr := testMR(repoID, number, withMRTitle("Current parent title"))
				mr.URL = url
				insertTestMRWithOptions(t, d, mr)
			},
		},
		{
			name:       "issue",
			itemType:   "issue",
			staleURL:   "https://github.com/acme/widget/issues/7",
			currentURL: "https://github.com/acme/gadget/issues/7",
			insertParent: func(t *testing.T, d *DB, repoID int64, number int, url string) {
				t.Helper()
				issue := testIssue(repoID, number, withIssueTitle("Current parent title"))
				issue.URL = url
				insertTestIssueWithOptions(t, d, issue)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			base := baseTime()
			number := 7

			entry, err := d.ObserveRepository(ctx, RepoIdentity{
				Platform: "github", PlatformHost: "github.com",
				Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
			})
			require.NoError(err)
			require.NoError(d.UpsertNotifications(ctx, []Notification{{
				Platform:               "github",
				PlatformHost:           "github.com",
				PlatformNotificationID: "ntf-stale-parent",
				RepoOwner:              "acme",
				RepoName:               "widget",
				SubjectType:            "PullRequest",
				SubjectTitle:           "Title at notification time",
				WebURL:                 tc.staleURL,
				ItemNumber:             &number,
				ItemType:               tc.itemType,
				ItemAuthor:             "carol",
				Reason:                 "mention",
				Unread:                 true,
				SourceUpdatedAt:        base.Add(10 * time.Minute),
				SyncedAt:               base.Add(10 * time.Minute),
			}}))
			_, err = d.ObserveRepository(ctx, RepoIdentity{
				Platform: "github", PlatformHost: "github.com",
				Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "gadget",
			})
			require.NoError(err)
			tc.insertParent(t, d, entry.Repository.ID, number, tc.currentURL)

			items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50, Types: []string{"notification"}})
			require.NoError(err)
			require.Len(items, 1)
			// The persisted notification keeps the route and title from when
			// it was synced. The feed row must report the linked parent's
			// current metadata so a renamed or reused route never leaks
			// through the notification, whether or not the frontend later
			// reconciles it against the capped parent snapshot.
			assert.Equal("gadget", items[0].RepoName)
			assert.Equal("Current parent title", items[0].ItemTitle)
			assert.Equal(tc.currentURL, items[0].ItemURL)
			assert.Equal(tc.currentURL, items[0].ActivityURL)
			assert.Equal("unread", items[0].ItemState)
			assert.Equal("open", items[0].SubjectState)
		})
	}
}

func TestActivityRecencyDerivesFromRenderedEventLedger(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	since := now.Add(-7 * 24 * time.Hour)
	repoID := insertTestRepo(t, d, "acme", "widget")

	// The provider bumped updated_at 16 minutes ago (mergeability recompute
	// after a base push), but the last visible timeline entry is a comment
	// from 14 hours ago. A cross reference an hour ago is in the ledger but
	// never renders in the feed, so it must not count either.
	stackedPR := testMR(repoID, 1347, withMRTitle("Stacked PR"), withMRActivity(now.Add(-10*24*time.Hour)))
	stackedPR.UpdatedAt = now.Add(-16 * time.Minute)
	stackedPR.LastActivityAt = now.Add(-16 * time.Minute)
	stackedPRID := insertTestMRWithOptions(t, d, stackedPR)
	lastComment := now.Add(-14 * time.Hour)
	require.NoError(d.UpsertMREvents(ctx, []MREvent{
		{
			MergeRequestID: stackedPRID, EventType: "issue_comment", Author: "reviewer",
			CreatedAt: lastComment, DedupeKey: "stack-comment",
		},
		{
			MergeRequestID: stackedPRID, EventType: "cross_referenced", Author: "bot",
			CreatedAt: now.Add(-time.Hour), DedupeKey: "stack-xref",
		},
	}))

	// Only the provider timestamp is inside the window; the ledger is stale.
	dormantPR := testMR(repoID, 2, withMRTitle("Dormant PR"), withMRActivity(now.Add(-30*24*time.Hour)))
	dormantPR.UpdatedAt = now.Add(-time.Hour)
	dormantPR.LastActivityAt = now.Add(-time.Hour)
	dormantPRID := insertTestMRWithOptions(t, d, dormantPR)
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: dormantPRID, EventType: "issue_comment", Author: "reviewer",
		CreatedAt: now.Add(-20 * 24 * time.Hour), DedupeKey: "dormant-comment",
	}}))

	// A merge is activity even without a rendered event row.
	mergedAt := now.Add(-2 * time.Hour)
	mergedPR := testMR(repoID, 3, withMRTitle("Merged PR"), withMRState(MergeRequestStateMerged),
		withMRActivity(now.Add(-30*24*time.Hour)))
	mergedPR.MergedAt = &mergedAt
	mergedPR.ClosedAt = &mergedAt
	insertTestMRWithOptions(t, d, mergedPR)

	// A reopen is a lifecycle action even though the feed renders no row for it.
	reopenedAt := now.Add(-3 * time.Hour)
	reopenedPRID := insertTestMRWithOptions(t, d, testMR(repoID, 5, withMRTitle("Reopened PR"),
		withMRActivity(now.Add(-30*24*time.Hour))))
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: reopenedPRID, EventType: "reopened", Author: "author",
		CreatedAt: reopenedAt, DedupeKey: "reopened-pr",
	}}))

	issue := testIssue(repoID, 4, withIssueTitle("Issue"), withIssueActivity(now.Add(-9*24*time.Hour)))
	issue.UpdatedAt = now.Add(-10 * time.Minute)
	issue.LastActivityAt = now.Add(-10 * time.Minute)
	issueID := insertTestIssueWithOptions(t, d, issue)
	lastIssueComment := now.Add(-5 * time.Hour)
	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{
		{
			IssueID: issueID, EventType: "issue_comment", Author: "reporter",
			CreatedAt: lastIssueComment, DedupeKey: "issue-comment",
		},
		{
			IssueID: issueID, EventType: "assigned", Author: "triager",
			CreatedAt: now.Add(-30 * time.Minute), DedupeKey: "issue-assigned",
		},
	}))

	subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{Since: &since, Limit: 50})
	require.NoError(err)
	activityByNumber := make(map[int]time.Time, len(subjects))
	for _, subject := range subjects {
		activityByNumber[subject.Subject.Key.ItemNumber] = subject.ActivityAt
	}
	assert.Equal(map[int]time.Time{
		1347: lastComment,
		3:    mergedAt,
		4:    lastIssueComment,
		5:    reopenedAt,
	}, activityByNumber, "provider updated_at must not admit or date parents")
	require.Len(subjects, 4)
	assert.Equal(3, subjects[0].Subject.Key.ItemNumber, "ordered by ledger recency")
	assert.Equal(5, subjects[1].Subject.Key.ItemNumber)
	assert.Equal(4, subjects[2].Subject.Key.ItemNumber)
	assert.Equal(1347, subjects[3].Subject.Key.ItemNumber)

	items, err := d.ListActivity(ctx, ListActivityOpts{Since: &since, Limit: 50})
	require.NoError(err)
	for _, item := range items {
		switch item.ItemNumber {
		case 1347:
			require.NotNil(item.ItemLastActivityAt, "%s row", item.ActivityType)
			assert.Equal(lastComment, *item.ItemLastActivityAt, "%s row", item.ActivityType)
		case 4:
			require.NotNil(item.ItemLastActivityAt, "%s row", item.ActivityType)
			assert.Equal(lastIssueComment, *item.ItemLastActivityAt, "%s row", item.ActivityType)
		}
	}
}

func TestListActivityAuthorsIncludeParentsRecentOnlyByCloseOrMerge(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	assert := assert.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	since := now.Add(-7 * 24 * time.Hour)
	repoID := insertTestRepo(t, d, "acme", "widget")

	mergedAt := now.Add(-time.Hour)
	mergedPR := testMR(repoID, 1, withMRAuthor("Merger"), withMRState(MergeRequestStateMerged),
		withMRActivity(now.Add(-30*24*time.Hour)))
	mergedPR.MergedAt = &mergedAt
	mergedPR.ClosedAt = &mergedAt
	insertTestMRWithOptions(t, d, mergedPR)

	closedAt := now.Add(-2 * time.Hour)
	closedIssue := testIssue(repoID, 2, withIssueAuthor("Closer"), withIssueActivity(now.Add(-30*24*time.Hour)))
	closedIssue.State = "closed"
	closedIssue.ClosedAt = &closedAt
	insertTestIssueWithOptions(t, d, closedIssue)

	reopenedIssueID := insertTestIssueWithOptions(t, d, testIssue(repoID, 4, withIssueAuthor("Reopener"),
		withIssueActivity(now.Add(-30*24*time.Hour))))
	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{{
		IssueID: reopenedIssueID, EventType: "reopened", Author: "Reopener",
		CreatedAt: now.Add(-3 * time.Hour), DedupeKey: "reopened-issue",
	}}))

	dormant := testMR(repoID, 3, withMRAuthor("Dormant"), withMRActivity(now.Add(-30*24*time.Hour)))
	dormant.LastActivityAt = now.Add(-time.Minute)
	insertTestMRWithOptions(t, d, dormant)

	subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{Since: &since, Limit: 50})
	require.NoError(err)
	require.Len(subjects, 3, "merge, close, and reopen admit parents to the window")

	authors, err := d.ListActivityAuthors(ctx, ListActivityAuthorsOpts{Since: &since})
	require.NoError(err)
	assert.Equal([]string{"Merger", "Closer", "Reopener"}, authors,
		"every parent visible in Activity must offer its author as a filter candidate")
}

func TestListActivityCachedCommitAuthor(t *testing.T) {
	t.Parallel()
	const sha = "1234567890abcdef1234567890abcdef12345678"
	for _, tc := range []struct {
		name, provider, metadata, actor, gitName, summary, prCommitAuthor, branchCommitAuthor string
		otherRepo, sharedSHA                                                                  bool
	}{
		{name: "original author", metadata: `{"commit_author":"original-login"}`, actor: "integrator", gitName: "A. Person", prCommitAuthor: "original-login", branchCommitAuthor: "original-login"},
		{name: "same author and committer", actor: "alice", gitName: "Alice Example", prCommitAuthor: "alice", branchCommitAuthor: "alice"},
		{name: "committer without git signature", actor: "integrator", prCommitAuthor: "integrator"},
		{name: "linked author without git signature", metadata: `{"commit_author":"original-login"}`, actor: "integrator", prCommitAuthor: "original-login", branchCommitAuthor: "original-login"},
		{name: "rewritten sha", metadata: `{"commit_author":"original-login"}`, actor: "integrator", gitName: "Git Author", summary: sha[:12] + "ffffffffffffffffffffffffffff", prCommitAuthor: "original-login", branchCommitAuthor: ""},
		{name: "other repository", metadata: `{"commit_author":"original-login"}`, actor: "integrator", gitName: "Git Author", otherRepo: true, prCommitAuthor: "original-login", branchCommitAuthor: ""},
		{name: "other provider", provider: "gitlab", actor: "integrator", gitName: "Git Author", prCommitAuthor: "", branchCommitAuthor: ""},
		{name: "shared SHA keeps PR authors and prefers latest detail sync", metadata: `{"commit_author":"original-login"}`, actor: "integrator", gitName: "Git Author", sharedSHA: true, prCommitAuthor: "original-login", branchCommitAuthor: "original-login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := openTestDB(t)
			provider := tc.provider
			if provider == "" {
				provider = "github"
			}
			repoID, err := seedTestRepo(t.Context(), d, verifiedTestRepoIdentity(provider, provider+".com", "acme", "widgets"))
			require.NoError(t, err)
			eventRepo := repoID
			if tc.otherRepo {
				eventRepo = insertTestRepo(t, d, "acme", "other")
			}
			mrID := insertTestMR(t, d, eventRepo, 1, "Cached pull", baseTime())
			summary := tc.summary
			if summary == "" {
				summary = sha
			}
			event := MREvent{MergeRequestID: mrID, EventType: "commit", Summary: summary, Author: tc.actor, MetadataJSON: tc.metadata, CreatedAt: baseTime(), DedupeKey: "commit-" + sha[:12]}
			require.NoError(t, d.UpsertMREvents(t.Context(), []MREvent{event}))
			if tc.sharedSHA {
				otherMR := insertTestMR(t, d, repoID, 2, "Second pull", baseTime())
				require.NoError(t, d.UpsertMREvents(t.Context(), []MREvent{
					{MergeRequestID: otherMR, EventType: "commit", Summary: sha, Author: "other-integrator", MetadataJSON: `{"commit_author":"previous-login"}`, CreatedAt: baseTime(), DedupeKey: sha},
				}))
				// The lower-ID pull was synced later, despite its older event ID.
				_, err = d.WriteDB().ExecContext(t.Context(), `UPDATE forge_merge_requests SET detail_fetched_at = CASE WHEN id = ? THEN '2026-10-22 12:00:00' ELSE '2026-10-21 12:00:00' END WHERE id IN (?, ?)`, mrID, mrID, otherMR)
				require.NoError(t, err)
			}
			branch := testBranchCommit(repoID, "main", sha, "Landed change", baseTime())
			branch.AuthorName = tc.gitName
			branch.CommitterName = "Different Committer"
			require.NoError(t, d.UpsertBranchCommits(t.Context(), []BranchCommit{branch}))
			opts := ListActivityOpts{Types: []string{"commit", "comment", "default_branch_commit"}, Limit: 50}
			items, err := d.ListActivity(t.Context(), opts)
			require.NoError(t, err)
			if tc.sharedSHA {
				require.Len(t, items, 3)
			} else {
				require.Len(t, items, 2)
			}
			for _, item := range items {
				if item.Source == "bc" {
					assert.Equal(t, tc.gitName, item.Author)
					assert.Equal(t, tc.gitName, item.AuthorName)
					assert.Equal(t, tc.branchCommitAuthor, item.CommitAuthor)
					assert.Equal(t, "Different Committer", item.CommitterName)
				}
				if item.Source == "pre" && item.ItemNumber == 2 {
					assert.Equal(t, "previous-login", item.CommitAuthor)
					assert.Equal(t, "other-integrator", item.Author)
				}
				if item.Source == "pre" && item.ItemNumber == 1 {
					assert.Equal(t, tc.actor, item.Author)
					assert.Equal(t, tc.prCommitAuthor, item.CommitAuthor)
				}
			}
		})
	}

	for _, tc := range []struct {
		name, metadata, actor, gitName string
		sharedSHA                      bool
		searchCounts                   map[string]int
	}{
		{name: "original author", metadata: `{"commit_author":"original-login"}`, actor: "integrator", gitName: "A. Person", searchCounts: map[string]int{"original-login": 2, "!original-login": 0, "integrator": 1, `"A. Person"`: 1}},
		{name: "same linked author and committer without git signature", metadata: `{"commit_author":"alice"}`, actor: "alice", searchCounts: map[string]int{"alice": 2}},
		{name: "shared SHA", metadata: `{"commit_author":"original-login"}`, actor: "integrator", gitName: "Git Author", sharedSHA: true, searchCounts: map[string]int{"original-login": 2, "!original-login": 1}},
	} {
		t.Run("search/"+tc.name, func(t *testing.T) {
			t.Parallel()
			d := openTestDB(t)
			repoID := insertTestRepo(t, d, "acme", "widgets")
			mrID := insertTestMR(t, d, repoID, 1, "Cached pull", baseTime())
			require.NoError(t, d.UpsertMREvents(t.Context(), []MREvent{
				{MergeRequestID: mrID, EventType: "commit", Summary: sha, Author: tc.actor, MetadataJSON: tc.metadata, CreatedAt: baseTime(), DedupeKey: "commit-" + sha[:12]},
			}))
			if tc.sharedSHA {
				otherMR := insertTestMR(t, d, repoID, 2, "Second pull", baseTime())
				require.NoError(t, d.UpsertMREvents(t.Context(), []MREvent{
					{MergeRequestID: otherMR, EventType: "commit", Summary: sha, Author: "other-integrator", MetadataJSON: `{"commit_author":"previous-login"}`, CreatedAt: baseTime(), DedupeKey: sha},
				}))
				_, err := d.WriteDB().ExecContext(t.Context(), `UPDATE forge_merge_requests SET detail_fetched_at = CASE WHEN id = ? THEN '2026-10-22 12:00:00' ELSE '2026-10-21 12:00:00' END WHERE id IN (?, ?)`, mrID, mrID, otherMR)
				require.NoError(t, err)
			}
			branch := testBranchCommit(repoID, "main", sha, "Landed change", baseTime())
			branch.AuthorName = tc.gitName
			require.NoError(t, d.UpsertBranchCommits(t.Context(), []BranchCommit{branch}))
			for search, count := range tc.searchCounts {
				matches, err := d.ListActivity(t.Context(), ListActivityOpts{Types: []string{"commit", "default_branch_commit"}, Search: search, Limit: 50})
				require.NoError(t, err)
				assert.Len(t, matches, count, search)
				if search == "original-login" {
					assert.ElementsMatch(t, []string{"pre", "bc"}, activitySources(matches))
				}
				if search == "!original-login" {
					for _, item := range matches {
						assert.NotEqual(t, "original-login", item.CommitAuthor)
					}
				}
			}
			if tc.sharedSHA {
				matches, err := d.ListActivity(t.Context(), ListActivityOpts{Types: []string{"commit", "default_branch_commit"}, Search: "previous-login", Limit: 50})
				require.NoError(t, err)
				require.Len(t, matches, 1)
				assert.Equal(t, "pre", matches[0].Source)
				assert.Equal(t, 2, matches[0].ItemNumber)
				assert.Equal(t, "previous-login", matches[0].CommitAuthor)
			}
		})
	}
}

func TestListActivityNewestDay(t *testing.T) { //nolint:tparallel // subtests share the seeded activity database and prepared-query fixture.
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	cut := now.Add(-24 * time.Hour)
	repo := insertTestRepo(t, d, "alice", "alpha")
	for i, at := range []time.Time{now.Add(time.Hour), now.Add(-30 * time.Minute), cut.Add(time.Minute), cut, now.Add(-3 * 24 * time.Hour), now.Add(-20 * 24 * time.Hour)} {
		insertTestMR(t, d, repo, i+1, "Activity", at)
	}
	insertTestIssue(t, d, repo, 10, "Tied activity", cut)

	for _, limit := range []int{2, 51} {
		for _, cursor := range []string{"none", "before", "at-or-before", "after"} {
			t.Run(fmt.Sprintf("30d/%d/%s", limit, cursor), func(t *testing.T) {
				opts := ListActivityOpts{Since: new(now.Add(-30 * 24 * time.Hour)), Limit: limit}
				switch cursor {
				case "before":
					opts.BeforeTime, opts.BeforeSource, opts.BeforeSourceID = &cut, "pr", 4
				case "at-or-before":
					opts.AtOrBeforeTime, opts.AtOrBeforeSource, opts.AtOrBeforeSourceID = &cut, "pr", 4
				case "after":
					opts.AfterTime, opts.AfterSource, opts.AfterSourceID = &cut, "pr", 4
				}
				want, err := queryActivityWithQueryer(ctx, d.roStmts, opts)
				require.NoError(t, err)
				got, err := d.ListActivity(ctx, opts)
				require.NoError(t, err)
				assert.Equal(t, want, got)
				wantCursor := ""
				if len(want) > 0 {
					wantCursor = EncodeCursor(want[0].CreatedAt, want[0].Source, want[0].SourceID)
				}
				gotCursor, err := activityEventCursorWithQueryer(ctx, d.roStmts, opts)
				require.NoError(t, err)
				assert.Equal(t, wantCursor, gotCursor)
			})
		}
	}

	for _, tc := range []struct {
		name        string
		opts        ListActivityOpts
		keys        []string
		reads       int
		cursorReads int
	}{
		{"day fills page", ListActivityOpts{Limit: 2}, []string{"pr:2", "pr:3"}, 1, 1},
		{"default limit", ListActivityOpts{}, []string{"pr:2", "pr:3", "pr:4", "issue:1", "pr:5", "pr:6"}, 2, 1},
		{"thread", ListActivityOpts{ParentRepoID: repo, ParentItemType: "pr", ParentItemNumber: 5}, []string{"pr:5"}, 1, 1},
		{"short window", ListActivityOpts{Since: new(cut.Add(time.Minute))}, []string{"pr:2", "pr:3"}, 1, 1},
		{"after boundary", ListActivityOpts{AfterTime: &cut, AfterSource: "pr", AfterSourceID: 4}, []string{"pr:2", "pr:3"}, 1, 1},
		{"absent author", ListActivityOpts{Author: "absent"}, nil, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			// Fix the upper cursor so the split falls exactly on the tied rows.
			tc.opts.AtOrBeforeTime, tc.opts.AtOrBeforeSource, tc.opts.AtOrBeforeSourceID = &now, "pr", 100
			q := &activityRecordingQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB()}
			got, err := listActivityWithQueryer(ctx, q, tc.opts)
			require.NoError(t, err)
			var keys []string
			for _, item := range got {
				keys = append(keys, activityKey(item))
			}
			assert.Equal(tc.keys, keys)
			assert.Len(q.plans, tc.reads)
			q.plans = nil
			cursor, err := activityEventCursorWithQueryer(ctx, q, tc.opts)
			require.NoError(t, err)
			assert.Len(q.plans, tc.cursorReads)
			if len(got) == 0 {
				assert.Empty(cursor)
			} else {
				assert.Equal(EncodeCursor(got[0].CreatedAt, got[0].Source, got[0].SourceID), cursor)
			}
		})
	}
}

func TestListActivitySubjectsNewestDay(t *testing.T) { //nolint:tparallel // subtests share the seeded activity database and prepared-query fixture.
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	cut := now.Add(-24 * time.Hour)
	repo := insertTestRepo(t, d, "alice", "alpha")
	insertTestMRWithOptions(t, d, testMR(repo, 1, withMRAuthor("alice"), withMRActivity(now.Add(-time.Hour))))
	insertTestMR(t, d, repo, 2, "Two hours", now.Add(-2*time.Hour))
	insertTestMR(t, d, repo, 3, "Three days", now.Add(-3*24*time.Hour))
	insertTestMRWithOptions(t, d, testMR(repo, 4, withMRAuthor("alice"), withMRTitle("Ten days"), withMRActivity(now.Add(-10*24*time.Hour))))
	insertTestMR(t, d, repo, 5, "At cut", cut)
	insertTestIssue(t, d, repo, 5, "Tied at cut", cut)
	raisedPR := insertTestMR(t, d, repo, 7, "Raised by comment", now.Add(-20*24*time.Hour))
	require.NoError(t, d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: raisedPR, EventType: "issue_comment", Author: "reviewer",
		CreatedAt: now.Add(-30 * time.Minute), DedupeKey: "raised-comment",
	}}))
	insertTestIssue(t, d, repo, 8, "Raised by notification", now.Add(-20*24*time.Hour))
	notifiedAt := now.Add(-40 * time.Minute)
	require.NoError(t, d.UpsertNotifications(ctx, []Notification{{
		Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "raised-issue",
		RepoOwner: "alice", RepoName: "alpha", SubjectType: "Issue", SubjectTitle: "Raised by notification",
		ItemNumber: new(8), ItemType: "issue", ItemAuthor: "author", Reason: "mention", Unread: true,
		SourceUpdatedAt: notifiedAt, SyncedAt: notifiedAt,
	}}))
	insertTestMR(t, d, repo, 9, "Under a day", now.Add(-23*time.Hour))
	insertTestIssue(t, d, repo, 10, "At now", now)

	keys := func(subjects []ActivitySubject) []string {
		var out []string
		for _, s := range subjects {
			out = append(out, fmt.Sprintf("%s:%d", s.Subject.Key.ItemType, s.Subject.Key.ItemNumber))
		}
		return out
	}
	month := now.Add(-30 * 24 * time.Hour)

	all, err := queryActivitySubjects(ctx, d.roStmts, ListActivitySubjectsOpts{Limit: 50})
	require.NoError(t, err)
	cursorAt := func(number int) *ActivitySubjectCursor {
		for _, s := range all {
			if s.Subject.Key.ItemNumber == number {
				return &ActivitySubjectCursor{ActivityAt: s.activityAtRaw, RepoID: s.Subject.Key.RepoID, ItemType: s.Subject.Key.ItemType, ItemNumber: number}
			}
		}
		require.Failf(t, "subject not found", "no subject %d", number)
		return nil
	}
	// The cursor at now fixes the split exactly on the tied rows.
	atNow := cursorAt(10)
	for _, tc := range []struct {
		name  string
		opts  ListActivitySubjectsOpts
		keys  []string
		reads int
	}{
		{"no cursor", ListActivitySubjectsOpts{Since: &month, Limit: 2}, []string{"issue:10", "pr:7"}, 1},
		{"exclude notification recency", ListActivitySubjectsOpts{Since: &month, Before: atNow, Limit: 4, ExcludeNotificationRecency: true}, []string{"pr:7", "pr:1", "pr:2", "pr:9"}, 1},
		{"workspace filter", ListActivitySubjectsOpts{Since: &month, Before: atNow, Limit: 3, PullAttributes: []string{"has_workspace"}, WorkspaceItems: []RepoItemNumber{{RepoID: repo, Number: 1}}}, []string{"issue:8", "pr:1", "issue:5"}, 1},
		{"tie split at the cut", ListActivitySubjectsOpts{Since: &month, Before: atNow, Limit: 6}, []string{"pr:7", "issue:8", "pr:1", "pr:2", "pr:9", "pr:5"}, 1},
		{"sparse day", ListActivitySubjectsOpts{Since: &month, Before: atNow, Limit: 8}, []string{"pr:7", "issue:8", "pr:1", "pr:2", "pr:9", "pr:5", "issue:5", "pr:3"}, 2},
		{"sparse by author", ListActivitySubjectsOpts{Since: &month, Before: atNow, Author: "alice", Limit: 2}, []string{"pr:1", "pr:4"}, 2},
		{"older page", ListActivitySubjectsOpts{Since: &month, Before: cursorAt(2), Limit: 2}, []string{"pr:9", "pr:5"}, 1},
		{"short window", ListActivitySubjectsOpts{Since: new(now.Add(-12 * time.Hour)), Before: atNow, Limit: 50}, []string{"pr:7", "issue:8", "pr:1", "pr:2"}, 1},
		{"nil since", ListActivitySubjectsOpts{Before: atNow, Limit: 1}, []string{"pr:7"}, 1},
		{"unparseable cursor", ListActivitySubjectsOpts{Since: new(time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC)), Before: &ActivitySubjectCursor{ActivityAt: "not a time"}, Limit: 1}, nil, 1},
		{"search", ListActivitySubjectsOpts{Since: &month, Before: atNow, Search: "ten days", Limit: 1}, []string{"pr:4"}, 1},
		//nolint:forbidigo // This case exercises a non-UTC since value.
		{"non-UTC since", ListActivitySubjectsOpts{Since: new(now.Add(-25 * time.Hour).In(time.FixedZone("", 14*60*60))), Before: atNow, Limit: 50}, nil, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := queryActivitySubjects(ctx, d.roStmts, tc.opts)
			require.NoError(t, err)
			q := &activityRecordingQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB()}
			got, err := listActivitySubjectsWithQueryer(ctx, q, tc.opts)
			require.NoError(t, err)
			assert.Equal(t, want, got)
			if tc.keys != nil {
				assert.Equal(t, tc.keys, keys(got))
			}
			assert.Len(t, q.args, tc.reads)
			if tc.name == "unparseable cursor" {
				require.NotEmpty(t, q.args)
				assert.Contains(t, q.args[0], *tc.opts.Since)
			}
			if tc.name == "no cursor" || tc.name == "exclude notification recency" || tc.name == "workspace filter" || tc.name == "sparse by author" {
				require.NotEmpty(t, q.args)
				foundCut := false
				for _, arg := range q.args[0] {
					if bound, ok := arg.(time.Time); ok && bound.Sub(cut).Abs() < time.Minute {
						foundCut = true
					}
				}
				assert.True(t, foundCut, "query should include the newest-day cut")
			}
		})
	}

	t.Run("pages across the cut match one read", func(t *testing.T) {
		want, err := queryActivitySubjects(ctx, d.roStmts, ListActivitySubjectsOpts{Since: &month, Before: atNow, Limit: 50})
		require.NoError(t, err)
		var got []ActivitySubject
		opts := ListActivitySubjectsOpts{Since: &month, Before: atNow, Limit: 3}
		for {
			page, err := listActivitySubjectsWithQueryer(ctx, d.roStmts, opts)
			require.NoError(t, err)
			got = append(got, page...)
			if len(page) < opts.Limit {
				break
			}
			last := page[len(page)-1]
			opts.Before = &ActivitySubjectCursor{ActivityAt: last.activityAtRaw, RepoID: last.Subject.Key.RepoID, ItemType: last.Subject.Key.ItemType, ItemNumber: last.Subject.Key.ItemNumber}
		}
		assert.Equal(t, keys(want), keys(got))
	})
}

func TestActivityOlderReadAvoidsCursorORPlan(t *testing.T) { //nolint:tparallel // subtests share the seeded activity database and prepared-query fixture.
	t.Parallel()
	d := openTestDB(t)
	now := time.Now().UTC()
	for _, filter := range []string{"author", "search"} {
		t.Run(filter, func(t *testing.T) {
			// Notification identity matching has its own unrelated OR plan.
			opts := ListActivityOpts{Since: new(now.Add(-30 * 24 * time.Hour)), Limit: 51, ExcludeNotifications: true}
			if filter == "author" {
				opts.Author = "absent"
			} else {
				opts.Search = "absent"
			}
			q := &activityRecordingQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB()}
			items, err := listActivityWithQueryer(t.Context(), q, opts)
			require.NoError(t, err)
			assert.Empty(t, items)
			// Guard plans[1]; TestListActivityNewestDay covers the read count.
			require.Len(t, q.plans, 2)
			assert.NotContains(t, strings.Join(q.plans[1], "\n"), "MULTI-INDEX OR")
		})
	}
}

func TestListActivitySubjectsDatesEachParentOnce(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	since := now.Add(-7 * 24 * time.Hour)
	widgets := insertTestRepo(t, d, "acme", "widgets")
	gadgets := insertTestRepo(t, d, "acme", "gadgets")
	insertTestMR(t, d, widgets, 1, "At since", since)
	insertTestMR(t, d, gadgets, 3, "Other repo", now)
	insertTestIssue(t, d, widgets, 4, "Newest", now)

	q := &activityRecordingQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB()}
	opts := ListActivitySubjectsOpts{Repo: "acme/widgets", Since: &since, Limit: 50}
	page, err := queryActivitySubjects(ctx, q, opts)
	require.NoError(t, err)
	require.Len(t, page, 2)
	assert.Equal(t, []int{4, 1}, []int{page[0].Subject.Key.ItemNumber, page[1].Subject.Key.ItemNumber})

	opts.Before = &ActivitySubjectCursor{
		ActivityAt: page[0].activityAtRaw, RepoID: page[0].Subject.Key.RepoID,
		ItemType: page[0].Subject.Key.ItemType, ItemNumber: page[0].Subject.Key.ItemNumber,
	}
	older, err := queryActivitySubjects(ctx, q, opts)
	require.NoError(t, err)
	require.Len(t, older, 1)
	assert.Equal(t, 1, older[0].Subject.Key.ItemNumber)

	// A lookup seeks both notification indexes, so dating each pull request
	// and issue once takes four searches.
	require.Len(t, q.plans, 2)
	for _, plan := range q.plans {
		searches := 0
		for _, step := range plan {
			if strings.HasPrefix(step, "SEARCH n ") {
				searches++
			}
		}
		assert.Equal(t, 4, searches, strings.Join(plan, "\n"))
	}
}

type activityRecordingQueryer struct {
	queryer
	t     *testing.T
	ro    *sql.DB
	plans [][]string
	args  [][]any
}

func (q *activityRecordingQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.plans = append(q.plans, explainQueryPlan(q.t, q.ro, query, args...))
	q.args = append(q.args, args)
	return q.queryer.QueryContext(ctx, query, args...)
}

// Inspect the actual Activity SQL while retaining its real database execution.
type activityPlanQueryer struct {
	queryer
	t           *testing.T
	ro          *sql.DB
	search      bool
	involvement bool
	signal      bool
}

func (q activityPlanQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	plan := explainQueryPlan(q.t, q.ro, query, args...)
	if q.signal {
		joined := strings.Join(plan, "\n")
		assert.Contains(q.t, joined, "SEARCH p USING INDEX idx_mr_repo_signal (repo_id=? AND activity_signal_at>?)")
		assert.Contains(q.t, joined, "SEARCH i USING INDEX idx_issues_repo_signal (repo_id=? AND activity_signal_at>?)")
		for _, step := range plan {
			assert.False(q.t, step == "SCAN p" || strings.HasPrefix(step, "SCAN p "), step)
			assert.False(q.t, step == "SCAN i" || strings.HasPrefix(step, "SCAN i "), step)
		}
		return q.queryer.QueryContext(ctx, query, args...)
	}
	if q.involvement {
		steps := 0
		for _, step := range plan {
			if strings.Contains(step, "involvement_event") {
				steps++
				assert.Contains(q.t, step, "SEARCH involvement_event")
				assert.True(q.t, strings.Contains(step, "merge_request_id=? AND <expr>=?") || strings.Contains(step, "issue_id=? AND <expr>=?"), "involvement must seek both subject and author: %s", step)
			}
		}
		require.GreaterOrEqual(q.t, steps, 2, "must check both PR and issue involvement")
		return q.queryer.QueryContext(ctx, query, args...)
	}
	if q.search {
		for _, step := range plan {
			assert.False(q.t, strings.HasPrefix(step, "SCAN e"), "search must not scan every cached commit event: %s", step)
			assert.False(q.t, strings.HasPrefix(step, "SCAN ce"), "search must not scan every cached commit event: %s", step)
		}
	}

	indexPosition, parentPosition, pagePosition, eventPosition := -1, -1, -1, -1
	searchIndexPosition := -1
	for i, step := range plan {
		if step == "SCAN page" {
			pagePosition = i
		}
		if strings.Contains(step, "idx_mr_events_commit_summary (summary=?)") {
			indexPosition = i
			if pagePosition < 0 {
				searchIndexPosition = i
			}
		}
		if strings.Contains(step, "SEARCH e USING INTEGER PRIMARY KEY") {
			eventPosition = i
		}
		if pagePosition >= 0 && indexPosition > pagePosition && strings.Contains(step, "SEARCH p USING INTEGER PRIMARY KEY") {
			parentPosition = i
		}
	}
	require.GreaterOrEqual(q.t, pagePosition, 0, "query must scan the materialized page")
	if q.search {
		require.GreaterOrEqual(q.t, searchIndexPosition, 0, "branch search must use the exact-SHA index before pagination")
	} else {
		require.Equal(q.t, -1, searchIndexPosition, "queries without parsed terms skip candidate identity lookups")
	}
	require.Greater(q.t, indexPosition, pagePosition, "commit identity lookup must follow pagination")
	require.Greater(q.t, parentPosition, indexPosition, "parent repository check must follow the SHA lookup")
	require.Greater(q.t, eventPosition, pagePosition, "PR commit identity lookup must follow pagination")
	return q.queryer.QueryContext(ctx, query, args...)
}

func TestListActivityExcludesEventsWithParentsOnRetiredDuplicate(t *testing.T) {
	d := openTestDB(t)
	seedRetiredDuplicateWithConflictingWorkspace(t, d)
	observeCatalogRepository(t, d, 1001, "org-a", "project-a")

	opts := ListActivityOpts{Since: new(baseTime().Add(time.Minute)), Limit: 50}
	items, err := d.ListActivity(t.Context(), opts)
	require.NoError(t, err)
	assert.Empty(t, items)
}

func TestActivityEventsSeekTheWindow(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	var repoID int64
	for _, name := range []string{"project-a", "project-b"} {
		repoID = insertTestRepo(t, d, "org-a", name)
		for number := 1; number <= 20; number++ {
			insertTestMR(t, d, repoID, number, "Pull", baseTime())
			insertTestIssue(t, d, repoID, number, "Issue", baseTime())
		}
		// Pin event-window seeks before parent lookups even with a long history.
		for _, table := range []struct{ events, parent, parentID string }{
			{"forge_mr_events", "forge_merge_requests", "merge_request_id"},
			{"forge_issue_events", "forge_issues", "issue_id"},
		} {
			execPageFixtureNumbers(t, d, 200, fmt.Sprintf(`
				INSERT INTO %s (%s, repo_id, event_type, author, created_at, dedupe_key)
				SELECT parent.id, parent.repo_id, 'issue_comment', 'alice',
				       datetime('2024-01-15 12:00:00', '+' || (n - 1) || ' hours') || ' +0000 UTC', 'comment-' || (n - 1)
				FROM %s parent CROSS JOIN numbers WHERE parent.repo_id = ?1`, table.events, table.parentID, table.parent), repoID)
		}
	}
	require.NoError(t, d.Optimize(ctx))
	opts := ListActivityOpts{Since: new(baseTime().Add(197 * time.Hour)), Limit: 1}
	fromSQL, args := activityEventsQuery(opts)
	plan := strings.Join(explainQueryPlan(t, d.ReadDB(), "SELECT created_at, source, source_id "+fromSQL, args...), "\n")
	assert := assert.New(t)
	for _, leg := range []struct {
		eventIndex string
		parent     string
	}{
		{"idx_mr_events_repo_created", "p"},
		{"idx_issue_events_repo_created", "i"},
	} {
		eventPosition := strings.Index(plan, "SEARCH e USING INDEX "+leg.eventIndex+" (repo_id=? AND created_at>?)")
		parentPosition := strings.Index(plan, "SEARCH "+leg.parent+" USING INTEGER PRIMARY KEY (rowid=?)")
		assert.GreaterOrEqual(eventPosition, 0, "events must seek the repository's time window: %s", plan)
		assert.Greater(parentPosition, eventPosition, "event seek must precede parent lookup: %s", plan)
	}
	assert.Contains(plan, "idx_issues_repo_created (repo_id=? AND created_at>?)")
	assert.NotContains(plan, "idx_mr_repo_activity (repo_id=?)")

	page := opts
	page.BeforeTime, page.BeforeSource, page.BeforeSourceID = new(baseTime().Add(198*time.Hour)), "pre", 1
	fromSQL, args = activityEventsQuery(page)
	plan = strings.Join(explainQueryPlan(t, d.ReadDB(), "SELECT created_at, source, source_id "+fromSQL, args...), "\n")
	for _, index := range []string{"idx_mr_events_repo_created", "idx_issue_events_repo_created"} {
		assert.Contains(plan, "SEARCH e USING INDEX "+index+" (repo_id=? AND created_at>? AND created_at<?)",
			"a page cursor must bound the event seek")
	}

	opts.ParentRepoID, opts.ParentItemType, opts.ParentItemNumber = repoID, "pr", 12
	fromSQL, args = activityEventsQuery(opts)
	plan = strings.Join(explainQueryPlan(t, d.ReadDB(), "SELECT created_at, source, source_id "+fromSQL, args...), "\n")
	assert.True(
		strings.Contains(plan, "SEARCH e USING INDEX idx_mr_events_created (merge_request_id=? AND created_at>?)") ||
			strings.Contains(plan, "SEARCH e USING INDEX idx_mr_events_type_created (merge_request_id=? AND event_type=? AND created_at>?)"),
		"events must seek the pull request and time window: %s", plan,
	)
}

func TestActivityCommitIdentityQueryPlan(t *testing.T) {
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widgets")
	var events []MREvent
	for i := range 20 {
		mrID := insertTestMR(t, d, repoID, i+1, "Pull", baseTime())
		for j := range 10 {
			sha := fmt.Sprintf("%040d", i*10+j)
			events = append(events, MREvent{MergeRequestID: mrID, EventType: "commit", Summary: sha, Author: "integrator", MetadataJSON: `{"commit_author":"alice"}`, CreatedAt: baseTime(), DedupeKey: sha})
		}
	}
	require.NoError(t, d.UpsertMREvents(t.Context(), events))
	var commits []BranchCommit
	for i := range 200 {
		commits = append(commits, testBranchCommit(repoID, "main", fmt.Sprintf("%040d", i), "Landed", baseTime().Add(time.Duration(i)*time.Second)))
	}
	require.NoError(t, d.UpsertBranchCommits(t.Context(), commits))
	require.NoError(t, d.Optimize(t.Context()))
	_, err := listActivityWithQueryer(t.Context(), activityPlanQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB()}, ListActivityOpts{Types: []string{"default_branch_commit"}, Limit: 1})
	require.NoError(t, err)
	_, err = listActivityWithQueryer(t.Context(), activityPlanQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB()}, ListActivityOpts{Types: []string{"commit"}, Limit: 1})
	require.NoError(t, err)
	// A standalone negation operator has no parsed terms.
	for _, search := range []string{"alice", "NOT"} {
		_, err = listActivityWithQueryer(t.Context(), activityPlanQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB(), search: search == "alice"}, ListActivityOpts{Types: []string{"commit", "default_branch_commit"}, Search: search, Limit: 1})
		require.NoError(t, err)
	}
}

func TestActivityRowsCarryReportedRepositoryPrivacy(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	base := baseTime()

	privateRepo := insertTestRepo(t, d, "acme", "private")
	publicRepo := insertTestRepo(t, d, "acme", "public")
	unknownRepo := insertTestRepo(t, d, "acme", "unknown")
	require.NoError(d.UpdateRepoProviderObservation(
		ctx, privateRepo, RepoProviderMetadata{Private: new(true)}, nil, nil,
	))
	require.NoError(d.UpdateRepoProviderObservation(
		ctx, publicRepo, RepoProviderMetadata{Private: new(false)}, nil, nil,
	))
	want := map[int64]*bool{privateRepo: new(true), publicRepo: new(false), unknownRepo: nil}
	for repoID := range want {
		insertTestMR(t, d, repoID, 1, "Change", base)
	}

	items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 10})
	require.NoError(err)
	require.Len(items, 3)
	for _, item := range items {
		assert.Equal(want[item.RepoID], item.RepoPrivate, item.RepoName)
	}

	subjects, err := d.ListActivitySubjects(ctx, ListActivitySubjectsOpts{Limit: 10})
	require.NoError(err)
	require.Len(subjects, 3)
	for _, subject := range subjects {
		assert.Equal(want[subject.Subject.Key.RepoID], subject.Subject.RepoPrivate, subject.Subject.RepoName)
	}

	metadata, err := d.ListWorkspaceSubjectMetadata(ctx, []WorkspaceSubjectKey{
		{RepoID: privateRepo, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 1},
		{RepoID: unknownRepo, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 1},
	})
	require.NoError(err)
	assert.Equal(new(true), metadata[WorkspaceSubjectKey{RepoID: privateRepo, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 1}].RepoPrivate)
	assert.Nil(metadata[WorkspaceSubjectKey{RepoID: unknownRepo, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 1}].RepoPrivate)
}

func TestActivityWindowAfterDuplicateRepositoryConversion(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"pr", "issue"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			d := openTestDB(t)
			ctx := t.Context()
			since := baseTime()
			old := since.Add(-30 * 24 * time.Hour)
			keptID := insertPendingGitHubRepository(t, d, "MDEwOlJlcG9zaXRvcnkxMDAx", "org-a", "project-a")
			duplicateID := insertPendingGitHubRepository(t, d, "R_kgDNA-k", "org-a", "project-a")
			require.NoError(d.CompleteGitHubRepositoryConversion(ctx, keptID, 1001))
			if kind == "pr" {
				insertTestMRWithOptions(t, d, testMR(duplicateID, 1, withMRActivity(old)))
			} else {
				insertTestIssueWithOptions(t, d, testIssue(duplicateID, 1, withIssueActivity(old)))
			}
			require.NoError(d.UpsertNotifications(ctx, []Notification{{
				Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "recent",
				RepoID: &keptID, RepoOwner: "org-a", RepoName: "project-a",
				ItemNumber: new(1), ItemType: kind, ItemAuthor: "author", Reason: "mention",
				SourceUpdatedAt: since, SyncedAt: since,
			}}))
			require.NoError(d.CompleteGitHubRepositoryConversion(ctx, duplicateID, 1001))
			observeCatalogRepository(t, d, 1001, "org-a", "project-a")

			opts := ListActivityProjectionOpts{Limit: 10, SubjectLimit: 10}
			all, err := d.ListCollapsedActivityProjection(ctx, opts)
			require.NoError(err)
			require.Len(all.Subjects, 1)
			require.Equal(keptID, all.Subjects[0].Subject.Key.RepoID)
			require.Equal(since, all.Subjects[0].ActivityAt)
			opts.Since = &since
			window, err := d.ListCollapsedActivityProjection(ctx, opts)
			require.NoError(err)
			require.Len(window.Subjects, 1, "recent notification must keep the converted subject in the window")
			require.Equal(all.Subjects, window.Subjects)
		})
	}
}

func TestActivitySubjectsSeekSignalWithStaleStatistics(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "example", "widget")
	since := baseTime()
	require.NoError(d.Optimize(t.Context()))
	insertTestMRWithOptions(t, d, testMR(repoID, 1))
	insertTestIssueWithOptions(t, d, testIssue(repoID, 1))
	q := activityPlanQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB(), signal: true}
	_, err := listActivitySubjectsWithQueryer(t.Context(), q, ListActivitySubjectsOpts{Since: &since})
	require.NoError(err)
	_, err = listActivityAuthorsWithQueryer(t.Context(), q, ListActivityAuthorsOpts{Since: &since})
	require.NoError(err)
}

func TestListCollapsedActivityProjectionSignalMatchesExactWindow(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"pr", "issue"} {
		for _, signal := range []string{"opening", "merge", "close", "issue_comment", "review", "reopened", "event-update", "unrendered", "notification", "legacy", "before-parent", "reason-change", "rename", "deleted"} {
			if kind == "issue" && (signal == "merge" || signal == "review") {
				continue
			}
			t.Run(kind+"/"+signal, func(t *testing.T) {
				t.Parallel()
				require := require.New(t)
				assert := assert.New(t)
				d := openTestDB(t)
				ctx := t.Context()
				repoID := insertTestRepo(t, d, "example", "widget")
				since := baseTime()
				old := since.Add(-30 * 24 * time.Hour)
				n := Notification{
					Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "signal",
					RepoOwner: "example", RepoName: "widget", ItemNumber: new(1), ItemType: kind,
					ItemAuthor: "author", Reason: "mention", SourceUpdatedAt: since, SyncedAt: since,
				}
				if signal == "before-parent" {
					require.NoError(d.UpsertNotifications(ctx, []Notification{n}))
				}
				mr := testMR(repoID, 1, withMRActivity(old))
				issue := testIssue(repoID, 1, withIssueActivity(old))
				if signal == "opening" {
					mr.CreatedAt, issue.CreatedAt = since, since
				}
				var id int64
				if kind == "pr" {
					id = insertTestMRWithOptions(t, d, mr)
				} else {
					id = insertTestIssueWithOptions(t, d, issue)
				}
				table := "forge_merge_requests"
				if kind == "issue" {
					table = "forge_issues"
				}
				switch signal {
				case "merge":
					mr.MergedAt = &since
					insertTestMRWithOptions(t, d, mr)
				case "close":
					if kind == "pr" {
						mr.ClosedAt = &since
						insertTestMRWithOptions(t, d, mr)
					} else {
						issue.ClosedAt = &since
						insertTestIssueWithOptions(t, d, issue)
					}
				case "notification", "legacy", "reason-change", "rename":
					if signal == "legacy" || signal == "rename" {
						n.RepoName = "renamed"
					}
					if signal == "reason-change" {
						n.Reason = "author"
					}
					require.NoError(d.UpsertNotifications(ctx, []Notification{n}))
					if signal == "reason-change" {
						var bound time.Time
						require.NoError(d.ReadDB().QueryRowContext(ctx, "SELECT activity_signal_at FROM "+table+" WHERE id = ?", id).Scan(&bound))
						assert.Equal(old, bound, "author notification insert must leave the bound unchanged")
						_, err := d.rwExecContext(ctx, `UPDATE forge_notification_items SET unread = 1 WHERE platform_notification_id = 'signal'`)
						require.NoError(err)
						require.NoError(d.ReadDB().QueryRowContext(ctx, "SELECT activity_signal_at FROM "+table+" WHERE id = ?", id).Scan(&bound))
						assert.Equal(old, bound, "author notification update must leave the bound unchanged")
						_, err = d.rwExecContext(ctx, `UPDATE forge_notification_items SET reason = 'mention' WHERE platform_notification_id = 'signal'`)
						require.NoError(err)
					}
					if signal == "legacy" {
						// A legacy row keeps its null ID when its route is corrected.
						_, err := d.rwExecContext(ctx, `UPDATE forge_notification_items SET repo_name = 'widget'`)
						require.NoError(err)
					}
					if signal == "rename" {
						identity := verifiedTestRepoIdentity("github", "github.com", "example", "widget")
						identity.Name = "renamed"
						_, err := seedTestRepo(ctx, d, identity)
						require.NoError(err)
					}
				case "opening", "before-parent":
				default:
					eventType := signal
					if signal == "event-update" {
						eventType = "issue_comment"
					}
					if signal == "unrendered" {
						eventType = "assigned"
					}
					if signal == "deleted" {
						eventType = "issue_comment"
					}
					if kind == "pr" {
						events := []MREvent{{MergeRequestID: id, EventType: eventType, Author: "author", CreatedAt: since, DedupeKey: "signal"}}
						if signal == "event-update" {
							events[0].CreatedAt = old
							require.NoError(d.UpsertMREvents(ctx, events))
							events[0].CreatedAt = since
						}
						require.NoError(d.UpsertMREvents(ctx, events))
					} else {
						events := []IssueEvent{{IssueID: id, EventType: eventType, Author: "author", CreatedAt: since, DedupeKey: "signal"}}
						if signal == "event-update" {
							events[0].CreatedAt = old
							require.NoError(d.UpsertIssueEvents(ctx, events))
							events[0].CreatedAt = since
						}
						require.NoError(d.UpsertIssueEvents(ctx, events))
					}
					var bound time.Time
					require.NoError(d.ReadDB().QueryRowContext(ctx, "SELECT activity_signal_at FROM "+table+" WHERE id = ?", id).Scan(&bound))
					assert.Equal(since, bound, "event must raise the bound before projection or deletion")
					if signal == "deleted" {
						table := "forge_mr_events"
						if kind == "issue" {
							table = "forge_issue_events"
						}
						_, err := d.rwExecContext(ctx, "DELETE FROM "+table)
						require.NoError(err)
					}
				}
				for _, exclude := range []bool{false, true} {
					opts := ListActivityProjectionOpts{ExcludeNotifications: exclude, Limit: 100, SubjectLimit: 100}
					all, err := d.ListCollapsedActivityProjection(ctx, opts)
					require.NoError(err)
					var expected []ActivitySubject
					for _, subject := range all.Subjects {
						if !subject.ActivityAt.Before(since) {
							expected = append(expected, subject)
						}
					}
					opts.Since = &since
					projection, err := d.ListCollapsedActivityProjection(ctx, opts)
					require.NoError(err)
					window := projection.Subjects
					assert.Equal(expected, window)
					visible := signal != "unrendered" && signal != "deleted"
					if exclude {
						switch signal {
						case "notification", "legacy", "before-parent", "reason-change", "rename":
							visible = false
						}
					}
					if visible {
						require.Len(window, 1)
						assert.Equal(since, window[0].ActivityAt)
					} else {
						assert.Empty(window)
					}
				}
				// Unchanged parent resyncs cannot lower an event or notification bound.
				var before, after string
				require.NoError(d.ReadDB().QueryRowContext(ctx, "SELECT activity_signal_at FROM "+table+" WHERE id = ?", id).Scan(&before))
				if kind == "pr" {
					insertTestMRWithOptions(t, d, mr)
				} else {
					insertTestIssueWithOptions(t, d, issue)
				}
				require.NoError(d.ReadDB().QueryRowContext(ctx, "SELECT activity_signal_at FROM "+table+" WHERE id = ?", id).Scan(&after))
				assert.Equal(before, after)
			})
		}
	}
}

// PR filters in Activity decide only which pull request rows show; issue rows
// always pass. A notification for a pull request that has not synced cannot be
// shown to match a required filter, so only exclusions keep it.
func TestActivityPullFiltersLeaveIssuesAndOnlyDirectionsMirrorHide(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := baseTime()
	since := now.Add(-24 * time.Hour)
	repoID := insertTestRepo(t, d, "acme", "widget")

	draftID := insertTestMRWithOptions(t, d, testMR(repoID, 1, withMRAuthor("ann"), withMRActivity(now.Add(-time.Hour)),
		func(mr *MergeRequest) { mr.IsDraft = true }))
	insertTestMRWithOptions(t, d, testMR(repoID, 2, withMRAuthor("bob"), withMRActivity(now.Add(-2*time.Hour)),
		func(mr *MergeRequest) { mr.ReviewDecision = "APPROVED" }))
	merged := testMR(repoID, 3, withMRAuthor("cy"), withMRState(MergeRequestStateMerged), withMRActivity(now.Add(-3*time.Hour)))
	merged.MergedAt = &merged.LastActivityAt
	insertTestMRWithOptions(t, d, merged)
	insertTestMRWithOptions(t, d, testMR(repoID, 4, withMRAuthor("renovate[bot]"), withMRActivity(now.Add(-4*time.Hour))))
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: draftID, EventType: "issue_comment", Author: "dependabot[bot]",
		CreatedAt: now.Add(-30 * time.Minute), DedupeKey: "bot-on-human",
	}}))
	insertTestIssueWithOptions(t, d, testIssue(repoID, 5, withIssueAuthor("eve"), withIssueActivity(now.Add(-5*time.Hour))))
	closedIssue := testIssue(repoID, 6, withIssueAuthor("fay"), withIssueActivity(now.Add(-6*time.Hour)))
	closedIssue.State = "closed"
	closedIssue.ClosedAt = &closedIssue.LastActivityAt
	insertTestIssueWithOptions(t, d, closedIssue)
	unsyncedPull := 7
	require.NoError(d.UpsertNotifications(ctx, []Notification{{
		Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "unsynced-pull",
		RepoOwner: "acme", RepoName: "widget", SubjectType: "PullRequest", SubjectTitle: "PR 7",
		WebURL: "https://github.com/acme/widget/pull/7", ItemNumber: &unsyncedPull, ItemType: "pr",
		ItemAuthor: "gil", Reason: "mention", Unread: true,
		SourceUpdatedAt: now.Add(-7 * time.Hour), SyncedAt: now.Add(-7 * time.Hour),
	}}))

	feed := func(opts ListActivityOpts) []string {
		opts.Since, opts.Limit = &since, 50
		items, err := d.ListActivity(ctx, opts)
		require.NoError(err)
		keys := []string{}
		for _, item := range items {
			key := fmt.Sprintf("%s:%d", item.ItemType, item.ItemNumber)
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
		return keys
	}
	subjects := func(opts ListActivitySubjectsOpts) []string {
		opts.Since, opts.Limit = &since, 50
		rows, err := d.ListActivitySubjects(ctx, opts)
		require.NoError(err)
		keys := []string{}
		for _, row := range rows {
			keys = append(keys, fmt.Sprintf("%s:%d", row.Subject.Key.ItemType, row.Subject.Key.ItemNumber))
		}
		return keys
	}

	issues := []string{"issue:5", "issue:6"}
	assert.ElementsMatch(append([]string{"pr:1"}, issues...), feed(ListActivityOpts{PullAttributes: []string{"draft"}}))
	assert.ElementsMatch(append([]string{"pr:2", "pr:3", "pr:4", "pr:7"}, issues...), feed(ListActivityOpts{HideDrafts: true}))
	assert.ElementsMatch(append([]string{"pr:1"}, issues...),
		feed(ListActivityOpts{HideDrafts: true, PullAttributes: []string{"draft"}}), "a required draft choice wins over the saved hide")
	assert.ElementsMatch(append([]string{"pr:2"}, issues...), feed(ListActivityOpts{PullAttributes: []string{"approved"}}))
	assert.ElementsMatch(append([]string{"pr:1", "pr:3", "pr:4", "pr:7"}, issues...), feed(ListActivityOpts{PullAttributes: []string{"not_approved"}}))
	assert.ElementsMatch(issues, feed(ListActivityOpts{OnlyMergeQueued: true}), "no PR is queued, and issues still show")
	assert.ElementsMatch([]string{"pr:3", "issue:6"}, feed(ListActivityOpts{OnlyClosedMerged: true, HideClosedMerged: true}))
	assert.ElementsMatch([]string{"pr:1", "pr:4"}, feed(ListActivityOpts{OnlyBots: true, HideBots: true}),
		"only bot-authored rows: the bot PR and the bot comment on a human PR")

	assert.ElementsMatch(append([]string{"pr:1"}, issues...), subjects(ListActivitySubjectsOpts{PullAttributes: []string{"draft"}}))
	assert.ElementsMatch(append([]string{"pr:2", "pr:3", "pr:4"}, issues...), subjects(ListActivitySubjectsOpts{HideDrafts: true}))
	assert.ElementsMatch([]string{"pr:3", "issue:6"}, subjects(ListActivitySubjectsOpts{OnlyClosedMerged: true}))
	assert.ElementsMatch([]string{"pr:4"}, subjects(ListActivitySubjectsOpts{OnlyBots: true}))

	projection, err := d.ListCollapsedActivityProjection(ctx, ListActivityProjectionOpts{
		OnlyBots: true, Since: &since, Limit: 50, SubjectLimit: 50,
	})
	require.NoError(err)
	parents := []string{}
	for _, subject := range projection.Subjects {
		parents = append(parents, fmt.Sprintf("%s:%d", subject.Subject.Key.ItemType, subject.Subject.Key.ItemNumber))
	}
	assert.Equal([]string{"pr:4"}, parents)
	direct := []string{}
	for _, row := range projection.DirectRows {
		direct = append(direct, fmt.Sprintf("%s:%d:%s", row.ItemType, row.ItemNumber, row.Author))
	}
	assert.Equal([]string{"pr:1:dependabot[bot]"}, direct, "a bot event on a hidden human parent stays direct")
}

func TestActivitySearchQueryPlansAvoidRedundantEventScans(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()

	repoID := insertTestRepo(t, d, "acme", "widget")
	now := baseTime()
	since := now.Add(-24 * time.Hour)

	openPRID := insertTestMRWithOptions(t, d, testMR(repoID, 1234,
		withMRTitle("fix(sync): restore deleted rows"),
		withMRAuthor("alice"),
		withMRState(MergeRequestStateOpen),
		withMRActivity(now),
	))
	closedPRID := insertTestMRWithOptions(t, d, testMR(repoID, 100,
		withMRTitle("closed PR"),
		withMRAuthor("bob"),
		withMRState(MergeRequestStateMerged),
		withMRActivity(now),
	))
	openIssueID := insertTestIssueWithOptions(t, d, testIssue(repoID, 1234,
		withIssueTitle("parser line breaks"),
		withIssueAuthor("carol"),
		withIssueActivity(now),
	))
	commentMatchPRID := insertTestMRWithOptions(t, d, testMR(repoID, 300,
		withMRTitle("unrelated title"),
		withMRAuthor("dave"),
		withMRState(MergeRequestStateOpen),
		withMRActivity(now),
	))
	require.NoError(d.UpsertMREvents(ctx, []MREvent{
		{MergeRequestID: openPRID, EventType: "issue_comment", Author: "alice", Body: "looks good", CreatedAt: now, DedupeKey: "c1"},
		{MergeRequestID: closedPRID, EventType: "issue_comment", Author: "bob", Body: "mentions 1234", CreatedAt: now, DedupeKey: "c2"},
		{MergeRequestID: commentMatchPRID, EventType: "issue_comment", Author: "eve", Body: "follow-up to #1234", CreatedAt: now, DedupeKey: "c3"},
	}))
	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{
		{IssueID: openIssueID, EventType: "issue_comment", Author: "carol", Body: "repro steps", CreatedAt: now, DedupeKey: "ic1"},
	}))
	require.NoError(d.Optimize(ctx))

	// 1. Open-only subject search must not duplicate a LIST SUBQUERY across
	// both UNION ALL arms, must keep closed/merged PRs out, and must find
	// subjects matched by number or by event body.
	opts := ListActivityOpts{
		Search:            "1234",
		Since:             &since,
		HideClosedMerged:  true,
		HideDefaultBranch: true,
		Limit:             50,
	}
	rec := &activityRecordingQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB()}
	subjects, err := listActivitySubjectsWithQueryer(ctx, rec, ActivitySubjectsOpts(opts, nil, 50))
	require.NoError(err)
	got := make([]string, 0, len(subjects))
	for _, s := range subjects {
		got = append(got, fmt.Sprintf("%s:%d", s.Subject.Key.ItemType, s.Subject.Key.ItemNumber))
	}
	assert.ElementsMatch([]string{"pr:1234", "pr:300", "issue:1234"}, got)
	require.Len(rec.plans, 1)
	subjectPlan := strings.Join(rec.plans[0], "\n")
	assert.NotContains(subjectPlan, "LIST SUBQUERY", "subject search should use per-arm EXISTS instead of a duplicated UNION ALL LIST SUBQUERY")
	assert.NotContains(subjectPlan, "forge_branch_commits", "subject search must not touch branch commits")

	// 2. Open-only event search with HideDefaultBranch prunes branch commits
	// and drives MR events from open parents rather than scanning all events.
	recEvents := &activityRecordingQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB()}
	items, err := listActivityWithQueryer(ctx, recEvents, opts)
	require.NoError(err)
	assert.NotEmpty(items)
	for _, plan := range recEvents.plans {
		joined := strings.Join(plan, "\n")
		assert.NotContains(joined, "bc", "HideDefaultBranch should prune forge_branch_commits")
		assert.NotContains(joined, "bfp", "HideDefaultBranch should prune forge_branch_force_pushes")
	}

	// 3. Keyed subject search (used for workspace search subjects) must not
	// force a full signal-index scan across all active repositories.
	recKeys := &activityRecordingQueryer{queryer: d.roStmts, t: t, ro: d.ReadDB()}
	keyOpts := ActivitySubjectsOpts(opts, nil, 1)
	keyOpts.Keys = []WorkspaceSubjectKey{{RepoID: repoID, ItemType: "pr", ItemNumber: 300}}
	keyed, err := listActivitySubjectsWithQueryer(ctx, recKeys, keyOpts)
	require.NoError(err)
	require.Len(keyed, 1)
	assert.Equal(300, keyed[0].Subject.Key.ItemNumber)
	require.Len(recKeys.plans, 1)
	keyedPlan := strings.Join(recKeys.plans[0], "\n")
	assert.NotContains(keyedPlan, "idx_mr_repo_signal", "keyed subject lookup should seek the requested keys directly")
}

func TestActivitySearchFullComment(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	repoID := insertTestRepo(t, d, "alice", "alpha")
	id := insertTestMRWithOptions(t, d, testMR(repoID, 1))
	body := "checklist " + strings.Repeat("step ", 45) + "rollback required"
	require.NoError(t, d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: id, EventType: "issue_comment", Author: "reviewer",
		Body: body, CreatedAt: baseTime(), DedupeKey: "comment",
	}}))
	issueID := insertTestIssue(t, d, repoID, 2, "Deployment", baseTime())
	require.NoError(t, d.UpsertIssueEvents(ctx, []IssueEvent{{
		IssueID: issueID, EventType: "issue_comment", Author: "reviewer",
		Body: body, CreatedAt: baseTime(), DedupeKey: "comment",
	}}))

	for _, tc := range []struct {
		search string
		want   int
	}{
		{"rollback", 2},
		{"checklist NOT rollback", 0},
	} {
		t.Run(tc.search, func(t *testing.T) {
			t.Parallel()
			opts := ListActivityOpts{Search: tc.search, Limit: 50}
			items, err := d.ListActivity(ctx, opts)
			require.NoError(t, err)
			assert.Len(t, items, tc.want)
			for _, item := range items {
				assert.Equal(t, body[:200], item.BodyPreview)
			}

			subjects, err := d.ListActivitySubjects(ctx, ActivitySubjectsOpts(opts, nil, opts.Limit))
			require.NoError(t, err)
			assert.Len(t, subjects, tc.want)
		})
	}
}

func TestListActivityPreviewKeepsCharactersWhole(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "alice", "alpha")
	id := insertTestMRWithOptions(t, d, testMR(repoID, 1))
	// An accented letter written as two code points straddles the preview's end.
	require.NoError(d.UpsertMREvents(ctx, []MREvent{{
		MergeRequestID: id, EventType: "issue_comment", Author: "reviewer",
		Body: strings.Repeat("a", 199) + "e\u0301 and more", CreatedAt: baseTime(), DedupeKey: "comment",
	}}))

	items, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50, Types: []string{"comment"}})

	require.NoError(err)
	require.Len(items, 1)
	assert.Equal(t, strings.Repeat("a", 199), items[0].BodyPreview)
}

func TestListActivityAndSubjectsSearchRepoNumber(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	now := baseTime()

	widgetRepoID := insertTestRepo(t, d, "acme", "widget")
	gadgetRepoID := insertTestRepo(t, d, "other", "gadget")

	widgetPRID := insertTestMRWithOptions(t, d, testMR(widgetRepoID, 12,
		withMRTitle("widget pull"), withMRActivity(now)))
	insertTestMRWithOptions(t, d, testMR(widgetRepoID, 99,
		withMRTitle("widget other"), withMRActivity(now.Add(-time.Minute))))
	gadgetPRID := insertTestMRWithOptions(t, d, testMR(gadgetRepoID, 12,
		withMRTitle("gadget pull"), withMRActivity(now.Add(-2*time.Minute))))
	widgetIssueID := insertTestIssueWithOptions(t, d, testIssue(widgetRepoID, 12,
		withIssueTitle("widget issue"), withIssueActivity(now.Add(-3*time.Minute))))

	require.NoError(d.UpsertMREvents(ctx, []MREvent{
		{MergeRequestID: widgetPRID, EventType: "issue_comment", Author: "reviewer", Body: "comment-needle", CreatedAt: now, DedupeKey: "w-pr-c"},
		{MergeRequestID: gadgetPRID, EventType: "issue_comment", Author: "reviewer", Body: "comment-needle", CreatedAt: now, DedupeKey: "g-pr-c"},
	}))
	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{
		{IssueID: widgetIssueID, EventType: "issue_comment", Author: "reviewer", Body: "issue-needle", CreatedAt: now, DedupeKey: "w-iss-c"},
	}))
	num12 := 12
	require.NoError(d.UpsertNotifications(ctx, []Notification{
		{
			Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "ntf-widget-pr-12",
			RepoOwner: "acme", RepoName: "widget", SubjectType: "PullRequest",
			ItemNumber: &num12, ItemType: "pr", Reason: "review_requested", Unread: true,
			SourceUpdatedAt: now, SyncedAt: now,
		},
		{
			Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "ntf-widget-issue-12",
			RepoOwner: "acme", RepoName: "widget", SubjectType: "Issue",
			ItemNumber: &num12, ItemType: "issue", Reason: "mention", Unread: true,
			SourceUpdatedAt: now, SyncedAt: now,
		},
	}))
	require.NoError(d.UpsertBranchCommits(ctx, []BranchCommit{
		testBranchCommit(widgetRepoID, "main", "deadbeef1234", "branch commit", now),
	}))

	// Flat activity: #12 matches both repos.
	items, err := d.ListActivity(ctx, ListActivityOpts{Search: "#12", Limit: 50})
	require.NoError(err)
	require.NotEmpty(items)
	seenRepos := map[int64]bool{}
	for _, it := range items {
		assert.Equal(12, it.ItemNumber)
		seenRepos[it.RepoID] = true
	}
	assert.True(seenRepos[widgetRepoID])
	assert.True(seenRepos[gadgetRepoID])

	// Flat activity: acme/widget#12 and widget#12 match only acme/widget #12 (PR, issue, events, notifications).
	for _, search := range []string{"acme/widget#12", "widget#12"} {
		items, err = d.ListActivity(ctx, ListActivityOpts{Search: search, Limit: 50})
		require.NoError(err, search)
		require.NotEmpty(items, search)
		seenTypes := map[string]bool{}
		for _, it := range items {
			assert.Equal(widgetRepoID, it.RepoID, search)
			assert.Equal(12, it.ItemNumber, search)
			seenTypes[it.ActivityType] = true
		}
		assert.True(seenTypes["comment"], search)
		assert.True(seenTypes["notification"], search)
	}

	// Flat activity: negated !acme/widget#12 excludes acme/widget #12 while keeping other/gadget #12 and acme/widget #99.
	items, err = d.ListActivity(ctx, ListActivityOpts{Search: "!acme/widget#12", Limit: 50})
	require.NoError(err)
	require.NotEmpty(items)
	var sawGadget12, sawWidget99 bool
	for _, it := range items {
		assert.False(it.RepoID == widgetRepoID && it.ItemNumber == 12 && (it.ItemType == "pr" || it.ItemType == "issue"))
		if it.RepoID == gadgetRepoID && it.ItemNumber == 12 {
			sawGadget12 = true
		}
		if it.RepoID == widgetRepoID && it.ItemNumber == 99 {
			sawWidget99 = true
		}
	}
	assert.True(sawGadget12)
	assert.True(sawWidget99)

	// Branch commits (item_type != 'pr'/'issue', item_number = 0) must not match repo#0.
	items, err = d.ListActivity(ctx, ListActivityOpts{Search: "acme/widget#0", Limit: 50})
	require.NoError(err)
	assert.Empty(items)

	subjectKeys := func(search string) []string {
		t.Helper()
		return activitySubjectKeys(t, d, search)
	}

	assert.ElementsMatch([]string{"acme/widget:pr:12", "acme/widget:issue:12", "other/gadget:pr:12"}, subjectKeys("#12"))
	assert.ElementsMatch([]string{"acme/widget:pr:12", "acme/widget:issue:12"}, subjectKeys("acme/widget#12"))
	assert.ElementsMatch([]string{"acme/widget:pr:12", "acme/widget:issue:12"}, subjectKeys("widget#12"))
	assert.ElementsMatch([]string{"acme/widget:pr:99", "other/gadget:pr:12"}, subjectKeys("!acme/widget#12"))

	// Event and notification arms in threaded subjects also match repo#number.
	assert.ElementsMatch([]string{"acme/widget:pr:12"}, subjectKeys("acme/widget#12 comment-needle"))
	assert.ElementsMatch([]string{"acme/widget:issue:12"}, subjectKeys("acme/widget#12 issue-needle"))
	assert.ElementsMatch([]string{"acme/widget:pr:12"}, subjectKeys("acme/widget#12 review_requested"))
	assert.ElementsMatch([]string{"acme/widget:issue:12"}, subjectKeys("acme/widget#12 mention"))
}

func TestListActivityAndSubjectsBareRepoAndMixedTerms(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	now := baseTime()

	widgetRepoID := insertTestRepo(t, d, "acme", "widget")
	gadgetRepoID := insertTestRepo(t, d, "other", "gadget")

	alphaPRID := insertTestMRWithOptions(t, d, testMR(widgetRepoID, 12,
		withMRTitle("alpha"), withMRActivity(now)))
	alphaIssueID := insertTestIssueWithOptions(t, d, testIssue(widgetRepoID, 13,
		withIssueTitle("alpha"), withIssueActivity(now.Add(-time.Minute))))
	insertTestMRWithOptions(t, d, testMR(gadgetRepoID, 20,
		withMRTitle("widget title"), withMRActivity(now.Add(-2*time.Minute))))

	require.NoError(d.UpsertMREvents(ctx, []MREvent{
		{MergeRequestID: alphaPRID, EventType: "issue_comment", Author: "reviewer", Body: "alpha-comment", CreatedAt: now, DedupeKey: "alpha-pr-c"},
	}))
	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{
		{IssueID: alphaIssueID, EventType: "issue_comment", Author: "reviewer", Body: "alpha-issue-comment", CreatedAt: now, DedupeKey: "alpha-iss-c"},
	}))
	num12, num13 := 12, 13
	require.NoError(d.UpsertNotifications(ctx, []Notification{
		{
			Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "ntf-alpha-pr-12",
			RepoOwner: "acme", RepoName: "widget", SubjectType: "PullRequest",
			ItemNumber: &num12, ItemType: "pr", Reason: "review_requested", Unread: true,
			SourceUpdatedAt: now, SyncedAt: now,
		},
		{
			Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "ntf-alpha-issue-13",
			RepoOwner: "acme", RepoName: "widget", SubjectType: "Issue",
			ItemNumber: &num13, ItemType: "issue", Reason: "mention", Unread: true,
			SourceUpdatedAt: now, SyncedAt: now,
		},
	}))

	flatKeys := func(search string) []string {
		t.Helper()
		items, err := d.ListActivity(ctx, ListActivityOpts{Search: search, Limit: 50})
		require.NoError(err, search)
		seen := map[string]bool{}
		var keys []string
		for _, it := range items {
			k := fmt.Sprintf("%s:%s:%d", it.RepoPath, it.ItemType, it.ItemNumber)
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		return keys
	}
	subjectKeys := func(search string) []string {
		t.Helper()
		return activitySubjectKeys(t, d, search)
	}

	all := []string{"acme/widget:pr:12", "acme/widget:issue:13", "other/gadget:pr:20"}

	// Bare repo name/path must not match repo_path in flat or threaded Activity (including event and notification arms).
	assert.ElementsMatch([]string{"other/gadget:pr:20"}, flatKeys("widget"))
	assert.ElementsMatch([]string{"other/gadget:pr:20"}, subjectKeys("widget"))
	assert.ElementsMatch([]string{"acme/widget:pr:12", "acme/widget:issue:13"}, flatKeys("!widget"))
	assert.ElementsMatch([]string{"acme/widget:pr:12", "acme/widget:issue:13"}, subjectKeys("!widget"))

	assert.Empty(flatKeys("acme/widget"))
	assert.Empty(subjectKeys("acme/widget"))
	assert.ElementsMatch(all, flatKeys("!acme/widget"))
	assert.ElementsMatch(all, subjectKeys("!acme/widget"))

	// Mixed queries with both repo#number terms and bare terms bind args accurately across all arms.
	assert.ElementsMatch([]string{"acme/widget:pr:12"}, flatKeys("acme/widget#12 alpha"))
	assert.ElementsMatch([]string{"acme/widget:pr:12"}, subjectKeys("acme/widget#12 alpha"))
	assert.ElementsMatch([]string{"acme/widget:pr:12"}, subjectKeys("acme/widget#12 alpha-comment"))
	assert.ElementsMatch([]string{"acme/widget:issue:13"}, subjectKeys("acme/widget#13 alpha-issue-comment"))
	assert.ElementsMatch([]string{"acme/widget:pr:12"}, subjectKeys("acme/widget#12 review_requested"))
	assert.ElementsMatch([]string{"acme/widget:issue:13"}, flatKeys("!acme/widget#12 alpha"))
	assert.ElementsMatch([]string{"acme/widget:issue:13"}, subjectKeys("!acme/widget#12 alpha"))
	assert.ElementsMatch([]string{"acme/widget:issue:13"}, flatKeys("alpha !acme/widget#12"))
	assert.ElementsMatch([]string{"acme/widget:issue:13"}, subjectKeys("alpha !acme/widget#12"))
	assert.ElementsMatch([]string{"acme/widget:issue:13"}, flatKeys("!acme/widget#12 !widget"))
	assert.ElementsMatch([]string{"acme/widget:issue:13"}, subjectKeys("!acme/widget#12 !widget"))
}

func activitySubjectKeys(t *testing.T, d *DB, search string) []string {
	t.Helper()
	opts := ListActivityOpts{Search: search, Limit: 50}
	subjects, err := d.ListActivitySubjects(t.Context(), ActivitySubjectsOpts(opts, nil, 50))
	require.NoError(t, err, search)
	keys := make([]string, 0, len(subjects))
	for _, s := range subjects {
		keys = append(keys, fmt.Sprintf("%s:%s:%d", s.Subject.RepoPath, s.Subject.Key.ItemType, s.Subject.Key.ItemNumber))
	}
	return keys
}

func TestListActivityAndSubjectsTrailingHash(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	now := baseTime()

	grpcRepoID := insertTestRepo(t, d, "acme", "grpc")

	insertTestMRWithOptions(t, d, testMR(grpcRepoID, 12,
		withMRTitle("add C# bindings"), withMRActivity(now)))
	unrelatedPRID := insertTestMRWithOptions(t, d, testMR(grpcRepoID, 13,
		withMRTitle("unrelated"), withMRActivity(now.Add(-time.Minute))))
	insertTestIssueWithOptions(t, d, testIssue(grpcRepoID, 14,
		withIssueTitle("add C# bindings"), withIssueActivity(now.Add(-2*time.Minute))))
	unrelatedIssueID := insertTestIssueWithOptions(t, d, testIssue(grpcRepoID, 15,
		withIssueTitle("unrelated"), withIssueActivity(now.Add(-3*time.Minute))))

	require.NoError(d.UpsertMREvents(ctx, []MREvent{
		{MergeRequestID: unrelatedPRID, EventType: "issue_comment", Author: "reviewer", Body: "unrelated-comment", CreatedAt: now, DedupeKey: "grpc-pr-c"},
	}))
	require.NoError(d.UpsertIssueEvents(ctx, []IssueEvent{
		{IssueID: unrelatedIssueID, EventType: "issue_comment", Author: "reviewer", Body: "unrelated-issue-comment", CreatedAt: now, DedupeKey: "grpc-iss-c"},
	}))
	num13, num15 := 13, 15
	require.NoError(d.UpsertNotifications(ctx, []Notification{
		{
			Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "ntf-grpc-pr-13",
			RepoOwner: "acme", RepoName: "grpc", SubjectType: "PullRequest",
			ItemNumber: &num13, ItemType: "pr", Reason: "review_requested", Unread: true,
			SourceUpdatedAt: now, SyncedAt: now,
		},
		{
			Platform: "github", PlatformHost: "github.com", PlatformNotificationID: "ntf-grpc-issue-15",
			RepoOwner: "acme", RepoName: "grpc", SubjectType: "Issue",
			ItemNumber: &num15, ItemType: "issue", Reason: "mention", Unread: true,
			SourceUpdatedAt: now, SyncedAt: now,
		},
	}))

	flatKeys := func(search string) []string {
		t.Helper()
		items, err := d.ListActivity(ctx, ListActivityOpts{Search: search, Limit: 50})
		require.NoError(err, search)
		seen := map[string]bool{}
		var keys []string
		for _, it := range items {
			k := fmt.Sprintf("%s:%s:%d", it.RepoPath, it.ItemType, it.ItemNumber)
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		return keys
	}

	assert.ElementsMatch([]string{"acme/grpc:pr:12", "acme/grpc:issue:14"}, flatKeys("c#"))
	assert.ElementsMatch([]string{"acme/grpc:pr:13", "acme/grpc:issue:15"}, flatKeys("!c#"))

	assert.ElementsMatch([]string{"acme/grpc:pr:12", "acme/grpc:issue:14"}, activitySubjectKeys(t, d, "c#"))
	assert.ElementsMatch([]string{"acme/grpc:pr:13", "acme/grpc:issue:15"}, activitySubjectKeys(t, d, "!c#"))

	assert.Empty(activitySubjectKeys(t, d, "c# unrelated-comment"))
	assert.Empty(activitySubjectKeys(t, d, "c# unrelated-issue-comment"))
	assert.Empty(activitySubjectKeys(t, d, "c# review_requested"))
	assert.Empty(activitySubjectKeys(t, d, "c# mention"))
}
