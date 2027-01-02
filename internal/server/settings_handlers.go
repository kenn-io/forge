package server

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/federationauth"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/repoapi"
	"go.kenn.io/forge/internal/server/settingsapi"
	"go.kenn.io/forge/internal/server/spokeapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
	"go.kenn.io/kit/fsname"
)

// buildLocalSettingsResponse builds the settings response from in-memory
// state (syncer tracked repos) plus the hidden-from-UI preferences persisted
// in SQLite, without calling the provider.
func (s *Server) buildLocalSettingsResponse(
	ctx context.Context,
) (spokeapi.SettingsResponse, error) {
	s.cfgMu.Lock()
	airplaneMode := s.cfg.AirplaneMode
	repos := slices.Clone(s.cfg.Repos)
	repoPresets := spokeapi.CloneRepoPresets(s.cfg.RepoPresets)
	if repoPresets == nil {
		repoPresets = []config.RepoPreset{}
	}
	pinnedFilters := append([]config.PinnedFilter{}, s.cfg.PinnedFilters...)
	activity := s.cfg.Activity
	detail := s.cfg.Detail
	syncSettings := spokeapi.SyncSettingsResponse{BudgetPerHour: s.cfg.SyncBudgetPerHour, Interval: s.cfg.SyncInterval, RestartRequired: s.cfg.SyncInterval != s.bootCfgSnapshot.SyncInterval}
	pullRequests := s.cfg.PullRequests
	workspaces := spokeapi.WorkspaceSettingsResponse{Workspaces: s.cfg.Workspaces, IssueBranchStyle: s.cfg.IssueWorkspaceBranchStyle}
	issues := s.cfg.Issues
	terminal := s.cfg.Terminal
	terminal.Backend = s.cfg.TerminalBackend()
	acp := s.cfg.ACP
	modes := spokeapi.CloneModeVisibility(s.cfg.Modes).WithDefaults()
	agents := spokeapi.CloneConfigAgents(s.cfg.Agents)
	quickActions := settingsapi.CloneQuickActions(s.cfg.QuickActions)
	kataProjects := slices.Clone(s.cfg.KataProjects)
	mcp := s.cfg.MCP
	mcpEnabled := s.cfg.MCPEnabled()
	mcpURL := s.cfg.MCPURL()
	roborev := s.cfg.Roborev
	if kataProjects == nil {
		// kata_projects is a required non-null array in the API schema, so a
		// nil clone (the default, no-mappings case) must serialize as [] rather
		// than null.
		kataProjects = []config.KataProjectRepoMapping{}
	}
	tmuxCommand := s.cfg.TmuxCommand()
	notificationSettings := spokeapi.NotificationsSettingsResponse{Mode: s.cfg.Notifications.Mode(), RestartRequired: s.cfg.NotificationPollingEnabled() != s.bootCfgSnapshot.NotificationPollingEnabled || s.cfg.Notifications.SyncInterval != s.bootCfgSnapshot.NotificationSyncInterval}
	fleetSettings := s.settingsapi.BuildFleetSettingsResponseLocked()
	s.cfgMu.Unlock()
	// Always report the boot policy, even if the file has a pending edit.
	workspaces.Enabled = nil
	var launchTargets []localruntime.LaunchTarget
	if s.bootCfgSnapshot.WorkspacesDisabled {
		workspaces.Enabled = new(false)
		workspaces.DefaultExecutionTarget = ""
		workspaces.ShowAgentStatusInLists = false
		modes.Workspaces = new(false)
		agents = []config.Agent{}
		quickActions = []config.QuickAction{}
	} else {
		launchTargets = localruntime.ResolveLaunchTargets(agents, tmuxCommand, nil)
		localruntime.ApplyT3CodeAvailability(launchTargets, s.t3Code.CheckAvailable)
	}
	if launchTargets == nil {
		launchTargets = []localruntime.LaunchTarget{}
	}

	hiddenSet, err := s.settingsapi.HiddenRepoCorrelationSet(ctx)
	if err != nil {
		return spokeapi.SettingsResponse{}, err
	}
	var tracked []ghclient.RepoRef
	if s.syncer != nil {
		tracked = s.syncer.TrackedRepos()
	}
	configured := make(
		[]ghclient.ConfiguredRepoStatus, len(repos),
	)
	for i, raw := range repos {
		repoKey, trackedRepoPath, repoPrivate, err := s.settingsapi.ConfiguredRepoProjection(
			ctx, raw, tracked,
		)
		if err != nil {
			return spokeapi.SettingsResponse{}, err
		}
		hiddenFromUI, err := s.settingsapi.ConfigEntryHidden(ctx, raw, tracked, hiddenSet)
		if err != nil {
			return spokeapi.SettingsResponse{}, err
		}
		caps := s.repoResolver.Capabilities(
			platform.Kind(raw.PlatformOrDefault()), raw.PlatformHostOrDefault(),
		)
		configured[i] = ghclient.ConfiguredRepoStatus{
			Provider:          raw.PlatformOrDefault(),
			PlatformHost:      raw.PlatformHostOrDefault(),
			Key:               repoKey,
			Owner:             raw.Owner,
			Name:              raw.Name,
			RepoPath:          settingsapi.ConfigRepoPath(raw),
			Private:           repoPrivate,
			TrackedRepoPath:   trackedRepoPath,
			WorktreeBasePath:  raw.WorktreeBasePath,
			IsGlob:            raw.HasNameGlob(),
			MatchedRepoCount:  settingsapi.MatchedRepoCount(raw, tracked),
			HiddenFromUI:      hiddenFromUI,
			IssuePRReferences: caps.ReadIssuePRReferences,
		}
	}
	return spokeapi.SettingsResponse{
		AirplaneMode:  airplaneMode,
		Repos:         configured,
		RepoPresets:   repoPresets,
		PinnedFilters: pinnedFilters,
		Activity:      activity,
		Detail:        detail,
		Sync:          syncSettings,
		PullRequests:  pullRequests,
		Workspaces:    workspaces,
		Issues:        issues,
		Notifications: notificationSettings,
		Terminal:      terminal,
		ACP:           acp,
		Modes:         modes,
		Agents:        agents,
		QuickActions:  quickActions,
		KataProjects:  kataProjects,
		LaunchTargets: launchTargets,
		Fleet:         fleetSettings,
		MCP: spokeapi.McpSettingsResponse{
			Enabled:            mcpEnabled,
			Port:               mcp.Port,
			DiffCacheMB:        mcp.DiffCacheMB,
			RestartRequired:    !reflect.DeepEqual(mcp, s.bootCfgSnapshot.MCP) || mcpURL != s.options.MCPURL,
			ActiveURL:          s.options.MCPURL,
			ActiveRequiresAuth: s.bootCfgSnapshot.RequireAuth,
		},
		// The running server's listener, host allowlist, and auth are startup-bound.
		Mobile: spokeapi.MobileConnectionResponse{
			ServerURLs: spokeapi.MobileServerURLs(
				s.bootCfgSnapshot.Host, s.bootCfgSnapshot.Port, s.bootCfgSnapshot.BasePath,
				s.bootCfgSnapshot.AllowedHosts, s.bootCfgSnapshot.FleetBaseURL,
			),
			RequireAuth:    s.bootCfgSnapshot.RequireAuth,
			TailscaleServe: s.bootCfgSnapshot.TailscaleServe.Enabled,
		},
		Roborev: spokeapi.RoborevSettingsResponse{
			InitManagedClones: roborev.InitManagedClones,
		},
	}, nil
}

