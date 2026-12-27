package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/kit/embedlocal"
)

// SearchByMeaningSelection is the model selected for search by meaning.
type SearchByMeaningSelection struct {
	Model string
	Name  string
	// Selected reports a saved model, a recorded local choice, or a listed
	// shared server. When search by meaning is turned off, it reports only a
	// model at a server address, which Turn on returns to without installing.
	Selected bool
	// Local reports that Forge finds or downloads the model on this computer.
	Local bool
	// Builtin skips Ollama for the local model.
	Builtin bool
}

// SearchByMeaningOptions lets Settings turn search by meaning on and off on
// the Forge that syncs providers.
type SearchByMeaningOptions struct {
	Selection SearchByMeaningSelection
	Select    func(*config.Config) (SearchByMeaningSelection, error)
	Open      func(context.Context, *config.Config) (*semantic.Indexer, SearchByMeaningSelection, error)
	// Inspect reports the shared local files and Ollama without downloading.
	Inspect func(ctx context.Context, selection SearchByMeaningSelection) (embedlocal.Status, error)
	// Install finds or downloads a local embedding server and returns its
	// endpoint.
	Install func(
		ctx context.Context, selection SearchByMeaningSelection,
		confirm func(context.Context, int64) (bool, error),
		progress func(downloaded, total int64),
	) (string, error)
}

// searchByMeaning holds the Turn on and Turn off job for this process.
type searchByMeaning struct {
	options SearchByMeaningOptions

	mu                sync.Mutex
	job               string
	downloaded, total int64
	err               string
}

func newSearchByMeaning(options *SearchByMeaningOptions) *searchByMeaning {
	if options == nil {
		return nil
	}
	return &searchByMeaning{options: *options}
}

type SearchByMeaningStatus struct {
	State           string `json:"state" enum:"hub,downloading,failed,unavailable,on,off" doc:"Search by meaning on this Forge, first match: hub when a fleet hub manages it, downloading, failed when the last Turn on failed, unavailable when the selected model couldn't start or is missing, on, off."`
	Model           string `json:"model,omitempty" doc:"Model used for search by meaning when on."`
	DownloadBytes   int64  `json:"download_bytes" doc:"Bytes Turn on would download, about; zero when nothing is missing."`
	OllamaAvailable bool   `json:"ollama_available" doc:"Whether Turn on would use Ollama on this computer instead of downloading."`
	Repairable      bool   `json:"repairable" doc:"Whether Turn on can download the unavailable model again."`
	Downloaded      int64  `json:"downloaded" doc:"Bytes downloaded so far while downloading."`
	Total           int64  `json:"total" doc:"Total bytes to download while downloading; zero when unknown."`
	Error           string `json:"error,omitempty" doc:"Why setup failed or search by meaning is unavailable."`
}

type SearchByMeaningOutput = httpapi.BodyOutput[SearchByMeaningStatus]

type TurnOnSearchByMeaningInput struct {
	Body struct {
		ShownBytes int64 `json:"shown_bytes" minimum:"0" doc:"The download size Settings showed."`
	}
}

func (s *Server) registerSearchByMeaningAPI(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "get-search-by-meaning",
		Method:      http.MethodGet,
		Path:        "/settings/search-by-meaning",
		Summary:     "Get search by meaning status on this Forge",
		Tags:        []string{"Settings"},
	}, s.getSearchByMeaning)
	huma.Register(api, huma.Operation{
		OperationID: "turn-on-search-by-meaning",
		Method:      http.MethodPost,
		Path:        "/settings/search-by-meaning",
		Summary:     "Turn on search by meaning on this Forge",
		Tags:        []string{"Settings"},
	}, s.turnOnSearchByMeaning)
	huma.Register(api, huma.Operation{
		OperationID: "turn-off-search-by-meaning",
		Method:      http.MethodDelete,
		Path:        "/settings/search-by-meaning",
		Summary:     "Turn off search by meaning on this Forge",
		Tags:        []string{"Settings"},
	}, s.turnOffSearchByMeaning)
}

func (s *Server) searchByMeaningChoice() (SearchByMeaningSelection, error) {
	s.cfgMu.Lock()
	cfg, err := config.LoadWithOverrides(s.cfgPath, s.cfg.RuntimeOverrides())
	s.cfgMu.Unlock()
	if err != nil {
		return SearchByMeaningSelection{}, err
	}
	return s.searchByMeaning.options.Select(cfg)
}

func (s *Server) getSearchByMeaning(ctx context.Context, _ *struct{}) (*SearchByMeaningOutput, error) {
	return &SearchByMeaningOutput{Body: s.searchByMeaningStatus(ctx)}, nil
}

