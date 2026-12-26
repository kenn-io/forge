package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/server/spokeapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/embedfake"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/kit/embedlocal"
)

const searchByMeaningTestSize = 295_000_000

type fakeSearchByMeaning struct {
	inspect    embedlocal.Status
	installs   atomic.Int32
	release    chan struct{}
	endpoint   string
	err        error
	inspectErr error
	// ask is the download size Install asks to approve; zero needs none.
	ask int64
	// builtin is the last builtin Install received.
	builtin atomic.Bool
	// onInstall runs after progress and before release.
	onInstall func()
	// canceled holds a canceled install until it is closed.
	canceled chan struct{}
	// cancelSeen is closed when the install sees its context canceled; it then
	// waits on canceled.
	cancelSeen chan struct{}
	// returned is set once a canceled install has returned.
	returned atomic.Bool
}

func newFakeSearchByMeaning() *fakeSearchByMeaning {
	return &fakeSearchByMeaning{
		inspect:    embedlocal.Status{DownloadBytes: searchByMeaningTestSize},
		ask:        searchByMeaningTestSize,
		release:    make(chan struct{}),
		canceled:   make(chan struct{}),
		cancelSeen: make(chan struct{}),
		endpoint:   "http://127.0.0.1:43210/v1",
	}
}

func (f *fakeSearchByMeaning) options(selection SearchByMeaningSelection) *SearchByMeaningOptions {
	return &SearchByMeaningOptions{
		Selection: selection,
		Inspect: func(context.Context, bool) (embedlocal.Status, error) {
			return f.inspect, f.inspectErr
		},
		Install: func(ctx context.Context, builtin bool, confirm func(context.Context, int64) (bool, error), progress func(int64, int64)) (string, error) {
			f.builtin.Store(builtin)
			if f.ask > 0 {
				if ok, err := confirm(ctx, f.ask); err != nil || !ok {
					return "", errors.New("download declined")
				}
			}
			f.installs.Add(1)
			progress(f.ask/2, f.ask)
			if f.onInstall != nil {
				f.onInstall()
			}
			select {
			case <-f.release:
			case <-ctx.Done():
				close(f.cancelSeen)
				<-f.canceled
				f.returned.Store(true)
				return "", ctx.Err()
			}
			if f.err != nil {
				return "", f.err
			}
			return f.endpoint, nil
		},
	}
}

func testSemanticIndex(t *testing.T) *semantic.Indexer {
	t.Helper()
	return testSemanticIndexWithError(t, semantic.ErrModelUnavailable)
}

func testSemanticIndexWithError(t *testing.T, cause error) *semantic.Indexer {
	t.Helper()
	missingModel := func(context.Context, semantic.Confirm) (string, bool, error) {
		return "", false, fmt.Errorf("local embeddings: %w", cause)
	}
	encoder, err := semantic.NewEncoder(embedfake.New(t, "cache").Embedder("test-model"), missingModel)
	require.NoError(t, err)
	indexer, err := semantic.Open(t.Context(), filepath.Join(t.TempDir(), semantic.SidecarFile), encoder, dbtest.Open(t), time.Hour)
	require.NoError(t, err)
	t.Cleanup(func() { _ = indexer.Close() })
	return indexer
}

var (
	selectedLocal  = SearchByMeaningSelection{Selected: true, Local: true}
	selectedShared = SearchByMeaningSelection{Selected: true}
)

func setupSearchByMeaningServer(t *testing.T, options *SearchByMeaningOptions, index *semantic.Indexer) (*Server, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	srv, _, cfgPath, _ := setupTestServerWithConfigContentAndOptions(
		t, serverfake.DefaultTestConfigContent, &serverfake.MockGH{},
		ServerOptions{HostCheckAllowLoopbackAnyPort: true, SearchByMeaning: options, SemanticSearch: index},
	)
	return srv, cfgPath
}

func getSearchByMeaningStatus(t *testing.T, srv *Server) SearchByMeaningStatus {
	t.Helper()
	rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings/search-by-meaning", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var status SearchByMeaningStatus
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&status))
	return status
}

