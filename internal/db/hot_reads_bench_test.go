package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// legacyConnectionDSN is the DSN the daemon used before per-connection cache,
// mmap, and temp_store pragmas were added. The hot-read benchmark opens
// pools with it to isolate what each layer of the change buys.
const legacyConnectionDSN = "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"

type hotReadVariant struct {
	name       string
	dsn        string
	cacheLimit int
}

func hotReadVariants() []hotReadVariant {
	return []hotReadVariant{
		{name: "baseline", dsn: legacyConnectionDSN, cacheLimit: 0}, // raw pools, per-call compile
		{name: "pragmas-only", dsn: connectionDSN, cacheLimit: 0},
		{name: "stmt-cache-only", dsn: legacyConnectionDSN, cacheLimit: stmtCacheLimit},
		{name: "pragmas+stmt-cache", dsn: connectionDSN, cacheLimit: stmtCacheLimit},
	}
}

// openHotReadDB builds a DB over an already-seeded file with the requested
// DSN and cache capacity, mirroring open() without running migrations.
func openHotReadDB(b *testing.B, path string, variant hotReadVariant) *DB {
	b.Helper()
	openPoolWith := func(size int) *sql.DB {
		pool, err := sql.Open("sqlite", path+variant.dsn)
		require.NoError(b, err)
		pool.SetMaxOpenConns(size)
		pool.SetMaxIdleConns(size)
		return pool
	}
	rw := openPoolWith(writePoolSize)
	ro := openPoolWith(readPoolSize)
	d := &DB{
		rw:      rw,
		ro:      ro,
		rwStmts: newStmtCache(rw, variant.cacheLimit),
		roStmts: newStmtCache(ro, variant.cacheLimit),
	}
	b.Cleanup(func() { require.NoError(b, d.Close()) })
	return d
}