func (s *Server) getSettings(
	ctx context.Context, _ *struct{},
) (*settingsapi.GetSettingsOutput, error) {
	if s.cfg == nil {
		return nil, httpapi.NotFound(httpapi.CodeSettingsUnavailable, "settings not available", nil)
	}
	if s.providerSource != nil && !s.streamapi.FederationEnabled() {
		return s.settingsOutputResponseWithProvider(ctx, nil)
	}

	return s.settingsOutputResponse(ctx)
}

func (s *Server) getLocalSettings(
	ctx context.Context, _ *struct{},
) (*settingsapi.SettingsOutput, error) {
	if s.cfg == nil {
		return nil, httpapi.NotFound(httpapi.CodeSettingsUnavailable, "settings not available", nil)
	}
	return s.settingsOutputResponseWithProvider(ctx, nil)
}

func (s *Server) mutateRepoPresets(
	ctx context.Context,
	mutate func([]config.RepoPreset) ([]config.RepoPreset, error),
) (*settingsapi.SettingsOutput, error) {
	if s.cfgPath == "" {
		return nil, httpapi.NotFound(httpapi.CodeSettingsUnavailable, "settings not available", nil)
	}
	s.configReloadMu.Lock()
	defer s.configReloadMu.Unlock()
	s.cfgMu.Lock()
	candidate := configreload.CloneReloadedConfig(s.cfg)
	next, err := mutate(spokeapi.CloneRepoPresets(candidate.RepoPresets))
	if err != nil {
		s.cfgMu.Unlock()
		return nil, err
	}
	candidate.RepoPresets = next
	if err := candidate.Validate(); err != nil {
		s.cfgMu.Unlock()
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), nil)
	}
	if err := candidate.Save(s.cfgPath); err != nil {
		s.cfgMu.Unlock()
		return nil, httpapi.SaveConfigProblem(err)
	}
	s.cfg.RepoPresets = spokeapi.CloneRepoPresets(candidate.RepoPresets)
	s.cfgMu.Unlock()
	return s.settingsOutputResponse(ctx)
}

// SetProviderAccountConnector supplies validation and late host startup.
func (s *Server) SetProviderAccountConnector(validate func(ctx context.Context, cfg *config.Config, kind, host, owner, token string) (string, error), start func(context.Context, *config.Config, string, string) error) {
	s.providerAccountValidate = validate
	s.configreload.StartProviderHost = start
}

func (s *Server) validateProviderAccount(ctx context.Context, kind, host, owner, token string) (string, error) {
	if s.providerAccountValidate == nil {
		return "", httpapi.ServiceUnavailable("provider connection is unavailable")
	}
	s.cfgMu.Lock()
	cfg := configreload.CloneReloadedConfig(s.cfg)
	s.cfgMu.Unlock()
	return s.providerAccountValidate(ctx, &cfg, kind, host, owner, token)
}

func (s *Server) connectProviderAccount(ctx context.Context, kind, host, owner, tokenPath string) (bool, error) {
	if s.cfgPath == "" || s.configreload.StartProviderHost == nil {
		return false, httpapi.NotFound(httpapi.CodeSettingsUnavailable, "settings not available", nil)
	}
	s.cfgMu.Lock()
	previous := configreload.CloneReloadedConfig(s.cfg)
	candidate := configreload.CloneReloadedConfig(s.cfg)
	if owner == "" {
		candidate.SetPlatformTokenFile(kind, host, tokenPath)
	} else {
		candidate.SetGitHubOwnerTokenFile(owner, tokenPath)
	}
	err := candidate.Validate()
	if err == nil {
		err = candidate.Save(s.cfgPath)
	}
	s.cfgMu.Unlock()
	if unloaded, ok := errors.AsType[*config.UnloadedEditsError](err); ok {
		return false, httpapi.SaveConfigProblem(unloaded)
	}
	if err != nil {
		return false, httpapi.Internal("save provider settings")
	}
	event := s.configreload.HandleAccountSavedLocked()
	if !event.Valid {
		if err := previous.Save(s.cfgPath); err != nil {
			return false, httpapi.Internal("restore provider settings")
		}
		return false, httpapi.BadRequest(httpapi.CodeBadRequest, event.Error, nil)
	}
	s.toolingStatus.Invalidate()
	// The routed write-credential cache key can't tell the new identity from the old one.
	s.writeCredProbeMu.Lock()
	clear(s.writeCredProbes)
	s.writeCredProbeMu.Unlock()
	s.authapi.InvalidateAuthenticatedViewerLogins(platform.Kind(kind), host)
	if owner != "" {
		// A running route is bound to its startup GitHub user, and this
		// token may belong to another one.
		return true, nil
	}
	// Other pending restarts (event.RestartRequired) do not stop this host's
	// token from taking effect, so scope the answer to the host's own wiring.
	restartRequired := s.ProviderHostRestartRequired(&candidate, kind, host)
	if s.syncer == nil {
		return restartRequired, nil
	}
	if kind == string(platform.KindGitHub) {
		ref := ghclient.RepoRef{Platform: platform.KindGitHub, PlatformHost: host}
		if !s.syncer.HasGitHubRouter(ref) {
			return true, nil
		}
		_, bound := s.syncer.WriteIdentityForRepo(ref)
		return restartRequired || !bound, nil
	}
	if s.syncer.Registry() != nil {
		_, startErr := s.syncer.Registry().Provider(platform.Kind(kind), host)
		restartRequired = restartRequired || startErr != nil
	}
	return restartRequired, nil
}

