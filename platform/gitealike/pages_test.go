package gitealike

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func pagesTestRef() platform.RepoRef {
	return platform.RepoRef{
		Platform: platform.KindForgejo, Host: "forge.example", Owner: "owner", Name: "repo",
	}
}

func TestLegacyArchiveCursorAfterRename(t *testing.T) {
	// This is the JSON saved by the previous cursor encoder.
	const saved = `{"mode":"historical_issues","repo":"forgejo\u0000forge.example\u0000forgejo\u0000forge.example\u0000old-owner\u0000old-name","page":3,"before":"2026-01-01T00:00:00Z"}`
	provider := NewProvider(platform.KindForgejo, "forge.example", &fakeTransport{})
	renamed := pagesTestRef()
	renamed.Owner, renamed.Name = "new-owner", "new-name"
	cursor, err := provider.decodePageCursor(renamed, 0, "historical_issues", time.Time{}, base64.RawURLEncoding.EncodeToString([]byte(saved)))
	require.NoError(t, err)
	assert.Equal(t, 3, cursor.Page)
	assert.Equal(t, "2026-01-01T00:00:00Z", cursor.Before)
}

func TestRenamedRepositoryContinuesPageCursor(t *testing.T) {
	provider := NewProvider(platform.KindForgejo, "forge.example", &fakeTransport{})
	ref := pagesTestRef()
	for _, mode := range []string{"historical_issues", "historical_merge_requests"} {
		t.Run(mode, func(t *testing.T) {
			cursor, err := provider.decodePageCursor(ref, 0, mode, time.Time{}, "")
			require.NoError(t, err)
			cursor.Page = 3
			encoded, err := encodePageCursor(cursor)
			require.NoError(t, err)
			renamed := ref
			renamed.Owner, renamed.Name = "new-owner", "new-name"
			resumed, err := provider.decodePageCursor(renamed, 0, mode, time.Time{}, encoded)
			require.NoError(t, err)
			assert.Equal(t, 3, resumed.Page)
			assert.Equal(t, cursor.Repo, resumed.Repo)
			otherHost := renamed
			otherHost.Host = "other.example"
			_, err = provider.decodePageCursor(otherHost, 0, mode, time.Time{}, encoded)
			require.ErrorIs(t, err, platform.ErrProviderContract)
		})
	}
}

func TestRenamedRepositoryContinuesIssueWalk(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, order := range []platform.ItemOrder{platform.ItemOrderCreated, platform.ItemOrderUpdated} {
		t.Run(string(order), func(t *testing.T) {
			transport := &archiveFakeTransport{
				fakeTransport: &fakeTransport{},
				issuePages: map[int][]IssueDTO{
					1: {{ID: 3, Index: 3, Created: base.Add(2 * time.Hour), Updated: base}},
					2: {{ID: 2, Index: 2, Created: base.Add(time.Hour), Updated: base}},
					3: {{ID: 1, Index: 1, Created: base, Updated: base}},
				},
				issueLast: 3,
			}
			provider := NewProvider(platform.KindForgejo, "forge.example", transport)
			query := platform.ItemPageQuery{Order: order}
			first, err := provider.ListIssuesPage(t.Context(), pagesTestRef(), query)
			require.NoError(t, err)
			require.NotEmpty(t, first.NextCursor)
			query.Cursor = first.NextCursor
			first, err = provider.ListIssuesPage(t.Context(), pagesTestRef(), query)
			require.NoError(t, err)
			require.Len(t, first.Items, 1)
			assert.Equal(t, 1, first.Items[0].Number)
			require.NotEmpty(t, first.NextCursor)
			renamed := pagesTestRef()
			renamed.Name = "renamed"
			query.Cursor = first.NextCursor
			var numbers []int
			for range 10 {
				page, err := provider.ListIssuesPage(t.Context(), renamed, query)
				require.NoError(t, err)
				for _, item := range page.Items {
					numbers = append(numbers, item.Number)
				}
				if page.Exhausted {
					query.Cursor = ""
					break
				}
				query.Cursor = page.NextCursor
			}
			require.Empty(t, query.Cursor)
			assert.Equal(t, []int{2, 3}, numbers)
		})
	}
}

func TestUpdatedOrderWithoutWatermarkUsesUpdatedTraversal(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	future := time.Now().UTC().Add(48 * time.Hour)
	transport := &archiveFakeTransport{
		fakeTransport: &fakeTransport{},
		pullPages: map[int][]PullRequestDTO{1: {
			{ID: 1, Index: 1, Created: base, Updated: future},
			{ID: 2, Index: 2, Created: base, Updated: base.Add(time.Hour)},
		}},
		pullPage:   map[int]Page{},
		issuePages: map[int][]IssueDTO{1: {{ID: 3, Index: 3, Created: base, Updated: base}}},
		issueLast:  1,
	}
	provider := NewProvider(platform.KindForgejo, "forge.example", transport)
	ref := pagesTestRef()

	mrPage, err := provider.ListMergeRequestsPage(t.Context(), ref, platform.ItemPageQuery{
		Order: platform.ItemOrderUpdated,
	})
	require.NoError(err)
	issuePage, err := provider.ListIssuesPage(t.Context(), ref, platform.ItemPageQuery{
		Order: platform.ItemOrderUpdated,
	})
	require.NoError(err)

	assert.Equal("recentupdate", transport.pullOptions[0].Sort,
		"updated-order traversal must request update-time sort even without a watermark")
	require.Len(mrPage.Items, 1,
		"the scan-start pin must bound updated-order traversal by update time, not creation time")
	assert.Equal(2, mrPage.Items[0].Number)
	assert.True(mrPage.Exhausted)
	assert.True(transport.issueOptions[0].Since.IsZero(),
		"an updated-order query without a watermark carries no since filter")
	require.Len(issuePage.Items, 1)
	assert.Equal(3, issuePage.Items[0].Number)
}

