package github

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	platformgithub "go.kenn.io/forge/platform/github"
)

func newListTestClient(t *testing.T, handler http.HandlerFunc) func() Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v3/repos/acme/widget" {
			_, _ = w.Write([]byte(`{"id":42,"name":"widget","full_name":"acme/widget","owner":{"login":"acme"},"default_branch":"main"}`))
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return func() Client {
		t.Helper()
		client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
		require.NoError(t, err)
		return client
	}
}

// largeListServer serves a two-page open pull request list and the
// one-item detector read. generation moves the most recently updated item.
// rateLimit refuses every read; quotaReset makes page 1 spend the last of
// the quota until that Unix time.
type largeListServer struct {
	generation     atomic.Int64
	failList       atomic.Bool
	failPage2      atomic.Bool
	rateLimitPage2 atomic.Bool
	rateLimit      atomic.Bool
	quotaReset     atomic.Int64
	listPages      atomic.Int64
	detectors      atomic.Int64
	detector304    atomic.Int64
}

func (s *largeListServer) handler(t *testing.T) http.Handler {
	t.Helper()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/repos/acme/widget/pulls" {
			assert.Failf(t, "unexpected path", "%s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if s.rateLimit.Load() {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "1")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"rate limited"}`))
			return
		}
		query := r.URL.Query()
		if query.Get("state") == "all" {
			s.detectors.Add(1)
			assert.Equal(t, "1", query.Get("per_page"))
			assert.Equal(t, "updated", query.Get("sort"))
			etag := `"top-` + strconv.FormatInt(s.generation.Load(), 10) + `"`
			if r.Header.Get("If-None-Match") == etag {
				s.detector304.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etag)
			_, _ = fmt.Fprintf(w, `[{"number":1,"updated_at":"2024-06-01T12:%02d:00Z"}]`, s.generation.Load())
			return
		}
		s.listPages.Add(1)
		if s.failList.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("ETag", `"page-etag"`)
		if query.Get("page") == "" || query.Get("page") == "1" {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?state=open&per_page=100&page=2>; rel="next"`, r.Host, r.URL.Path))
			if reset := s.quotaReset.Load(); reset != 0 {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
			}
			_, _ = w.Write([]byte(`[{"id":101,"number":1,"state":"open"}]`))
			return
		}
		if s.failPage2.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if s.rateLimitPage2.Load() {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "1")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"rate limited"}`))
			return
		}
		_, _ = w.Write([]byte(`[{"id":102,"number":2,"state":"open"}]`))
	})
}

func TestLargeOpenListIsSkippedWhileNoPullRequestChanged(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)

	srv := &largeListServer{}
	server := httptest.NewServer(srv.handler(t))
	t.Cleanup(server.Close)
	budget := NewSyncBudget(100)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, budget,
		WithBaseURLForTesting(server.URL))
	require.NoError(err)
	ctx := WithSyncBudget(t.Context())
	list := func() ([]int, error) {
		prs, err := client.ListOpenPullRequests(ctx, "acme", "widget")
		numbers := make([]int, 0, len(prs))
		for _, pr := range prs {
			numbers = append(numbers, pr.GetNumber())
		}
		return numbers, err
	}

	// First read learns the list is paginated; second captures the
	// detector before reading the list again in full.
	for range 2 {
		numbers, err := list()
		require.NoError(err)
		assert.Equal([]int{1, 2}, numbers)
	}
	assert.Equal(int64(4), srv.listPages.Load())
	assert.Equal(int64(1), srv.detectors.Load())

	// Nothing changed: one free detector 304 answers for the whole list.
	spent := budget.Spent()
	_, err = list()
	require.True(platformgithub.IsNotModified(err), "an unchanged large list reads as not modified: %v", err)
	assert.Equal(int64(4), srv.listPages.Load())
	assert.Equal(int64(1), srv.detector304.Load())
	assert.Equal(spent, budget.Spent(), "the detector 304 must not spend the sync budget")

	// A pull request changed, but the full read fails: the new detector
	// validator must not be kept, or the next read would hide the change.
	srv.generation.Add(1)
	srv.failList.Store(true)
	_, err = list()
	require.Error(err)
	srv.failList.Store(false)
	numbers, err := list()
	require.NoError(err)
	assert.Equal([]int{1, 2}, numbers)

	// Once the full read succeeds, the next unchanged read is free again.
	_, err = list()
	require.True(platformgithub.IsNotModified(err))
	assert.Equal(int64(2), srv.detector304.Load())
}

func TestExpiredLargeListDetectorCannotVouch(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)

	url := "https://api.github.com/repos/o/n/pulls?per_page=100&state=open"
	var detectorConditional, listReads int
	et := &etagTransport{base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if r.URL.Query().Get("state") == "all" {
			if r.Header.Get("If-None-Match") != "" {
				detectorConditional++
			}
			rec.Header().Set("ETag", `"top-new"`)
			rec.WriteHeader(http.StatusOK)
			return rec.Result(), nil
		}
		listReads++
		rec.Header().Set("Link", `<https://api.github.com/repos/o/n/pulls?page=2>; rel="next"`)
		rec.WriteHeader(http.StatusOK)
		return rec.Result(), nil
	})}
	et.cache.Store(url, etagEntry{
		paginated: true, detectorETag: `"top-old"`,
		cachedAt: time.Now().Add(-etagTTL - time.Minute),
	})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(err)
	resp, err := et.RoundTrip(req)
	require.NoError(err)
	defer resp.Body.Close()

	assert.Equal(http.StatusOK, resp.StatusCode)
	assert.Equal(0, detectorConditional, "an expired detector must not vouch")
	assert.Equal(1, listReads)
	val, ok := et.cache.Load(url)
	require.True(ok)
	entry := val.(etagEntry)
	assert.Equal(`"top-new"`, entry.detectorETag)
	assert.WithinDuration(time.Now(), entry.cachedAt, time.Minute)
}

