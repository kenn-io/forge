package server

import (
	"context"
	"fmt"
	"net"
	"net/http"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/server/settingsapi"

	"github.com/danielgtaylor/huma/v2"
)

// setActiveWorktree records which worktree has focus in the client
// driving this daemon (a native panel, an embedding shell). The SPA
// reads the key from its served config to scope navigations to the
// focused worktree's repository.
func (s *Server) setActiveWorktree(
	_ context.Context, in *settingsapi.SetActiveWorktreeInput,
) (*struct{}, error) {
	s.SetActiveWorktreeKey(in.Body.Key)
	return &struct{}{}, nil
}

func (s *Server) restartServer(ctx context.Context, _ *struct{}) (*struct{}, error) {
	if s.options.Restart == nil {
		return nil, huma.NewError(http.StatusNotImplemented, "Restart Forge the way you started it.")
	}
	if err := s.checkRestartConfig(ctx); err != nil {
		return nil, err
	}
	s.options.Restart()
	return &struct{}{}, nil
}

func (s *Server) checkRestartConfig(ctx context.Context) error {
	s.cfgMu.Lock()
	overrides := s.cfg.RuntimeOverrides()
	s.cfgMu.Unlock()
	cfg, err := config.LoadWithOverrides(s.cfgPath, overrides)
	if err != nil {
		return huma.Error409Conflict("Cannot load saved settings. Fix the config before restarting.", err)
	}
	// The running daemon releases its own addresses on shutdown; every other
	// destination must be free before it stops.
	candidates := []string{cfg.ListenAddr()}
	if addr := cfg.MCPListenAddr(); addr != "" && !cfg.MCPSharesMainListener() {
		candidates = append(candidates, addr)
	}
	for _, addr := range candidates {
		if overlapsOwnedListener(addr, s.options.OwnedAddrs) {
			continue
		}
		listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
		if err != nil {
			return huma.Error409Conflict(fmt.Sprintf("Cannot listen on %s: %v. Choose an available address or port before restarting.", addr, err))
		}
		if err := listener.Close(); err != nil {
			return huma.Error500InternalServerError("Could not check the port.", err)
		}
	}
	return nil
}

func overlapsOwnedListener(candidate string, owned []string) bool {
	addr, err := net.ResolveTCPAddr("tcp", candidate)
	if err != nil || addr.IP == nil {
		return false
	}
	for _, bound := range owned {
		other, err := net.ResolveTCPAddr("tcp", bound)
		if err != nil || other.IP == nil || addr.Port != other.Port || (addr.IP.To4() == nil) != (other.IP.To4() == nil) {
			continue
		}
		if addr.IP.Equal(other.IP) || other.IP.IsUnspecified() {
			return true
		}
	}
	return false
}