func (s *Server) createRepoPreset(
	ctx context.Context, input *settingsapi.CreateRepoPresetInput,
) (*settingsapi.SettingsOutput, error) {
	return s.mutateRepoPresets(ctx, func(presets []config.RepoPreset) ([]config.RepoPreset, error) {
		for _, preset := range presets {
			if strings.EqualFold(preset.Name, input.Body.Name) {
				return nil, httpapi.Conflict(httpapi.CodeConflict, "repository preset already exists", nil)
			}
		}
		return append(presets, input.Body), nil
	})
}

func (s *Server) updateRepoPreset(
	ctx context.Context, input *settingsapi.UpdateRepoPresetInput,
) (*settingsapi.SettingsOutput, error) {
	return s.mutateRepoPresets(ctx, func(presets []config.RepoPreset) ([]config.RepoPreset, error) {
		for i := range presets {
			if strings.EqualFold(presets[i].Name, input.Name) {
				presets[i].Repos = slices.Clone(input.Body.Repos)
				return presets, nil
			}
		}
		return nil, httpapi.NotFound(httpapi.CodeNotFound, "repository preset not found", nil)
	})
}

func (s *Server) deleteRepoPreset(
	ctx context.Context, input *settingsapi.DeleteRepoPresetInput,
) (*settingsapi.SettingsOutput, error) {
	return s.mutateRepoPresets(ctx, func(presets []config.RepoPreset) ([]config.RepoPreset, error) {
		for i := range presets {
			if strings.EqualFold(presets[i].Name, input.Name) {
				return append(presets[:i], presets[i+1:]...), nil
			}
		}
		return nil, httpapi.NotFound(httpapi.CodeNotFound, "repository preset not found", nil)
	})
}

// settingsOutputResponse wraps buildLocalSettingsResponse for handlers that
// answer with the full settings payload.
func (s *Server) settingsOutputResponse(
	ctx context.Context,
) (*settingsapi.SettingsOutput, error) {
	provider, err := s.settingsapi.FetchProviderSettings(ctx)
	if err != nil {
		return nil, err
	}
	return s.settingsOutputResponseWithProvider(ctx, provider)
}

func (s *Server) settingsOutputResponseWithProvider(
	ctx context.Context, provider *spokeapi.ProviderSettingsProjection,
) (*settingsapi.SettingsOutput, error) {
	body, err := s.buildLocalSettingsResponse(ctx)
	if err != nil {
		return nil, httpapi.Internal(err.Error())
	}
	if provider != nil {
		body.ApplyProviderSettings(provider.Settings)
	}
	body.ProviderSettingsLoaded = s.providerSource == nil || provider != nil
	return &settingsapi.SettingsOutput{Body: body}, nil
}

func (s *Server) updateSettings(
	ctx context.Context, input *settingsapi.UpdateSettingsInput,
) (*settingsapi.SettingsOutput, error) {
	if _, federationRequest := federationauth.PrincipalFromContext(ctx); federationRequest {
		providerUpdate, localUpdate := settingsapi.SplitSettingsUpdate(input.Body)
		if settingsapi.HasSettingsUpdate(localUpdate) {
			return nil, httpapi.Forbidden(
				"federation credentials cannot change hub-local settings",
				map[string]any{"reason": "nodeLocalSettings"},
			)
		}
		return s.updateLocalSettings(ctx, &settingsapi.UpdateSettingsInput{Body: providerUpdate})
	}
	if s.providerSource == nil {
		return s.updateLocalSettings(ctx, input)
	}
	providerUpdate, localUpdate := settingsapi.SplitSettingsUpdate(input.Body)
	providerChanged := settingsapi.HasSettingsUpdate(providerUpdate)
	localChanged := settingsapi.HasSettingsUpdate(localUpdate)
	if providerChanged && localChanged {
		return nil, httpapi.BadRequest(
			httpapi.CodeValidationError,
			"a spoke settings update cannot mix hub-owned and spoke-owned fields",
			map[string]any{"reason": "mixedSettingsOwnership"},
		)
	}
	if providerChanged {
		if _, err := s.providerSource.UpdateSettings(ctx, providerUpdate); err != nil {
			return nil, err
		}
	}
	if localChanged {
		return s.updateLocalSettings(ctx, &settingsapi.UpdateSettingsInput{Body: localUpdate})
	}
	return s.settingsOutputResponse(ctx)
}

func (s *Server) updateLocalSettings(
	ctx context.Context, input *settingsapi.UpdateSettingsInput,
) (*settingsapi.SettingsOutput, error) {
	if err := s.commitLocalSettings(ctx, input); err != nil {
		return nil, err
	}
	// A spoke's hub-owned fields are optional here: the local change is already
	// committed, so a slow or unavailable hub must not delay or fail the response.
	s.cfgMu.Lock()
	fleet := s.cfg.Fleet
	s.cfgMu.Unlock()
	providerContext, cancel := context.WithTimeout(ctx, fleet.PeerTimeoutOrDefault())
	defer cancel()
	provider, err := s.settingsapi.FetchProviderSettings(providerContext)
	if err != nil {
		slog.Warn("load hub settings after spoke-local settings save", "err", err)
		provider = nil
	}
	return s.settingsOutputResponseWithProvider(ctx, provider)
}

