package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// terminalReport is what the terminal commands print: the multiplexer this
// host gives new workspaces, and whether its Rex server can back them.
type terminalReport struct {
	Backend     string                 `json:"backend"`
	RexEndpoint string                 `json:"rex_endpoint,omitempty"`
	Rex         localruntime.RexStatus `json:"rex"`
}

func newTerminalCommand(stdout io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "terminal",
		Short: "Choose the terminal multiplexer for new workspaces",
		Long: `Choose the terminal multiplexer for new workspaces on this host.

New workspaces run their shells and terminal agents in tmux, or in a Rex
session when this host has a Rex server. A workspace keeps the multiplexer it
was created with.`,
	}
	var configPath string
	cmd.PersistentFlags().StringVar(&configPath, "config", config.DefaultConfigPath(), "path to config file")

	var statusJSON bool
	status := &cobra.Command{
		Use:   "status",
		Short: "Show the multiplexer in use and whether Rex is ready",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadTerminalConfig(configPath)
			if err != nil {
				return err
			}
			return writeTerminalReport(stdout, terminalReportFor(cmd.Context(), cfg), statusJSON)
		},
	}
	status.Flags().BoolVar(&statusJSON, "json", false, "print JSON")

	var (
		useJSON     bool
		rexEndpoint string
	)
	use := &cobra.Command{
		Use:   "use {tmux|rex}",
		Short: "Set the multiplexer for new workspaces",
		Long: `Set the multiplexer for new workspaces. A running Forge applies the change
without a restart.

Switching to rex requires a running Rex 1.0.1 or later server on this host.
Forge finds the account's own server; --rex-endpoint names another socket.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadTerminalConfig(configPath)
			if err != nil {
				return err
			}
			cfg.Terminal.Backend = args[0]
			if cmd.Flags().Changed("rex-endpoint") {
				cfg.Terminal.RexEndpoint = rexEndpoint
			}
			if err := cfg.Validate(); err != nil {
				return err
			}
			report := terminalReportFor(cmd.Context(), cfg)
			if report.Backend == config.TerminalBackendRex && report.Rex.State != localruntime.RexStateReady {
				return fmt.Errorf("not switching to Rex: %w", &localruntime.RexUnavailableError{Status: report.Rex})
			}
			if err := cfg.Save(configPath); err != nil {
				return fmt.Errorf("save config: %w", err)
			}
			return writeTerminalReport(stdout, report, useJSON)
		},
	}
	use.Flags().BoolVar(&useJSON, "json", false, "print JSON")
	use.Flags().StringVar(&rexEndpoint, "rex-endpoint", "", "Rex server socket to use instead of the account's own; empty clears it")

	cmd.AddCommand(status, use)
	return cmd
}

// loadTerminalConfig reads the config, or the defaults when Forge has not
// written one yet.
func loadTerminalConfig(configPath string) (*config.Config, error) {
	cfg, err := config.Load(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return config.Default()
	}
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	return cfg, nil
}

func terminalReportFor(ctx context.Context, cfg *config.Config) terminalReport {
	return terminalReport{
		Backend:     cfg.TerminalBackend(),
		RexEndpoint: cfg.TerminalRexEndpoint(),
		Rex:         localruntime.ProbeRex(ctx, cfg.TerminalRexEndpoint()),
	}
}

func writeTerminalReport(stdout io.Writer, report terminalReport, asJSON bool) error {
	if asJSON {
		return json.MarshalWrite(stdout, report, json.Deterministic(true))
	}
	_, _ = fmt.Fprintf(stdout, "New workspaces use: %s\n", report.Backend)
	if report.Rex.State == localruntime.RexStateReady {
		_, err := fmt.Fprintf(stdout, "Rex: ready (Rex %s at %s)\n", report.Rex.Version, report.Rex.Endpoint)
		return err
	}
	_, err := fmt.Fprintf(stdout, "Rex: not ready. %s\n", report.Rex.Detail)
	return err
}