// Only refresh the download estimate for display. Turn on checks the choice
// itself and must report any error before starting a download.
func (s *Server) searchByMeaningStatus(ctx context.Context) SearchByMeaningStatus {
	m := s.searchByMeaning
	if m == nil {
		return SearchByMeaningStatus{State: "hub"}
	}
	m.mu.Lock()
	selection := m.options.Selection
	job, message, downloaded, total := m.job, m.err, m.downloaded, m.total
	m.mu.Unlock()
	if job == "downloading" {
		return SearchByMeaningStatus{State: "downloading", Downloaded: downloaded, Total: total}
	}
	index, failed := s.options.SemanticSearch.Current()
	s.cfgMu.Lock()
	off := s.cfg != nil && s.cfg.SearchByMeaningOff
	s.cfgMu.Unlock()
	if job != "failed" && failed && !off {
		return SearchByMeaningStatus{State: "unavailable", Error: httpapi.SemanticSearchStartFailure}
	}
	if job != "failed" && index != nil {
		cause := index.ModelError()
		if cause != nil {
			status := SearchByMeaningStatus{State: "unavailable", Error: semantic.ModelReason(cause), Repairable: selection.Local && !errors.Is(cause, semantic.ErrOllamaModelMissing)}
			if status.Repairable {
				inspection, _ := m.options.Inspect(ctx, selection)
				status.DownloadBytes, status.OllamaAvailable = inspection.DownloadBytes, inspection.OllamaAvailable
			}
			return status
		}
		return SearchByMeaningStatus{State: "on", Model: selection.Name}
	}
	if job != "failed" {
		if s.cfgPath != "" {
			if choice, err := s.searchByMeaningChoice(); err == nil {
				selection = choice
			}
		}
		if selection.Selected && !selection.Local {
			return SearchByMeaningStatus{State: "off"}
		}
	}
	inspection, _ := m.options.Inspect(ctx, selection)
	status := SearchByMeaningStatus{State: "off", DownloadBytes: inspection.DownloadBytes, OllamaAvailable: inspection.OllamaAvailable}
	if job == "failed" {
		status.State, status.Error, status.Repairable = "failed", message, !off && (index != nil || failed)
	}
	return status
}

func (s *Server) turnOnSearchByMeaning(
	ctx context.Context, _ *TurnOnSearchByMeaningInput,
) (*SearchByMeaningOutput, error) {
	m := s.searchByMeaning
	if m == nil || s.cfgPath == "" {
		return nil, httpapi.ServiceUnavailable(s.turnOnUnavailable())
	}
	s.configReloadMu.Lock()
	defer s.configReloadMu.Unlock()
	m.mu.Lock()
	downloading := m.job == "downloading"
	m.mu.Unlock()
	if downloading {
		return s.getSearchByMeaning(ctx, nil)
	}
	selection, err := s.searchByMeaningChoice()
	if err != nil {
		return nil, httpapi.Internal("check search by meaning: " + err.Error())
	}
	if selection.Selected && !selection.Local {
		if err := s.applySearchByMeaning(ctx, false, selection, ""); err != nil {
			return nil, err
		}
		return s.getSearchByMeaning(ctx, nil)
	}
	m.mu.Lock()
	m.job, m.downloaded, m.total, m.err = "downloading", 0, 0, ""
	m.mu.Unlock()
	if !s.streamapi.RunBackground(func(ctx context.Context) { s.installSearchByMeaning(ctx, selection) }) {
		m.mu.Lock()
		m.job = ""
		m.mu.Unlock()
		return nil, httpapi.ServiceUnavailable("Forge is shutting down.")
	}
	return s.getSearchByMeaning(ctx, nil)
}

func (s *Server) turnOffSearchByMeaning(
	ctx context.Context, _ *struct{},
) (*SearchByMeaningOutput, error) {
	if s.searchByMeaning == nil || s.cfgPath == "" {
		return nil, httpapi.ServiceUnavailable(s.turnOnUnavailable())
	}
	s.configReloadMu.Lock()
	defer s.configReloadMu.Unlock()
	m := s.searchByMeaning
	m.mu.Lock()
	downloading := m.job == "downloading"
	m.mu.Unlock()
	if downloading {
		return nil, httpapi.Conflict(httpapi.CodeConflict, "Search by meaning is downloading. Try again when it finishes.", nil)
	}
	if index, failed := s.options.SemanticSearch.Current(); index == nil && !failed {
		return nil, httpapi.Conflict(httpapi.CodeConflict, "Search by meaning can't be turned off from its current state.", nil)
	}
	if err := s.applySearchByMeaning(ctx, true, SearchByMeaningSelection{}, ""); err != nil {
		return nil, err
	}
	return s.getSearchByMeaning(ctx, nil)
}

