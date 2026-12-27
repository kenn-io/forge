package semantic

import (
	"cmp"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/embedfake"
)

type fakeSources struct {
	mu   sync.Mutex
	rows map[db.SemanticSourceKind][]db.SemanticSource
}

func (f *fakeSources) ListSemanticSources(
	_ context.Context, kind db.SemanticSourceKind, afterID int64, limit int,
) ([]db.SemanticSource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []db.SemanticSource
	for _, row := range f.rows[kind] {
		if row.ID > afterID && len(out) < limit {
			out = append(out, row)
		}
	}
	return out, nil
}

func (f *fakeSources) set(rows ...db.SemanticSource) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = make(map[db.SemanticSourceKind][]db.SemanticSource)
	for _, row := range rows {
		f.rows[row.Kind] = append(f.rows[row.Kind], row)
	}
	for kind := range f.rows {
		slices.SortFunc(f.rows[kind], func(a, b db.SemanticSource) int { return int(a.ID - b.ID) })
	}
}

func pull(id int64, repoID int64, number int, title, body string) db.SemanticSource {
	return db.SemanticSource{
		Kind: db.SemanticSourcePull, ID: id, RepoID: repoID, ItemType: "pr",
		ItemNumber: number, Title: title, Body: body,
	}
}

func issue(id int64, repoID int64, number int, title, body string) db.SemanticSource {
	return db.SemanticSource{
		Kind: db.SemanticSourceIssue, ID: id, RepoID: repoID, ItemType: "issue",
		ItemNumber: number, Title: title, Body: body,
	}
}

func pullComment(id int64, repoID int64, number int, body string) db.SemanticSource {
	return db.SemanticSource{
		Kind: db.SemanticSourcePullComment, ID: id, RepoID: repoID, ItemType: "pr",
		ItemNumber: number, Body: body,
	}
}

type fixture struct {
	endpoint *embedfake.Server
	sources  *fakeSources
	path     string
}

func newFixture(tb testing.TB) *fixture {
	tb.Helper()
	return &fixture{
		endpoint: embedfake.New(tb, "cache", "login", "flaky", "docs"),
		sources:  &fakeSources{},
		path:     filepath.Join(tb.TempDir(), SidecarFile),
	}
}

func (f *fixture) open(tb testing.TB, model string) *Indexer {
	tb.Helper()
	encoder, err := NewEncoder(f.endpoint.Embedder(model), nil)
	require.NoError(tb, err)
	x, err := Open(tb.Context(), f.path, encoder, f.sources, time.Hour)
	require.NoError(tb, err)
	tb.Cleanup(func() { _ = x.Close() })
	return x
}

func item(repoID int64, number int) db.RepoItemNumber {
	return db.RepoItemNumber{RepoID: repoID, Number: number}
}

// rank ranks candidate items of itemType and returns them best first.
func rank(t *testing.T, x *Indexer, text, itemType string, offset, limit int, candidates ...db.RepoItemNumber) []db.RepoItemNumber {
	t.Helper()
	ranked, err := Rank(t.Context(), x, text, itemType, candidates,
		func(row db.RepoItemNumber) db.RepoItemNumber { return row }, offset, limit)
	require.NoError(t, err)
	assert.True(t, slices.IsSortedFunc(ranked, func(a, b Ranked[db.RepoItemNumber]) int {
		return cmp.Compare(b.Score, a.Score)
	}), "scores descend")
	rows := make([]db.RepoItemNumber, len(ranked))
	for i, match := range ranked {
		rows[i] = match.Row
	}
	return rows
}

