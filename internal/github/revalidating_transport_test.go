package github

import (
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

func TestPullRequestReadsRevalidate(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	var pr, comments, reviews, commits atomic.Int64
	versions := map[string]*atomic.Int64{
		"pulls/7": &pr, "issues/7/comments": &comments,
		"pulls/7/reviews": &reviews, "pulls/7/commits": &commits,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v3/repos/acme/widget/")
		version := versions[path]
		if version == nil {
			http.NotFound(w, r)
			return
		}
		n := version.Load()
		etag := fmt.Sprintf(`"%d"`, n)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		switch path {
		case "pulls/7":
			_, _ = fmt.Fprintf(w, `{"title":"%d"}`, n)
		case "pulls/7/commits":
			_, _ = fmt.Fprintf(w, `[{"sha":"%d"}]`, n)
		default:
			_, _ = fmt.Fprintf(w, `[{"body":"%d"}]`, n)
		}
	}))
	t.Cleanup(server.Close)
	budget := NewSyncBudget(100)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, budget, WithBaseURLForTesting(server.URL))
	require.NoError(err)
	ctx := WithSyncBudget(t.Context())
	read := func() []string {
		p, err := client.GetPullRequest(ctx, "acme", "widget", 7)
		require.NoError(err)
		c, err := client.ListIssueComments(ctx, "acme", "widget", 7)
		require.NoError(err)
		require.Len(c, 1)
		r, err := client.ListReviews(ctx, "acme", "widget", 7)
		require.NoError(err)
		require.Len(r, 1)
		commits, err := client.ListCommits(ctx, "acme", "widget", 7)
		require.NoError(err)
		require.Len(commits, 1)
		return []string{p.GetTitle(), c[0].GetBody(), r[0].GetBody(), commits[0].GetSHA()}
	}
	want := []string{"0", "0", "0", "0"}
	require.Equal(want, read())
	require.Equal(4, budget.Spent())
	require.Equal(want, read())
	require.Equal(4, budget.Spent())
	for i, version := range []*atomic.Int64{&pr, &comments, &reviews, &commits} {
		version.Add(1)
		want[i] = "1"
		require.Equal(want, read())
		require.Equal(5+i, budget.Spent())
	}

	getter, ok := client.(conditionalPullRequestGetter)
	require.True(ok)
	_, _, unchanged, err := getter.GetPullRequestIfChanged(ctx, "acme", "widget", 7, `"1"`)
	require.NoError(err)
	require.True(unchanged)
	changed, _, unchanged, err := getter.GetPullRequestIfChanged(ctx, "acme", "widget", 7, `"0"`)
	require.NoError(err)
	require.False(unchanged)
	require.Equal("1", changed.GetTitle())
	_, err = client.ListIssueCommentsIfChanged(ctx, "acme", "widget", 7)
	require.NoError(err)
	_, err = client.ListIssueCommentsIfChanged(ctx, "acme", "widget", 7)
	require.True(platformgithub.IsNotModified(err))
	require.Equal(want, read())
	require.Equal(9, budget.Spent())
}