func postSearchByMeaning(t *testing.T, srv *Server, shown int64) SearchByMeaningStatus {
	t.Helper()
	rr := testutil.DoJSON(t, srv, http.MethodPost, "/api/v1/settings/search-by-meaning", map[string]int64{"shown_bytes": shown})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var status SearchByMeaningStatus
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&status))
	return status
}

func waitSearchByMeaningState(t *testing.T, srv *Server, state string) SearchByMeaningStatus {
	t.Helper()
	var status SearchByMeaningStatus
	require.Eventually(t, func() bool {
		status = getSearchByMeaningStatus(t, srv)
		return status.State == state
	}, 5*time.Second, 10*time.Millisecond, "last status %+v", status)
	return status
}

func settingsSearchByMeaningRestart(t *testing.T, srv *Server) bool {
	t.Helper()
	rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings/local", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var resp spokeapi.SettingsResponse
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&resp))
	return resp.SearchByMeaningRestartRequired
}

func TestSearchByMeaningStatus(t *testing.T) {
	tests := []struct {
		name      string
		selection SearchByMeaningSelection
		inspect   embedlocal.Status
		index     bool
		spoke     bool
		want      SearchByMeaningStatus
	}{
		{
			name: "nothing selected", inspect: embedlocal.Status{DownloadBytes: searchByMeaningTestSize},
			want: SearchByMeaningStatus{State: "off", DownloadBytes: searchByMeaningTestSize},
		},
		{
			name: "Ollama answers", inspect: embedlocal.Status{DownloadBytes: searchByMeaningTestSize, OllamaAvailable: true},
			want: SearchByMeaningStatus{State: "off", DownloadBytes: searchByMeaningTestSize, OllamaAvailable: true},
		},
		{name: "index open", selection: SearchByMeaningSelection{Selected: true, Name: "model-a"}, index: true, want: SearchByMeaningStatus{State: "on", Model: "model-a"}},
		{name: "spoke", spoke: true, want: SearchByMeaningStatus{State: "hub"}},
		{
			name: "recorded local choice couldn't start", selection: SearchByMeaningSelection{Selected: true, Local: true, Builtin: true},
			inspect: embedlocal.Status{DownloadBytes: searchByMeaningTestSize},
			want:    SearchByMeaningStatus{State: "unavailable", Repairable: true, DownloadBytes: searchByMeaningTestSize},
		},
		{name: "shared server couldn't start", selection: selectedShared, want: SearchByMeaningStatus{State: "unavailable"}},
		{
			name: "local index couldn't open with the model in place", selection: selectedLocal,
			want: SearchByMeaningStatus{State: "unavailable"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeSearchByMeaning()
			fake.inspect = tt.inspect
			options := fake.options(tt.selection)
			if tt.spoke {
				options = nil
			}
			var index *semantic.Indexer
			if tt.index {
				index = testSemanticIndex(t)
			}
			srv, _ := setupSearchByMeaningServer(t, options, index)
			assert.Equal(t, tt.want, getSearchByMeaningStatus(t, srv))
			if tt.want.State != "off" && !tt.want.Repairable {
				rr := testutil.DoJSON(t, srv, http.MethodPost, "/api/v1/settings/search-by-meaning", map[string]int64{"shown_bytes": 0})
				want := http.StatusConflict
				if tt.spoke {
					want = http.StatusServiceUnavailable
				}
				assert.Equal(t, want, rr.Code, rr.Body.String())
				assert.Zero(t, fake.installs.Load())
			}
		})
	}
}

func TestSearchByMeaningLargerDownloadProceeds(t *testing.T) {
	fake := newFakeSearchByMeaning()
	// A damaged model file of the right size passes Inspect, so Settings shows
	// nothing to download while Install verifies it and must download.
	fake.inspect = embedlocal.Status{}
	close(fake.release)
	srv, _ := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
	require.Equal(t, int64(0), getSearchByMeaningStatus(t, srv).DownloadBytes)

	postSearchByMeaning(t, srv, 0)
	waitSearchByMeaningState(t, srv, "restart")
	assert.Equal(t, int32(1), fake.installs.Load())
}