func (s *Server) commitLocalSettings(
	ctx context.Context, input *settingsapi.UpdateSettingsInput,
) error {
	if s.cfgPath == "" {
		return httpapi.NotFound(httpapi.CodeSettingsUnavailable, "settings not available", nil)
	}
	if s.bootCfgSnapshot.WorkspacesDisabled {
		update := input.Body
		if update.Workspaces != nil || update.Agents != nil || update.QuickActions != nil ||
			update.Terminal != nil || update.ACP != nil || update.Roborev != nil || update.KataProjects != nil {
			return httpapi.Forbidden("workspaces are disabled on this host", nil)
		}
	}
	if workspaces := input.Body.Workspaces; workspaces != nil && workspaces.DefaultExecutionTarget != nil {
		target, err := config.NormalizeDefaultExecutionTarget(*workspaces.DefaultExecutionTarget)
		if err != nil {
			return httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), nil)
		}
		workspaces.DefaultExecutionTarget = &target
	}

	if err := s.checkRexBeforeSwitch(ctx, input.Body.Terminal); err != nil {
		return err
	}

	s.configReloadMu.Lock()
	defer s.configReloadMu.Unlock()
	s.cfgMu.Lock()
	if activity := input.Body.Activity; activity != nil && activity.DefaultBranchRetentionDays != 0 && activity.DefaultBranchRetentionDays != s.cfg.Activity.DefaultBranchRetentionDays {
		s.cfgMu.Unlock()
		return httpapi.BadRequest(httpapi.CodeBadRequest, "change retention through sync.branch_retention_days", nil)
	}
	prevAirplaneMode := s.cfg.AirplaneMode
	prevPinnedFilters := slices.Clone(s.cfg.PinnedFilters)
	prevActivity := s.cfg.Activity
	prevDetail := s.cfg.Detail
	prevSyncBudgetPerHour := s.cfg.SyncBudgetPerHour
	prevSyncInterval := s.cfg.SyncInterval
	prevNotifications := s.cfg.Notifications
	prevIssueBranchStyle := s.cfg.IssueWorkspaceBranchStyle
	prevPullRequests := s.cfg.PullRequests
	prevWorkspaces := s.cfg.Workspaces
	prevIssues := s.cfg.Issues
	prevTerminal := s.cfg.Terminal
	prevACP := s.cfg.ACP
	prevModes := spokeapi.CloneModeVisibility(s.cfg.Modes)
	prevAgents := spokeapi.CloneConfigAgents(s.cfg.Agents)
	prevQuickActions := settingsapi.CloneQuickActions(s.cfg.QuickActions)
	prevKataProjects := slices.Clone(s.cfg.KataProjects)
	prevMCP := s.cfg.MCP
	prevRoborev := s.cfg.Roborev
	if input.Body.AirplaneMode != nil {
		s.cfg.AirplaneMode = *input.Body.AirplaneMode
	}
	if input.Body.PinnedFilters != nil {
		s.cfg.PinnedFilters = slices.Clone(*input.Body.PinnedFilters)
	}
	if input.Body.Activity != nil {
		s.cfg.Activity = activitySettings(*input.Body.Activity, s.cfg.Activity.DefaultBranchRetentionDays)
	}
	if input.Body.Detail != nil {
		s.cfg.Detail = *input.Body.Detail
	}
	if input.Body.Sync != nil && input.Body.Sync.BudgetPerHour != nil {
		s.cfg.SyncBudgetPerHour = *input.Body.Sync.BudgetPerHour
	}
	if input.Body.Sync != nil {
		if input.Body.Sync.BranchRetentionDays != nil {
			s.cfg.Activity.DefaultBranchRetentionDays = *input.Body.Sync.BranchRetentionDays
		}
		if input.Body.Sync.Interval != nil {
			s.cfg.SyncInterval = *input.Body.Sync.Interval
		}
	}
	if input.Body.Notifications != nil && input.Body.Notifications.Mode != nil {
		s.cfg.Notifications.SetMode(*input.Body.Notifications.Mode)
	}
	if input.Body.PullRequests != nil {
		s.cfg.PullRequests = *input.Body.PullRequests
	}
	if input.Body.Workspaces != nil {
		if input.Body.Workspaces.IdleRuntimeStopHours != nil {
			s.cfg.Workspaces.IdleRuntimeStopHours = *input.Body.Workspaces.IdleRuntimeStopHours
		}
		if input.Body.Workspaces.AdoptExternalAgents != nil {
			s.cfg.Workspaces.AdoptExternalAgents = *input.Body.Workspaces.AdoptExternalAgents
		}
		if input.Body.Workspaces.IssueBranchStyle != nil {
			s.cfg.IssueWorkspaceBranchStyle = *input.Body.Workspaces.IssueBranchStyle
		}
		if input.Body.Workspaces.DefaultExecutionTarget != nil {
			s.cfg.Workspaces.DefaultExecutionTarget = *input.Body.Workspaces.DefaultExecutionTarget
		}
		if input.Body.Workspaces.AutoAssignOnCreate != nil {
			s.cfg.Workspaces.AutoAssignOnCreate = *input.Body.Workspaces.AutoAssignOnCreate
		}
		if input.Body.Workspaces.ShowAgentStatusInLists != nil {
			s.cfg.Workspaces.ShowAgentStatusInLists = *input.Body.Workspaces.ShowAgentStatusInLists
		}
		if input.Body.Workspaces.DefaultSidebarView != nil {
			s.cfg.Workspaces.DefaultSidebarView = *input.Body.Workspaces.DefaultSidebarView
		}
		if input.Body.Workspaces.DetailSessionPlacement != nil {
			s.cfg.Workspaces.DetailSessionPlacement = *input.Body.Workspaces.DetailSessionPlacement
		}
	}
	if input.Body.Issues != nil {
		s.cfg.Issues = *input.Body.Issues
	}
	if input.Body.Terminal != nil {
		terminal := *input.Body.Terminal
		if terminal.Backend == "" {
			// A client that does not name the multiplexer keeps the host's choice.
			terminal.Backend, terminal.RexEndpoint = s.cfg.Terminal.Backend, s.cfg.Terminal.RexEndpoint
		}
		s.cfg.Terminal = terminal
	}
	if input.Body.ACP != nil {
		if input.Body.ACP.FontFamily != nil {
			s.cfg.ACP.FontFamily = *input.Body.ACP.FontFamily
		}
		if input.Body.ACP.FontSize != nil {
			s.cfg.ACP.FontSize = *input.Body.ACP.FontSize
		}
	}
	if input.Body.Modes != nil {
		s.cfg.Modes = spokeapi.CloneModeVisibility(*input.Body.Modes).WithDefaults()
		if s.bootCfgSnapshot.WorkspacesDisabled {
			s.cfg.Modes.Workspaces = prevModes.Workspaces
		}
	}
	if input.Body.Agents != nil {
		s.cfg.Agents = spokeapi.CloneConfigAgents(*input.Body.Agents)
	}
	if input.Body.QuickActions != nil {
		s.cfg.QuickActions = settingsapi.CloneQuickActions(*input.Body.QuickActions)
	}
	if input.Body.KataProjects != nil {
		s.cfg.KataProjects = slices.Clone(*input.Body.KataProjects)
	}
	if input.Body.MCP != nil {
		want := s.cfg.MCPEnabled()
		if input.Body.MCP.Enabled != nil {
			want = *input.Body.MCP.Enabled
		}
		if input.Body.MCP.Port != nil {
			s.cfg.MCP.Port = *input.Body.MCP.Port
		}
		if input.Body.MCP.DiffCacheMB != nil {
			s.cfg.MCP.DiffCacheMB = *input.Body.MCP.DiffCacheMB
		}
		s.cfg.SetMCPEnabled(want)
	}
	if input.Body.Roborev != nil && input.Body.Roborev.InitManagedClones != nil {
		s.cfg.Roborev.InitManagedClones = *input.Body.Roborev.InitManagedClones
	}
	if err := s.cfg.Validate(); err != nil {
		s.cfg.AirplaneMode = prevAirplaneMode
		s.cfg.PinnedFilters = prevPinnedFilters
		s.cfg.Activity = prevActivity
		s.cfg.Detail = prevDetail
		s.cfg.SyncBudgetPerHour = prevSyncBudgetPerHour
		s.cfg.SyncInterval = prevSyncInterval
		s.cfg.Notifications = prevNotifications
		s.cfg.IssueWorkspaceBranchStyle = prevIssueBranchStyle
		s.cfg.PullRequests = prevPullRequests
		s.cfg.Workspaces = prevWorkspaces
		s.cfg.Issues = prevIssues
		s.cfg.Terminal = prevTerminal
		s.cfg.ACP = prevACP
		s.cfg.Modes = prevModes
		s.cfg.Agents = prevAgents
		s.cfg.QuickActions = prevQuickActions
		s.cfg.KataProjects = prevKataProjects
		s.cfg.MCP = prevMCP
		s.cfg.Roborev = prevRoborev
		s.cfgMu.Unlock()
		return httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), nil)
	}
	if err := s.cfg.Save(s.cfgPath); err != nil {
		s.cfg.AirplaneMode = prevAirplaneMode
		s.cfg.PinnedFilters = prevPinnedFilters
		s.cfg.Activity = prevActivity
		s.cfg.Detail = prevDetail
		s.cfg.SyncBudgetPerHour = prevSyncBudgetPerHour
		s.cfg.SyncInterval = prevSyncInterval
		s.cfg.Notifications = prevNotifications
		s.cfg.IssueWorkspaceBranchStyle = prevIssueBranchStyle
		s.cfg.PullRequests = prevPullRequests
		s.cfg.Workspaces = prevWorkspaces
		s.cfg.Issues = prevIssues
		s.cfg.Terminal = prevTerminal
		s.cfg.ACP = prevACP
		s.cfg.Modes = prevModes
		s.cfg.Agents = prevAgents
		s.cfg.QuickActions = prevQuickActions
		s.cfg.KataProjects = prevKataProjects
		s.cfg.MCP = prevMCP
		s.cfg.Roborev = prevRoborev
		s.cfgMu.Unlock()
		return httpapi.SaveConfigProblem(err)
	}
	budgetRaised := false
	if s.syncer != nil {
		s.syncer.SetAirplaneMode(s.cfg.AirplaneMode)
		budgetRaised = s.syncer.SetBudgetLimit(s.cfg.BudgetPerHour)
		s.syncer.SetBranchActivityLimits(
			s.cfg.BranchActivityRetention(),
			s.cfg.Activity.DefaultBranchMaxCommits,
		)
	}
	nativeStacksEnabled := s.cfg.PullRequests.GitHubNativeStacksEnabled()
	nativeStacksPrevious := s.syncevents.SwapGitHubNativeStackPreferenceLocked(nativeStacksEnabled)
	s.settingsapi.RefreshRuntimeTargetsLocked()
	s.streamapi.ApplyWorkspaceConfigLocked()
	s.streamapi.ApplyFleetConfigLocked()
	s.streamapi.ApplyPullConfigLocked()
	s.streamapi.ApplyIssueConfigLocked()
	tmuxGraphicsChanged := (prevTerminal.Graphics == nil || *prevTerminal.Graphics) !=
		s.cfg.TerminalGraphicsEnabled()
	s.cfgMu.Unlock()
	if tmuxGraphicsChanged {
		s.settingsapi.ApplyTmuxGraphics(ctx)
	}
	s.settingsapi.ApplyTmuxMouse(ctx)
	s.syncevents.ReconcileGitHubNativeStackProjection(nativeStacksPrevious, nativeStacksEnabled)
	if budgetRaised {
		// A sync paused at the old ceiling reports that failure until its
		// next pass; run one now so the raised ceiling takes visible effect.
		s.syncer.TriggerRun(context.WithoutCancel(ctx))
	}

	return nil
}

