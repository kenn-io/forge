package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/embedfake"
)

// A second Server in the same process must not take over the first one's
// missing-model signal.
func TestSearchByMeaningMissingModelStaysWithItsServer(t *testing.T) {
	first := newFakeSearchByMeaning()
	close(first.release)
	indexA := testSemanticIndex(t)
	srvA, _ := setupSearchByMeaningServer(t, first.options(selectedLocal), indexA)
	require.Equal(t, "on", getSearchByMeaningStatus(t, srvA).State)

	second := newFakeSearchByMeaning()
	close(second.release)
	srvB, _ := setupSearchByMeaningServer(t, second.options(selectedLocal), testSemanticIndex(t))
	require.Equal(t, "on", getSearchByMeaningStatus(t, srvB).State)

	// A search served by srvA hits the missing model.
	failMeaningSearch(t, indexA)

	assert.Equal(t, "unavailable", getSearchByMeaningStatus(t, srvA).State, "the server whose search failed reports it")
	assert.Equal(t, "on", getSearchByMeaningStatus(t, srvB).State, "the other server is unaffected")
}

// The encoder resolves the endpoint on every request, so repairing a missing
// model on a running index needs no restart.
func TestSearchByMeaningRepairWithRunningIndexNeedsNoRestart(t *testing.T) {
	fake := newFakeSearchByMeaning()
	close(fake.release)
	index := testSemanticIndex(t)
	srv, cfgPath := setupSearchByMeaningServer(t, fake.options(selectedLocal), index)
	// Forge started with the recipe saved, so the repair changes no config.
	srv.cfgMu.Lock()
	srv.cfg.Embeddings, srv.cfg.LocalEmbeddings = config.DefaultLocalEmbeddingRecipe(), "auto"
	require.NoError(t, srv.cfg.Save(cfgPath))
	srv.bootCfgSnapshot = configreload.SnapshotStartupConfig(srv.cfg)
	srv.cfgMu.Unlock()
	failMeaningSearch(t, index)
	require.True(t, getSearchByMeaningStatus(t, srv).Repairable)

	postSearchByMeaning(t, srv, searchByMeaningTestSize)
	require.Eventually(t, func() bool { return fake.installs.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
	var state string
	require.Eventually(t, func() bool {
		state = getSearchByMeaningStatus(t, srv).State
		return state != "downloading"
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, "on", state)
	assert.False(t, settingsSearchByMeaningRestart(t, srv))
}

// With no config path the node isn't hub-managed, so the message must not say so.
func TestSearchByMeaningNoConfigPathDoesNotBlameHub(t *testing.T) {
	fake := newFakeSearchByMeaning()
	srv, _ := setupSearchByMeaningServer(t, fake.options(selectedLocal), nil)
	srv.cfgPath = ""
	rr := testutil.DoJSON(t, srv, http.MethodPost, "/api/v1/settings/search-by-meaning", map[string]int64{"shown_bytes": searchByMeaningTestSize})
	require.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
	assert.NotContains(t, strings.ToLower(rr.Body.String()), "hub")
}

// A hand edit to the config file that the running Forge hasn't loaded, such
// as a restart-required setting, survives Turn on.
func TestSearchByMeaningTurnOnKeepsHandEditedConfig(t *testing.T) {
	fake := newFakeSearchByMeaning()
	close(fake.release)
	srv, cfgPath := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
	data, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	edited := strings.Replace(string(data), "port = 8091", "port = 9123", 1)
	require.NotEqual(t, string(data), edited)
	require.NoError(t, os.WriteFile(cfgPath, []byte(edited), 0o600))

	postSearchByMeaning(t, srv, searchByMeaningTestSize)
	waitSearchByMeaningState(t, srv, "restart")
	after, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, 9123, after.Port)
}

// A search canceled after one found the model missing, as the palette cancels
// superseded searches, keeps Settings offering the repair.
func TestSearchByMeaningCanceledSearchKeepsMissingModel(t *testing.T) {
	// The lookup's context ends while it runs, after one found the model missing.
	var canceled atomic.Bool
	resolve := func(context.Context) (string, bool, error) {
		if canceled.Load() {
			return "", false, context.Canceled
		}
		return "", false, fmt.Errorf("local embeddings: %w", semantic.ErrModelUnavailable)
	}
	encoder, err := semantic.NewEncoder(embedfake.New(t, "cache").Embedder("test-model"), resolve)
	require.NoError(t, err)
	index, err := semantic.Open(t.Context(), filepath.Join(t.TempDir(), semantic.SidecarFile), encoder, dbtest.Open(t), time.Hour)
	require.NoError(t, err)
	t.Cleanup(func() { _ = index.Close() })
	fake := newFakeSearchByMeaning()
	close(fake.release)
	srv, _ := setupSearchByMeaningServer(t, fake.options(selectedLocal), index)
	failMeaningSearch(t, index)

	canceled.Store(true)
	item := db.RepoItemNumber{RepoID: 1, Number: 1}
	_, err = semantic.Rank(t.Context(), index, "cache", "pr", []db.RepoItemNumber{item},
		func(row db.RepoItemNumber) db.RepoItemNumber { return row }, 0, 0)
	require.Error(t, err)

	status := getSearchByMeaningStatus(t, srv)
	assert.Equal(t, "unavailable", status.State)
	assert.True(t, status.Repairable)
}

// Turn on works when Forge started with a --host flag the file alone would
// fail validation without, and the file keeps its own host.
func TestSearchByMeaningTurnOnKeepsListenerOverrides(t *testing.T) {
	fake := newFakeSearchByMeaning()
	close(fake.release)
	srv, cfgPath := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
	data, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	wide := strings.Replace(string(data), `host = "127.0.0.1"`, `host = "0.0.0.0"`, 1)
	require.NotEqual(t, string(data), wide)
	require.NoError(t, os.WriteFile(cfgPath, []byte(wide), 0o600))
	host := "127.0.0.1"
	cfg, err := config.LoadWithOverrides(cfgPath, config.Overrides{Host: &host})
	require.NoError(t, err)
	srv.cfgMu.Lock()
	*srv.cfg = *cfg
	srv.cfgMu.Unlock()

	postSearchByMeaning(t, srv, searchByMeaningTestSize)
	waitSearchByMeaningState(t, srv, "restart")
	after, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.Contains(t, string(after), `host = "0.0.0.0"`)
	assert.Contains(t, string(after), "[embeddings]")
}