func TestSearchByMeaningTurnOnDownloadsThenAsksForRestart(t *testing.T) {
	fake := newFakeSearchByMeaning()
	srv, cfgPath := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
	assert.False(t, settingsSearchByMeaningRestart(t, srv))

	assert.Equal(t, "downloading", postSearchByMeaning(t, srv, searchByMeaningTestSize).State)
	var progress SearchByMeaningStatus
	require.Eventually(t, func() bool {
		progress = getSearchByMeaningStatus(t, srv)
		return progress.Total == searchByMeaningTestSize
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, "downloading", progress.State)
	assert.Equal(t, int64(searchByMeaningTestSize/2), progress.Downloaded)
	assert.Equal(t, "downloading", postSearchByMeaning(t, srv, searchByMeaningTestSize).State)
	close(fake.release)

	waitSearchByMeaningState(t, srv, "restart")
	assert.Equal(t, int32(1), fake.installs.Load())
	assert.True(t, settingsSearchByMeaningRestart(t, srv))
	saved, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, config.DefaultLocalEmbeddingRecipe(), saved.Embeddings)
	assert.Equal(t, "auto", saved.LocalEmbeddings)
	recorded, err := embedlocal.ChoiceRecorded()
	require.NoError(t, err)
	assert.True(t, recorded)

	assert.Equal(t, "restart", postSearchByMeaning(t, srv, searchByMeaningTestSize).State)
	assert.Equal(t, int32(1), fake.installs.Load())
}

func TestSearchByMeaningFailedSaveCanRetry(t *testing.T) {
	fake := newFakeSearchByMeaning()
	close(fake.release)
	srv, cfgPath := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
	before, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	fake.onInstall = func() {
		assert.NoError(t, os.WriteFile(cfgPath, []byte("[broken"), 0o600))
	}
	postSearchByMeaning(t, srv, searchByMeaningTestSize)
	failed := waitSearchByMeaningState(t, srv, "failed")
	assert.Contains(t, failed.Error, "Couldn't save the search by meaning settings")
	assert.False(t, settingsSearchByMeaningRestart(t, srv))

	fake.onInstall = nil
	require.NoError(t, os.WriteFile(cfgPath, before, 0o600))
	postSearchByMeaning(t, srv, searchByMeaningTestSize)
	waitSearchByMeaningState(t, srv, "restart")
}

func TestSearchByMeaningFailedInstallKeepsConfig(t *testing.T) {
	fake := newFakeSearchByMeaning()
	fake.inspect = embedlocal.Status{DownloadBytes: searchByMeaningTestSize}
	fake.err = &net.OpError{Op: "dial", Err: errors.New("no such host")}
	close(fake.release)
	srv, cfgPath := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
	before, err := config.Load(cfgPath)
	require.NoError(t, err)

	postSearchByMeaning(t, srv, searchByMeaningTestSize)
	failed := waitSearchByMeaningState(t, srv, "failed")
	if config.GraniteServed() {
		assert.Contains(t, failed.Error, "internet connection")
	} else {
		assert.Contains(t, failed.Error, "Ollama")
	}
	assert.Equal(t, int64(searchByMeaningTestSize), failed.DownloadBytes)
	assert.False(t, settingsSearchByMeaningRestart(t, srv))
	after, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, before.Embeddings, after.Embeddings)
	assert.Equal(t, before.LocalEmbeddings, after.LocalEmbeddings)

	fake.err = nil
	postSearchByMeaning(t, srv, searchByMeaningTestSize)
	waitSearchByMeaningState(t, srv, "restart")
	assert.Equal(t, int32(2), fake.installs.Load())
}

