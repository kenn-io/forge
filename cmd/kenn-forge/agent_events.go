package main

import (
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"go.kenn.io/forge/internal/agentevents"
	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonclient"
)

func newAgentEventsCommand() *cobra.Command {
	var opts agentevents.Options
	var configPath string
	cmd := &cobra.Command{
		Use: "events", Short: "Follow reported workspace agent sessions as JSON Lines", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("stall-after") && opts.StallAfter <= 0 {
				return errors.New("--stall-after must be positive")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			err := agentevents.Watch(ctx, func() (*apiclient.Client, error) {
				daemon, err := daemonclient.Discover(configPath, 0)
				if errors.Is(err, daemonclient.ErrNotRunning) {
					return nil, agentevents.ErrDisconnected
				}
				if err != nil {
					return nil, errors.New("cannot discover the Forge daemon; check configuration and permissions")
				}
				client, err := apiclient.NewWithHTTPClient(daemon.BaseURL, daemon.Client)
				if err != nil {
					return nil, errors.New("invalid daemon configuration")
				}
				return client, nil
			}, opts, cmd.OutOrStdout())
			if ctx.Err() != nil {
				return nil
			}
			return err
		},
	}
	cmd.Flags().StringVar(&configPath, "config", config.DefaultConfigPath(), "path to config file")
	cmd.Flags().StringArrayVar(&opts.Workspaces, "workspace", nil, "workspace ID (repeatable)")
	cmd.Flags().BoolVar(&opts.Once, "once", false, "read one snapshot per workspace and exit")
	cmd.Flags().DurationVar(&opts.StallAfter, "stall-after", 0, "flag working reports unchanged for this duration")
	return cmd
}
