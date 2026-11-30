package archive

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

// snapshotBenchStore is a synthetic store shaped like a maintainer install
// that archives many repositories: every repository carries archive items
// with per-dataset progress, open and recently merged pull requests with
// timeline events, and open and closed issues.
type snapshotBenchStore struct {
	database *db.DB
	service  *Service
	refs     []platform.RepoRef
	repoIDs  []int64
	now      time.Time
}

const (
	snapshotBenchRepos         = 30
	snapshotBenchArchiveItems  = 3000
	snapshotBenchPullsPerRepo  = 200
	snapshotBenchIssuesPerRepo = 200
	snapshotBenchEventsPerPull = 6
)

func seedSnapshotBenchStore(b *testing.B) snapshotBenchStore {
	b.Helper()
	ctx := b.Context()
	now := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	database := dbtest.OpenAt(b, filepath.Join(b.TempDir(), "snapshot-bench.db"))
	store := snapshotBenchStore{database: database, now: now}
	// Seeding writes one row per transaction; skipping fsync on the single
	// writer connection keeps setup in seconds. Reads are unaffected.
	_, err := database.WriteDB().ExecContext(ctx, "PRAGMA synchronous=OFF")
	require.NoError(b, err)
	for r := range snapshotBenchRepos {
		ref := archiveServiceRef(platform.KindGitHub, "github.test", fmt.Sprintf("service-%03d", r))
		repoID, err := reposeed.Seed(ctx, database, platformdb.DBRepoIdentity(ref))
		require.NoError(b, err)
		store.refs = append(store.refs, ref)
		store.repoIDs = append(store.repoIDs, repoID)
		for n := 1; n <= snapshotBenchPullsPerRepo; n++ {
			mr := &db.MergeRequest{RepoID: repoID, PlatformID: int64(n), Number: n, Title: fmt.Sprintf("Change %d", n), Author: fmt.Sprintf("author-%d", n%9), AuthorAssociation: new("CONTRIBUTOR"), State: db.MergeRequestStateOpen, Body: "body text", CreatedAt: now.Add(-time.Duration(n) * time.Hour), UpdatedAt: now.Add(-time.Duration(n) * time.Minute), LastActivityAt: now.Add(-time.Duration(n) * time.Minute)}
			if n%4 != 0 {
				merged := now.Add(-time.Duration(n) * 3 * time.Hour)
				mr.State = db.MergeRequestStateMerged
				mr.MergedAt = &merged
				mr.ClosedAt = &merged
			}
			mrID, err := database.UpsertMergeRequest(ctx, mr)
			require.NoError(b, err)
			events := make([]db.MREvent, 0, snapshotBenchEventsPerPull)
			for e := range snapshotBenchEventsPerPull {
				kind := "issue_comment"
				if e%3 == 0 {
					kind = "review"
				}
				events = append(events, db.MREvent{MergeRequestID: mrID, EventType: kind, Author: fmt.Sprintf("member-%d", e%4), AuthorAssociation: new("MEMBER"), Body: "looks good", Summary: "COMMENTED", DedupeKey: fmt.Sprintf("%s-%d-%d", kind, mrID, e), CreatedAt: mr.CreatedAt.Add(time.Duration(e) * time.Minute)})
			}
			require.NoError(b, database.UpsertMREvents(ctx, events))
		}
		for n := 1; n <= snapshotBenchIssuesPerRepo; n++ {
			state := "closed"
			if n%3 == 0 {
				state = "open"
			}
			_, err := database.UpsertIssue(ctx, &db.Issue{RepoID: repoID, PlatformID: int64(r*100000 + n), Number: 10000 + n, Title: "Issue", Author: "reporter", State: state, CreatedAt: now.Add(-time.Duration(n) * time.Hour), UpdatedAt: now, LastActivityAt: now})
			require.NoError(b, err)
		}
	}
	registry, err := platform.NewRegistry(newArchiveServiceProvider(platform.KindGitHub, "github.test"))
	require.NoError(b, err)
	store.service, err = NewService(database, registry, nil, archiveTestSource{refs: store.refs}, nil, fixedClock{value: now})
	require.NoError(b, err)
	_, err = store.service.EnsureConfigured(ctx, store.refs)
	require.NoError(b, err)
	_, err = database.WriteDB().ExecContext(ctx, `
		WITH RECURSIVE n(v) AS (SELECT 1 UNION ALL SELECT v+1 FROM n WHERE v < ?)
		INSERT INTO forge_archive_items(repo_id,item_type,item_number,provider_item_id,provider_created_at,provider_updated_at,lifecycle_state)
		SELECT r.repo_id, CASE WHEN n.v % 2 THEN 'issue' ELSE 'merge_request' END, n.v + 100000, r.repo_id || ':' || n.v,
			'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 'active'
		FROM forge_archive_repos r, n`, snapshotBenchArchiveItems)
	require.NoError(b, err)
	_, err = database.WriteDB().ExecContext(ctx, `
		INSERT INTO forge_archive_dataset_progress(repo_id,item_type,item_number,dataset,status,updated_at)
		SELECT i.repo_id, i.item_type, i.item_number, d.name,
			CASE WHEN i.item_number % 50 = 0 THEN 'pending' WHEN i.item_number % 71 = 0 THEN 'failed' ELSE 'complete' END,
			'2026-01-01T00:00:00Z'
		FROM forge_archive_items i, (SELECT 'lookup' AS name UNION ALL SELECT 'comments' UNION ALL SELECT 'reviews') d`)
	require.NoError(b, err)
	require.NoError(b, database.Optimize(ctx))
	return store
}