// A repair that didn't finish leaves the model missing, so Turn off stays
// available. A first Turn on that failed has nothing to turn off.
func TestSearchByMeaningTurnOffAfterTurnOnStops(t *testing.T) {
	for _, tt := range []struct {
		name      string
		selection SearchByMeaningSelection
		shown     int64
		state     string
		code      int
	}{
		{name: "repair failed", selection: selectedLocal, shown: searchByMeaningTestSize, state: "failed", code: http.StatusOK},
		{name: "first Turn on failed", shown: searchByMeaningTestSize, state: "failed", code: http.StatusConflict},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeSearchByMeaning()
			fake.err = errors.New("install failed")
			close(fake.release)
			srv, cfgPath := setupSearchByMeaningServer(t, fake.options(tt.selection), nil)

			// A Forge that was never turned on has nothing to turn off.
			if tt.code == http.StatusConflict {
				deleteSearchByMeaning(t, srv, tt.code)
			}
			postSearchByMeaning(t, srv, tt.shown)
			status := waitSearchByMeaningState(t, srv, tt.state)
			assert.Equal(t, tt.code == http.StatusOK, status.Repairable)

			deleteSearchByMeaning(t, srv, tt.code)

			saved, err := config.Load(cfgPath)
			require.NoError(t, err)
			assert.Equal(t, tt.code == http.StatusOK, saved.SearchByMeaningOff)
		})
	}
}

// Turn on keeps a model written to the config file before or during install.
func TestSearchByMeaningKeepsConfiguredModel(t *testing.T) {
	configured := config.DefaultLocalEmbeddingRecipe()
	configured.BaseURL = "http://127.0.0.1:43211/v1"
	configured.Model = "other-model"
	for _, tc := range []struct {
		name      string
		selection SearchByMeaningSelection
		meanwhile bool
		edit      string
	}{
		{name: "configured before Turn on", selection: SearchByMeaningSelection{Selected: true, Local: true, Builtin: true}},
		{name: "configured during the install", meanwhile: true},
		{name: "hand edited port", edit: "port"},
		{name: "listener override", edit: "host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeSearchByMeaning()
			srv, cfgPath := setupSearchByMeaningServer(t, fake.options(tc.selection), nil)
			if tc.edit != "" {
				data, err := os.ReadFile(cfgPath)
				require.NoError(t, err)
				old, replacement := "port = 8091", "port = 9123"
				if tc.edit == "host" {
					old, replacement = `host = "127.0.0.1"`, `host = "0.0.0.0"`
				}
				edited := strings.Replace(string(data), old, replacement, 1)
				require.NotEqual(t, string(data), edited)
				require.NoError(t, os.WriteFile(cfgPath, []byte(edited), 0o600))
				if tc.edit == "host" {
					host := "127.0.0.1"
					cfg, err := config.LoadWithOverrides(cfgPath, config.Overrides{Host: &host})
					require.NoError(t, err)
					srv.cfgMu.Lock()
					*srv.cfg = *cfg
					srv.cfgMu.Unlock()
				}
				postSearchByMeaning(t, srv, searchByMeaningTestSize)
				close(fake.release)
				waitSearchByMeaningState(t, srv, "restart")
				after, err := os.ReadFile(cfgPath)
				require.NoError(t, err)
				assert.Contains(t, string(after), replacement)
				assert.Contains(t, string(after), "[embeddings]")
				return
			}
			saveConfigured := func() error {
				// A hand edit: the file changes, the running Forge's memory doesn't.
				file, err := config.Load(cfgPath)
				if err != nil {
					return err
				}
				file.Embeddings, file.LocalEmbeddings = configured, "builtin"
				return file.Save(cfgPath)
			}
			var saveErr error
			if tc.meanwhile {
				fake.onInstall = func() { saveErr = saveConfigured() }
			} else {
				require.NoError(t, saveConfigured())
				require.True(t, getSearchByMeaningStatus(t, srv).Repairable)
			}

			postSearchByMeaning(t, srv, searchByMeaningTestSize)
			close(fake.release)
			waitSearchByMeaningState(t, srv, "restart")
			require.NoError(t, saveErr)
			assert.Equal(t, tc.selection.Builtin, fake.builtin.Load())
			saved, err := config.Load(cfgPath)
			require.NoError(t, err)
			assert.Equal(t, configured, saved.Embeddings)
			assert.Equal(t, "builtin", saved.LocalEmbeddings)
		})
	}
}

