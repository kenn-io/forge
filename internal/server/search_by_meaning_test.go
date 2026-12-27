package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server/configreload"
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
	err        error
	inspectErr error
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
		release:    make(chan struct{}),
		canceled:   make(chan struct{}),
		cancelSeen: make(chan struct{}),
	}
}

func (f *fakeSearchByMeaning) options(selection SearchByMeaningSelection) *SearchByMeaningOptions {
	return &SearchByMeaningOptions{
		Selection: selection,
		Select: func(cfg *config.Config) (SearchByMeaningSelection, error) {
			return SearchByMeaningSelection{Selected: cfg.Embeddings.BaseURL != "", Builtin: selection.Builtin}, nil
		},
		Inspect: func(context.Context, SearchByMeaningSelection) (embedlocal.Status, error) {
			return f.inspect, f.inspectErr
		},
		Install: func(ctx context.Context, _ SearchByMeaningSelection, confirm func(context.Context, int64) (bool, error), progress func(int64, int64)) (string, error) {
			if ok, err := confirm(ctx, searchByMeaningTestSize); err != nil || !ok {
				return "", errors.New("download declined")
			}
			f.installs.Add(1)
			progress(searchByMeaningTestSize/2, searchByMeaningTestSize)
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
			return "http://127.0.0.1:43210/v1", nil
		},
	}
}

func testSemanticIndex(t *testing.T) *semantic.Indexer {
	t.Helper()
	return testSemanticIndexWithError(t, semantic.ErrModelUnavailable)
}

