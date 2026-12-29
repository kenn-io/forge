package configreload

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/configwatch"
	ghclient "go.kenn.io/forge/internal/github"
	katacatalog "go.kenn.io/forge/internal/kata"
	"go.kenn.io/forge/internal/server/docsapi"
	"go.kenn.io/forge/internal/server/spokeapi"
	"go.kenn.io/forge/internal/server/syncevents"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	"go.kenn.io/kit/embedconfig"
)

// configChangedEvent is the payload broadcast on the SSE "config.changed"
// channel. A late subscriber receives the most recently broadcast event so
// it can detect a stale-config state even if it connected after the parse
// error landed.
type ConfigChangedEvent struct {
	// Valid reports whether the reloaded file parsed and validated. The
	// daemon keeps the previous in-memory config when Valid is false.
	Valid bool `json:"valid"`
	// Error is set when Valid is false; it contains a sanitized message
	// derived from the config parser/validator.
	Error string `json:"error,omitempty"`
	// RestartRequired is true when one or more startup-bound fields
	// (listener address, base path, sync interval, data dir, token env
	// names, platform registry, tmux/shell command, etc.) differ from
	// the boot-time snapshot. Hot-reloadable fields (repos, activity,
	// terminal, agents, docs) are applied regardless.
	RestartRequired bool `json:"restart_required"`
}

// startupConfigSnapshot is a deep copy of the fields the server binds at
// startup. It is taken once in newServer and compared in applyConfigChange
// to detect drift that the watcher cannot fix without a restart.
type StartupConfigSnapshot struct {
	WorkspacesDisabled              bool
	ExecutionWorker                 config.ExecutionWorker
	Devboxes                        config.Devboxes
	Relays                          []config.Relay
	SyncInterval                    string
	NotificationSyncInterval        string
	NotificationPollingEnabled      bool
	NotificationPropagationInterval string
	NotificationBatchSize           int
	DefaultPlatformHost             string
	Host                            string
	Port                            int
	MCP                             config.MCP
	BasePath                        string
	DataDir                         string
	AllowedHosts                    []config.HostKey
	TrustReverseProxy               bool
	ProviderHosts                   []tokenauth.Key
	PlatformTransports              []startupPlatformTransport
	// GitHubCredentialRoutes records the scoped client routes built at startup.
	// Adding, removing, or changing a route descriptor requires rebuilding the
	// bounded client pool and re-resolving authenticated identity. Token values
	// may still rotate underneath an unchanged env/file descriptor.
	GitHubCredentialRoutes []tokenauth.Descriptor
	// GitHubArchiveCredentialRoutes records the dedicated archive client routes
	// built at startup. Archive clients and their quota trackers are also
	// startup-bound, so archive App changes require a restart.
	GitHubArchiveCredentialRoutes []tokenauth.Descriptor
	// GitHubAppSplitHosts lists hosts whose effective credential chain
	// resolves sync reads through a GitHub App installation token.
	// Split topology is startup-bound: write rate trackers and the
	// write-credential clients are wired in buildProviderStartup, so a
	// reload that adds or removes an app for a host must flag a
	// restart instead of leaving mutation availability gating on the
	// wrong bucket.
	GitHubAppSplitHosts []string
	// TokenEnvNames is the boot-time baseline of provider token env
	// names used to accumulate runtime strip-env lists; it is not
	// compared for restart-required drift.
	TokenEnvNames   []string
	RoborevEndpoint string
	Tmux            config.Tmux
	Shell           config.Shell
	FleetSessions   config.FleetSessions
	FleetRole       config.FleetRole
	FleetBaseURL    string
	Hub             *fleetHubStartupBinding
	RequireAuth     bool
	TailscaleServe  config.TailscaleServeAPI

	// Embeddings builds the semantic index's encoder and resolves its API
	// key each time the index opens.
	Embeddings         embedconfig.Embedder
	LocalEmbeddings    string
	SearchByMeaningOff bool
}

type fleetHubStartupBinding struct {
	NodeID  string
	BaseURL string
}

type startupPlatformTransport struct {
	Platform      string
	Host          string
	BaseURL       string
	AllowInsecure bool
}

func SnapshotStartupConfig(cfg *config.Config) StartupConfigSnapshot {
	if cfg == nil {
		return StartupConfigSnapshot{}
	}
	snap := StartupConfigSnapshot{
		WorkspacesDisabled:              cfg.Workspaces.Disabled(),
		ExecutionWorker:                 cfg.ExecutionWorker,
		Devboxes:                        cfg.Devboxes,
		Relays:                          config.CloneRelays(cfg.Relays),
		SyncInterval:                    cfg.SyncInterval,
		NotificationSyncInterval:        cfg.Notifications.SyncInterval,
		NotificationPollingEnabled:      cfg.NotificationPollingEnabled(),
		NotificationPropagationInterval: cfg.Notifications.PropagationInterval,
		NotificationBatchSize:           cfg.Notifications.BatchSize,
		DefaultPlatformHost:             cfg.DefaultPlatformHost,
		Host:                            cfg.Host,
		Port:                            cfg.Port,
		MCP:                             cfg.MCP,
		BasePath:                        cfg.BasePath,
		DataDir:                         cfg.DataDir,
		AllowedHosts:                    startupAllowedHosts(cfg),
		TrustReverseProxy:               cfg.TrustReverseProxy,
		ProviderHosts:                   startupProviderHosts(cfg),
		PlatformTransports:              startupPlatformTransports(cfg),
		GitHubCredentialRoutes:          githubCredentialRoutes(cfg),
		GitHubArchiveCredentialRoutes:   githubArchiveCredentialRoutes(cfg),
		GitHubAppSplitHosts:             githubAppSplitHosts(cfg),
		RoborevEndpoint:                 cfg.RoborevEndpoint(),
		Embeddings:                      cfg.Embeddings,
		LocalEmbeddings:                 cfg.LocalEmbeddings,
		SearchByMeaningOff:              cfg.SearchByMeaningOff,
	}
	snap.Tmux.Command = slices.Clone(cfg.Tmux.Command)
	if cfg.Tmux.AgentSessions != nil {
		v := *cfg.Tmux.AgentSessions
		snap.Tmux.AgentSessions = &v
	}
	snap.Shell.Command = slices.Clone(cfg.Shell.Command)
	snap.TokenEnvNames = startupBoundTokenEnvNames(cfg)
	// API auth, private-ingress policy, fleet identity, and session monitoring
	// are wired at startup, so edits require a restart.
	snap.FleetSessions = cfg.Fleet.Sessions
	snap.FleetRole = cfg.Fleet.RoleOrDefault()
	snap.FleetBaseURL = cfg.Fleet.BaseURL
	if cfg.Fleet.Hub != nil {
		snap.Hub = &fleetHubStartupBinding{
			NodeID:  cfg.Fleet.Hub.NodeID,
			BaseURL: cfg.Fleet.Hub.BaseURL,
		}
	}
	snap.RequireAuth = cfg.API.RequireAuth
	snap.TailscaleServe = cfg.API.TailscaleServe
	snap.TailscaleServe.AllowedUsers = slices.Clone(
		cfg.API.TailscaleServe.AllowedUsers,
	)
	return snap
}