// checkRexBeforeSwitch refuses to point new workspaces at a Rex server that
// cannot run them, so a switch never leaves workspace creation failing.
// Saving other terminal settings on a host already using Rex needs no check.
func (s *Server) checkRexBeforeSwitch(ctx context.Context, terminal *config.Terminal) error {
	if terminal == nil || terminal.Backend != config.TerminalBackendRex {
		return nil
	}
	endpoint, err := config.NormalizeRexEndpoint(terminal.RexEndpoint)
	if err != nil {
		return httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), nil)
	}
	s.cfgMu.Lock()
	unchanged := s.cfg.TerminalBackend() == config.TerminalBackendRex && s.cfg.TerminalRexEndpoint() == endpoint
	s.cfgMu.Unlock()
	if unchanged {
		return nil
	}
	_, err = localruntime.ResolveRexEndpoint(ctx, endpoint)
	if unavailable, ok := errors.AsType[*localruntime.RexUnavailableError](err); ok {
		return workspaceapi.RexUnavailableProblem(unavailable)
	}
	return err
}

type getTerminalRexStatusInput struct {
	Endpoint string `query:"endpoint" doc:"Rex socket to check instead of the saved setting, so a new value can be tried before it is saved."`
}

type getTerminalRexStatusOutput struct {
	Body localruntime.RexStatus
}