func testSemanticIndexWithError(t *testing.T, cause error) *semantic.Indexer {
	t.Helper()
	missingModel := func(context.Context) (string, bool, error) {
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

// failMeaningSearch reports a meaning search that couldn't find the local model.
func failMeaningSearch(t *testing.T, index *semantic.Indexer) {
	t.Helper()
	item := db.RepoItemNumber{RepoID: 1, Number: 1}
	_, err := semantic.Rank(t.Context(), index, "cache", "pr", []db.RepoItemNumber{item},
		func(row db.RepoItemNumber) db.RepoItemNumber { return row }, 0, 0)
	require.ErrorIs(t, err, semantic.ErrModelUnavailable)
}

func setupSearchByMeaningServer(t *testing.T, options *SearchByMeaningOptions, index *semantic.Indexer) (*Server, string) {
	t.Helper()
	srv, path, _ := setupSearchByMeaningEndpoint(t, options, index)
	return srv, path
}

func setupSearchByMeaningEndpoint(t *testing.T, options *SearchByMeaningOptions, index *semantic.Indexer) (*Server, string, *embedfake.Server) {
	t.Helper()
	var endpoint *embedfake.Server
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	live := semantic.NewLive(t.Context(), index, options != nil && options.Selection.Selected && index == nil)
	srv, _, cfgPath, _ := setupTestServerWithConfigContentAndOptions(
		t, serverfake.DefaultTestConfigContent, &serverfake.MockGH{},
		ServerOptions{HostCheckAllowLoopbackAnyPort: true, SearchByMeaning: options, SemanticSearch: live},
	)
	if options != nil && options.Open == nil {
		endpoint = embedfake.New(t, "test")
		encoder, err := semantic.NewEncoder(endpoint.Embedder("test-model"), nil)
		require.NoError(t, err)
		path := filepath.Join(home, semantic.SidecarFile)
		srv.searchByMeaning.options.Open = func(ctx context.Context, cfg *config.Config) (*semantic.Indexer, SearchByMeaningSelection, error) {
			index, err := semantic.Open(ctx, path, encoder, srv.db, time.Hour)
			return index, selectedLocal, err
		}
	}
	t.Cleanup(func() { assert.NoError(t, live.Close()) })
	return srv, cfgPath, endpoint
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

func TestSearchByMeaningStatus(t *testing.T) {
	tests := []struct {
		name       string
		selection  SearchByMeaningSelection
		inspect    embedlocal.Status
		inspectErr error
		cause      error
		index      bool
		spoke      bool
		want       SearchByMeaningStatus
	}{
		{
			name: "nothing selected", inspect: embedlocal.Status{DownloadBytes: searchByMeaningTestSize},
			want: SearchByMeaningStatus{State: "off", DownloadBytes: searchByMeaningTestSize},
		},
		{
			name: "Ollama answers", inspect: embedlocal.Status{DownloadBytes: searchByMeaningTestSize, OllamaAvailable: true},
			want: SearchByMeaningStatus{State: "off", DownloadBytes: searchByMeaningTestSize, OllamaAvailable: true},
		},
		{name: "unsupported bundle", inspectErr: errors.New("unsupported bundle"), want: SearchByMeaningStatus{State: "off"}},
		{
			name: "missing local model", selection: selectedLocal, cause: semantic.ErrModelUnavailable,
			inspect: embedlocal.Status{DownloadBytes: searchByMeaningTestSize},
			want:    SearchByMeaningStatus{State: "unavailable", Repairable: true, DownloadBytes: searchByMeaningTestSize, Error: semantic.ModelReason(semantic.ErrModelUnavailable)},
		},
		{
			name: "Ollama available after local failure", selection: selectedLocal, cause: semantic.ErrModelUnavailable,
			inspect: embedlocal.Status{OllamaAvailable: true},
			want:    SearchByMeaningStatus{State: "unavailable", Repairable: true, OllamaAvailable: true, Error: semantic.ModelReason(semantic.ErrModelUnavailable)},
		},
		{
			name: "inspection failed after local failure", selection: selectedLocal, cause: semantic.ErrModelUnavailable,
			inspectErr: errors.New("inspection failed"),
			want:       SearchByMeaningStatus{State: "unavailable", Repairable: true, Error: semantic.ModelReason(semantic.ErrModelUnavailable)},
		},
		{
			name: "missing Ollama model", selection: selectedLocal, cause: semantic.ErrOllamaModelMissing,
			want: SearchByMeaningStatus{State: "unavailable", Error: semantic.ModelReason(semantic.ErrOllamaModelMissing)},
		},
		{name: "index open", selection: SearchByMeaningSelection{Selected: true, Name: "model-a"}, index: true, want: SearchByMeaningStatus{State: "on", Model: "model-a"}},
		{name: "spoke", spoke: true, want: SearchByMeaningStatus{State: "hub"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeSearchByMeaning()
			fake.inspect, fake.inspectErr = tt.inspect, tt.inspectErr
			options := fake.options(tt.selection)
			if tt.spoke {
				options = nil
			}
			var index *semantic.Indexer
			if tt.cause != nil {
				index = testSemanticIndexWithError(t, tt.cause)
				failMeaningSearch(t, index)
			} else if tt.index {
				index = testSemanticIndex(t)
			}
			srv, _ := setupSearchByMeaningServer(t, options, index)
			assert.Equal(t, tt.want, getSearchByMeaningStatus(t, srv))
			if tt.spoke {
				rr := testutil.DoJSON(t, srv, http.MethodPost, "/api/v1/settings/search-by-meaning", map[string]int64{"shown_bytes": 0})
				assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
				assert.Zero(t, fake.installs.Load())
			}
		})
	}
}

func TestSearchByMeaningTurnOnDownloads(t *testing.T) {
	fake := newFakeSearchByMeaning()
	srv, cfgPath := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)

	assert.Equal(t, "downloading", postSearchByMeaning(t, srv, 0).State)
	var progress SearchByMeaningStatus
	require.Eventually(t, func() bool {
		progress = getSearchByMeaningStatus(t, srv)
		return progress.Total == searchByMeaningTestSize
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, "downloading", progress.State)
	assert.Equal(t, int64(searchByMeaningTestSize/2), progress.Downloaded)
	assert.Equal(t, "downloading", postSearchByMeaning(t, srv, searchByMeaningTestSize).State)
	close(fake.release)

	waitSearchByMeaningState(t, srv, "on")
	assert.Equal(t, int32(1), fake.installs.Load())
	saved, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, config.DefaultLocalEmbeddingRecipe(), saved.Embeddings)
	assert.Equal(t, "auto", saved.LocalEmbeddings)
	recorded, err := embedlocal.ChoiceRecorded()
	require.NoError(t, err)
	assert.True(t, recorded)
}

func TestSearchByMeaningRepairEstimateFollowsServerChoice(t *testing.T) {
	for _, state := range []string{"unavailable", "failed"} {
		t.Run(state, func(t *testing.T) {
			index := testSemanticIndex(t)
			failMeaningSearch(t, index)
			fake := newFakeSearchByMeaning()
			fake.err = errors.New("install failed")
			close(fake.release)
			options := fake.options(selectedLocal)
			choice := selectedLocal
			options.Select = func(*config.Config) (SearchByMeaningSelection, error) { return choice, nil }
			srv, _ := setupSearchByMeaningServer(t, options, index)
			if state == "failed" {
				postSearchByMeaning(t, srv, searchByMeaningTestSize)
			}
			status := waitSearchByMeaningState(t, srv, state)
			require.Equal(t, int64(searchByMeaningTestSize), status.DownloadBytes)
			choice = selectedShared
			status.DownloadBytes = 0
			assert.Equal(t, status, getSearchByMeaningStatus(t, srv))
		})
	}
}

func TestSearchByMeaningFailedTurnOnCanRetry(t *testing.T) {
	installReason := "internet connection"
	if !config.GraniteServed() {
		installReason = "Ollama"
	}
	for _, tt := range []struct {
		name       string
		installErr error
		want       string
	}{
		{"install", &net.OpError{Op: "dial", Err: errors.New("no such host")}, installReason},
		{"save", nil, "Couldn't save the search by meaning settings"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeSearchByMeaning()
			close(fake.release)
			srv, path := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			fake.err = tt.installErr
			if tt.installErr == nil {
				fake.onInstall = func() {
					assert.NoError(t, os.WriteFile(path, []byte("[broken"), 0o600))
				}
			}
			postSearchByMeaning(t, srv, searchByMeaningTestSize)
			failed := waitSearchByMeaningState(t, srv, "failed")
			assert.Contains(t, failed.Error, tt.want)
			if tt.installErr != nil {
				assert.Equal(t, int64(searchByMeaningTestSize), failed.DownloadBytes)
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				fake.err = nil
			} else {
				fake.onInstall = nil
				require.NoError(t, os.WriteFile(path, before, 0o600))
			}
			postSearchByMeaning(t, srv, searchByMeaningTestSize)
			waitSearchByMeaningState(t, srv, "on")
			assert.Equal(t, int32(2), fake.installs.Load())
		})
	}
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
			var index *semantic.Indexer
			if !tc.meanwhile && tc.edit == "" {
				index = testSemanticIndex(t)
				failMeaningSearch(t, index)
			}
			srv, cfgPath := setupSearchByMeaningServer(t, fake.options(tc.selection), index)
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
				waitSearchByMeaningState(t, srv, "on")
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
			waitSearchByMeaningState(t, srv, "on")
			require.NoError(t, saveErr)
			assert.Equal(t, tc.meanwhile, fake.installs.Load() == 1)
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

func TestSearchByMeaningTurnOffSaves(t *testing.T) {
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

			require.Equal(t, tt.state, getSearchByMeaningStatus(t, srv).State)

			deleteSearchByMeaning(t, srv, http.StatusOK)
			assert.Equal(t, "off", getSearchByMeaningStatus(t, srv).State)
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

func TestSearchByMeaningTurnOffDuringOverlappingRepair(t *testing.T) {
	fake := newFakeSearchByMeaning()
	options := fake.options(selectedLocal)
	selectModel := options.Select
	selecting, proceed := make(chan struct{}), make(chan struct{})
	options.Select = func(cfg *config.Config) (SearchByMeaningSelection, error) {
		close(selecting)
		<-proceed
		return selectModel(cfg)
	}
	index := testSemanticIndex(t)
	failMeaningSearch(t, index)
	srv, cfgPath := setupSearchByMeaningServer(t, options, index)
	repair := make(chan error, 1)
	go func() {
		_, err := srv.turnOnSearchByMeaning(t.Context(), &TurnOnSearchByMeaningInput{})
		repair <- err
	}()
	<-selecting
	// Turn off races with the repair before the download has started.
	off := make(chan int, 1)
	go func() {
		off <- testutil.DoJSON(t, srv, http.MethodDelete, "/api/v1/settings/search-by-meaning", nil).Code
	}()
	close(proceed)
	assert.Equal(t, http.StatusConflict, <-off)
	require.NoError(t, <-repair)
	saved, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.False(t, saved.SearchByMeaningOff)

	close(fake.release)
	waitSearchByMeaningState(t, srv, "on")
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
		{name: "model configured since start", model: configured, wantModel: configured},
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

			srv.cfg.Embeddings = tt.model
			require.NoError(t, srv.cfg.Save(cfgPath))
			srv.cfgMu.Unlock()
			assert.Equal(t, SearchByMeaningStatus{State: "off", DownloadBytes: tt.download}, getSearchByMeaningStatus(t, srv))

			postSearchByMeaning(t, srv, searchByMeaningTestSize)
			waitSearchByMeaningState(t, srv, "on")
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
		options := fake.options(SearchByMeaningSelection{})
		options.Open = func(context.Context, *config.Config) (*semantic.Indexer, SearchByMeaningSelection, error) {
			return nil, SearchByMeaningSelection{}, nil
		}
		srv, _ := setupSearchByMeaningServer(t, options, nil)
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

	open := srv.searchByMeaning.options.Open
	srv.searchByMeaning.options.Open = func(ctx context.Context, cfg *config.Config) (*semantic.Indexer, SearchByMeaningSelection, error) {
		if !cfg.SearchByMeaningOff {
			rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/issues?q=test&semantic=true", nil)
			assert.NotContains(t, rr.Body.String(), "semanticSearchOff")
		}
		return open(ctx, cfg)
	}
	postSearchByMeaning(t, srv, searchByMeaningTestSize)
	require.Eventually(t, func() bool { return fake.installs.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
	var state string
	require.Eventually(t, func() bool {
		state = getSearchByMeaningStatus(t, srv).State
		return state != "downloading"
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, "on", state)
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

func TestSearchByMeaningLive(t *testing.T) {
	fake := newFakeSearchByMeaning()
	close(fake.release)
	srv, path, endpoint := setupSearchByMeaningEndpoint(t, fake.options(SearchByMeaningSelection{}), nil)
	serverfake.SeedPR(t, srv.db, "acme", "widget", 42)
	var restarts atomic.Int32
	srv.options.Restart = func() { restarts.Add(1) }
	session := connectForgeMCP(t, srv)
	search := func(meaning bool) string {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_search_items", Arguments: map[string]any{"query": "test", "semantic": meaning}})
		require.NoError(t, err)
		require.False(t, result.IsError, result.Content)
		return result.Content[0].(*mcp.TextContent).Text
	}
	turnOn := func() {
		postSearchByMeaning(t, srv, 0)
		waitSearchByMeaningState(t, srv, "on")
		require.Eventually(t, func() bool {
			result := search(true)
			return strings.Contains(result, "Test PR #42") && !strings.Contains(result, "keyword_results")
		}, 5*time.Second, 20*time.Millisecond)
	}
	turnOn()
	assert.False(t, srv.configreload.ApplyConfigChange(t.Context()).RestartRequired)
	endpoint.ResetInputs()
	deleteSearchByMeaning(t, srv, http.StatusOK)
	rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/pulls?q=test&semantic=true", nil)
	require.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
	assert.Contains(t, rr.Body.String(), "semanticSearchOff")
	assert.False(t, srv.configreload.ApplyConfigChange(t.Context()).RestartRequired)
	assert.Contains(t, search(false), "Test PR #42")
	assert.Contains(t, search(true), "keyword_results")
	turnOn()
	assert.Zero(t, restarts.Load())
	assert.NotContains(t, strings.Join(endpoint.Inputs(), " "), "Test PR #42")
	assert.False(t, srv.configreload.ApplyConfigChange(t.Context()).RestartRequired)
	cfg, err := config.Load(path)
	require.NoError(t, err)
	cfg.Embeddings.Model = "different-model"
	require.NoError(t, cfg.Save(path))
	assert.True(t, srv.configreload.ApplyConfigChange(t.Context()).RestartRequired)
}

func TestSearchByMeaningTurnOffDuringEmbedding(t *testing.T) {
	for _, query := range []bool{false, true} {
		t.Run(map[bool]string{false: "document", true: "query"}[query], func(t *testing.T) {
			endpoint := embedfake.New(t, "test")
			recipe := endpoint.Embedder("test-model")
			started, release, canceled := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var block atomic.Bool
			encoder, err := semantic.NewEncoder(recipe, func(ctx context.Context) (string, bool, error) {
				if block.CompareAndSwap(true, false) {
					close(started)
					select {
					case <-ctx.Done():
						close(canceled)
						return "", false, ctx.Err()
					case <-release:
					}
				}
				return recipe.BaseURL, false, nil
			})
			require.NoError(t, err)
			database := dbtest.Open(t)
			serverfake.SeedPR(t, database, "acme", "widget", 42)
			index, err := semantic.Open(t.Context(), filepath.Join(t.TempDir(), semantic.SidecarFile), encoder, database, time.Hour)
			require.NoError(t, err)
			if query {
				require.NoError(t, index.Refresh(t.Context()))
			}
			block.Store(true)
			srv, _ := setupSearchByMeaningServer(t, newFakeSearchByMeaning().options(selectedLocal), index)
			serverfake.SeedPR(t, srv.db, "acme", "widget", 42)
			response := make(chan string, 1)
			if query {
				go func() {
					rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/pulls?q=test&semantic=true", nil)
					response <- rr.Body.String()
				}()
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("embedding did not start")
			}
			done := make(chan error, 1)
			go func() { _, err := srv.turnOffSearchByMeaning(t.Context(), nil); done <- err }()
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("Turn off waited for embedding")
			}
			if query {
				close(release)
				assert.Contains(t, <-response, "Search by meaning failed")
			} else {
				select {
				case <-canceled:
				default:
					t.Error("indexing was not canceled")
				}
				assert.Empty(t, endpoint.Inputs())
			}
		})
	}
}

func TestSearchByMeaningFailedOpen(t *testing.T) {
	fake := newFakeSearchByMeaning()
	close(fake.release)
	srv, path := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
	open := srv.searchByMeaning.options.Open
	var fail atomic.Bool
	fail.Store(true)
	srv.searchByMeaning.options.Open = func(ctx context.Context, cfg *config.Config) (*semantic.Indexer, SearchByMeaningSelection, error) {
		if !cfg.SearchByMeaningOff && fail.CompareAndSwap(true, false) {
			return nil, selectedLocal, errors.New("cannot open index")
		}
		return open(ctx, cfg)
	}
	postSearchByMeaning(t, srv, 0)
	status := waitSearchByMeaningState(t, srv, "unavailable")
	assert.Contains(t, status.Error, "couldn't start")
	cfg, err := config.Load(path)
	require.NoError(t, err)
	cfg.SearchByMeaningOff = true
	require.NoError(t, cfg.Save(path))
	require.True(t, srv.configreload.ApplyConfigChange(t.Context()).RestartRequired)
	assert.Equal(t, status, getSearchByMeaningStatus(t, srv))
	for _, route := range []string{"issues", "pulls"} {
		rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/"+route+"?q=test&semantic=true", nil)
		require.Equal(t, http.StatusServiceUnavailable, rr.Code)
		assert.Contains(t, rr.Body.String(), "semanticSearchUnavailable")
	}
	deleteSearchByMeaning(t, srv, http.StatusOK)
	postSearchByMeaning(t, srv, 0)
	waitSearchByMeaningState(t, srv, "on")
}

func TestSearchByMeaningStatusWithInvalidConfig(t *testing.T) {
	fake := newFakeSearchByMeaning()
	srv, path := setupSearchByMeaningServer(t, fake.options(SearchByMeaningSelection{}), nil)
	require.NoError(t, os.WriteFile(path, []byte("[embeddings"), 0o600))
	assert.Equal(t, "off", getSearchByMeaningStatus(t, srv).State)
}

func TestSearchByMeaningFailedCheckDoesNotInstall(t *testing.T) {
	fake := newFakeSearchByMeaning()
	options := fake.options(SearchByMeaningSelection{})
	options.Select = func(*config.Config) (SearchByMeaningSelection, error) {
		return SearchByMeaningSelection{}, errors.New("cannot read shared server")
	}
	srv, _ := setupSearchByMeaningServer(t, options, testSemanticIndex(t))
	deleteSearchByMeaning(t, srv, http.StatusOK)
	require.Equal(t, "off", getSearchByMeaningStatus(t, srv).State)
	search := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/issues?q=test&semantic=true", nil)
	require.Equal(t, http.StatusServiceUnavailable, search.Code)
	assert.Contains(t, search.Body.String(), "semanticSearchOff")
	rr := testutil.DoJSON(t, srv, http.MethodPost, "/api/v1/settings/search-by-meaning", map[string]int64{"shown_bytes": 0})
	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.Zero(t, fake.installs.Load())
}
