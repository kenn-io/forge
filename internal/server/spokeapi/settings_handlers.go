package spokeapi

import (
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"go.kenn.io/forge/internal/config"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
)

type SettingsResponse struct {
	AirplaneMode  bool                            `json:"airplane_mode"`
	Repos         []ghclient.ConfiguredRepoStatus `json:"repos" nullable:"false"`
	RepoPresets   []config.RepoPreset             `json:"repo_presets" nullable:"false"`
	PinnedFilters []config.PinnedFilter           `json:"pinned_filters" nullable:"false"`
	Activity      config.Activity                 `json:"activity"`
	Detail        config.Detail                   `json:"detail"`
	Sync          SyncSettingsResponse            `json:"sync"`
	PullRequests  config.PullRequests             `json:"pull_requests"`
	Workspaces    WorkspaceSettingsResponse       `json:"workspaces"`
	Issues        config.Issues                   `json:"issues"`
	Notifications NotificationsSettingsResponse   `json:"notifications"`
	Terminal      config.Terminal                 `json:"terminal"`
	ACP           config.ACP                      `json:"acp"`
	Modes         config.ModeVisibility           `json:"modes,omitzero"`
	Agents        []config.Agent                  `json:"agents" nullable:"false"`
	QuickActions  []config.QuickAction            `json:"quick_actions" nullable:"false"`
	KataProjects  []config.KataProjectRepoMapping `json:"kata_projects" nullable:"false"`
	LaunchTargets []localruntime.LaunchTarget     `json:"launch_targets,omitempty"`
	Fleet         FleetSettingsResponse           `json:"fleet"`
	MCP           McpSettingsResponse             `json:"mcp"`
	Mobile        MobileConnectionResponse        `json:"mobile"`
	Roborev       RoborevSettingsResponse         `json:"roborev"`
	// SearchByMeaningRestartRequired is true after a search by meaning change
	// until Forge restarts.
	SearchByMeaningRestartRequired bool `json:"search_by_meaning_restart_required,omitempty" doc:"Whether a search by meaning change waits for a restart."`
	// ProviderSettingsLoaded is false on a spoke whose response lacks the hub's
	// settings; its hub-owned fields then hold spoke-local values.
	ProviderSettingsLoaded bool `json:"provider_settings_loaded" doc:"Whether hub-owned fields (repositories, presets, activity, detail, sync, pull requests, issues, notifications) hold the effective values. False on a spoke when the hub's settings were not loaded; those fields cannot be edited until they are."`
}

type WorkspaceSettingsResponse struct {
	config.Workspaces
	IssueBranchStyle string `json:"issue_branch_style" enum:"slug,bare"`
}

// SyncSettingsResponse reports the configured hourly sync ceiling, or none while
// each provider uses its default. The schema bounds mirror config.MinSyncBudgetPerHour and config.MaxSyncBudgetPerHour so
// the UI can reject an out-of-range value before sending it.
type SyncSettingsResponse struct {
	Interval        string `json:"interval"`
	RestartRequired bool   `json:"restart_required"`
	BudgetPerHour   int    `json:"budget_per_hour,omitempty" minimum:"50" maximum:"15000"`
}

type NotificationsSettingsResponse struct {
	Mode            string `json:"mode" enum:"on,slower,off"`
	RestartRequired bool   `json:"restart_required"`
}

type McpSettingsResponse struct {
	Enabled            bool   `json:"enabled"`
	Port               int    `json:"port,omitempty"`
	DiffCacheMB        int    `json:"diff_cache_mb,omitempty"`
	RestartRequired    bool   `json:"restart_required"`
	ActiveURL          string `json:"active_url,omitempty"`
	ActiveRequiresAuth bool   `json:"active_requires_auth"`
}

// MobileConnectionResponse tells the Settings page what to offer the Android
// app's connect QR code. It never carries the API token.
type MobileConnectionResponse struct {
	ServerURLs     []string `json:"server_urls" nullable:"false" doc:"Non-loopback URLs, including the base path, that a phone may use to reach this server, best guess first. Derived from the fleet base URL, allowed_hosts, and the bind address; the user can correct them."`
	RequireAuth    bool     `json:"require_auth" doc:"Whether the running server requires an API token or another credential."`
	TailscaleServe bool     `json:"tailscale_serve" doc:"Whether Tailscale Serve users are authorized without a token."`
}

