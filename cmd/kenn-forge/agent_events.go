package main

import (
	"context"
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
		Use: "events", Short: "Follow a workspace's agent sessions as JSON Lines", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			err := agentevents.Watch(ctx, func() (*apiclient.Client, error) {
				daemon, err := daemonclient.Discover(configPath, 0)
				if err != nil {
					return nil, err
				}
				return apiclient.NewWithHTTPClient(daemon.BaseURL, daemon.Client)
			}, opts, cmd.OutOrStdout())
			if errors.Is(err, context.Canceled) {
				return nil // Ctrl-C ends the watch normally.
			}
			return err
		},
	}
	cmd.Flags().StringVar(&configPath, "config", config.DefaultConfigPath(), "path to config file")
	cmd.Flags().StringVar(&opts.Workspace, "workspace", "", "workspace ID (required)")
	cmd.Flags().BoolVar(&opts.Once, "once", false, "print the current sessions and exit")
	return cmd
}
