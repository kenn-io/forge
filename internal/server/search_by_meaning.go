package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/kit/embedlocal"
)

// SearchByMeaningSelection is the model startup selected for search by meaning.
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
	// Inspect reports the shared local files and Ollama without downloading.
	Inspect func(ctx context.Context, skipOllama bool) (embedlocal.Status, error)
	// Install finds or downloads a local embedding server and returns its
	// endpoint.
	Install func(
		ctx context.Context, builtin bool,
		confirm func(context.Context, int64) (bool, error),
		progress func(downloaded, total int64),
	) (string, error)
}

// searchByMeaning holds the Turn on and Turn off job for this process.
type searchByMeaning struct {
	options SearchByMeaningOptions

	mu sync.Mutex
	// job is "", "downloading", "failed", "off" (the download was larger than
	// shown), or "restart".
	job        string
	downloaded int64
	total      int64
	// asked is the download size of a Turn on that stopped because it was
	// larger than the size shown.
	asked int64
	err   string
}

func newSearchByMeaning(options *SearchByMeaningOptions) *searchByMeaning {
	if options == nil {
		return nil
	}
	return &searchByMeaning{options: *options}
}

type SearchByMeaningStatus struct {
	State           string `json:"state" enum:"hub,downloading,restart,failed,unavailable,on,off" doc:"Search by meaning on this Forge, first match: hub when a fleet hub manages it, downloading, restart when a restart would apply Turn on or Turn off, failed when the last Turn on failed, unavailable when the selected model couldn't start or is missing, on, off."`
	Model           string `json:"model,omitempty" doc:"Model used for search by meaning when on."`
	DownloadBytes   int64  `json:"download_bytes" doc:"Bytes Turn on would download, about; zero when nothing is missing."`
	OllamaAvailable bool   `json:"ollama_available" doc:"Whether Turn on would use Ollama on this computer instead of downloading."`
	Repairable      bool   `json:"repairable" doc:"Whether Turn on can download the unavailable model again."`
	Downloaded      int64  `json:"downloaded" doc:"Bytes downloaded so far while downloading."`
	Total           int64  `json:"total" doc:"Total bytes to download while downloading; zero when unknown."`
	Error           string `json:"error,omitempty" doc:"What stopped the last Turn on."`
}

type SearchByMeaningOutput = httpapi.BodyOutput[SearchByMeaningStatus]