// MobileServerURLs lists the URLs a phone may use to reach this server, best
// guess first: the fleet base URL, then each non-loopback allowed host, then a
// specific non-loopback bind address. An allowed host on a loopback-bound
// server is reached through a proxy such as Tailscale Serve, so it is
// offered as HTTPS; otherwise it is offered as HTTP.
func MobileServerURLs(
	bindHost string, port int, basePath string, allowedHosts []config.HostKey, fleetBaseURL string,
) []string {
	suffix := strings.TrimSuffix(basePath, "/")
	urls := []string{}
	add := func(origin string) {
		if full := origin + suffix; !slices.Contains(urls, full) {
			urls = append(urls, full)
		}
	}
	loopback := func(host string) bool {
		return config.IsLoopbackHostname(strings.Trim(host, "[]"))
	}
	if parsed, err := url.Parse(fleetBaseURL); err == nil &&
		(parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" && !loopback(parsed.Hostname()) {
		add(parsed.Scheme + "://" + parsed.Host)
	}
	bindPort := strconv.Itoa(port)
	proxied := loopback(bindHost)
	for _, key := range allowedHosts {
		if loopback(key.Host) {
			continue
		}
		// Host validation matches the configured authority exactly, so keep it.
		if proxied {
			add("https://" + key.String())
		} else {
			add("http://" + key.String())
		}
	}
	if ip := net.ParseIP(bindHost); !proxied && bindHost != "" && (ip == nil || !ip.IsUnspecified()) {
		add("http://" + net.JoinHostPort(bindHost, bindPort))
	}
	return urls
}

type RoborevSettingsResponse struct {
	InitManagedClones bool `json:"init_managed_clones"`
}

type UpdateSettingsRequest struct {
	AirplaneMode  *bool                            `json:"airplane_mode,omitempty"`
	PinnedFilters *[]config.PinnedFilter           `json:"pinned_filters,omitzero"`
	Activity      *config.Activity                 `json:"activity,omitempty"`
	Detail        *config.Detail                   `json:"detail,omitempty"`
	Notifications *NotificationsSettingsUpdate     `json:"notifications,omitempty"`
	Sync          *SyncSettingsUpdate              `json:"sync,omitempty"`
	PullRequests  *config.PullRequests             `json:"pull_requests,omitempty"`
	Workspaces    *WorkspaceSettingsUpdate         `json:"workspaces,omitempty"`
	Issues        *config.Issues                   `json:"issues,omitempty"`
	Terminal      *config.Terminal                 `json:"terminal,omitempty"`
	ACP           *ACPSettingsUpdate               `json:"acp,omitempty"`
	Modes         *config.ModeVisibility           `json:"modes,omitempty"`
	Agents        *[]config.Agent                  `json:"agents,omitempty"`
	QuickActions  *[]config.QuickAction            `json:"quick_actions,omitempty"`
	KataProjects  *[]config.KataProjectRepoMapping `json:"kata_projects,omitempty"`
	MCP           *McpSettingsUpdate               `json:"mcp,omitempty"`
	Roborev       *RoborevSettingsUpdate           `json:"roborev,omitempty"`
}

type ACPSettingsUpdate struct {
	FontFamily *string `json:"font_family,omitempty"`
	FontSize   *int    `json:"font_size,omitempty" minimum:"8" maximum:"32"`
}

type WorkspaceSettingsUpdate struct {
	IdleRuntimeStopHours   *int    `json:"idle_runtime_stop_hours,omitempty" minimum:"0" maximum:"720"`
	AdoptExternalAgents    *bool   `json:"adopt_external_agents,omitempty"`
	IssueBranchStyle       *string `json:"issue_branch_style,omitempty" enum:"slug,bare"`
	DefaultExecutionTarget *string `json:"default_execution_target,omitempty"`
	ShowAgentStatusInLists *bool   `json:"show_agent_status_in_lists,omitempty"`
	AutoAssignOnCreate     *bool   `json:"auto_assign_on_create,omitempty"`
	DefaultSidebarView     *string `json:"default_sidebar_view,omitempty" enum:"diff,item"`
	DetailSessionPlacement *string `json:"detail_session_placement,omitempty" enum:"bottom,right,left,top,tab"`
}

type NotificationsSettingsUpdate struct {
	Mode *string `json:"mode,omitempty" enum:"on,slower,off"`
}

type PinnedFiltersSettingsUpdate struct {
	Items []config.PinnedFilter `json:"items" nullable:"false"`
}