func TestRankOrdersCandidatesByTheirClosestDocument(t *testing.T) {
	assert := assert.New(t)
	f := newFixture(t)
	f.sources.set(
		pull(1, 10, 101, "Speed up cache warmup", "The cache is cold after deploys."),
		pull(2, 10, 102, "Fix login redirect", "Users bounce back to the login page."),
		pull(3, 20, 103, "Docs typo", "The docs page misspells a word."),
		issue(4, 10, 101, "Flaky flaky flaky", "Same number as a pull request."),
		pullComment(50, 10, 102, "This also looks flaky in CI, flaky flaky."),
	)
	x := f.open(t, "test-model")
	require.NoError(t, x.Refresh(t.Context()))

	pulls := []db.RepoItemNumber{item(10, 101), item(10, 102), item(20, 103)}
	ranked := rank(t, x, "flaky tests", "pr", 0, 0, pulls...)
	assert.Len(ranked, 3, "one row per item even when several of its documents match")
	assert.Equal(item(10, 102), ranked[0], "a comment ranks its pull request")

	assert.ElementsMatch([]db.RepoItemNumber{item(10, 101), item(20, 103)},
		rank(t, x, "flaky tests", "pr", 0, 0, item(10, 101), item(20, 103)),
		"documents outside the candidates never take a candidate's place")
	assert.Equal(ranked[1:2], rank(t, x, "flaky tests", "pr", 1, 1, pulls...), "offset and limit page the ranking")

	score := func(itemType string) float32 {
		ranked, err := Rank(t.Context(), x, "flaky", itemType, []db.RepoItemNumber{item(10, 101)},
			func(row db.RepoItemNumber) db.RepoItemNumber { return row }, 0, 0)
		require.NoError(t, err)
		require.Len(t, ranked, 1)
		return ranked[0].Score
	}
	assert.Greater(score("issue"), score("pr"), "an issue's text never ranks the pull request with its number")
}

func TestRefreshReembedsOnlyChangedDocumentsAndDropsDeletedOnes(t *testing.T) {
	assert := assert.New(t)
	f := newFixture(t)
	f.sources.set(
		pull(1, 10, 101, "Speed up cache warmup", "The cache is cold."),
		pull(2, 10, 102, "Fix login redirect", "Login loops."),
	)
	x := f.open(t, "test-model")
	require.NoError(t, x.Refresh(t.Context()))
	f.endpoint.ResetInputs()

	// PR 102 is rewritten and a docs issue appears; PR 101 is unchanged.
	f.sources.set(
		pull(1, 10, 101, "Speed up cache warmup", "The cache is cold."),
		pull(2, 10, 102, "Rewrite docs index", "The docs index is stale."),
		issue(3, 20, 7, "Docs build", "docs docs"),
	)
	require.NoError(t, x.Refresh(t.Context()))
	encoded := f.endpoint.Inputs()
	assert.Len(encoded, 2, "unchanged text is not sent to the endpoint again")
	assert.NotContains(strings.Join(encoded, "\n"), "cache")
	assert.Equal(item(10, 102), rank(t, x, "docs", "pr", 0, 0, item(10, 101), item(10, 102))[0],
		"the rewritten description ranks with its new text")

	f.sources.set(pull(1, 10, 101, "Speed up cache warmup", "The cache is cold."))
	require.NoError(t, x.Refresh(t.Context()))
	assert.Equal([]db.RepoItemNumber{item(10, 101)}, rank(t, x, "docs", "pr", 0, 0, item(10, 101), item(10, 102)),
		"deleted sources leave the index")
}

func TestFailedPruneKeepsStaleDocumentsSearchable(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	f := newFixture(t)
	f.sources.set(
		pull(1, 10, 101, "Cache fix", "cache"),
		pull(2, 10, 102, "Login fix", "login"),
	)
	x := f.open(t, "test-model")
	require.NoError(x.Refresh(t.Context()))

	// Both pull requests go stale, but the second one's vectors cannot go.
	f.sources.set()
	_, err := x.db.ExecContext(t.Context(), `
CREATE TRIGGER refuse_prune BEFORE DELETE ON semantic_vectors_chunks WHEN old.doc_key = 'pr:2'
BEGIN SELECT RAISE(ABORT, 'prune refused'); END`)
	require.NoError(err)
	require.ErrorContains(x.Refresh(t.Context()), "prune refused")
	assert.Equal([]db.RepoItemNumber{item(10, 101), item(10, 102)},
		rank(t, x, "cache", "pr", 0, 0, item(10, 101), item(10, 102)),
		"a failed prune removes neither documents nor vectors")

	_, err = x.db.ExecContext(t.Context(), `DROP TRIGGER refuse_prune`)
	require.NoError(err)
	require.NoError(x.Refresh(t.Context()))
	var docs, chunks int
	require.NoError(x.db.QueryRowContext(t.Context(), `
SELECT (SELECT count(*) FROM semantic_docs), (SELECT count(*) FROM semantic_vectors_chunks)`).Scan(&docs, &chunks))
	assert.Zero(docs, "the next pass removes the stale documents")
	assert.Zero(chunks, "the next pass removes their vectors")
}

