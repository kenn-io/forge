package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	shellquote "github.com/kballard/go-shellquote"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/kit/agenthook"
	"go.kenn.io/kit/agentmcp"
	"go.kenn.io/kit/agentsetup"
)

func newAgentCommand(load mcpQuickstartLoader, runner daemonCommandRunner) *cobra.Command {
	group := &cobra.Command{Use: "agent", Short: "Connect agents to Forge", Args: cobra.NoArgs}
	var setup *cobra.Command
	configPath := config.DefaultConfigPath()
	discover := func() (mcpQuickstartInfo, error) {
		info, err := load(setup.Context(), configPath, 5*time.Second)
		if err != nil || info.pid != 0 {
			return info, err
		}
		// A running daemon uses the file on disk, so only a stopped one gets
		// the preview of the settings its next start will use.
		next, err := config.LoadNextStart(configPath)
		if err != nil {
			return mcpQuickstartInfo{}, err
		}
		info = stoppedMCPQuickstart(next.MCPEnabled(), configPath)
		check, _ := setup.Flags().GetBool("check")
		printOnly, _ := setup.Flags().GetBool("print")
		if !info.Enabled || check || printOnly {
			return info, nil
		}
		if err := runner.Start(setup.Context(), configPath, setup.ErrOrStderr()); err != nil {
			return mcpQuickstartInfo{}, err
		}
		return load(setup.Context(), configPath, 5*time.Second)
	}
	// Several agents share one look at the daemon and at most one start.
	var discoverOnce func() (mcpQuickstartInfo, error)
	options := agentsetup.Options{
		SetupCommand: "kenn-forge agent setup",
		Items: func(agent string) ([]agentsetup.Item, error) {
			// Items runs only after agent names are accepted. Discovery comes
			// before the hook target because starting the daemon can import old
			// settings and change where hooks report.
			info, discoveryErr := discoverOnce()
			// Same rule as discovery: only a stopped daemon's hooks follow the
			// settings its next start will use.
			loadConfig := config.LoadPending
			if discoveryErr == nil && info.pid == 0 {
				loadConfig = config.LoadNextStart
			}
			target, err := resolveAgentHookTarget(configPath, "", loadConfig)
			var hooks agentsetup.Item
			if err != nil {
				hooks = agentsetup.Item{Name: "hooks", Check: func(context.Context) (agentsetup.Status, error) {
					return agentsetup.Status{State: agentsetup.StateFailed, Reason: err.Error(), NextStep: "Check the Forge data directory and config, then retry."}, nil
				}}
			} else {
				hooks = agentsetup.Hooks(agent, target.options(agenthook.Agent(agent)))
			}
			selected, _ := setup.Flags().GetStringSlice("agent")
			command := setupCommand(configPath)
			if len(selected) > 0 {
				command += " --agent " + strings.Join(selected, ",")
			}
			return []agentsetup.Item{hooks, forgeSetupMCP(agent, configPath, info, discoveryErr, command)}, nil
		},
	}
	setup = agentsetup.NewCommand(options)
	setup.Flags().StringVar(&configPath, "config", configPath, "path to config file")
	setup.RunE = func(cmd *cobra.Command, args []string) error {
		options.SetupCommand = setupCommand(configPath)
		configured := agentsetup.NewCommand(options)
		var flagErr error
		cmd.Flags().Visit(func(flag *pflag.Flag) {
			target := configured.Flags().Lookup(flag.Name)
			if target == nil || flagErr != nil {
				return
			}
			if values, ok := flag.Value.(pflag.SliceValue); ok {
				flagErr = target.Value.(pflag.SliceValue).Replace(values.GetSlice())
			} else {
				flagErr = target.Value.Set(flag.Value.String())
			}
		})
		if flagErr != nil {
			return flagErr
		}
		discoverOnce = sync.OnceValues(discover)
		configured.SetOut(cmd.OutOrStdout())
		configured.SetContext(cmd.Context())
		err := configured.RunE(configured, args)
		cmd.SilenceErrors, cmd.SilenceUsage = configured.SilenceErrors, configured.SilenceUsage
		return err
	}
	group.AddCommand(setup)
	return group
}

func setupCommand(configPath string) string {
	args := []string{"kenn-forge", "agent", "setup"}
	if configPath != config.DefaultConfigPath() {
		args = append(args, "--config", configPath)
	}
	return shellquote.Join(args...)
}

func forgeSetupMCP(agent, configPath string, info mcpQuickstartInfo, discoveryErr error, command string) agentsetup.Item {
	if discoveryErr == nil && info.Active {
		server, err := forgeMCPServer(configPath, info)
		if err == nil {
			return agentsetup.MCP(agent, "kenn-forge", server)
		}
		discoveryErr = err
	}
	// Enabled is the saved setting; Active is what the running daemon serves.
	reason, steps := "Forge MCP is on in settings but isn't active in the running daemon", info.NextSteps
	switch {
	case discoveryErr != nil:
		reason, steps = discoveryErr.Error(), []string{"Check the Forge config and daemon."}
	case !info.Enabled:
		reason = "Forge MCP is off in settings"
	case info.pid == 0:
		reason = "Forge daemon isn't running"
	}
	nextStep := strings.TrimSuffix(strings.Join(steps, " "), ".") + ", then run `" + command + "`."
	return agentsetup.Item{Name: "mcp kenn-forge", Check: func(context.Context) (agentsetup.Status, error) {
		return agentsetup.Status{State: agentsetup.StateFailed, Reason: reason, NextStep: nextStep}, nil
	}, Commands: func() (agenthook.Commands, error) {
		return agenthook.Commands{}, fmt.Errorf("%s: %s", reason, nextStep)
	}}
}

// forgeMCPServer registers the HTTP endpoint, or the stdio relay when a token
// is required: the relay reads the token itself, while an HTTP entry would
// depend on a variable that setup can't export into the user's shell.
func forgeMCPServer(configPath string, info mcpQuickstartInfo) (agentmcp.Server, error) {
	if !info.Authentication.Required {
		return agentmcp.Server{URL: info.Endpoint, PreviousBearerTokenEnvVar: mcpTokenEnvironment}, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return agentmcp.Server{}, fmt.Errorf("resolve kenn-forge executable: %w", err)
	}
	absoluteConfigPath, err := filepath.Abs(configPath)
	if err != nil {
		return agentmcp.Server{}, fmt.Errorf("resolve Forge config path: %w", err)
	}
	server := agentmcp.Server{Command: executable, Args: []string{"mcp", "serve", "--config", absoluteConfigPath}}
	if home := os.Getenv("KENN_FORGE_HOME"); home != "" {
		server.Env = map[string]string{"KENN_FORGE_HOME": home}
	}
	return server, nil
}