func (s *Server) registerSettingsAPI(api huma.API) {
	s.registerSearchByMeaningAPI(api)
	huma.Register(api, huma.Operation{
		OperationID: "restart-server", Method: http.MethodPost, Path: "/settings/restart",
		DefaultStatus: http.StatusAccepted, Summary: "Restart Forge", Tags: []string{"Settings"},
	}, s.restartServer)
	if !s.bootCfgSnapshot.WorkspacesDisabled {
		huma.Register(api, huma.Operation{
			OperationID: "test-acp-agent",
			Method:      http.MethodPost,
			Path:        "/settings/agents/test-acp",
			Summary:     "Test an ACP executable on this host",
			Tags:        []string{"Settings"},
		}, s.testACPAgent)
	}
	huma.Register(api, huma.Operation{
		OperationID: "get-fleet-settings",
		Method:      http.MethodGet,
		Path:        "/settings/fleet",
		Summary:     "Get fleet settings",
		Tags:        []string{"Settings"},
	}, s.settingsapi.GetFleetSettings)
	huma.Register(api, huma.Operation{
		OperationID: "update-fleet-settings",
		Method:      http.MethodPut,
		Path:        "/settings/fleet",
		Summary:     "Update fleet settings",
		Tags:        []string{"Settings"},
	}, s.settingsapi.UpdateFleetSettings)
	if !s.bootCfgSnapshot.WorkspacesDisabled {
		huma.Register(api, huma.Operation{
			OperationID:   "set-active-worktree",
			Method:        http.MethodPut,
			Path:          "/ui/active-worktree",
			DefaultStatus: http.StatusNoContent,
			Summary:       "Set the focused worktree",
			Tags:          []string{"Settings"},
		}, s.setActiveWorktree)
	}
	huma.Register(api, huma.Operation{
		OperationID: "get-settings",
		Method:      http.MethodGet,
		Path:        "/settings",
		Summary:     "Get settings",
		Tags:        []string{"Settings"},
	}, s.getSettings)
	huma.Register(api, huma.Operation{
		OperationID: "get-local-settings",
		Method:      http.MethodGet,
		Path:        "/settings/local",
		Summary:     "Get settings owned by this Forge without contacting a fleet hub",
		Tags:        []string{"Settings"},
	}, s.getLocalSettings)
	huma.Register(api, huma.Operation{
		OperationID: "update-settings",
		Method:      http.MethodPut,
		Path:        "/settings",
		Summary:     "Update settings",
		Tags:        []string{"Settings"},
	}, s.updateSettings)
	if !s.bootCfgSnapshot.WorkspacesDisabled {
		huma.Register(api, huma.Operation{
			OperationID: "get-terminal-rex-status",
			Method:      http.MethodGet,
			Path:        "/settings/terminal/rex",
			Summary:     "Check Rex terminal server readiness on this host",
			Tags:        []string{"Settings"},
		}, s.getTerminalRexStatus)
	}
	huma.Register(api, huma.Operation{
		OperationID: "create-repo-preset",
		Method:      http.MethodPost, Path: "/settings/repo-presets",
		DefaultStatus: http.StatusCreated,
		Summary:       "Create repository preset", Tags: []string{"Settings"},
	}, s.createRepoPreset)
	huma.Register(api, huma.Operation{
		OperationID: "update-repo-preset",
		Method:      http.MethodPut, Path: "/settings/repo-presets/{name}",
		Summary: "Update repository preset", Tags: []string{"Settings"},
	}, s.updateRepoPreset)
	huma.Register(api, huma.Operation{
		OperationID: "delete-repo-preset",
		Method:      http.MethodDelete, Path: "/settings/repo-presets/{name}",
		Summary: "Delete repository preset", Tags: []string{"Settings"},
	}, s.deleteRepoPreset)
	huma.Register(api, huma.Operation{
		OperationID:   "add-repo",
		Method:        http.MethodPost,
		Path:          "/repos",
		DefaultStatus: http.StatusCreated,
		Summary:       "Add repository",
		Tags:          []string{"Settings"},
	}, s.addConfiguredRepo)
	huma.Register(api, huma.Operation{
		OperationID: "refresh-repo",
		Method:      http.MethodPost,
		Path:        "/repo/{provider}/{owner}/{name}/refresh",
		Summary:     "Refresh repository",
		Tags:        []string{"Settings"},
	}, s.refreshConfiguredRepo)
	huma.Register(api, huma.Operation{
		OperationID: "refresh-repo-on-host",
		Method:      http.MethodPost,
		Path:        "/host/{platform_host}/repo/{provider}/{owner}/{name}/refresh",
		Summary:     "Refresh repository",
		Tags:        []string{"Settings"},
	}, s.refreshConfiguredRepoOnHost)
	if !s.bootCfgSnapshot.WorkspacesDisabled {
		huma.Register(api, huma.Operation{
			OperationID: "update-repo-worktree-base",
			Method:      http.MethodPut,
			Path:        "/repo/{provider}/{owner}/{name}/worktree-base",
			Summary:     "Update repository worktree base",
			Tags:        []string{"Settings"},
		}, s.updateConfiguredRepoWorktreeBase)
		huma.Register(api, huma.Operation{
			OperationID: "update-repo-worktree-base-on-host",
			Method:      http.MethodPut,
			Path:        "/host/{platform_host}/repo/{provider}/{owner}/{name}/worktree-base",
			Summary:     "Update repository worktree base",
			Tags:        []string{"Settings"},
		}, s.updateConfiguredRepoWorktreeBaseOnHost)
	}
	huma.Register(api, huma.Operation{
		OperationID: "update-repo-ui-visibility",
		Method:      http.MethodPut,
		Path:        "/repo/{provider}/{owner}/{name}/ui-visibility",
		Summary:     "Update repository UI visibility",
		Tags:        []string{"Settings"},
	}, s.updateConfiguredRepoUIVisibility)
	huma.Register(api, huma.Operation{
		OperationID: "update-repo-ui-visibility-on-host",
		Method:      http.MethodPut,
		Path:        "/host/{platform_host}/repo/{provider}/{owner}/{name}/ui-visibility",
		Summary:     "Update repository UI visibility",
		Tags:        []string{"Settings"},
	}, s.updateConfiguredRepoUIVisibilityOnHost)
	huma.Register(api, huma.Operation{
		OperationID:   "delete-repo",
		Method:        http.MethodDelete,
		Path:          "/repo/{provider}/{owner}/{name}",
		DefaultStatus: http.StatusNoContent,
		Summary:       "Delete repository",
		Tags:          []string{"Settings"},
	}, s.settingsapi.DeleteConfiguredRepo)
	huma.Register(api, huma.Operation{
		OperationID:   "delete-repo-on-host",
		Method:        http.MethodDelete,
		Path:          "/host/{platform_host}/repo/{provider}/{owner}/{name}",
		DefaultStatus: http.StatusNoContent,
		Summary:       "Delete repository",
		Tags:          []string{"Settings"},
	}, s.settingsapi.DeleteConfiguredRepoOnHost)
}