func deleteSearchByMeaning(t *testing.T, srv *Server, code int) {
	t.Helper()
	rr := testutil.DoJSON(t, srv, http.MethodDelete, "/api/v1/settings/search-by-meaning", nil)
	require.Equal(t, code, rr.Code, rr.Body.String())
}

func TestSearchByMeaningTurnOffSavesAndAsksForRestart(t *testing.T) {
	for _, tt := range []struct {
		state     string
		selection SearchByMeaningSelection
		index     bool
		// inspectErr fails the look at the local model files.
		inspectErr error
	}{
		{state: "on", selection: selectedLocal, index: true},
		{state: "unavailable", selection: selectedShared},
		{state: "unavailable", selection: selectedLocal, inspectErr: errors.New("inspect failed")},
	} {
		t.Run(tt.state, func(t *testing.T) {
			fake := newFakeSearchByMeaning()
			fake.inspectErr = tt.inspectErr
			var index *semantic.Indexer
			if tt.index {
				index = testSemanticIndex(t)
			}
			srv, cfgPath := setupSearchByMeaningServer(t, fake.options(tt.selection), index)
			srv.cfgMu.Lock()
			srv.cfg.Embeddings, srv.cfg.LocalEmbeddings = config.DefaultLocalEmbeddingRecipe(), "auto"
			require.NoError(t, srv.cfg.Save(cfgPath))
			srv.cfgMu.Unlock()
			require.NoError(t, embedlocal.RecordChoice())
			require.Equal(t, SearchByMeaningStatus{State: tt.state}, getSearchByMeaningStatus(t, srv))

			deleteSearchByMeaning(t, srv, http.StatusOK)
			assert.Equal(t, "restart", getSearchByMeaningStatus(t, srv).State)
			assert.True(t, settingsSearchByMeaningRestart(t, srv))
			saved, err := config.Load(cfgPath)
			require.NoError(t, err)
			assert.True(t, saved.SearchByMeaningOff)
			assert.Equal(t, config.DefaultLocalEmbeddingRecipe(), saved.Embeddings)
			assert.Equal(t, "auto", saved.LocalEmbeddings)
			// Other apps keep the shared choice.
			recorded, err := embedlocal.ChoiceRecorded()
			require.NoError(t, err)
			assert.True(t, recorded)
		})
	}
}

// A choice made while a restart is pending replaces the pending one.
func TestSearchByMeaningChangeBeforeRestart(t *testing.T) {
	for _, tt := range []struct {
		name      string
		selection SearchByMeaningSelection
		index     bool
		first     string
		second    string
		wantOff   bool
		installs  int32
	}{
		{name: "Turn off after Turn on", first: http.MethodPost, second: http.MethodDelete, wantOff: true, installs: 1},
		{name: "Turn on after Turn off", selection: selectedLocal, index: true, first: http.MethodDelete, second: http.MethodPost},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeSearchByMeaning()
			close(fake.release)
			var index *semantic.Indexer
			if tt.index {
				index = testSemanticIndex(t)
			}
			srv, cfgPath := setupSearchByMeaningServer(t, fake.options(tt.selection), index)

			for _, method := range []string{tt.first, tt.second} {
				if method == http.MethodPost {
					postSearchByMeaning(t, srv, searchByMeaningTestSize)
					waitSearchByMeaningState(t, srv, "restart")
				} else {
					deleteSearchByMeaning(t, srv, http.StatusOK)
				}
			}

			assert.Equal(t, "restart", getSearchByMeaningStatus(t, srv).State)
			saved, err := config.Load(cfgPath)
			require.NoError(t, err)
			assert.Equal(t, tt.wantOff, saved.SearchByMeaningOff)
			assert.Equal(t, tt.installs, fake.installs.Load())
		})
	}
}