// getTerminalRexStatus reports whether Rex can back new workspaces on this
// host, and what to fix when it cannot.
func (s *Server) getTerminalRexStatus(
	ctx context.Context,
	input *getTerminalRexStatusInput,
) (*getTerminalRexStatusOutput, error) {
	endpoint := input.Endpoint
	if strings.TrimSpace(endpoint) == "" {
		s.cfgMu.Lock()
		endpoint = s.cfg.TerminalRexEndpoint()
		s.cfgMu.Unlock()
	}
	return &getTerminalRexStatusOutput{Body: localruntime.ProbeRex(ctx, endpoint)}, nil
}

func activitySettings(activity config.Activity, retention int) config.Activity {
	activity.DefaultBranchRetentionDays = retention
	if activity.ViewMode == "" {
		activity.ViewMode = "threaded"
	}
	if activity.TimeRange == "" {
		activity.TimeRange = "7d"
	}
	return activity
}

func (s *Server) addConfiguredRepo(
	ctx context.Context, input *settingsapi.AddRepoInput,
) (*settingsapi.SettingsOutput, error) {
	if s.cfgPath == "" {
		return nil, httpapi.NotFound(httpapi.CodeSettingsUnavailable, "settings not available", nil)
	}
	if input.Body.Owner == "" || input.Body.Name == "" {
		return nil, httpapi.Validation("body", "owner and name are required")
	}

	rawHost := repoapi.ImportRequestHost(input.Body.Host, input.Body.PlatformHost)
	providerKind, normalizedHost, err := httpapi.NormalizeImportPlatform(input.Body.Provider, rawHost)
	if err != nil {
		return nil, httpapi.Validation("body.provider", err.Error())
	}
	provider := string(providerKind)
	if !platform.AllowsNestedOwner(providerKind) && strings.Contains(input.Body.Owner, "/") {
		return nil, httpapi.Validation("body.owner", "owner must not contain /")
	}
	host := normalizedHost
	if rawHost == "" {
		host = ""
	}
	newRepo := config.Repo{
		Platform:     provider,
		PlatformHost: host,
		Owner:        input.Body.Owner,
		Name:         input.Body.Name,
	}
	if platform.AllowsNestedOwner(providerKind) && strings.Contains(input.Body.Owner, "/") {
		newRepo.RepoPath = input.Body.Owner + "/" + input.Body.Name
	}

	// Pre-check (racy but gives a fast 400 before the provider call).
	s.cfgMu.Lock()
	for _, rp := range s.cfg.Repos {
		if settingsapi.SameConfiguredRepo(rp, newRepo) {
			s.cfgMu.Unlock()
			return nil, httpapi.BadRequest(httpapi.CodeBadRequest,
				input.Body.Owner+"/"+input.Body.Name+
					" is already configured", nil)
		}
	}
	s.cfgMu.Unlock()

	_, expanded, err := s.syncer.ResolveConfiguredRepo(ctx, newRepo)
	if err != nil {
		return nil, settingsapi.ClassifyResolveProblem(err)
	}
	if len(expanded) == 1 && expanded[0].MarkedForDeletion {
		return nil, httpapi.BadRequest(
			httpapi.CodeBadRequest,
			input.Body.Owner+"/"+input.Body.Name+" is scheduled for deletion",
			nil,
		)
	}

	// Re-acquire lock and apply the addition to current state
	// so concurrent activity/settings changes are not lost.
	s.configReloadMu.Lock()
	s.cfgMu.Lock()
	for _, rp := range s.cfg.Repos {
		if settingsapi.SameConfiguredRepo(rp, newRepo) {
			s.cfgMu.Unlock()
			s.configReloadMu.Unlock()
			return nil, httpapi.BadRequest(httpapi.CodeBadRequest,
				input.Body.Owner+"/"+input.Body.Name+
					" is already configured", nil)
		}
	}
	s.cfg.Repos = append(s.cfg.Repos, newRepo)
	if err := s.cfg.Validate(); err != nil {
		s.cfg.Repos = s.cfg.Repos[:len(s.cfg.Repos)-1]
		s.cfgMu.Unlock()
		s.configReloadMu.Unlock()
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), nil)
	}
	if err := s.cfg.Save(s.cfgPath); err != nil {
		s.cfg.Repos = s.cfg.Repos[:len(s.cfg.Repos)-1]
		s.cfgMu.Unlock()
		s.configReloadMu.Unlock()
		return nil, httpapi.SaveConfigProblem(err)
	}
	if err := s.settingsapi.PersistResolvedRepos(ctx, expanded); err != nil {
		slog.Warn("could not catalog saved repositories before sync", "err", err)
	}
	added := s.settingsapi.MergeTrackedRepos(expanded)
	s.streamapi.ApplyWorkspaceConfigLocked()
	s.cfgMu.Unlock()
	s.configReloadMu.Unlock()

	s.syncer.TriggerRunForAdded(context.WithoutCancel(ctx), added)
	return s.settingsOutputResponse(ctx)
}