func (store snapshotBenchStore) scopedOptions(index int) SnapshotOptions {
	return SnapshotOptions{Start: store.now.Add(-7 * 24 * time.Hour), End: store.now, Repositories: []platform.RepoRef{store.refs[index%len(store.refs)]}, IssueScope: "open"}
}

func (store snapshotBenchStore) communityOptions(index int) SnapshotOptions {
	return SnapshotOptions{Start: store.now.Add(-30 * 24 * time.Hour), End: store.now, Repositories: []platform.RepoRef{store.refs[index%len(store.refs)]}, IssueScope: "open", PullRequestScope: "recently_closed"}
}

// BenchmarkArchiveSnapshot measures one scoped snapshot of each shape a
// release board pass requests, and the latency of a pull request read plus a
// repository list read while a pass of concurrent snapshots runs.
func BenchmarkArchiveSnapshot(b *testing.B) {
	store := seedSnapshotBenchStore(b)
	b.Run("scoped-open", func(b *testing.B) {
		for i := 0; b.Loop(); i++ {
			_, err := store.service.Snapshot(b.Context(), store.scopedOptions(i))
			require.NoError(b, err)
		}
	})
	b.Run("community", func(b *testing.B) {
		for i := 0; b.Loop(); i++ {
			_, err := store.service.Snapshot(b.Context(), store.communityOptions(i))
			require.NoError(b, err)
		}
	})
	// Eight concurrent snapshot loops match a release board pass: four
	// scoped exports plus four community exports in flight at once.
	b.Run("short-reads-during-snapshots", func(b *testing.B) {
		ctx, cancel := context.WithCancel(b.Context())
		var workers sync.WaitGroup
		var exports atomic.Int64
		failures := make(chan error, 8)
		var exporting sync.Once
		inTransaction := make(chan struct{})
		markExporting := func() error {
			exporting.Do(func() { close(inTransaction) })
			return nil
		}
		started := time.Now()
		for w := range 8 {
			workers.Go(func() {
				for i := w; ctx.Err() == nil; i += 8 {
					options := store.scopedOptions(i)
					if w%2 == 1 {
						options = store.communityOptions(i)
					}
					if _, err := store.service.snapshot(ctx, options, markExporting); err != nil {
						if ctx.Err() == nil {
							failures <- err
						}
						return
					}
					exports.Add(1)
				}
			})
		}
		<-inTransaction
		var latencies []time.Duration
		for i := 0; b.Loop(); i++ {
			readStarted := time.Now()
			_, err := store.database.GetMergeRequestByRepoIDAndNumber(ctx, store.repoIDs[i%len(store.repoIDs)], 1+i%snapshotBenchPullsPerRepo)
			require.NoError(b, err)
			_, err = store.database.ListRepos(ctx)
			require.NoError(b, err)
			latencies = append(latencies, time.Since(readStarted))
			time.Sleep(20 * time.Millisecond) //nolint:kennlint // sleeptest: spaces reads like an interactive client; it waits for no event
		}
		cancel()
		workers.Wait()
		close(failures)
		for err := range failures {
			require.NoError(b, err)
		}
		b.ReportMetric(float64(exports.Load())/time.Since(started).Seconds(), "snapshots/s")
		slices.Sort(latencies)
		b.ReportMetric(float64(latencies[len(latencies)/2].Microseconds())/1000, "p50-ms")
		b.ReportMetric(float64(latencies[len(latencies)*99/100].Microseconds())/1000, "p99-ms")
		b.ReportMetric(float64(latencies[len(latencies)-1].Microseconds())/1000, "max-ms")
	})
}
