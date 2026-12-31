package main

import (
	"github.com/spf13/cobra"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/promo"
)

func newDaemonCommand(runner daemonCommandRunner) *cobra.Command {
	var configPath string
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Manage the background server",
		Args:  cobra.NoArgs,
	}
	cmd.PersistentFlags().StringVar(
		&configPath,
		"config",
		config.DefaultConfigPath(),
		"path to config file",
	)

	start := &cobra.Command{
		Use:   "start",
		Short: "Start the background server",
		Long: `Start the server in the background and return when it is ready.

Use "kenn-forge serve" to run the server in the foreground.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := runner.Start(cmd.Context(), configPath, cmd.OutOrStdout()); err != nil {
				return err
			}
			showPromo(cmd, configPath)
			return nil
		},
	}
	var asJSON bool
	status := &cobra.Command{
		Use:   "status",
		Short: "Show background server status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runner.Status(cmd.Context(), configPath, asJSON, cmd.OutOrStdout())
		},
	}
	status.Flags().BoolVar(&asJSON, "json", false, "render output as JSON")
	stop := &cobra.Command{
		Use:   "stop",
		Short: "Stop the background server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runner.Stop(cmd.Context(), configPath, cmd.OutOrStdout())
		},
	}
	restart := &cobra.Command{
		Use:   "restart",
		Short: "Restart the background server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := runner.Restart(cmd.Context(), configPath, cmd.OutOrStdout()); err != nil {
				return err
			}
			showPromo(cmd, configPath)
			return nil
		},
	}
	cmd.AddCommand(start, status, stop, restart)
	return cmd
}

// showPromo prints the one-time Kenn app notice after the daemon started. A
// configuration that cannot be read skips it.
func showPromo(cmd *cobra.Command, configPath string) {
	if cfg, err := config.LoadForLocalClient(configPath); err == nil {
		promo.Show(cfg.DataDir, cfg.DisablePromo, cmd.OutOrStdout(), cmd.ErrOrStderr())
	}
}