func TestRefreshSkipsOnlyDocumentsTheEndpointRejects(t *testing.T) {
	f := newFixture(t)
	f.endpoint.RejectInputsContaining("enormous")
	f.sources.set(
		pull(1, 10, 101, "Cache fix", "cache"),
		pull(2, 10, 102, "Huge paste", "enormous log output"),
	)
	x := f.open(t, "test-model")
	require.NoError(t, x.Refresh(t.Context()))
	assert.Equal(t, []db.RepoItemNumber{item(10, 101)}, rank(t, x, "cache", "pr", 0, 0, item(10, 101), item(10, 102)))
}

func TestModelChangeRebuildsTheIndex(t *testing.T) {
	assert := assert.New(t)
	f := newFixture(t)
	f.sources.set(pull(1, 10, 101, "Cache fix", "cache"))
	first := f.open(t, "model-a")
	require.NoError(t, first.Refresh(t.Context()))
	require.NoError(t, first.Close())

	// The new model's endpoint refuses every request, so its backfill fails
	// rather than marking the document skipped.
	f.endpoint.RefuseModel("model-b")
	second := f.open(t, "model-b")
	require.Error(t, second.Refresh(t.Context()))
	f.endpoint.RefuseModel("")
	assert.Empty(rank(t, second, "cache", "pr", 0, 0, item(10, 101)), "model-a vectors are never compared with a model-b query")

	require.NoError(t, second.Refresh(t.Context()))
	assert.Equal("model-b", f.endpoint.LastModel())
	assert.Equal([]db.RepoItemNumber{item(10, 101)}, rank(t, second, "cache", "pr", 0, 0, item(10, 101)))
}

func TestEndpointSwitchKeepsIndex(t *testing.T) {
	f := newFixture(t)
	f.sources.set(pull(1, 10, 101, "Cache fix", "cache"), pull(2, 10, 102, "Login fix", "login"))
	first := f.open(t, "nomic-embed-text")
	require.NoError(t, first.Refresh(t.Context()))
	candidates := []db.RepoItemNumber{item(10, 101), item(10, 102)}
	before := rank(t, first, "cache", "pr", 0, 0, candidates...)
	require.NoError(t, first.Close())
	secondEndpoint := embedfake.New(t, "cache", "login", "flaky", "docs")
	encoder, err := NewEncoder(secondEndpoint.Embedder("nomic-embed-text"), nil)
	require.NoError(t, err)
	second, err := Open(t.Context(), f.path, encoder, f.sources, time.Hour)
	require.NoError(t, err)
	t.Cleanup(func() { _ = second.Close() })
	require.NoError(t, second.Refresh(t.Context()))
	assert.Empty(t, secondEndpoint.Inputs())
	assert.Equal(t, before, rank(t, second, "cache", "pr", 0, 0, candidates...))
}

func TestWakesNeverStartPassesLessThanAMinuteApart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		assert := assert.New(t)
		x := &Indexer{wake: make(chan struct{}, 1)}
		start := time.Now()
		var mu sync.Mutex
		var passes []time.Duration
		started := func() []time.Duration {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(passes)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go schedulePasses(ctx, time.Hour, x.wake, func() {
			mu.Lock()
			defer mu.Unlock()
			passes = append(passes, time.Since(start))
		})

		synctest.Wait()
		assert.Equal([]time.Duration{0}, started(), "the first pass starts immediately")

		for range 5 {
			time.Sleep(10 * time.Second)
			x.Wake()
			synctest.Wait()
		}
		assert.Equal([]time.Duration{0}, started(), "wakes inside the gap wait it out")

		time.Sleep(10 * time.Second)
		synctest.Wait()
		assert.Equal([]time.Duration{0, time.Minute}, started(),
			"one pass answers every wake that arrived during the gap")

		time.Sleep(10 * time.Minute)
		synctest.Wait()
		assert.Len(started(), 2, "coalesced wakes leave no pass behind")

		x.Wake()
		synctest.Wait()
		assert.Equal([]time.Duration{0, time.Minute, 11 * time.Minute}, started(),
			"a wake after the gap starts a pass immediately")
	})
}