// The caller holds configReloadMu. Save before touching the live index, then
// close it before Open can replace the sidecar for a different model.
func (s *Server) applySearchByMeaning(ctx context.Context, off bool, choice SearchByMeaningSelection, endpoint string) error {
	if err := s.saveSearchByMeaning(off, choice); err != nil {
		return httpapi.Internal("save search by meaning: " + err.Error())
	}
	if endpoint != "" {
		if err := config.RecordLocalEmbeddingChoice(endpoint); err != nil {
			slog.Warn("record search by meaning choice", "err", err)
		}
	}
	m := s.searchByMeaning
	var selection SearchByMeaningSelection
	err := s.options.SemanticSearch.Replace(func() (*semantic.Indexer, error) {
		s.cfgMu.Lock()
		cfg := config.Config{
			DataDir: s.bootCfgSnapshot.DataDir, SyncInterval: s.bootCfgSnapshot.SyncInterval,
			Embeddings: s.cfg.Embeddings, LocalEmbeddings: s.cfg.LocalEmbeddings, SearchByMeaningOff: s.cfg.SearchByMeaningOff,
		}
		s.cfgMu.Unlock()
		if cfg.SearchByMeaningOff {
			return nil, nil
		}
		var index *semantic.Indexer
		var err error
		index, selection, err = m.options.Open(context.WithoutCancel(ctx), &cfg)
		return index, err
	})
	if err != nil {
		slog.Warn("semantic search disabled", "err", err)
	}
	s.cfgMu.Lock()
	s.bootCfgSnapshot.AdoptEmbeddings(s.cfg)
	s.cfgMu.Unlock()
	m.mu.Lock()
	m.options.Selection = selection
	m.job, m.err = "", ""
	m.mu.Unlock()
	return nil
}

// Preserve edits on disk but only apply the three search settings to the running config.
func (s *Server) saveSearchByMeaning(off bool, choice SearchByMeaningSelection) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	candidate, err := config.LoadWithOverrides(s.cfgPath, s.cfg.RuntimeOverrides())
	if err != nil {
		return err
	}
	candidate.SearchByMeaningOff = off
	if !off && (!choice.Selected || choice.Local) && !candidate.Embeddings.Enabled() {
		candidate.Embeddings = config.DefaultLocalEmbeddingRecipe()
		if candidate.LocalEmbeddings == "" {
			candidate.LocalEmbeddings = "auto"
			if choice.Builtin {
				candidate.LocalEmbeddings = "builtin"
			}
		}
	}
	if err := candidate.Save(s.cfgPath); err != nil {
		return err
	}
	s.cfg.Embeddings, s.cfg.LocalEmbeddings, s.cfg.SearchByMeaningOff = candidate.Embeddings, candidate.LocalEmbeddings, off
	return nil
}

// turnOnUnavailable says why this Forge can't turn search by meaning on or off.
func (s *Server) turnOnUnavailable() string {
	if s.searchByMeaning == nil {
		return "Search by meaning is managed by the fleet hub."
	}
	return "Forge started without a config file, so it has nowhere to save search by meaning."
}

func (s *Server) installSearchByMeaning(ctx context.Context, selection SearchByMeaningSelection) {
	m := s.searchByMeaning

	confirm := func(context.Context, int64) (bool, error) { return true, nil }
	progress := func(downloaded, total int64) {
		m.mu.Lock()
		m.downloaded, m.total = downloaded, total
		m.mu.Unlock()
	}
	endpoint, err := m.options.Install(ctx, selection, confirm, progress)
	s.configReloadMu.Lock()
	defer s.configReloadMu.Unlock()
	var message string
	if err != nil {
		message = searchByMeaningFailure(err)
	} else if err = s.applySearchByMeaning(ctx, false, selection, endpoint); err != nil {
		message = "Couldn't save the search by meaning settings. Check Forge's log, then try again."
	} else {
		return
	}
	slog.Warn("turn on search by meaning", "err", err)
	m.mu.Lock()
	m.job, m.err = "failed", message
	m.mu.Unlock()
}

// searchByMeaningFailure tells the person what to do after a failed Turn on;
// the cause goes to Forge's log.
func searchByMeaningFailure(err error) string {
	if !config.GraniteServed() {
		return semantic.ModelReason(semantic.ErrOllamaModelMissing)
	}
	return semantic.ModelFailure(err) + " Then try again."
}