func startupPlatformTransports(cfg *config.Config) []startupPlatformTransport {
	if cfg == nil {
		return nil
	}
	transports := make([]startupPlatformTransport, 0, len(cfg.Platforms))
	for _, configured := range cfg.Platforms {
		transports = append(transports, startupPlatformTransport{
			Platform:      configured.Type,
			Host:          configured.Host,
			BaseURL:       configured.BaseURL,
			AllowInsecure: configured.AllowInsecure,
		})
	}
	slices.SortFunc(transports, func(a, b startupPlatformTransport) int {
		if cmp := strings.Compare(a.Platform, b.Platform); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Host, b.Host)
	})
	return transports
}

func startupAllowedHosts(cfg *config.Config) []config.HostKey {
	if cfg == nil {
		return nil
	}
	allowed := cfg.ParsedAllowedHosts()
	slices.SortFunc(allowed, func(a, b config.HostKey) int {
		if cmp := strings.Compare(a.Host, b.Host); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Port, b.Port)
	})
	return allowed
}

func startupProviderHosts(cfg *config.Config) []tokenauth.Key {
	if cfg == nil {
		return nil
	}
	seen := make(map[tokenauth.Key]struct{}, len(cfg.Platforms)+len(cfg.Repos)+1)
	out := make([]tokenauth.Key, 0, len(cfg.Platforms)+len(cfg.Repos)+1)
	add := func(platformName, host string) {
		key := tokenauth.Key{Platform: platformName, Host: host}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	for _, p := range cfg.Platforms {
		add(p.Type, p.Host)
	}
	for _, r := range cfg.Repos {
		add(r.PlatformOrDefault(), r.PlatformHostOrDefault())
	}
	add(string(platform.KindGitHub), platform.DefaultGitHubHost)
	slices.SortFunc(out, func(a, b tokenauth.Key) int {
		if cmp := strings.Compare(a.Platform, b.Platform); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Host, b.Host)
	})
	return out
}

func githubCredentialRoutes(cfg *config.Config) []tokenauth.Descriptor {
	if cfg == nil {
		return nil
	}
	seen := make(map[tokenauth.Key]struct{})
	var routes []tokenauth.Descriptor
	for _, plan := range cfg.ProviderTokenSources() {
		key := plan.Descriptor.Key
		if key.Platform != string(platform.KindGitHub) || key.Scope == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		routes = append(routes, plan.Descriptor)
	}
	slices.SortFunc(routes, func(a, b tokenauth.Descriptor) int {
		if cmp := strings.Compare(a.Key.Host, b.Key.Host); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Key.Scope, b.Key.Scope)
	})
	return routes
}

func githubArchiveCredentialRoutes(cfg *config.Config) []tokenauth.Descriptor {
	if cfg == nil {
		return nil
	}
	seen := make(map[tokenauth.Key]struct{})
	var routes []tokenauth.Descriptor
	for _, plan := range cfg.ProviderTokenSources() {
		key := plan.ArchiveDescriptor.Key
		if key.Platform != string(platform.KindGitHub) || key.Scope == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		routes = append(routes, plan.ArchiveDescriptor)
	}
	slices.SortFunc(routes, func(a, b tokenauth.Descriptor) int {
		if cmp := strings.Compare(a.Key.Host, b.Key.Host); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Key.Scope, b.Key.Scope)
	})
	return routes
}

func startupBoundTokenEnvNames(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	names := cfg.TokenEnvNames()
	slices.Sort(names)
	return names
}