func TestPullRequestListsReadPastFullPage(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	var grew, failNext atomic.Bool
	var replayed atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "2" {
			if failNext.Swap(false) {
				w.WriteHeader(http.StatusBadRequest)
			} else if grew.Load() {
				_, _ = w.Write([]byte(`[{"id":101,"sha":"101"}]`))
			} else {
				_, _ = w.Write([]byte("[]"))
			}
			return
		}
		if r.Header.Get("If-None-Match") == `"first"` {
			replayed.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"first"`)
		_, _ = w.Write([]byte("[" + strings.Repeat("{},", 99) + "{}]"))
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(err)
	ctx := t.Context()
	read := func(count int) {
		comments, err := client.ListIssueComments(ctx, "acme", "widget", 7)
		require.NoError(err)
		require.Len(comments, count)
		reviews, err := client.ListReviews(ctx, "acme", "widget", 7)
		require.NoError(err)
		require.Len(reviews, count)
		commits, err := client.ListCommits(ctx, "acme", "widget", 7)
		require.NoError(err)
		require.Len(commits, count)
	}
	read(100)
	grew.Store(true)
	read(101)
	require.Equal(int64(3), replayed.Load())

	grew.Store(false)
	failNext.Store(true)
	_, err = client.ListIssueCommentsIfChanged(ctx, "acme", "widget", 8)
	require.Error(err)
	comments, err := client.ListIssueCommentsIfChanged(ctx, "acme", "widget", 8)
	require.NoError(err)
	require.Len(comments, 100)
}

func TestRepositoryMetadataReadsRevalidate(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	var notModified atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch r.URL.Path {
		case "/api/v3/repositories/42":
			body = `{"id":42,"name":"widget","owner":{"login":"acme"}}`
		case "/api/v3/repos/acme/widget/releases":
			body = `[{"id":1,"tag_name":"v1.0"}]`
		case "/api/v3/repos/acme/widget/releases/latest":
			body = `{"id":1,"tag_name":"v1.0"}`
		case "/api/v3/repos/acme/widget/tags":
			body = `[{"name":"v1.0","commit":{"sha":"abc123"}}]`
		case "/api/v3/repos/acme/widget/labels":
			body = `[{"id":1,"name":"label"}]`
		default:
			assert.Failf("unexpected path", "%s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		etag := fmt.Sprintf(`"%s-%s"`, r.URL.Path, r.URL.RawQuery)
		if r.Header.Get("If-None-Match") == etag {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(err)
	labels, ok := client.(platformgithub.LabelAPI)
	require.True(ok)
	ctx := t.Context()

	read := func() {
		_, err := client.GetRepositoryByID(ctx, "acme", "widget", 42)
		require.NoError(err)
		_, _, err = client.ListReleases(ctx, "acme", "widget", 10)
		require.NoError(err)
		_, err = client.GetLatestRelease(ctx, "acme", "widget")
		require.NoError(err)
		_, err = client.ListTags(ctx, "acme", "widget", 3)
		require.NoError(err)
		_, err = labels.ListRepoLabels(ctx, "acme", "widget")
		require.NoError(err)
	}
	read()
	read()
	assert.Equal(int64(5), notModified.Load())
}

func TestLabelCatalogReadsPastFullLastPage(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	var generation, notModified atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/repos/acme/widget/labels" {
			assert.Failf("unexpected path", "%s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		page := r.URL.Query().Get("page")
		gen := int64(0)
		if page == "2" {
			gen = generation.Load()
		}
		etag := fmt.Sprintf(`"page-%s-%d"`, page, gen)
		if r.Header.Get("If-None-Match") == etag {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		if page == "2" {
			if gen > 0 {
				_, _ = w.Write([]byte(`[{"id":101,"name":"new-label"}]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
			return
		}
		_, _ = w.Write([]byte(fullLabelPage()))
	}))
	t.Cleanup(server.Close)
	budget := NewSyncBudget(100)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, budget, WithBaseURLForTesting(server.URL))
	require.NoError(err)
	labels, ok := client.(platformgithub.LabelAPI)
	require.True(ok)
	ctx := WithSyncBudget(t.Context())

	first, err := labels.ListRepoLabels(ctx, "acme", "widget")
	require.NoError(err)
	require.Len(first, 100)
	require.Equal(2, budget.Spent(), "read the empty page after a full last page")
	again, err := labels.ListRepoLabels(ctx, "acme", "widget")
	require.NoError(err)
	assert.Equal(first, again)
	assert.Equal(int64(2), notModified.Load())
	assert.Equal(2, budget.Spent())

	// Page one's body, ETag, and absent next link stay unchanged.
	generation.Add(1)
	changed, err := labels.ListRepoLabels(ctx, "acme", "widget")
	require.NoError(err)
	require.Len(changed, 101)
	assert.Equal(first, changed[:100])
	assert.Equal("new-label", changed[100].GetName())
	assert.Equal(int64(3), notModified.Load())
	assert.Equal(3, budget.Spent())
}

func fullLabelPage() string {
	var labels []string
	for i := range 100 {
		labels = append(labels, fmt.Sprintf(`{"id":%d,"name":"label-%03d"}`, i+1, i+1))
	}
	return "[" + strings.Join(labels, ",") + "]"
}

// ciServer serves two pages of check runs and one combined status. Each
// response's ETag is its generation, so bumping the generation changes CI.
type ciServer struct {
	generation   atomic.Int64
	notModified  atomic.Int64
	conditionals atomic.Int64
	requests     atomic.Int64
}