// A repair that starts after Turn off read the status saves the model later, so
// Turn off conflicts instead of confirming a choice the repair would undo.
func TestSearchByMeaningTurnOffDuringOverlappingRepair(t *testing.T) {
	fake := newFakeSearchByMeaning()
	options := fake.options(selectedLocal)
	inspect := options.Inspect
	var srv *Server
	var overlap atomic.Bool
	var repairErr error
	options.Inspect = func(ctx context.Context, skipOllama bool) (embedlocal.Status, error) {
		if overlap.CompareAndSwap(true, false) {
			input := &TurnOnSearchByMeaningInput{}
			input.Body.ShownBytes = searchByMeaningTestSize
			_, repairErr = srv.turnOnSearchByMeaning(ctx, input)
		}
		return inspect(ctx, skipOllama)
	}
	var cfgPath string
	srv, cfgPath = setupSearchByMeaningServer(t, options, nil)

	overlap.Store(true)
	deleteSearchByMeaning(t, srv, http.StatusConflict)
	require.NoError(t, repairErr)
	saved, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.False(t, saved.SearchByMeaningOff)

	close(fake.release)
	waitSearchByMeaningState(t, srv, "restart")
}

// Turn on after Turn off only clears the saved choice while there is a model to
// return to; otherwise it sets one up as the first time, staying on the built-in
// server a Forge already uses, even with Ollama around.
func TestSearchByMeaningTurnOnAfterTurnOff(t *testing.T) {
	configured := config.DefaultLocalEmbeddingRecipe()
	configured.BaseURL, configured.Model = "http://127.0.0.1:43211/v1", "other-model"
	for _, tt := range []struct {
		name      string
		selection SearchByMeaningSelection
		model     embedconfig.Embedder
		download  int64
		installs  int32
		wantModel embedconfig.Embedder
		wantLocal string
	}{
		{name: "model to return to", selection: selectedShared, model: configured, wantModel: configured},
		{name: "model configured since start", model: configured, download: searchByMeaningTestSize, installs: 1, wantModel: configured},
		{
			name: "built-in server without a model", selection: SearchByMeaningSelection{Builtin: true},
			download: searchByMeaningTestSize, installs: 1,
			wantModel: config.DefaultLocalEmbeddingRecipe(), wantLocal: "builtin",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeSearchByMeaning()
			close(fake.release)
			srv, cfgPath := setupSearchByMeaningServer(t, fake.options(tt.selection), nil)
			srv.cfgMu.Lock()
			srv.cfg.SearchByMeaningOff = true
			srv.bootCfgSnapshot = configreload.SnapshotStartupConfig(srv.cfg)
			srv.cfg.Embeddings = tt.model
			require.NoError(t, srv.cfg.Save(cfgPath))
			srv.cfgMu.Unlock()
			assert.Equal(t, SearchByMeaningStatus{State: "off", DownloadBytes: tt.download}, getSearchByMeaningStatus(t, srv))

			postSearchByMeaning(t, srv, searchByMeaningTestSize)
			waitSearchByMeaningState(t, srv, "restart")
			assert.Equal(t, tt.installs, fake.installs.Load())
			saved, err := config.Load(cfgPath)
			require.NoError(t, err)
			assert.False(t, saved.SearchByMeaningOff)
			assert.Equal(t, tt.wantModel, saved.Embeddings)
			assert.Equal(t, tt.wantLocal, saved.LocalEmbeddings)
		})
	}
}

// Turn on during a shutdown says so and leaves Turn on available.
func TestSearchByMeaningTurnOnAfterShutdown(t *testing.T) {
	fake := newFakeSearchByMeaning()
	srv, _ := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
	require.NoError(t, srv.Shutdown(t.Context()))

	rr := testutil.DoJSON(t, srv, http.MethodPost, "/api/v1/settings/search-by-meaning", map[string]int64{"shown_bytes": 0})
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
	assert.Equal(t, "off", getSearchByMeaningStatus(t, srv).State)
	assert.Zero(t, fake.installs.Load())
}