func InitialRuntimeStripEnvNames(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	names := cfg.TokenEnvNames()
	if cfg.ExecutionWorker.Enabled {
		names = append(names, "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "SSH_AUTH_SOCK", "SSH_AGENT_PID", "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL")
	}
	slices.Sort(names)
	return names
}

func runtimeStripEnvNamesForConfig(
	boot StartupConfigSnapshot,
	current []string,
	cfg *config.Config,
) []string {
	names := slices.Clone(boot.TokenEnvNames)
	for _, name := range current {
		if name == "" || slices.Contains(names, name) {
			continue
		}
		names = append(names, name)
	}
	for _, name := range cfg.TokenEnvNames() {
		if name == "" || slices.Contains(names, name) {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (s *Handlers) updateRuntimeStripEnvVarsLocked(cfg *config.Config) []string {
	(*s.RuntimeStripEnvVars) = runtimeStripEnvNamesForConfig(
		(*s.BootCfgSnapshot),
		(*s.RuntimeStripEnvVars),
		cfg,
	)
	return slices.Clone((*s.RuntimeStripEnvVars))
}

// githubAppSplitHosts returns the sorted GitHub hosts whose effective
// provider credential chain carries an active github_app candidate,
// mirroring how startup resolves one source per (platform, host):
// the first plan per key wins, so a host fully covered by terminal
// repo overrides does not count as split.
func githubAppSplitHosts(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	seen := make(map[tokenauth.Key]struct{})
	var hosts []string
	for _, plan := range cfg.ProviderTokenSources() {
		key := plan.Descriptor.Key
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if key.Platform == string(platform.KindGitHub) &&
			plan.Descriptor.HasActiveGitHubApp() {
			hosts = append(hosts, key.Host)
		}
	}
	slices.Sort(hosts)
	return hosts
}

func (s *StartupConfigSnapshot) RestartRequiredFor(cfg *config.Config) bool {
	if cfg == nil {
		return true
	}
	candidate := SnapshotStartupConfig(cfg)
	// TokenEnvNames is the boot baseline for runtime strip-env
	// accumulation, not a startup binding: token env changes hot-reload
	// through the token sources, so they must not flag a restart.
	current := *s
	current.TokenEnvNames = nil
	candidate.TokenEnvNames = nil
	// Reflect-deep-equal handles slice and pointer comparison correctly
	// here; the snapshot owns its own slices so external mutation cannot
	// blur the comparison.
	return !reflect.DeepEqual(current, candidate)
}

// providerHostBinding is the part of the snapshot that wires one provider
// host at startup: its presence, transport, and credential routes.
type providerHostBinding struct {
	Hosts            []tokenauth.Key
	Transports       []startupPlatformTransport
	CredentialRoutes []tokenauth.Descriptor
	ArchiveRoutes    []tokenauth.Descriptor
	AppSplit         bool
}

func (s *StartupConfigSnapshot) providerHostBinding(platformName, host string) providerHostBinding {
	matches := func(key tokenauth.Key) bool {
		return key.Platform == platformName && strings.EqualFold(key.Host, host)
	}
	routes := func(descs []tokenauth.Descriptor) []tokenauth.Descriptor {
		var out []tokenauth.Descriptor
		for _, desc := range descs {
			if matches(desc.Key) {
				out = append(out, desc)
			}
		}
		return out
	}
	var binding providerHostBinding
	for _, key := range s.ProviderHosts {
		if matches(key) {
			binding.Hosts = append(binding.Hosts, key)
		}
	}
	for _, transport := range s.PlatformTransports {
		if transport.Platform == platformName && strings.EqualFold(transport.Host, host) {
			binding.Transports = append(binding.Transports, transport)
		}
	}
	binding.CredentialRoutes = routes(s.GitHubCredentialRoutes)
	binding.ArchiveRoutes = routes(s.GitHubArchiveCredentialRoutes)
	binding.AppSplit = platformName == string(platform.KindGitHub) &&
		slices.ContainsFunc(s.GitHubAppSplitHosts, func(h string) bool { return strings.EqualFold(h, host) })
	return binding
}

// ProviderHostRestartRequired reports whether cfg changed a setting that
// wires the provider host at startup. Reloads keep such a change from taking
// effect until restart, so a host that starts late must not apply it either.
func (s *StartupConfigSnapshot) ProviderHostRestartRequired(cfg *config.Config, platformName, host string) bool {
	candidate := SnapshotStartupConfig(cfg)
	return !reflect.DeepEqual(
		s.providerHostBinding(platformName, host),
		candidate.providerHostBinding(platformName, host),
	)
}

// AdoptEmbeddings records the settings applied to the running index.
func (s *StartupConfigSnapshot) AdoptEmbeddings(cfg *config.Config) {
	s.Embeddings, s.LocalEmbeddings, s.SearchByMeaningOff = cfg.Embeddings, cfg.LocalEmbeddings, cfg.SearchByMeaningOff
}

// AdoptProviderHost updates the startup binding for a host started at runtime.
// A change to GitHub App topology still requires a restart.
func (s *StartupConfigSnapshot) AdoptProviderHost(cfg *config.Config, platformName, host string) bool {
	next := SnapshotStartupConfig(cfg)
	oldBinding := s.providerHostBinding(platformName, host)
	newBinding := next.providerHostBinding(platformName, host)
	if oldBinding.AppSplit != newBinding.AppSplit {
		return false
	}
	matches := func(key tokenauth.Key) bool {
		return key.Platform == platformName && strings.EqualFold(key.Host, host)
	}
	s.ProviderHosts = append(slices.DeleteFunc(slices.Clone(s.ProviderHosts), matches), newBinding.Hosts...)
	slices.SortFunc(s.ProviderHosts, func(a, b tokenauth.Key) int {
		if c := strings.Compare(a.Platform, b.Platform); c != 0 {
			return c
		}
		return strings.Compare(a.Host, b.Host)
	})
	s.PlatformTransports = append(slices.DeleteFunc(slices.Clone(s.PlatformTransports), func(t startupPlatformTransport) bool {
		return t.Platform == platformName && strings.EqualFold(t.Host, host)
	}), newBinding.Transports...)
	slices.SortFunc(s.PlatformTransports, func(a, b startupPlatformTransport) int {
		if c := strings.Compare(a.Platform, b.Platform); c != 0 {
			return c
		}
		return strings.Compare(a.Host, b.Host)
	})
	mergeRoutes := func(current, replacement []tokenauth.Descriptor) []tokenauth.Descriptor {
		current = append(slices.DeleteFunc(slices.Clone(current), func(d tokenauth.Descriptor) bool { return matches(d.Key) }), replacement...)
		slices.SortFunc(current, func(a, b tokenauth.Descriptor) int {
			if c := strings.Compare(a.Key.Host, b.Key.Host); c != 0 {
				return c
			}
			return strings.Compare(a.Key.Scope, b.Key.Scope)
		})
		return current
	}
	s.GitHubCredentialRoutes = mergeRoutes(s.GitHubCredentialRoutes, newBinding.CredentialRoutes)
	s.GitHubArchiveCredentialRoutes = mergeRoutes(s.GitHubArchiveCredentialRoutes, newBinding.ArchiveRoutes)
	return true
}

// startConfigWatcher initializes the fsnotify-based watcher. It is a noop
// when cfgPath is empty (tests that build a Server without persistence) or
// when the parent directory of cfgPath does not exist on disk. The
// watcher goroutine is registered with runBackground so Shutdown waits
// for it to drain.
func (s *Handlers) StartConfigWatcher() {
	if (*s.CfgPath) == "" {
		return
	}
	s.CfgMu.Lock()
	if (*s.Cfg) != nil {
		(*s.Cfg).OnRefusedSave(s.reloadAfterRefusedSave)
	}
	s.CfgMu.Unlock()
	w, err := configwatch.New(configwatch.Options{
		Path:     (*s.CfgPath),
		OnChange: s.HandleConfigFileChanged,
	})
	if err != nil {
		slog.Warn("config watcher init failed", "err", err)
		return
	}
	(*s.ConfigWatcher) = w
	if !s.RunBackground(func(ctx context.Context) {
		w.Start(ctx)
		<-w.Done()
	}) {
		// Shutdown started before we could schedule the watcher; the
		// daemon is on its way out, nothing more to do.
		(*s.ConfigWatcher) = nil
	}
}

// reloadAfterRefusedSave loads edits the watcher missed, such as one to the
// target of a symlinked config, so that trying the save again works or reports
// why they were rejected. The refused save still holds the config locks, so the
// reload waits for them in the background.
func (s *Handlers) reloadAfterRefusedSave() {
	syncing := (*s.Syncer).Syncing()
	s.RunBackground(func(ctx context.Context) {
		s.ConfigReloadMu.Lock()
		defer s.ConfigReloadMu.Unlock()
		// The server may have started to shut down during the wait.
		if ctx.Err() == nil {
			s.handleConfigFileChangedLocked(false, syncing)
		}
	})
}

// handleConfigFileChanged is invoked by the watcher after debouncing a
// burst of fsnotify events on the config file. It reloads the file,
// applies hot-reloadable fields, and broadcasts a config.changed SSE
// event. The daemon stays running on the previous in-memory config when
// the reload fails so an editor mid-save cannot crash the process.
func (s *Handlers) HandleConfigFileChanged() {
	syncing := (*s.Syncer).Syncing()
	s.ConfigReloadMu.Lock()
	defer s.ConfigReloadMu.Unlock()
	s.handleConfigFileChangedLocked(false, syncing)
}

// HandleAccountSavedLocked applies a config written by an account save while
// the caller holds ConfigReloadMu. The save changes only a credential the
// provider just accepted, so another route's token failure is not this
// reload's to reject.
// The watcher re-reads this write with probes enabled and may broadcast
// valid:false for another broken credential. The config is already applied,
// and the frontend ignores that event.
func (s *Handlers) HandleAccountSavedLocked() ConfigChangedEvent {
	return s.handleConfigFileChangedLocked(true, false)
}

func (s *Handlers) handleConfigFileChangedLocked(skipTokenProbes, syncing bool) ConfigChangedEvent {
	// Checked under the reload lock: cfgPath is settled at construction,
	// but tests swap it to exercise persistence failures.
	if (*s.CfgPath) == "" {
		return ConfigChangedEvent{}
	}

	event := s.applyConfigChange(s.BgCtx, skipTokenProbes, syncing)
	(*s.Hub).Broadcast(syncevents.Event{
		Type: "config.changed",
		Data: event,
	})
	// Revocation persists membership changes to the config file, so it runs
	// after this reload releases the config locks.
	if event.Valid && s.ReconcileDeclaredSpokes != nil {
		s.RunBackground(s.ReconcileDeclaredSpokes)
	}
	return event
}

// applyConfigChange reloads the config file, copies hot-reloadable fields
// onto the in-memory config, refreshes the syncer's repo set and runtime
// targets, and returns the payload to broadcast. Repository expansion can
// touch provider clients, so it happens before taking cfgMu. The lock is
// held only while applying the already-resolved result to in-memory state.
// The SSE broadcast is intentionally moved out of this function (to
// handleConfigFileChanged) so a slow subscriber cannot stall the daemon.
func (s *Handlers) ApplyConfigChange(ctx context.Context) ConfigChangedEvent {
	return s.applyConfigChange(ctx, false, false)
}

func (s *Handlers) applyConfigChange(ctx context.Context, skipTokenProbes, syncing bool) ConfigChangedEvent {
	s.CfgMu.Lock()
	if (*s.Cfg) == nil {
		s.CfgMu.Unlock()
		return ConfigChangedEvent{
			Valid: false,
			Error: "config reload disabled: server has no in-memory config",
		}
	}
	overrides := (*s.Cfg).RuntimeOverrides()
	s.CfgMu.Unlock()
	newCfg, err := config.LoadWithOverrides((*s.CfgPath), overrides)
	// Accumulate the candidate's token env names from any parseable
	// candidate — config.Load returns the parsed config alongside
	// structural validation errors — before every failure path: a
	// rejected reload must still stop those names from reaching future
	// tmux panes, since the user just declared them credentials. The
	// lists are monotonic, so over-stripping from a rejected candidate
	// is safe.
	s.UpdateRuntimeStripEnvVars(newCfg)
	reject := func(err error) ConfigChangedEvent {
		reason := SanitizeConfigError(err, (*s.CfgPath))
		s.CfgMu.Lock()
		(*s.Cfg).RejectEdits(newCfg, reason)
		s.CfgMu.Unlock()
		return ConfigChangedEvent{Valid: false, Error: reason}
	}
	if err != nil {
		slog.Warn(
			"config reload failed; keeping last-known-good",
			"path", (*s.CfgPath),
			"err", err,
		)
		return reject(err)
	}
	if err := ValidateReloadCloneTokenSources(newCfg); err != nil {
		slog.Warn(
			"config reload failed clone token validation; keeping last-known-good",
			"path", (*s.CfgPath),
			"err", err,
		)
		return reject(err)
	}
	if !skipTokenProbes {
		if err := s.ValidateReloadProviderTokenSources(ctx, newCfg); err != nil {
			slog.Warn(
				"config reload failed provider token validation; keeping last-known-good",
				"path", (*s.CfgPath),
				"err", err,
			)
			return reject(err)
		}
	}

	s.CfgMu.Lock()
	if (*s.Cfg) == nil {
		s.CfgMu.Unlock()
		// Defensive: a Server constructed without a cfg cannot be hot
		// reloaded; treat the change as a parse error so subscribers
		// learn nothing useful was applied.
		return ConfigChangedEvent{
			Valid: false,
			Error: "config reload disabled: server has no in-memory config",
		}
	}
	previousAirplaneMode := (*s.Cfg).AirplaneMode
	s.CfgMu.Unlock()

	s.UpdateTokenSourcesForReload(newCfg)
	startNeedsRestart := s.startCredentialedHosts(ctx, newCfg)
	s.CfgMu.Lock()
	restartRequired := s.BootCfgSnapshot.RestartRequiredFor(newCfg)
	s.CfgMu.Unlock()
	if startNeedsRestart {
		restartRequired = true
	}
	docsapi.WarnDaemonBindings(newCfg.DocFolders)
	// Kata catalogs load lazily on Kata routes; a catalog edited since
	// boot may declare new token names. Refresh the catalog-derived
	// strip names on every config reload so terminals never race a
	// catalog edit; rejected catalogs still carry declared names.
	if catalog, err := katacatalog.LoadCatalog(); err == nil || len(catalog.TokenEnvNames()) > 0 {
		s.UpdateCatalogStripEnvVars(catalog.TokenEnvNames())
	}

	// Resolve the new repo set against the boot-time registry. Repos
	// whose (platform, host) the registry never learned about cannot
	// reach a client without a restart; skip those for SetRepos but
	// keep them in s.cfg so the UI mirrors the file. A server built
	// without a syncer (embedded or test setups) still hot-reloads the
	// non-sync surfaces below, so the syncer is nil-guarded rather than
	// treated as a reload failure.
	var previous []ghclient.RepoRef
	if (*s.Syncer) != nil {
		previous = (*s.Syncer).TrackedRepos()
	}
	discoverCtx := ghclient.WithBackgroundDiscovery(ctx)
	var pauseUntil time.Time
	resolved, skipped := s.resolveReposForReload(discoverCtx, newCfg, previous, &pauseUntil)
	if len(skipped) > 0 {
		slog.Info(
			"config reload: skipping repos for unknown platform hosts",
			"path", (*s.CfgPath),
			"skipped", skipped,
		)
		restartRequired = true
	}
	if (*s.Syncer) != nil {
		(*s.Syncer).SetAirplaneMode(newCfg.AirplaneMode)
		if err := (*s.Syncer).SetReposWithContext(discoverCtx, resolved, true); err != nil {
			(*s.Syncer).SetAirplaneMode(previousAirplaneMode)
			return reject(fmt.Errorf("apply archive repository lifecycle: %w", err))
		}
		// A pass can start or finish while this reload applies the edit.
		syncing = syncing || (*s.Syncer).Syncing()
	}

	s.CfgMu.Lock()
	tmuxGraphicsChanged := (*s.Cfg).TerminalGraphicsEnabled() !=
		newCfg.TerminalGraphicsEnabled()
	newCfg.OnRefusedSave(s.reloadAfterRefusedSave)
	*(*s.Cfg) = CloneReloadedConfig(newCfg)
	if s.UpdateExternalContext != nil {
		s.UpdateExternalContext((*s.Cfg).ExternalContext)
	}
	nativeStacksPrevious := s.SwapGitHubNativeStackPreferenceLocked(
		newCfg.PullRequests.GitHubNativeStacksEnabled(),
	)
	s.RefreshRuntimeTargetsLocked()
	stripEnvVars := s.updateRuntimeStripEnvVarsLocked(newCfg)
	if (*s.Workspaces) != nil {
		(*s.Workspaces).UpdateTmuxStripEnvVars(stripEnvVars)
	}
	if (*s.PtyOwnerClient) != nil {
		(*s.PtyOwnerClient).UpdateStripEnvVars(stripEnvVars)
	}
	if (*s.Runtime) != nil {
		(*s.Runtime).UpdateStripEnvVars(stripEnvVars)
	}
	s.ApplyWorkspaceConfigLocked()
	s.ApplyFleetConfigLocked()
	s.ApplyKataConfigLocked()
	s.ApplyPullConfigLocked()
	s.ApplyIssueConfigLocked()
	s.CfgMu.Unlock()

	if (*s.Syncer) != nil {
		(*s.Syncer).SetBudgetLimit(newCfg.BudgetPerHour)
		(*s.Syncer).SetBranchActivityLimits(
			newCfg.BranchActivityRetention(),
			newCfg.Activity.DefaultBranchMaxCommits,
		)
		(*s.Syncer).SetWatchInterval(newCfg.ActivePRRefreshDuration())
		(*s.Syncer).SetActiveMRWindow(newCfg.ActivePRWindowDuration())
		(*s.Syncer).SetActiveMRRefreshPolicy(newCfg.ActivePRHotWindowDuration(), newCfg.ActivePRWarmRefreshDuration())
		if syncing {
			(*s.Syncer).SyncConfigAdditions(ctx, previous, resolved)
		}
	}

	s.scheduleReloadPauseRetry(pauseUntil)
	if tmuxGraphicsChanged {
		s.ApplyTmuxGraphics(ctx)
	}
	s.ApplyTmuxMouse(ctx)

	if (*s.DocsAPI) != nil {
		(*s.DocsAPI).ReplaceFolders(newCfg.DocFolders)
	}
	s.ReconcileGitHubNativeStackProjection(
		nativeStacksPrevious, newCfg.PullRequests.GitHubNativeStacksEnabled(),
	)
	if s.PruneGitHubTeamCache != nil {
		s.PruneGitHubTeamCache(ctx)
	}

	// Removing an exact entry from the TOML file must release its
	// hidden-from-UI preference just like the DELETE handler; otherwise a
	// glob can keep the repository tracked and filtered with no exact row
	// offering a "Show in UI" control.
	if err := s.ReconcileOrphanedRepoVisibility(ctx); err != nil {
		slog.Warn(
			"release orphaned hidden-from-UI preferences after config reload",
			"err", err,
		)
	}

	slog.Info(
		"config reload applied",
		"path", (*s.CfgPath),
		"repo_count", len(resolved),
		"restart_required", restartRequired,
	)
	return ConfigChangedEvent{Valid: true, RestartRequired: restartRequired}
}

// startCredentialedHosts adopts host bindings only after their clients start.
func (s *Handlers) startCredentialedHosts(ctx context.Context, cfg *config.Config) bool {
	if (*s.Syncer) == nil || cfg == nil {
		return false
	}
	needsRestart := false
	for _, pc := range cfg.Platforms {
		if _, err := (*s.Syncer).Registry().Provider(platform.Kind(pc.Type), pc.Host); err == nil {
			continue
		}
		if s.StartProviderHost == nil {
			if (*s.TokenSources) != nil {
				if src, ok := (*s.TokenSources).Get(tokenauth.Key{Platform: pc.Type, Host: pc.Host}); ok && src != nil {
					if _, err := src.Token(ctx); err == nil {
						needsRestart = true
					}
				}
			}
			continue
		}
		s.CfgMu.Lock()
		next := *s.BootCfgSnapshot
		adopted := next.AdoptProviderHost(cfg, pc.Type, pc.Host)
		s.CfgMu.Unlock()
		if !adopted {
			needsRestart = true
			continue
		}
		if err := s.StartProviderHost(ctx, cfg, pc.Type, pc.Host); err != nil {
			if !errors.Is(err, tokenauth.ErrMissingToken) {
				needsRestart = true
			}
			continue
		}
		if s.Clones != nil {
			s.Clones.SetAllowInsecureHTTP(pc.Type, pc.Host, pc.AllowInsecure)
		}
		s.CfgMu.Lock()
		s.BootCfgSnapshot.AdoptProviderHost(cfg, pc.Type, pc.Host)
		s.CfgMu.Unlock()
	}
	return needsRestart
}

func (s *Handlers) UpdateTokenSourcesForReload(cfg *config.Config) {
	if (*s.TokenSources) == nil || cfg == nil {
		return
	}
	// Split-auth topology is startup-bound: write rate trackers and
	// the dedicated write clients are wired in buildProviderStartup.
	// If a reload adds or removes a GitHub App for a host, applying
	// the new chain here would flip sync reads to or from the app
	// token immediately while mutation gating still consults the
	// boot-time tracker topology. Those hosts keep their boot chain
	// until the restart the reload already flags as required.
	frozenHosts := s.splitTopologyChangedHosts(cfg)
	if len(frozenHosts) > 0 {
		slog.Info(
			"config reload: github app split topology changed; keeping boot credential chains until restart",
			"hosts", slices.Sorted(maps.Keys(frozenHosts)),
		)
	}
	// Clone credentials live under host-level keys (tokenauth.CloneKey)
	// rather than the provider platform, but they carry the same chain
	// — including the app candidate — so a frozen host's clone source
	// must stay on the boot chain too, keyed by host alone.
	updateIfKnown := func(desc tokenauth.Descriptor) {
		if desc.Key.Platform == string(platform.KindGitHub) ||
			desc.Key == tokenauth.CloneKey(desc.Key.Host) {
			if _, frozen := frozenHosts[desc.Key.Host]; frozen {
				return
			}
		}
		if _, ok := (*s.TokenSources).Get(desc.Key); !ok {
			return
		}
		(*s.TokenSources).Upsert(desc)
	}
	bootRoutes := make(map[tokenauth.Key]tokenauth.Descriptor,
		len(s.BootCfgSnapshot.GitHubCredentialRoutes))
	for _, desc := range s.BootCfgSnapshot.GitHubCredentialRoutes {
		bootRoutes[desc.Key] = desc
	}
	for _, plan := range cfg.ProviderTokenSources() {
		desc := plan.Descriptor
		if boot, bounded := bootRoutes[desc.Key]; bounded &&
			desc.Key.Platform == string(platform.KindGitHub) &&
			desc.Key.Scope != "" && !desc.EqualSource(boot) {
			continue
		}
		updateIfKnown(desc)
	}
	// When a provider entry on a shared host loses or changes its token
	// the clone source follows the host's surviving effective chain
	// instead of staying pinned to whichever provider source startup
	// picked.
	for _, desc := range cfg.CloneTokenDescriptors() {
		updateIfKnown(desc)
	}
}

// splitTopologyChangedHosts returns the GitHub hosts whose split-auth
// classification under cfg differs from the boot snapshot — hosts
// that would gain or lose an active GitHub App chain if the reload
// were applied.
func (s *Handlers) splitTopologyChangedHosts(cfg *config.Config) map[string]struct{} {
	boot := make(map[string]struct{}, len(s.BootCfgSnapshot.GitHubAppSplitHosts))
	for _, host := range s.BootCfgSnapshot.GitHubAppSplitHosts {
		boot[host] = struct{}{}
	}
	next := make(map[string]struct{})
	for _, host := range githubAppSplitHosts(cfg) {
		next[host] = struct{}{}
	}
	changed := make(map[string]struct{})
	for host := range next {
		if _, ok := boot[host]; !ok {
			changed[host] = struct{}{}
		}
	}
	for host := range boot {
		if _, ok := next[host]; !ok {
			changed[host] = struct{}{}
		}
	}
	return changed
}

func (s *Handlers) ValidateReloadProviderTokenSources(
	ctx context.Context,
	cfg *config.Config,
) error {
	if (*s.TokenSources) == nil || cfg == nil {
		return nil
	}
	probes := (*s.TokenSources).NewProbeBatch()
	for _, plan := range cfg.ProviderTokenSources() {
		if !plan.Required {
			continue
		}
		desc := plan.Descriptor
		if plan.ArchiveOnly {
			// Archive-only routes deliberately have no ordinary PAT. Their
			// required credential is the independent archive App source.
			desc = plan.ArchiveDescriptor
		}
		if (*s.Syncer) != nil {
			registry := (*s.Syncer).Registry()
			if registry == nil {
				continue
			}
			if _, err := registry.Provider(
				platform.Kind(desc.Key.Platform), desc.Key.Host,
			); err != nil {
				continue
			}
		}
		if _, ok := (*s.TokenSources).Get(desc.Key); !ok {
			continue
		}
		tokenCtx := ctx
		if plan.GitHubOwner != "" {
			tokenCtx = tokenauth.WithGitHubOwner(tokenCtx, plan.GitHubOwner)
		}
		if _, err := probes.ProbeToken(tokenCtx, desc); err != nil {
			label := fmt.Sprintf("%s host %s", desc.Key.Platform, desc.Key.Host)
			if plan.GitHubOwner != "" {
				label = fmt.Sprintf("%s owner %s", label, plan.GitHubOwner)
			}
			return fmt.Errorf(
				"no token for %s via %s: %w", label, desc.DisplayString(), err,
			)
		}
	}
	return nil
}

func ValidateReloadCloneTokenSources(cfg *config.Config) error {
	return cfg.ValidateRepoTokenSourceConsistency()
}

func CloneReloadedConfig(in *config.Config) config.Config {
	if in == nil {
		return config.Config{}
	}
	out := *in
	out.AllowedHosts = slices.Clone(in.AllowedHosts)
	out.Repos = slices.Clone(in.Repos)
	out.RepoPresets = spokeapi.CloneRepoPresets(in.RepoPresets)
	out.PinnedFilters = slices.Clone(in.PinnedFilters)
	out.Platforms = slices.Clone(in.Platforms)
	out.GitHubOwnerTokens = slices.Clone(in.GitHubOwnerTokens)
	out.GitHubApps = slices.Clone(in.GitHubApps)
	for i := range out.GitHubApps {
		out.GitHubApps[i].SelectedRepos = slices.Clone(
			in.GitHubApps[i].SelectedRepos,
		)
	}
	out.Modes = spokeapi.CloneModeVisibility(in.Modes)
	out.Agents = spokeapi.CloneConfigAgents(in.Agents)
	out.ExternalContext = slices.Clone(in.ExternalContext)
	for i := range out.ExternalContext {
		out.ExternalContext[i].Command = slices.Clone(in.ExternalContext[i].Command)
	}
	out.Relays = config.CloneRelays(in.Relays)
	out.DocFolders = slices.Clone(in.DocFolders)
	out.Tmux.Command = slices.Clone(in.Tmux.Command)
	if in.Tmux.AgentSessions != nil {
		v := *in.Tmux.AgentSessions
		out.Tmux.AgentSessions = &v
	}
	out.Shell.Command = slices.Clone(in.Shell.Command)
	out.Fleet.Members = slices.Clone(in.Fleet.Members)
	out.Fleet.DeclaredSpokes = slices.Clone(in.Fleet.DeclaredSpokes)
	if in.Fleet.Hub != nil {
		hub := *in.Fleet.Hub
		out.Fleet.Hub = &hub
	}
	return out
}

// resolveReposForReload walks the reloaded repo list and asks the syncer
// (via the boot-time platform registry) whether each (provider, host)
// pair has a client. Known hosts are resolved into RepoRefs; unknown
// hosts are returned in the skipped slice with a "owner/name@host"
// display string for logging.
func (s *Handlers) resolveReposForReload(
	ctx context.Context,
	cfg *config.Config,
	previous []ghclient.RepoRef,
	pauseUntil *time.Time,
) ([]ghclient.RepoRef, []string) {
	if (*s.Syncer) == nil {
		return nil, nil
	}
	set := ghclient.NewExpandedRepoSet()
	skipped := make([]string, 0)

	for _, raw := range cfg.Repos {
		host := raw.PlatformHostOrDefault()
		kind := platform.Kind(raw.PlatformOrDefault())
		if _, err := (*s.Syncer).RepositoryReader(kind, host); err != nil {
			expanded := ghclient.FallbackConfiguredRepoRefs(previous, raw)
			ghclient.RegisterConfiguredRepoCredentialAliases((*s.Syncer).GitHubRouters(), raw, expanded)
			for _, repo := range expanded {
				if !repo.Key.IsZero() || slices.Contains(previous, repo) {
					set.Add(repo, false)
				}
			}
			skipped = append(skipped, fmt.Sprintf(
				"%s/%s@%s/%s",
				string(kind), host, raw.Owner, raw.Name,
			))
			continue
		}
		if cfg.AirplaneMode {
			expanded := ghclient.FallbackConfiguredRepoRefs(previous, raw)
			ghclient.RegisterConfiguredRepoCredentialAliases((*s.Syncer).GitHubRouters(), raw, expanded)
			for _, repo := range expanded {
				set.Add(repo, false)
			}
			continue
		}
		resolveCtx := ctx
		if kind == platform.KindGitHub &&
			cfg.ResolveGitHubArchiveTokenSource(raw).Key.Host != "" {
			resolveCtx = ghclient.WithArchiveSyncBudget(ctx)
		}
		_, expanded, err := ghclient.ResolveConfiguredRepoWithRegistry(
			resolveCtx, (*s.Syncer).SyncRegistry(), raw,
		)
		if err != nil {
			ghclient.EarlierBackgroundPause(pauseUntil, err)
			// Preserve cached references when resolution fails. Only
			// unpinned entries may fall back to an unverified route.
			slog.Warn(
				"config reload resolve repo failed; using fallback",
				"owner", raw.Owner,
				"name", raw.Name,
				"err", err,
			)
			expanded = ghclient.FallbackConfiguredRepoRefs(previous, raw)
		}
		ghclient.RegisterConfiguredRepoCredentialAliases((*s.Syncer).GitHubRouters(), raw, expanded)
		for _, repo := range expanded {
			set.Add(repo, err == nil)
		}
	}
	return set.Refs(), skipped
}

func (s *Handlers) scheduleReloadPauseRetry(until time.Time) {
	if until.IsZero() {
		return
	}
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if !s.retryAt.IsZero() {
		if until.Before(s.retryAt) {
			s.retryAt = until
			s.retryTimer.Reset(time.Until(until))
		}
		return
	}
	s.retryAt = until
	s.retryTimer = time.NewTimer(time.Until(until))
	s.RunBackground(s.retryReposAfterPause)
}

// RunPauseRetryNowForTesting fires the scheduled retry and returns the time it
// was due. The time is zero when no retry is scheduled.
func (s *Handlers) RunPauseRetryNowForTesting() time.Time {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if !s.retryAt.IsZero() {
		s.retryTimer.Reset(0)
	}
	return s.retryAt
}

func (s *Handlers) retryReposAfterPause(ctx context.Context) {
	s.retryMu.Lock()
	timer := s.retryTimer
	s.retryMu.Unlock()
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}
	s.retryMu.Lock()
	s.retryAt = time.Time{}
	s.retryMu.Unlock()
	var next time.Time
	err := s.InitializeProviderRepositories(ctx, func(ctx context.Context, cfg *config.Config) []ghclient.RepoRef {
		repos, _ := s.resolveReposForReload(ctx, cfg, (*s.Syncer).TrackedRepos(), &next)
		return repos
	})
	if err != nil {
		slog.Warn("retry config reload repositories", "err", err)
		return
	}
	s.scheduleReloadPauseRetry(next)
}

// sanitizeConfigError trims internal path prefixes from the error so the
// frontend payload does not leak the absolute config path on the user's
// machine. The path is already known to the operator from logs.
func SanitizeConfigError(err error, cfgPath string) string {
	msg := err.Error()
	if cfgPath != "" {
		msg = strings.ReplaceAll(msg, cfgPath, "config.toml")
	}
	return tokenauth.RedactKnownSecrets(msg)
}

// WithConfig runs fn with a copy of the current configuration while holding
// the reload lock, so settings saves and reloads wait until fn has read the
// configuration and published what it built from it.
func (s *Handlers) WithConfig(ctx context.Context, fn func(*config.Config) error) error {
	s.ConfigReloadMu.Lock()
	defer s.ConfigReloadMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.CfgMu.Lock()
	cfg := CloneReloadedConfig((*s.Cfg))
	s.CfgMu.Unlock()
	return fn(&cfg)
}

// InitializeProviderRepositories discovers the current configuration after HTTP
// readiness. Serialize with reloads and repository mutation handlers so startup
// cannot restore an older repo set.
func (s *Handlers) InitializeProviderRepositories(
	ctx context.Context,
	resolve func(context.Context, *config.Config) []ghclient.RepoRef,
) error {
	syncing := (*s.Syncer).Syncing()
	ctx = ghclient.WithBackgroundDiscovery(ctx)
	s.ConfigReloadMu.Lock()
	defer s.ConfigReloadMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.CfgMu.Lock()
	if (*s.Cfg) == nil || (*s.Syncer) == nil {
		s.CfgMu.Unlock()
		return nil
	}
	cfg := CloneReloadedConfig((*s.Cfg))
	s.CfgMu.Unlock()
	repos := resolve(ctx, &cfg)
	if err := ctx.Err(); err != nil {
		return err
	}
	previous := (*s.Syncer).TrackedRepos()
	if err := (*s.Syncer).SetReposWithContext(ctx, repos, false); err != nil {
		return err
	}
	if syncing || (*s.Syncer).Syncing() {
		(*s.Syncer).SyncConfigAdditions(ctx, previous, repos)
	}
	return nil
}