// seedHotReadDatabase writes a store shaped like a busy maintainer install:
// many repositories, thousands of merge requests, and tens of thousands of
// timeline events with comment-sized bodies. It returns the file path.
func seedHotReadDatabase(b *testing.B, repos, mrsPerRepo, eventsPerMR int) string {
	b.Helper()
	path := filepath.Join(b.TempDir(), "hot-reads.db")
	d, err := Open(path)
	require.NoError(b, err)
	ctx := b.Context()
	body := make([]byte, 600)
	for i := range body {
		body[i] = 'a' + byte(i%26)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for r := range repos {
		identity := verifiedTestRepoIdentity("github", "github.com", "acme", fmt.Sprintf("service-%03d", r))
		repoID, err := seedTestRepo(ctx, d, identity)
		require.NoError(b, err)
		events := make([]MREvent, 0, mrsPerRepo*eventsPerMR)
		for n := 1; n <= mrsPerRepo; n++ {
			mr := testMR(repoID, n)
			mr.LastActivityAt = base.Add(time.Duration(r*mrsPerRepo+n) * time.Minute)
			mr.UpdatedAt = mr.LastActivityAt
			if n%3 == 0 {
				mr.State = "merged"
			}
			mrID, err := d.UpsertMergeRequest(ctx, mr)
			require.NoError(b, err)
			for e := range eventsPerMR {
				events = append(events, MREvent{
					MergeRequestID:     mrID,
					PlatformExternalID: fmt.Sprintf("evt-%d-%d", mrID, e),
					EventType:          "issue_comment",
					Author:             fmt.Sprintf("user-%d", e%7),
					Summary:            "commented",
					Body:               string(body),
					CreatedAt:          mr.LastActivityAt.Add(time.Duration(e) * time.Second),
					DedupeKey:          fmt.Sprintf("comment:%d:%d", mrID, e),
				})
			}
		}
		require.NoError(b, d.UpsertMREvents(ctx, events))
	}
	require.NoError(b, d.Close())
	return path
}

// hotReadDatabase returns the file to benchmark. Set KENN_FORGE_BENCH_DB to a
// SQLite backup of a real store to measure against production-shaped data.
// The file is copied into the benchmark's private temp dir first, and only
// the copy is migrated and opened; the supplied file is never written.
// Without it the benchmark seeds a synthetic store.
func hotReadDatabase(b *testing.B) string {
	b.Helper()
	if snapshot := os.Getenv("KENN_FORGE_BENCH_DB"); snapshot != "" {
		path := filepath.Join(b.TempDir(), "snapshot.db")
		content, err := os.ReadFile(snapshot)
		require.NoError(b, err)
		require.NoError(b, os.WriteFile(path, content, 0o600))
		d, err := Open(path)
		require.NoError(b, err)
		require.NoError(b, d.Close())
		return path
	}
	const repos, mrsPerRepo, eventsPerMR = 50, 100, 10
	return seedHotReadDatabase(b, repos, mrsPerRepo, eventsPerMR)
}

// BenchmarkHotReads measures the read paths a running daemon repeats most:
// the repository summary list, the open merge request list, one merge
// request detail with its timeline, and the activity feed. Each variant
// toggles the connection pragmas and the statement cache independently so
// the contribution of each is visible.
func BenchmarkHotReads(b *testing.B) {
	b.Run("PullAttributesPage", func(b *testing.B) {
		for _, count := range []int{400, 4000, 40000} {
			for _, density := range []string{"dense", "sparse", "empty", "search-only", "search-failed-ci"} {
				b.Run(fmt.Sprintf("%d/%s", count, density), func(b *testing.B) {
					path := seedHotReadDatabase(b, 1, count, 0)
					d := openHotReadDB(b, path, hotReadVariants()[3])
					ctx := b.Context()
					_, err := d.WriteDB().ExecContext(ctx, `UPDATE forge_merge_requests SET state = 'open', assignees_json = '["other"]'`)
					require.NoError(b, err)
					if strings.HasPrefix(density, "search-") {
						_, err = d.WriteDB().ExecContext(ctx, `UPDATE forge_merge_requests SET ci_status = 'success', ci_checks_json = '[{"status":"completed","conclusion":"success"},{"status":"completed","conclusion":"success"},{"status":"completed","conclusion":"success"}]'`)
						require.NoError(b, err)
					}
					if density == "dense" || density == "sparse" {
						condition := "1"
						if density == "sparse" {
							condition = "number % 1000 = 0"
						}
						_, err = d.WriteDB().ExecContext(ctx, `INSERT INTO forge_merge_queue_states (repo_id, number, base_branch, queue_enabled, merge_method, queued, position, state, removal_reason, observed_at)
							SELECT repo_id, number, 'main', 1, 'squash', 1, 1, 'queued', '', updated_at FROM forge_merge_requests WHERE `+condition)
						require.NoError(b, err)
					}
					require.NoError(b, d.Optimize(ctx))
					opts := ListMergeRequestsOpts{State: "all", Unassigned: true, Attributes: []string{"merge_queue"}, Limit: 50}
					if strings.HasPrefix(density, "search-") {
						opts.Search = "zzzz"
						opts.Attributes = nil
						if density == "search-failed-ci" {
							opts.Attributes = []string{"failed_ci"}
						}
					}
					rows, err := d.ListMergeRequests(ctx, opts)
					require.NoError(b, err)
					want := 50
					if density == "sparse" {
						want = count / 1000
					}
					if density == "empty" || strings.HasPrefix(density, "search-") {
						want = 0
					}
					require.Len(b, rows, want)
					b.ReportAllocs()
					for b.Loop() {
						_, err := d.ListMergeRequests(ctx, opts)
						require.NoError(b, err)
					}
				})
			}
		}
	})
	path := hotReadDatabase(b)
	info, err := os.Stat(path)
	require.NoError(b, err)
	ctx := b.Context()

	probe, err := Open(path)
	require.NoError(b, err)
	var repos, mrs, events int
	require.NoError(b, probe.ReadDB().QueryRowContext(ctx, "SELECT COUNT(*) FROM forge_repos").Scan(&repos))
	require.NoError(b, probe.ReadDB().QueryRowContext(ctx, "SELECT COUNT(*) FROM forge_merge_requests").Scan(&mrs))
	require.NoError(b, probe.ReadDB().QueryRowContext(ctx, "SELECT COUNT(*) FROM forge_mr_events").Scan(&events))
	openMRs, err := probe.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Limit: 1})
	require.NoError(b, err)
	require.NotEmpty(b, openMRs, "benchmark store needs at least one open merge request")
	detail := openMRs[0]
	detailRepo, err := probe.GetRepoByID(ctx, detail.RepoID)
	require.NoError(b, err)
	require.NotNil(b, detailRepo)
	activity, err := probe.ListActivity(ctx, ListActivityOpts{Limit: 50})
	require.NoError(b, err)
	require.NotEmpty(b, activity, "benchmark store needs activity rows")
	windowStart := activity[0].CreatedAt.AddDate(0, 0, -7)
	require.NoError(b, probe.Close())
	b.Logf("store: %d repos, %d merge requests, %d events, %.1f MB; newest activity is %q",
		repos, mrs, events, float64(info.Size())/1e6, activity[0].ActivityType)

	reads := []struct {
		name string
		run  func(d *DB) error
	}{
		{name: "ListRepoSummaries", run: func(d *DB) error {
			_, err := d.ListRepoSummaries(ctx)
			return err
		}},
		{name: "ListClosedMergeRequestsPage", run: func(d *DB) error {
			_, err := d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "closed", Limit: 200})
			return err
		}},
		{name: "ListMergeRequests", run: func(d *DB) error {
			_, err := d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "open", Limit: 50})
			return err
		}},
		{name: "MergeRequestDetail", run: func(d *DB) error {
			mr, err := d.GetMergeRequest(ctx, detailRepo.Platform, detailRepo.PlatformHost, detailRepo.Owner, detailRepo.Name, detail.Number)
			if err != nil {
				return err
			}
			_, err = d.ListMREvents(ctx, mr.ID)
			return err
		}},
		{name: "ListActivity", run: func(d *DB) error {
			_, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50})
			return err
		}},
		// The activity route always applies a seven-day window unless the
		// caller supplies one, so this is the shape production runs.
		{name: "ActivityFeedWindowed", run: func(d *DB) error {
			_, err := d.ListActivity(ctx, ListActivityOpts{Limit: 50, Since: &windowStart})
			return err
		}},
		{name: "ActivityAuthorsWindowed", run: func(d *DB) error {
			_, err := d.ListActivityAuthors(ctx, ListActivityAuthorsOpts{Since: &windowStart})
			return err
		}},
	}
	for _, read := range reads {
		b.Run(read.name, func(b *testing.B) {
			for _, variant := range hotReadVariants() {
				b.Run(variant.name, func(b *testing.B) {
					d := openHotReadDB(b, path, variant)
					require.NoError(b, read.run(d), "warm-up")
					b.ResetTimer()
					for b.Loop() {
						require.NoError(b, read.run(d))
					}
				})
			}
		})
	}
}