func (s *Server) refreshConfiguredRepo(
	ctx context.Context, input *settingsapi.RepoConfigInput,
) (*settingsapi.SettingsOutput, error) {
	if s.cfgPath == "" {
		return nil, httpapi.NotFound(httpapi.CodeSettingsUnavailable, "settings not available", nil)
	}

	owner := input.Owner
	name := input.Name
	provider, err := settingsapi.NormalizeRouteProvider(input.Provider)
	if err != nil {
		return nil, httpapi.Validation("path.provider", err.Error())
	}
	targetRef := config.Repo{
		Platform:     provider,
		PlatformHost: input.PlatformHost,
		Owner:        owner,
		Name:         name,
	}

	s.cfgMu.Lock()
	repos := slices.Clone(s.cfg.Repos)
	s.cfgMu.Unlock()

	var target *config.Repo
	for i := range repos {
		if settingsapi.SameConfiguredRepo(
			repos[i],
			targetRef,
		) {
			target = &repos[i]
			break
		}
	}
	if target == nil {
		return nil, httpapi.NotFound(httpapi.CodeRepoNotFound,
			owner+"/"+name+" is not configured", nil)
	}
	if !target.HasNameGlob() {
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest,
			"refresh is only supported for glob patterns", nil)
	}

	_, expanded, err := s.syncer.ResolveConfiguredRepoForSync(ctx, *target)
	if err != nil {
		return nil, settingsapi.ClassifyResolveProblem(err)
	}

	// Re-acquire cfgMu and verify the target glob still exists
	// in the config before applying the resolved matches.
	// Without this, a concurrent DELETE on the same glob
	// could run between the unlock above and the helper below,
	// and the stale expansion would resurrect removed repos.
	s.configReloadMu.Lock()
	s.cfgMu.Lock()
	stillExists := false
	currentRepos := slices.Clone(s.cfg.Repos)
	for _, rp := range currentRepos {
		if settingsapi.SameConfiguredRepo(
			rp,
			targetRef,
		) {
			stillExists = true
			break
		}
	}
	if !stillExists {
		s.cfgMu.Unlock()
		s.configReloadMu.Unlock()
		return nil, httpapi.NotFound(httpapi.CodeRepoNotFound,
			owner+"/"+name+" is no longer configured", nil)
	}
	if err := s.settingsapi.PersistResolvedRepos(ctx, expanded); err != nil {
		s.cfgMu.Unlock()
		s.configReloadMu.Unlock()
		return nil, httpapi.Internal("persist resolved repos: " + err.Error())
	}
	added := s.settingsapi.ReplaceGlobRepos(*target, expanded, currentRepos)
	s.cfgMu.Unlock()
	s.configReloadMu.Unlock()

	s.syncer.TriggerRunForAdded(context.WithoutCancel(ctx), added)
	return s.settingsOutputResponse(ctx)
}

func (s *Server) refreshConfiguredRepoOnHost(
	ctx context.Context, input *settingsapi.RepoConfigHostInput,
) (*settingsapi.SettingsOutput, error) {
	return s.refreshConfiguredRepo(ctx, &settingsapi.RepoConfigInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
	})
}

func (s *Server) updateConfiguredRepoWorktreeBase(
	ctx context.Context, input *settingsapi.RepoWorktreeBaseInput,
) (*settingsapi.SettingsOutput, error) {
	return s.updateConfiguredRepoWorktreeBasePath(ctx, settingsapi.RepoConfigInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
	}, input.Body.WorktreeBasePath)
}

func (s *Server) updateConfiguredRepoWorktreeBaseOnHost(
	ctx context.Context, input *settingsapi.RepoWorktreeBaseHostInput,
) (*settingsapi.SettingsOutput, error) {
	return s.updateConfiguredRepoWorktreeBasePath(ctx, settingsapi.RepoConfigInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
	}, input.Body.WorktreeBasePath)
}