type TurnOnSearchByMeaningInput struct {
	Body struct {
		ShownBytes int64 `json:"shown_bytes" minimum:"0" doc:"The download size Settings showed; a clearly larger download stops before it starts."`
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

// searchByMeaningRestartRequired reports whether a finished Turn on or Turn
// off waits for a restart.
func (s *Server) searchByMeaningRestartRequired() bool {
	m := s.searchByMeaning
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.job == "restart"
}

func (s *Server) getSearchByMeaning(ctx context.Context, _ *struct{}) (*SearchByMeaningOutput, error) {
	status, err := s.searchByMeaningStatus(ctx)
	if err != nil {
		return nil, err
	}
	return &SearchByMeaningOutput{Body: status}, nil
}

func (s *Server) searchByMeaningStatus(ctx context.Context) (SearchByMeaningStatus, error) {
	m := s.searchByMeaning
	if m == nil {
		return SearchByMeaningStatus{State: "hub"}, nil
	}
	m.mu.Lock()
	job, asked, message, downloaded, total := m.job, m.asked, m.err, m.downloaded, m.total
	m.mu.Unlock()
	missing := s.options.SemanticSearch.ModelMissing()
	selection := m.options.Selection
	unavailable := selection.Selected && (s.options.SemanticSearch == nil || missing)
	switch job {
	case "downloading":
		return SearchByMeaningStatus{State: "downloading", Downloaded: downloaded, Total: total}, nil
	case "restart":
		return SearchByMeaningStatus{State: "restart"}, nil
	case "off":
		return SearchByMeaningStatus{State: "off", DownloadBytes: asked, Error: message, Repairable: unavailable}, nil
	}
	if s.bootCfgSnapshot.SearchByMeaningOff && selection.Selected {
		return SearchByMeaningStatus{State: "off"}, nil
	}
	if job != "failed" && !unavailable && s.options.SemanticSearch != nil {
		return SearchByMeaningStatus{State: "on", Model: selection.Name}, nil
	}
	if job != "failed" && unavailable && !selection.Local {
		return SearchByMeaningStatus{State: "unavailable"}, nil
	}
	inspection, err := m.options.Inspect(ctx, selection.Builtin)
	if err != nil && unavailable {
		return SearchByMeaningStatus{State: "unavailable"}, nil
	} else if err != nil {
		return SearchByMeaningStatus{}, httpapi.Internal("inspect local embeddings: " + err.Error())
	}
	status := SearchByMeaningStatus{State: "off", DownloadBytes: inspection.DownloadBytes, OllamaAvailable: inspection.OllamaAvailable}
	switch {
	case job == "failed":
		status.State, status.Error, status.Repairable = "failed", message, unavailable
	case unavailable && (missing || inspection.DownloadBytes > 0 && !inspection.OllamaAvailable):
		status.State, status.Repairable = "unavailable", true
	case unavailable:
		// The model is in place, so a download can't fix what stopped startup,
		// such as an index file Forge can't open.
		return SearchByMeaningStatus{State: "unavailable"}, nil
	}
	return status, nil
}

func (s *Server) turnOnSearchByMeaning(
	ctx context.Context, input *TurnOnSearchByMeaningInput,
) (*SearchByMeaningOutput, error) {
	m := s.searchByMeaning
	if m == nil || s.cfgPath == "" {
		return nil, httpapi.ServiceUnavailable(s.turnOnUnavailable())
	}
	status, err := s.searchByMeaningStatus(ctx)
	if err != nil {
		return nil, err
	}
	if status.State == "downloading" {
		return &SearchByMeaningOutput{Body: status}, nil
	}
	if status.State != "off" && status.State != "failed" && status.State != "restart" && !status.Repairable {
		return nil, httpapi.Conflict(httpapi.CodeConflict, "Search by meaning can't be turned on from its current state.", nil)
	}
	// Clearing the saved choice is enough when a restart is pending, which may
	// be for Turn off, or when turned off with a model to return to, which
	// startup then selects as before.
	if status.State == "restart" || s.bootCfgSnapshot.SearchByMeaningOff && m.options.Selection.Selected {
		if err := s.askRestartForSearchByMeaningOff(false); err != nil {
			return nil, err
		}
		return s.getSearchByMeaning(ctx, nil)
	}
	m.mu.Lock()
	if m.job == "downloading" || m.job == "restart" {
		m.mu.Unlock()
		return s.getSearchByMeaning(ctx, nil)
	}
	m.job, m.downloaded, m.total, m.asked, m.err = "downloading", 0, 0, 0, ""
	m.mu.Unlock()
	shown := input.Body.ShownBytes
	if !s.streamapi.RunBackground(func(ctx context.Context) { s.installSearchByMeaning(ctx, shown) }) {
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
	status, err := s.searchByMeaningStatus(ctx)
	if err != nil {
		return nil, err
	}
	// A pending restart may be for Turn on, so Turn off saves over it.
	if status.State != "on" && status.State != "unavailable" && status.State != "restart" && !status.Repairable {
		return nil, httpapi.Conflict(httpapi.CodeConflict, "Search by meaning can't be turned off from its current state.", nil)
	}
	if err := s.askRestartForSearchByMeaningOff(true); err != nil {
		return nil, err
	}
	return s.getSearchByMeaning(ctx, nil)
}

// askRestartForSearchByMeaningOff saves whether search by meaning is off to
// the config file as it is now, so a hand edit Forge hasn't loaded survives,
// and asks for the restart that applies it. No shared record or model file
// changes, so other apps keep their search by meaning. A running download
// saves the model when it finishes, so it conflicts. The job lock is held
// from that check until the restart is asked, and is taken after cfgMu.
func (s *Server) askRestartForSearchByMeaningOff(off bool) error {
	s.configReloadMu.Lock()
	defer s.configReloadMu.Unlock()
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	m := s.searchByMeaning
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.job == "downloading" {
		return httpapi.Conflict(httpapi.CodeConflict, "Search by meaning is downloading. Try again when it finishes.", nil)
	}
	candidate, err := config.LoadWithOverrides(s.cfgPath, s.cfg.RuntimeOverrides())
	if err == nil {
		candidate.SearchByMeaningOff = off
		err = candidate.Save(s.cfgPath)
	}
	if err != nil {
		return httpapi.Internal("save search by meaning: " + err.Error())
	}
	s.cfg.SearchByMeaningOff = off
	m.job = "restart"
	return nil
}

// turnOnUnavailable says why this Forge can't turn search by meaning on or off.
func (s *Server) turnOnUnavailable() string {
	if s.searchByMeaning == nil {
		return "Search by meaning is managed by the fleet hub."
	}
	return "Forge started without a config file, so it has nowhere to save search by meaning."
}

// finishedSearchByMeaningJob is the job a finished Turn on leaves: a restart
// for a Forge that started without the index or whose model changed since,
// none once a running index finds the model again.
func (s *Server) finishedSearchByMeaningJob(modelChanged bool) string {
	index := s.options.SemanticSearch
	if index == nil || modelChanged {
		return "restart"
	}
	index.ClearModelMissing()
	return ""
}

func (s *Server) installSearchByMeaning(ctx context.Context, shown int64) {
	m := s.searchByMeaning
	asked, modelChanged := int64(0), false
	confirm := func(_ context.Context, size int64) (bool, error) {
		if size > shown {
			asked = size
			return false, nil
		}
		return true, nil
	}
	progress := func(downloaded, total int64) {
		m.mu.Lock()
		m.downloaded, m.total = downloaded, total
		m.mu.Unlock()
	}
	endpoint, err := m.options.Install(ctx, m.options.Selection.Builtin, confirm, progress)
	if err == nil {
		modelChanged, err = s.saveSearchByMeaning(endpoint)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case err != nil && asked > 0:
		m.job, m.asked = "off", asked
		m.err = fmt.Sprintf("The download grew to about %d MB. Turn on again to start it.", (asked+500_000)/1_000_000)
	case err != nil:
		slog.Warn("turn on search by meaning", "err", err)
		m.job, m.err = "failed", searchByMeaningFailure(err)
	default:
		m.job = s.finishedSearchByMeaningJob(modelChanged)
	}
}

// searchByMeaningFailure tells the person what to do after a failed Turn on;
// the cause goes to Forge's log.
func searchByMeaningFailure(err error) string {
	if _, ok := errors.AsType[net.Error](err); ok {
		return "Couldn't download search by meaning. Check your internet connection, then try again."
	}
	return "Couldn't turn on search by meaning. Try again, or check Forge's log."
}

// saveSearchByMeaning saves the default local recipe, as the embeddings CLI
// does, unless a model is already configured, and records the choice for
// other apps that share the built-in model. It reports whether the saved
// model differs from the one Forge started with.
func (s *Server) saveSearchByMeaning(endpoint string) (bool, error) {
	s.configReloadMu.Lock()
	defer s.configReloadMu.Unlock()
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	saved, err := s.saveLocalRecipe()
	if err != nil {
		return false, err
	}
	if err := config.RecordLocalEmbeddingChoice(endpoint); err != nil {
		slog.Warn("record search by meaning choice", "err", err)
	}
	return saved, nil
}

// modelChangedSinceStart reports whether cfg's model differs from the one the
// running index started with.
func (s *Server) modelChangedSinceStart(cfg *config.Config) bool {
	boot := s.bootCfgSnapshot
	return !reflect.DeepEqual(cfg.Embeddings, boot.Embeddings) ||
		cfg.LocalEmbeddings != boot.LocalEmbeddings
}

// saveLocalRecipe adds the default local recipe to the config file as it is
// now, unless the file already configures a model, so a hand edit Forge
// hasn't loaded survives. It also clears a saved Turn off. It reports whether
// the file's model differs from the one Forge started with. The caller holds
// cfgMu.
func (s *Server) saveLocalRecipe() (bool, error) {
	candidate, err := config.LoadWithOverrides(s.cfgPath, s.cfg.RuntimeOverrides())
	if err != nil {
		return false, err
	}
	configured := candidate.Embeddings.Enabled()
	if configured && !candidate.SearchByMeaningOff {
		return s.modelChangedSinceStart(candidate), nil
	}
	candidate.SearchByMeaningOff = false
	if !configured {
		candidate.Embeddings = config.DefaultLocalEmbeddingRecipe()
		if candidate.LocalEmbeddings == "" {
			candidate.LocalEmbeddings = "auto"
			// "auto" prefers Ollama at startup, which would replace the
			// built-in server this Forge already uses.
			if s.searchByMeaning.options.Selection.Builtin {
				candidate.LocalEmbeddings = "builtin"
			}
		}
	}
	if err := candidate.Save(s.cfgPath); err != nil {
		return false, err
	}
	s.cfg.Embeddings, s.cfg.LocalEmbeddings = candidate.Embeddings, candidate.LocalEmbeddings
	s.cfg.SearchByMeaningOff = false
	return !configured || s.modelChangedSinceStart(candidate), nil
}