// BenchmarkTextSearch measures searches that read every row. An accented term
// needs Unicode case folding, which SQLite cannot do by itself. "plain" is a
// store where 1% of the titles have accents; "accented" has them in every title
// and comment.
func BenchmarkTextSearch(b *testing.B) {
	path := seedHotReadDatabase(b, 1, 5000, 4)
	d, err := Open(path)
	require.NoError(b, err)
	b.Cleanup(func() { require.NoError(b, d.Close()) })
	ctx := b.Context()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, text := range []struct{ name, update string }{
		{name: "plain", update: `UPDATE forge_merge_requests SET title = 'Repair CAFÉ export' WHERE number % 100 = 0`},
		{name: "accented", update: `UPDATE forge_merge_requests SET title = 'Réparer ' || title;
			UPDATE forge_mr_events SET body = 'Réparé: ' || body`},
	} {
		_, err := d.WriteDB().ExecContext(ctx, text.update)
		require.NoError(b, err)
		for _, term := range []string{"zzzz", "café"} {
			b.Run(text.name+"/pulls/"+term, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					_, err := d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "all", Search: term, Limit: 50})
					require.NoError(b, err)
				}
			})
			b.Run(text.name+"/activity/"+term, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					_, err := d.ListActivity(ctx, ListActivityOpts{Search: term, Since: &since, Limit: 50})
					require.NoError(b, err)
				}
			})
		}
	}
}

// BenchmarkActivityInvolvesMeHotPullRequest compares the same event count on
// one busy pull request and across many pull requests for an uninvolved viewer.
func BenchmarkActivityInvolvesMeHotPullRequest(b *testing.B) {
	for _, count := range []int{500, 2000, 8000} {
		for _, mode := range []string{"one_pr", "spread"} {
			b.Run(fmt.Sprintf("%d/%s", count, mode), func(b *testing.B) {
				prs := 1
				if mode == "spread" {
					prs = 100
				}
				path := seedHotReadDatabase(b, 1, prs, count/prs)
				d, err := Open(path)
				require.NoError(b, err)
				b.Cleanup(func() { require.NoError(b, d.Close()) })
				ctx := b.Context()
				repos, err := d.ListRepos(ctx)
				require.NoError(b, err)
				require.Len(b, repos, 1)
				base := time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC)
				since := base.AddDate(0, 0, -7)
				opts := ListActivityOpts{Limit: 50, Since: &since, ViewerLogins: []RepoViewerLogin{{RepoID: repos[0].ID, Login: "viewer"}}}
				items, err := d.ListActivity(ctx, opts)
				require.NoError(b, err)
				require.Empty(b, items, "viewer must be uninvolved")
				b.ReportAllocs()
				for b.Loop() {
					_, err := d.ListActivity(ctx, opts)
					require.NoError(b, err)
				}
			})
		}
	}
}