type SyncSettingsUpdate struct {
	BranchRetentionDays *int    `json:"branch_retention_days,omitempty" enum:"30,90,180,365"`
	Interval            *string `json:"interval,omitempty" enum:"1m,5m,15m,30m,1h"`
	BudgetPerHour       *int    `json:"budget_per_hour,omitempty" minimum:"50" maximum:"15000"`
}

type McpSettingsUpdate struct {
	Enabled     *bool `json:"enabled,omitempty"`
	Port        *int  `json:"port,omitempty"`
	DiffCacheMB *int  `json:"diff_cache_mb,omitempty"`
}

type RoborevSettingsUpdate struct {
	InitManagedClones *bool `json:"init_managed_clones,omitempty"`
}

func TrackedRepoPath(repo ghclient.RepoRef) string {
	if strings.TrimSpace(repo.RepoPath) != "" {
		return strings.TrimSpace(repo.RepoPath)
	}
	return repo.Owner + "/" + repo.Name
}

func RepoProvider(repo ghclient.RepoRef) string {
	provider := string(repo.Platform)
	if provider == "" {
		return "github"
	}
	return strings.ToLower(provider)
}

func TrackedRepoHost(repo ghclient.RepoRef) string {
	host := strings.TrimSpace(repo.PlatformHost)
	if host != "" {
		return strings.ToLower(host)
	}
	if defaultHost, ok := platform.DefaultHost(platform.Kind(RepoProvider(repo))); ok {
		return defaultHost
	}
	return ""
}

func TrackedRepoKey(repo ghclient.RepoRef) string {
	return RepoProvider(repo) + "\x00" +
		TrackedRepoHost(repo) + "\x00" +
		strings.ToLower(strings.Trim(TrackedRepoPath(repo), "/ "))
}

func SamePlatformHost(left, right string) bool {
	if left == "" {
		left = "github.com"
	}
	if right == "" {
		right = "github.com"
	}
	return strings.EqualFold(left, right)
}

func (s *SettingsResponse) ApplyProviderSettings(provider SettingsResponse) {
	localRepos := s.Repos
	s.Repos = provider.Repos
	for i := range s.Repos {
		for _, local := range localRepos {
			if !s.Repos[i].Key.IsZero() &&
				s.Repos[i].Key == local.Key &&
				strings.EqualFold(s.Repos[i].Provider, local.Provider) &&
				SamePlatformHost(s.Repos[i].PlatformHost, local.PlatformHost) {
				s.Repos[i].WorktreeBasePath = local.WorktreeBasePath
				break
			}
		}
	}
	s.RepoPresets = provider.RepoPresets
	s.PinnedFilters = provider.PinnedFilters
	s.Activity = provider.Activity
	s.Detail = provider.Detail
	s.Sync = provider.Sync
	s.PullRequests = provider.PullRequests
	s.Issues = provider.Issues
	s.Notifications = provider.Notifications
}

func CloneRepoPresets(presets []config.RepoPreset) []config.RepoPreset {
	if presets == nil {
		return nil
	}
	out := slices.Clone(presets)
	for i := range out {
		out[i].Repos = slices.Clone(out[i].Repos)
	}
	return out
}

func CloneModeVisibility(modes config.ModeVisibility) config.ModeVisibility {
	out := modes
	if modes.Activity != nil {
		v := *modes.Activity
		out.Activity = &v
	}
	if modes.Repos != nil {
		v := *modes.Repos
		out.Repos = &v
	}
	if modes.Docs != nil {
		v := *modes.Docs
		out.Docs = &v
	}
	if modes.Actions != nil {
		v := *modes.Actions
		out.Actions = &v
	}
	if modes.Pulls != nil {
		v := *modes.Pulls
		out.Pulls = &v
	}
	if modes.Issues != nil {
		v := *modes.Issues
		out.Issues = &v
	}
	if modes.Workspaces != nil {
		v := *modes.Workspaces
		out.Workspaces = &v
	}
	return out
}

func CloneConfigAgents(agents []config.Agent) []config.Agent {
	if agents == nil {
		return []config.Agent{}
	}
	cloned := make([]config.Agent, len(agents))
	for i, agent := range agents {
		cloned[i] = agent
		cloned[i].Command = slices.Clone(agent.Command)
		cloned[i].Env = maps.Clone(agent.Env)
	}
	return cloned
}