func (s *ciServer) handler(t *testing.T) http.Handler {
	t.Helper()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gen := s.generation.Load()
		etag := `W/"gen-` + strconv.FormatInt(gen, 10) + `-` + r.URL.RawQuery + `"`
		// Every answer, 304s included, reports one less request left.
		w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(5000-s.requests.Add(1), 10))
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		if match := r.Header.Get("If-None-Match"); match != "" {
			s.conditionals.Add(1)
			if match == etag {
				s.notModified.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/repos/acme/widget/commits/abc123/check-runs":
			page := r.URL.Query().Get("page")
			if page == "" || page == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=2&per_page=100>; rel="next"`, r.Host, r.URL.Path))
				_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":1,"name":"build-%d","status":"completed","conclusion":"success"}]}`, gen)
				return
			}
			_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":2,"name":"test-%d","status":"in_progress"}]}`, gen)
		case "/api/v3/repos/acme/widget/commits/abc123/status":
			_, _ = fmt.Fprintf(w, `{"state":"pending","statuses":[{"context":"lint-%d","state":"pending"}]}`, gen)
		default:
			assert.Failf(t, "unexpected path", "%s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func TestUnchangedCIReadsAreFreeAndReturnTheCachedAnswer(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)

	ci := &ciServer{}
	server := httptest.NewServer(ci.handler(t))
	t.Cleanup(server.Close)

	budget := NewSyncBudget(100)
	rate := NewRateTracker(openTestDB(t), "github.com", "host", "rest")
	client, err := NewClient(
		testTokenSource("token"), "github.com", rate, budget,
		WithBaseURLForTesting(server.URL),
	)
	require.NoError(err)
	ctx := WithSyncBudget(t.Context())

	read := func() ([]string, string) {
		runs, err := client.ListCheckRunsForRef(ctx, "acme", "widget", "abc123")
		require.NoError(err)
		status, err := client.GetCombinedStatus(ctx, "acme", "widget", "abc123")
		require.NoError(err)
		names := make([]string, 0, len(runs))
		for _, run := range runs {
			names = append(names, run.GetName())
		}
		return names, status.Statuses[0].GetContext()
	}

	firstRuns, firstStatus := read()
	assert.Equal([]string{"build-0", "test-0"}, firstRuns)
	assert.Equal("lint-0", firstStatus)
	spentAfterFirst := budget.Spent()
	require.Equal(3, spentAfterFirst)

	// Unchanged CI: every read revalidates, GitHub answers 304, and the
	// caller still gets both pages and the status.
	againRuns, againStatus := read()
	assert.Equal(firstRuns, againRuns)
	assert.Equal(firstStatus, againStatus)
	assert.Equal(int64(3), ci.notModified.Load())
	assert.Equal(spentAfterFirst, budget.Spent(), "304s must not spend the sync budget")
	// The replayed answer carries the 304's quota headers, not the cached
	// ones: six requests so far leave 4994.
	assert.Equal(4994, rate.Remaining(), "quota must come from the 304, not the cached answer")

	// Changed CI: the stale validator misses and the new answer is read.
	ci.generation.Add(1)
	changedRuns, changedStatus := read()
	assert.Equal([]string{"build-1", "test-1"}, changedRuns)
	assert.Equal("lint-1", changedStatus)
	assert.Equal(int64(3), ci.notModified.Load())
	assert.Equal(spentAfterFirst+3, budget.Spent())
}

func TestUnconditionalCIReadReturnsRevalidatedBody(t *testing.T) {
	t.Parallel()

	require := require.New(t)

	ci := &ciServer{}
	server := httptest.NewServer(ci.handler(t))
	t.Cleanup(server.Close)

	client, err := NewClient(
		testTokenSource("token"), "github.com", nil, nil,
		WithBaseURLForTesting(server.URL),
	)
	require.NoError(err)

	_, err = client.GetCombinedStatus(t.Context(), "acme", "widget", "abc123")
	require.NoError(err)
	status, err := client.GetCombinedStatus(
		platformgithub.WithUnconditionalRead(t.Context()), "acme", "widget", "abc123",
	)
	require.NoError(err)
	require.Len(status.Statuses, 1)
	assert.Equal(t, "lint-0", status.Statuses[0].GetContext())
	assert.Equal(t, int64(1), ci.notModified.Load())
}

func TestWorkflowRunReadsRevalidatePerHeadCommit(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)

	// Each head commit has its own runs; generation clears head-a's
	// approval-required run.
	var generation, notModified atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/repos/acme/widget/actions/runs" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		sha := r.URL.Query().Get("head_sha")
		etag := `W/"` + sha + "-" + strconv.FormatInt(generation.Load(), 10) + `"`
		if r.Header.Get("If-None-Match") == etag {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		if sha == "head-a" && generation.Load() > 0 {
			_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":1,"name":"ci-%s","status":"action_required"}]}`, sha)
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil,
		WithBaseURLForTesting(server.URL))
	require.NoError(err)
	names := func(sha string) []string {
		runs, err := client.ListWorkflowRunsForHeadSHA(t.Context(), "acme", "widget", sha)
		require.NoError(err)
		out := make([]string, 0, len(runs))
		for _, run := range runs {
			out = append(out, run.GetName())
		}
		return out
	}

	assert.Equal([]string{"ci-head-a"}, names("head-a"))
	assert.Equal([]string{"ci-head-a"}, names("head-a"), "an unchanged read replays the cached runs")
	assert.Equal(int64(1), notModified.Load())
	// Another head commit shares the path but never the cached answer.
	assert.Equal([]string{"ci-head-b"}, names("head-b"))
	assert.Equal(int64(1), notModified.Load())

	// The approval-required run goes away: the stale validator misses.
	generation.Add(1)
	assert.Empty(names("head-a"))
}

func TestRequiredCheckReadsRevalidate(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	require := require.New(t)

	var notModified atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		etag := `"` + r.URL.EscapedPath() + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/rules/branches/") {
			_, _ = w.Write([]byte(`[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"deploy-gate"}]}}]`))
			return
		}
		_, _ = w.Write([]byte(`{"name":"release/1.x","protection":{"required_status_checks":{"contexts":["build"],"checks":[]}}}`))
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(err)

	for range 2 {
		required, err := client.GetRequiredChecks(t.Context(), "acme", "widget", "release/1.x")
		require.NoError(err)
		assert.Equal([]string{"build", "deploy-gate"}, required.Contexts)
	}
	assert.Equal(int64(2), notModified.Load(), "the second read of each source costs a 304")
}