// BenchmarkActivityPullFilters reads one page of Activity from the last 100
// pull requests through filters on the pull request. The time must not grow
// with the older pull requests the window leaves out.
func BenchmarkActivityPullFilters(b *testing.B) {
	for _, stored := range []int{1000, 10000} {
		path := seedHotReadDatabase(b, 1, stored, 2)
		d, err := Open(path)
		require.NoError(b, err)
		b.Cleanup(func() { require.NoError(b, d.Close()) })
		ctx := b.Context()
		check := `{"name":"build","status":"completed","conclusion":"%s","url":"https://example.com/acme/widget/actions/runs/1/job/1"}`
		passed := strings.Repeat(fmt.Sprintf(check, "success")+",", 19)
		_, err = d.WriteDB().ExecContext(ctx, `UPDATE forge_merge_requests SET ci_status = 'failure', ci_checks_json = ?`,
			"["+passed+fmt.Sprintf(check, "failure")+"]")
		require.NoError(b, err)
		require.NoError(b, d.Optimize(ctx))
		since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(stored-99) * time.Minute)
		for _, filter := range []struct {
			name string
			opts ListActivityOpts
			rows int
		}{
			{"failed-ci", ListActivityOpts{PullAttributes: []string{"failed_ci"}}, 200},
			{"hide-drafts", ListActivityOpts{HideDrafts: true}, 200},
			{"label", ListActivityOpts{Labels: []string{"none"}}, 0},
			{"without-label", ListActivityOpts{ExcludeLabels: []string{"none"}}, 200},
		} {
			b.Run(fmt.Sprintf("%d/%s", stored, filter.name), func(b *testing.B) {
				filter.opts.Since, filter.opts.Limit = &since, 200
				for b.Loop() {
					items, err := d.ListActivity(ctx, filter.opts)
					require.NoError(b, err)
					require.Len(b, items, filter.rows)
				}
			})
		}
	}
}

// BenchmarkListsByWorkspaceActivity reads the first page of both lists when
// workspace times change the order. The time must not grow with items times
// workspaces.
func BenchmarkListsByWorkspaceActivity(b *testing.B) {
	const items, page = 512, 25
	path := seedHotReadDatabase(b, 1, items, 0)
	d, err := Open(path)
	require.NoError(b, err)
	b.Cleanup(func() { require.NoError(b, d.Close()) })
	ctx := b.Context()
	repos, err := d.ListRepos(ctx)
	require.NoError(b, err)
	require.Len(b, repos, 1)
	repoID := repos[0].ID
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for number := 1; number <= items; number++ {
		issue := testIssue(repoID, number)
		issue.LastActivityAt = base.Add(time.Duration(number) * time.Minute)
		_, err := d.UpsertIssue(ctx, issue)
		require.NoError(b, err)
	}
	require.NoError(b, d.Optimize(ctx))

	lists := []struct {
		name string
		read func(overrides []ItemActivityOverride) ([]int, error)
	}{
		{name: "issues", read: func(overrides []ItemActivityOverride) ([]int, error) {
			rows, err := d.ListIssues(ctx, ListIssuesOpts{State: "all", Limit: page, WorkspaceActivity: overrides})
			numbers := make([]int, 0, len(rows))
			for _, row := range rows {
				numbers = append(numbers, row.Number)
			}
			return numbers, err
		}},
		{name: "pulls", read: func(overrides []ItemActivityOverride) ([]int, error) {
			rows, err := d.ListMergeRequests(ctx, ListMergeRequestsOpts{State: "all", Limit: page, WorkspaceActivity: overrides})
			numbers := make([]int, 0, len(rows))
			for _, row := range rows {
				numbers = append(numbers, row.Number)
			}
			return numbers, err
		}},
	}
	for _, list := range lists {
		for _, workspaces := range []int{0, 1, 16, 128} {
			b.Run(fmt.Sprintf("%s/%d", list.name, workspaces), func(b *testing.B) {
				// The oldest items get the newest workspace times, so they lead the page.
				overrides := make([]ItemActivityOverride, 0, workspaces)
				for i := range workspaces {
					overrides = append(overrides, ItemActivityOverride{
						RepoID: repoID, ItemNumber: i + 1, ActivityAt: base.AddDate(1, 0, 0).Add(-time.Duration(i) * time.Minute),
					})
				}
				want := make([]int, 0, page)
				for i := range page {
					if i < workspaces {
						want = append(want, i+1)
					} else {
						want = append(want, items-(i-workspaces))
					}
				}
				got, err := list.read(overrides)
				require.NoError(b, err)
				require.Equal(b, want, got)
				b.ReportAllocs()
				for b.Loop() {
					_, err := list.read(overrides)
					require.NoError(b, err)
				}
			})
		}
	}
}