func TestLocalEndpointRediscoveredForRequests(t *testing.T) {
	first := embedfake.New(t, "cache")
	second := embedfake.New(t, "cache")
	cfg := first.Embedder("nomic-embed-text")
	endpoint := cfg.BaseURL
	encoder, err := NewEncoder(cfg, func(context.Context, Confirm) (string, bool, error) { return endpoint, false, nil })
	require.NoError(t, err)
	_, err = encoder.query(t.Context(), "cache")
	require.NoError(t, err)
	endpoint = second.Embedder("nomic-embed-text").BaseURL
	_, err = encoder.documents(t.Context(), []string{"cache document"})
	require.NoError(t, err)
	assert.Equal(t, []string{"cache"}, first.Inputs())
	assert.Equal(t, []string{"cache document"}, second.Inputs())
}

func TestRefreshRepairsMissingModelWithoutPendingDocuments(t *testing.T) {
	f := newFixture(t)
	f.sources.set(pull(1, 10, 101, "cache", "cold"))
	x := f.open(t, "test-model")
	ctx := t.Context()
	require.NoError(t, x.Refresh(ctx))
	downloads := 0
	running := false
	x.encoder.resolve = func(ctx context.Context, confirm Confirm) (string, bool, error) {
		if confirm == nil {
			if !running {
				return "", false, ErrModelPending
			}
			return f.endpoint.Embedder("test-model").BaseURL, true, nil
		}
		ok, err := confirm(ctx, 100)
		require.NoError(t, err)
		require.True(t, ok)
		downloads++
		if running {
			require.NoError(t, x.ModelError())
		} else {
			_, err = x.encoder.query(ctx, "cache")
			require.ErrorIs(t, err, ErrModelDownloading)
		}
		if downloads == 1 {
			return "", false, ErrModelUnavailable
		}
		return f.endpoint.Embedder("test-model").BaseURL, true, nil
	}
	_, err := x.rank(ctx, "cache", []string{"pr"})
	require.ErrorIs(t, err, ErrModelPending)
	require.NoError(t, x.ModelError())
	require.Len(t, x.wake, 1)
	require.Zero(t, downloads)
	require.ErrorIs(t, x.Refresh(ctx), ErrModelUnavailable)
	_, err = x.encoder.query(ctx, "cache")
	require.ErrorIs(t, err, ErrModelUnavailable)
	running = true
	_, err = x.encoder.query(ctx, "cache")
	require.NoError(t, err)
	require.ErrorIs(t, x.ModelError(), ErrModelUnavailable)
	running = false
	require.NoError(t, x.Refresh(ctx))
	require.NoError(t, x.ModelError())
	require.Equal(t, 2, downloads)
	running = true
	require.NoError(t, x.Refresh(ctx))
	assert.Equal(t, 2, downloads)
}

func TestRefreshFillsDuringFailedModelRepair(t *testing.T) {
	f := newFixture(t)
	x := f.open(t, "test-model")
	running := false
	x.encoder.resolve = func(_ context.Context, confirm Confirm) (string, bool, error) {
		if confirm != nil {
			return "", false, ErrModelUnavailable
		}
		if !running {
			return "", false, ErrModelPending
		}
		return f.endpoint.Embedder("test-model").BaseURL, true, nil
	}
	require.ErrorIs(t, x.Refresh(t.Context()), ErrModelUnavailable)
	running = true
	f.sources.set(pull(1, 10, 101, "cache", "cold"))
	require.ErrorIs(t, x.Refresh(t.Context()), ErrModelUnavailable)
	require.ErrorIs(t, x.ModelError(), ErrModelUnavailable)
	assert.Len(t, f.endpoint.Inputs(), 1)
}

func TestRefreshRecordsMissingModelAfterSuccessfulRepair(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusFailedDependency)
	}))
	t.Cleanup(server.Close)
	f := newFixture(t)
	f.sources.set(pull(1, 10, 101, "cache", "cold"))
	x := f.open(t, "test-model")
	running := false
	x.encoder.resolve = func(_ context.Context, confirm Confirm) (string, bool, error) {
		if confirm != nil {
			running = true
		}
		if !running {
			return "", false, ErrModelPending
		}
		return server.URL, true, nil
	}
	require.ErrorIs(t, x.Refresh(t.Context()), ErrModelPending)
	assert.ErrorIs(t, x.ModelError(), ErrModelPending)
}