func (s *Server) updateConfiguredRepoWorktreeBasePath(
	ctx context.Context, ref settingsapi.RepoConfigInput, rawPath string,
) (*settingsapi.SettingsOutput, error) {
	if s.cfgPath == "" {
		return nil, httpapi.NotFound(httpapi.CodeSettingsUnavailable, "settings not available", nil)
	}

	provider, err := settingsapi.NormalizeRouteProvider(ref.Provider)
	if err != nil {
		return nil, httpapi.Validation("path.provider", err.Error())
	}
	targetRef := config.Repo{
		Platform:     provider,
		PlatformHost: ref.PlatformHost,
		Owner:        ref.Owner,
		Name:         ref.Name,
	}
	providerSettings, err := s.settingsapi.FetchProviderSettings(ctx)
	if err != nil {
		return nil, err
	}
	targetRef, err = settingsapi.WorktreeBaseMutationTarget(targetRef, providerSettings)
	if err != nil {
		return nil, err
	}

	worktreeBasePath := strings.TrimSpace(fsname.UnquoteWindowsPath(strings.TrimSpace(rawPath)))
	if worktreeBasePath != "" {
		allowInsecureHTTP := s.clones != nil && s.clones.AllowsInsecureHTTP(
			provider, targetRef.PlatformHostOrDefault(),
		)
		base, err := workspace.ValidateWorktreeBasePath(
			ctx, worktreeBasePath, provider, targetRef.PlatformHostOrDefault(),
			targetRef.Owner, targetRef.Name, allowInsecureHTTP,
		)
		if err != nil {
			return nil, httpapi.Validation("body.worktree_base_path", err.Error())
		}
		worktreeBasePath = base.Path
	}

	s.configReloadMu.Lock()
	defer s.configReloadMu.Unlock()
	s.cfgMu.Lock()
	idx, err := s.settingsapi.WorktreeBaseRepoIndexLocked(ctx, targetRef)
	if err != nil {
		s.cfgMu.Unlock()
		return nil, httpapi.Internal(err.Error())
	}
	appended := false
	if idx == -1 {
		if providerSettings == nil {
			s.cfgMu.Unlock()
			return nil, httpapi.NotFound(httpapi.CodeRepoNotFound,
				ref.Owner+"/"+ref.Name+" is not configured", nil)
		}
		s.cfg.Repos = append(s.cfg.Repos, targetRef)
		idx = len(s.cfg.Repos) - 1
		appended = true
	}
	if s.cfg.Repos[idx].HasNameGlob() {
		s.cfgMu.Unlock()
		return nil, httpapi.BadRequest(
			httpapi.CodeBadRequest,
			"worktree base paths are only supported for exact repositories",
			nil,
		)
	}

	prev := s.cfg.Repos[idx]
	restore := func() {
		if appended {
			s.cfg.Repos = s.cfg.Repos[:idx]
			return
		}
		s.cfg.Repos[idx] = prev
	}
	s.cfg.Repos[idx].Platform = targetRef.Platform
	s.cfg.Repos[idx].PlatformHost = targetRef.PlatformHost
	s.cfg.Repos[idx].SetRepositoryKey(targetRef.RepositoryKey())
	s.cfg.Repos[idx].Owner = targetRef.Owner
	s.cfg.Repos[idx].Name = targetRef.Name
	s.cfg.Repos[idx].RepoPath = targetRef.RepoPath
	s.cfg.Repos[idx].WorktreeBasePath = worktreeBasePath
	if err := s.cfg.Validate(); err != nil {
		restore()
		s.cfgMu.Unlock()
		return nil, httpapi.BadRequest(httpapi.CodeBadRequest, err.Error(), nil)
	}
	if err := s.cfg.Save(s.cfgPath); err != nil {
		restore()
		s.cfgMu.Unlock()
		return nil, httpapi.SaveConfigProblem(err)
	}
	s.cfgMu.Unlock()

	return s.settingsOutputResponseWithProvider(ctx, providerSettings)
}

func (s *Server) updateConfiguredRepoUIVisibility(
	ctx context.Context, input *settingsapi.RepoUIVisibilityInput,
) (*settingsapi.SettingsOutput, error) {
	return s.updateConfiguredRepoUIVisibilityState(ctx, settingsapi.RepoConfigInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
	}, input.Body.Hidden)
}

func (s *Server) updateConfiguredRepoUIVisibilityOnHost(
	ctx context.Context, input *settingsapi.RepoUIVisibilityHostInput,
) (*settingsapi.SettingsOutput, error) {
	return s.updateConfiguredRepoUIVisibilityState(ctx, settingsapi.RepoConfigInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
	}, input.Body.Hidden)
}

// updateConfiguredRepoUIVisibilityState persists the hidden-from-UI
// preference for the exact configured repository named by ref. The preference
// attaches to the catalog row's stable identity, so the entry must resolve to
// a provider-verified repository before it can be hidden.
func (s *Server) updateConfiguredRepoUIVisibilityState(
	ctx context.Context, ref settingsapi.RepoConfigInput, hidden bool,
) (*settingsapi.SettingsOutput, error) {
	if s.cfg == nil || s.db == nil {
		return nil, httpapi.NotFound(httpapi.CodeSettingsUnavailable, "settings not available", nil)
	}

	provider, err := settingsapi.NormalizeRouteProvider(ref.Provider)
	if err != nil {
		return nil, httpapi.Validation("path.provider", err.Error())
	}
	targetRef := config.Repo{
		Platform:     provider,
		PlatformHost: ref.PlatformHost,
		Owner:        ref.Owner,
		Name:         ref.Name,
	}

	// Membership is validated and the preference written under the same
	// visibility lock the orphan sweep takes: a concurrent exact-entry
	// removal either completes first (the check below then rejects the
	// mutation) or waits for the write and sweeps it, so the preference can
	// never outlive its exact entry unreachable behind a glob.
	s.repoVisibilityMu.Lock()
	defer s.repoVisibilityMu.Unlock()

	s.cfgMu.Lock()
	var target *config.Repo
	for i := range s.cfg.Repos {
		if settingsapi.SameConfiguredRepo(s.cfg.Repos[i], targetRef) {
			raw := s.cfg.Repos[i]
			target = &raw
			break
		}
	}
	s.cfgMu.Unlock()
	if target == nil {
		return nil, httpapi.NotFound(httpapi.CodeRepoNotFound,
			ref.Owner+"/"+ref.Name+" is not configured", nil)
	}
	if target.HasNameGlob() {
		return nil, httpapi.BadRequest(
			httpapi.CodeBadRequest,
			"UI visibility is only supported for exact repositories",
			nil,
		)
	}

	repo, err := s.settingsapi.ApplyVisibilityUnderReconciliationRead(
		ctx, s.settingsapi.VisibilityLookupIdentity(*target), hidden,
	)
	if err != nil {
		return nil, httpapi.Internal("save visibility: " + err.Error())
	}
	if repo == nil {
		return nil, httpapi.Conflict(httpapi.CodeConflict,
			ref.Owner+"/"+ref.Name+
				" does not resolve to an active provider-verified repository yet; retry after sync",
			nil)
	}

	return s.settingsOutputResponse(ctx)
}