func TestFailedLaterPageCannotLeaveTheDetectorVouching(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		fail func(srv *largeListServer, budget *SyncBudget, restore bool)
	}{
		{name: "provider error", fail: func(srv *largeListServer, _ *SyncBudget, restore bool) {
			srv.failPage2.Store(!restore)
		}},
		{name: "rate limit", fail: func(srv *largeListServer, _ *SyncBudget, restore bool) {
			srv.rateLimitPage2.Store(!restore)
		}},
		{name: "budget refusal", fail: func(_ *largeListServer, budget *SyncBudget, restore bool) {
			if restore {
				budget.Reset()
				budget.SetLimit(100)
				return
			}
			// The detector and page 1 fit; page 2 is refused before the wire.
			budget.Reset()
			budget.SetLimit(2)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)

			srv := &largeListServer{}
			server := httptest.NewServer(srv.handler(t))
			t.Cleanup(server.Close)
			budget := NewSyncBudget(100)
			client, err := NewClient(testTokenSource("token"), "github.com", nil, budget,
				WithBaseURLForTesting(server.URL))
			require.NoError(err)
			ctx := WithSyncBudget(t.Context())
			for range 2 {
				_, err := client.ListOpenPullRequests(ctx, "acme", "widget")
				require.NoError(err)
			}

			// A pull request changed and page 1 arrived, but page 2 failed.
			srv.generation.Add(1)
			tc.fail(srv, budget, false)
			_, err = client.ListOpenPullRequests(ctx, "acme", "widget")
			require.Error(err)

			// After recovery the list is read in full, not vouched for by a
			// detector validator taken from the incomplete read.
			tc.fail(srv, budget, true)
			prs, err := client.ListOpenPullRequests(ctx, "acme", "widget")
			require.NoError(err, "a detector taken from an incomplete read must not vouch")
			assert.Len(prs, 2)
		})
	}
}

func TestLargeIssueListUsesNewestIssueDetector(t *testing.T) {
	t.Parallel()
	var detectors atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("state") == "all" {
			detectors.Add(1)
			w.Header().Set("ETag", `"newest"`)
			if r.Header.Get("If-None-Match") == `"newest"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = w.Write([]byte(`[{"number":200,"state":"open"}]`))
			return
		}
		page := r.URL.Query().Get("page")
		end := 100
		if page == "" {
			end = 200
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?state=open&page=2>; rel="next"`, r.Host, r.URL.Path))
		}
		var rows []string
		for n := end; n > end-100; n-- {
			rows = append(rows, fmt.Sprintf(`{"number":%d,"state":"open"}`, n))
		}
		w.Header().Set("ETag", fmt.Sprintf(`"page-%d"`, end))
		_, _ = w.Write([]byte("[" + strings.Join(rows, ",") + "]"))
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	for range 2 {
		issues, err := client.ListOpenIssues(t.Context(), "acme", "widget")
		require.NoError(t, err)
		require.Len(t, issues, 200)
	}
	_, err = client.ListOpenIssues(t.Context(), "acme", "widget")
	require.True(t, platformgithub.IsNotModified(err))
	assert.Equal(t, int64(2), detectors.Load())
}

func TestLargeIssueListDeletionAfterDetectorExpiry(t *testing.T) {
	t.Parallel()
	var deleted atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("state") == "all" {
			w.Header().Set("ETag", `"newest"`)
			if r.Header.Get("If-None-Match") == `"newest"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = w.Write([]byte(`[{"number":300}]`))
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		var rows []string
		for n := 300; n >= 1; n-- {
			if n == 150 && deleted.Load() {
				continue
			}
			rows = append(rows, fmt.Sprintf(`{"number":%d,"state":"open"}`, n))
		}
		start := (page - 1) * 100
		end := min(start+100, len(rows))
		if end < len(rows) {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?state=open&page=%d>; rel="next"`, r.Host, r.URL.Path, page+1))
		}
		body := "[" + strings.Join(rows[start:end], ",") + "]"
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(body))))
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	budget := NewSyncBudget(100)
	et := &etagTransport{base: WrapSyncBudgetTransport(http.DefaultTransport, budget)}
	hc := &http.Client{Transport: et}
	client, err := platformgithub.NewClient(platformgithub.ClientConfig{
		Read: hc, Write: hc, Notifications: hc, Clock: time.Now, APIBase: server.URL + "/api/v3/",
	})
	require.NoError(t, err)
	ctx := WithSyncBudget(t.Context())
	for range 2 {
		issues, err := client.ListOpenIssues(ctx, "acme", "widget")
		require.NoError(t, err)
		require.Len(t, issues, 300)
	}
	deleted.Store(true)
	spent := budget.Spent()
	_, err = client.ListOpenIssues(ctx, "acme", "widget")
	require.True(t, platformgithub.IsNotModified(err))
	assert.Equal(t, spent, budget.Spent())
	et.cache.Range(func(key, value any) bool {
		entry := value.(etagEntry)
		entry.cachedAt = time.Now().Add(-etagTTL - time.Minute)
		et.cache.Store(key, entry)
		return true
	})
	issues, err := client.ListOpenIssues(ctx, "acme", "widget")
	require.NoError(t, err)
	require.Len(t, issues, 299)
	for _, issue := range issues {
		assert.NotEqual(t, 150, issue.GetNumber())
	}
}