func TestCreatedOrderResumeCoversBoundaryTimestampTies(t *testing.T) {
	base := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	tie := base.Add(time.Hour)

	t.Run("merge requests", func(t *testing.T) {
		require := require.New(t)
		a := PullRequestDTO{ID: 1, Index: 1, Created: base, Updated: base}
		b := PullRequestDTO{ID: 2, Index: 2, Created: tie, Updated: tie}
		c := PullRequestDTO{ID: 3, Index: 3, Created: tie, Updated: tie}
		d := PullRequestDTO{ID: 4, Index: 4, Created: tie.Add(time.Hour), Updated: tie.Add(time.Hour)}
		transport := &archiveFakeTransport{
			fakeTransport: &fakeTransport{},
			pullPages:     map[int][]PullRequestDTO{1: {a, b}, 2: {c, d}},
			pullPage:      map[int]Page{1: {Next: 2}},
		}
		provider := NewProvider(platform.KindForgejo, "forge.example", transport)
		query := func(cursor string) platform.ItemPageQuery {
			return platform.ItemPageQuery{
				Order: platform.ItemOrderCreated, Cursor: cursor,
			}
		}

		first, err := provider.ListMergeRequestsPage(t.Context(), pagesTestRef(), query(""))
		require.NoError(err)
		require.NotEmpty(first.NextCursor)
		delivered := make([]int, 0, 8)
		for _, item := range first.Items {
			delivered = append(delivered, item.Number)
		}
		// Interruption: the provider re-orders the equal-created items across
		// the consumed page boundary while the scan is suspended.
		transport.pullPages = map[int][]PullRequestDTO{1: {a, c}, 2: {b, d}}

		cursor := first.NextCursor
		for range 20 {
			page, err := provider.ListMergeRequestsPage(t.Context(), pagesTestRef(), query(cursor))
			require.NoError(err)
			for _, item := range page.Items {
				delivered = append(delivered, item.Number)
			}
			if page.Exhausted {
				cursor = ""
				break
			}
			require.NotEmpty(page.NextCursor)
			cursor = page.NextCursor
		}
		require.Empty(cursor, "traversal must reach exhaustion")
		assert.Subset(t, delivered, []int{1, 2, 3, 4},
			"equal-created items across the resume boundary must survive an interrupted scan")
	})

	t.Run("issues", func(t *testing.T) {
		require := require.New(t)
		a := IssueDTO{ID: 1, Index: 1, Created: base, Updated: base}
		b := IssueDTO{ID: 2, Index: 2, Created: tie, Updated: tie}
		c := IssueDTO{ID: 3, Index: 3, Created: tie, Updated: tie}
		d := IssueDTO{ID: 4, Index: 4, Created: tie.Add(time.Hour), Updated: tie.Add(time.Hour)}
		transport := &archiveFakeTransport{
			fakeTransport: &fakeTransport{},
			issuePages:    map[int][]IssueDTO{1: {d, c}, 2: {b, a}},
			issueLast:     2,
		}
		provider := NewProvider(platform.KindForgejo, "forge.example", transport)
		query := func(cursor string) platform.ItemPageQuery {
			return platform.ItemPageQuery{
				Order: platform.ItemOrderCreated, Cursor: cursor,
			}
		}

		discovery, err := provider.ListIssuesPage(t.Context(), pagesTestRef(), query(""))
		require.NoError(err)
		require.True(discovery.ProgressOnly)
		oldest, err := provider.ListIssuesPage(t.Context(), pagesTestRef(), query(discovery.NextCursor))
		require.NoError(err)
		require.NotEmpty(oldest.NextCursor)
		delivered := make([]int, 0, 8)
		for _, item := range oldest.Items {
			delivered = append(delivered, item.Number)
		}
		// Interruption: the provider re-orders the equal-created items across
		// the consumed page boundary while the scan is suspended.
		transport.issuePages = map[int][]IssueDTO{1: {d, b}, 2: {c, a}}

		cursor := oldest.NextCursor
		for range 20 {
			page, err := provider.ListIssuesPage(t.Context(), pagesTestRef(), query(cursor))
			require.NoError(err)
			for _, item := range page.Items {
				delivered = append(delivered, item.Number)
			}
			if page.Exhausted {
				cursor = ""
				break
			}
			require.NotEmpty(page.NextCursor)
			cursor = page.NextCursor
		}
		require.Empty(cursor, "traversal must reach exhaustion")
		assert.Subset(t, delivered, []int{1, 2, 3, 4},
			"equal-created items across the resume boundary must survive an interrupted scan")
	})
}

func TestCollectTransportPagesRejectsRepeatedPages(t *testing.T) {
	_, err := collectTransportPages(t.Context(), func(_ context.Context, opts PageOptions) ([]int, Page, error) {
		return []int{opts.Page}, Page{Next: opts.Page}, nil
	})
	require.ErrorIs(t, err, platform.ErrProviderContract)
}

func TestCollectTransportPagesBoundsPageBudget(t *testing.T) {
	_, err := collectTransportPages(t.Context(), func(_ context.Context, opts PageOptions) ([]int, Page, error) {
		return []int{opts.Page}, Page{Next: opts.Page + 1}, nil
	})
	require.ErrorIs(t, err, platform.ErrPageLimit)
}