func TestSearchByMeaningShutdownWaitsForInstall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Channels made inside the bubble count as durably blocking.
		fake := newFakeSearchByMeaning()
		srv, _ := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
		input := &TurnOnSearchByMeaningInput{}
		input.Body.ShownBytes = searchByMeaningTestSize
		_, err := srv.turnOnSearchByMeaning(t.Context(), input)
		require.NoError(t, err)

		// Shutdown cancels the install, which then holds on fake.canceled.
		// synctest.Wait returns once every other goroutine is blocked, so
		// Shutdown has returned by then only if it stopped waiting for the install.
		done := make(chan error, 1)
		go func() { done <- srv.Shutdown(t.Context()) }()
		synctest.Wait()
		select {
		case err := <-done:
			close(fake.canceled)
			require.FailNow(t, "Shutdown returned while the install was still running", "err: %v", err)
		default:
		}
		<-fake.cancelSeen

		close(fake.canceled)
		synctest.Wait()
		require.NoError(t, <-done)
		assert.True(t, fake.returned.Load(), "Shutdown returned before the install did")
	})
}

func TestSearchByMeaningTurnOffStopsBackgroundRepair(t *testing.T) {
	fake := newFakeSearchByMeaning()
	close(fake.canceled)
	opts := fake.options(selectedLocal)
	resolver := func(ctx context.Context, confirm semantic.Confirm) (string, bool, error) {
		if confirm == nil {
			return "", false, semantic.ErrModelPending
		}
		ep, err := opts.Install(ctx, true, confirm, func(int64, int64) {})
		return ep, true, err
	}
	encoder, err := semantic.NewEncoder(embedfake.New(t, "cache").Embedder("test-model"), resolver)
	require.NoError(t, err)
	index, err := semantic.Open(t.Context(), filepath.Join(t.TempDir(), semantic.SidecarFile), encoder, dbtest.Open(t), time.Hour)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, index.Close()) })
	srv, path := setupSearchByMeaningServer(t, opts, index)
	done := make(chan struct{})
	go func() { defer close(done); index.Run(t.Context()) }()
	t.Cleanup(func() { index.Stop(); <-done })
	require.Eventually(t, func() bool { return fake.installs.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
	status := postSearchByMeaning(t, srv, 0)
	require.Equal(t, "unavailable", status.State)
	require.True(t, status.Repairable)
	deleteSearchByMeaning(t, srv, http.StatusOK)
	require.Eventually(t, func() bool { return fake.returned.Load() && getSearchByMeaningStatus(t, srv).Error != "" }, 5*time.Second, 10*time.Millisecond)
	saved, err := config.Load(path)
	require.NoError(t, err)
	assert.True(t, saved.SearchByMeaningOff)
	assert.Equal(t, int32(1), fake.installs.Load())
}

// With no config path, explain why the selection cannot be saved.
func TestSearchByMeaningNoConfigPathDoesNotBlameHub(t *testing.T) {
	fake := newFakeSearchByMeaning()
	srv, _ := setupSearchByMeaningServer(t, fake.options(selectedLocal), nil)
	srv.cfgPath = ""
	rr := testutil.DoJSON(t, srv, http.MethodPost, "/api/v1/settings/search-by-meaning", map[string]int64{"shown_bytes": searchByMeaningTestSize})
	require.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
	assert.Contains(t, rr.Body.String(), "Forge started without a config file")
}

func TestSearchByMeaningBackgroundRepairStatus(t *testing.T) {
	fake := newFakeSearchByMeaning()
	fake.inspectErr = errors.New("inspect failed")
	for _, tc := range []struct {
		cause     error
		selection SearchByMeaningSelection
		want      SearchByMeaningStatus
	}{
		{semantic.ErrModelDownloading, selectedLocal, SearchByMeaningStatus{State: "unavailable", Repairable: true, Error: semantic.ModelReason(semantic.ErrModelDownloading)}},
		{semantic.ErrModelUnavailable, selectedLocal, SearchByMeaningStatus{State: "unavailable", Repairable: true, Error: semantic.ModelReason(semantic.ErrModelUnavailable)}},
		{semantic.ErrOllamaModelMissing, selectedLocal, SearchByMeaningStatus{State: "unavailable", Error: semantic.ModelReason(semantic.ErrOllamaModelMissing)}},
	} {
		t.Run(tc.cause.Error(), func(t *testing.T) {
			index := testSemanticIndexWithError(t, tc.cause)
			srv, _ := setupSearchByMeaningServer(t, fake.options(tc.selection), index)
			srv.searchByMeaning.downloaded, srv.searchByMeaning.total = 5, 10
			require.ErrorIs(t, index.Refresh(t.Context()), tc.cause)
			assert.Equal(t, tc.want, getSearchByMeaningStatus(t, srv))
			deleteSearchByMeaning(t, srv, http.StatusOK)
		})
	}
}

func TestSearchByMeaningRestartsAfterSave(t *testing.T) {
	for _, off := range []bool{true, false} {
		t.Run(fmt.Sprintf("off=%t", off), func(t *testing.T) {
			fake := newFakeSearchByMeaning()
			close(fake.release)
			srv, path := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{Selected: off}), nil)
			srv.options.OwnedAddrs = []string{srv.cfg.ListenAddr()}
			var calls atomic.Int32
			srv.options.Restart = func() {
				saved, err := config.Load(path)
				if assert.NoError(t, err) {
					assert.Equal(t, off, saved.SearchByMeaningOff)
					assert.Equal(t, !off, saved.Embeddings.Enabled())
				}
				calls.Add(1)
			}
			if off {
				deleteSearchByMeaning(t, srv, http.StatusOK)
			} else {
				postSearchByMeaning(t, srv, 0)
			}
			waitSearchByMeaningState(t, srv, "restart")
			assert.Zero(t, calls.Load())
			require.Eventually(t, func() bool { return calls.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
		})
	}
}

func TestSearchByMeaningBlockedRestart(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	fake := newFakeSearchByMeaning()
	srv, path := setupSearchByMeaningServer(t, fake.options(selectedShared), nil)
	srv.options.Restart = func() { assert.Fail(t, "unexpected restart") }
	srv.cfg.Port = listener.Addr().(*net.TCPAddr).Port
	require.NoError(t, srv.cfg.Save(path))
	deleteSearchByMeaning(t, srv, http.StatusOK)
	require.Eventually(t, func() bool {
		status := getSearchByMeaningStatus(t, srv)
		return status.State == "restart" && strings.Contains(status.Error, "Cannot listen")
	}, 5*time.Second, 10*time.Millisecond)
}

func TestSearchByMeaningFailureReasons(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{&url.Error{Op: "download", Err: syscall.ENOSPC}, "disk is full"},
		{&os.PathError{Op: "write", Err: os.ErrPermission}, "permission"},
		{&net.OpError{Op: "dial", Err: errors.New("unreachable")}, "internet connection"},
		{&os.PathError{Op: "open", Err: os.ErrNotExist}, "Forge's log"},
	} {
		cause := fmt.Errorf("%w: %w", semantic.ErrModelUnavailable, tc.cause)
		assert.Contains(t, semantic.ModelReason(cause), tc.want)
		if config.GraniteServed() {
			assert.Contains(t, searchByMeaningFailure(cause), tc.want)
		}
	}
}

func TestSearchByMeaningTurnOnWithoutBundleInspection(t *testing.T) {
	fake := newFakeSearchByMeaning()
	fake.inspect = embedlocal.Status{}
	fake.inspectErr = errors.New("unsupported bundle")
	fake.endpoint = "http://127.0.0.1:11434/v1"
	fake.ask = 0
	close(fake.release)
	srv, _ := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
	require.Equal(t, "off", getSearchByMeaningStatus(t, srv).State)
	postSearchByMeaning(t, srv, 0)
	waitSearchByMeaningState(t, srv, "restart")
	assert.Equal(t, int32(1), fake.installs.Load())
}
