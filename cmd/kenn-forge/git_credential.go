package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonclient"
	"go.kenn.io/forge/internal/devbox"
)

const gitCredentialTimeout = 30 * time.Second

// newGitCredentialCommand is the Git credential helper that workspace Git
// settings name. Git runs it only after the user's other helpers gave nothing.
func newGitCredentialCommand(stdin io.Reader, stdout io.Writer) *cobra.Command {
	var workspaceID, configPath string
	cmd := &cobra.Command{
		Use:    "git-credential get|store|erase",
		Short:  "Answer Git's credential request from a workspace",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Git asks helpers to store and erase too; Forge keeps its own tokens.
			if args[0] != "get" {
				return nil
			}
			return getGitCredential(cmd.Context(), workspaceID, configPath, stdin, stdout)
		},
	}
	cmd.Flags().StringVar(&workspaceID, "workspace", "", "workspace ID")
	cmd.Flags().StringVar(&configPath, "config", config.DefaultConfigPath(), "kenn-forge config path")
	return cmd
}

// getGitCredential prints the running Forge's answer. When Forge declines or
// is not running it prints nothing, so Git carries on without it.
//
// The answer is a ready-made Authorization value marked ephemeral, so the
// user's saving helpers (store, a keychain) never keep Forge's token. Git
// reads this form from 2.46 on; older Git ignores it and gets no fallback.
func getGitCredential(
	ctx context.Context, workspaceID, configPath string,
	stdin io.Reader, stdout io.Writer,
) error {
	fields, err := devbox.ParseCredentialRequest(stdin)
	if err != nil {
		return err
	}
	daemon, err := daemonclient.Discover(configPath, gitCredentialTimeout)
	if err != nil {
		return nil //nolint:nilerr // without a running Forge, Git carries on without it
	}
	client, err := apiclient.NewWithHTTPClient(daemon.BaseURL, daemon.Client)
	if err != nil {
		return fmt.Errorf("create git credential API client: %w", err)
	}
	response, err := client.HTTP.GetWorkspaceGitCredentialWithResponse(ctx, &generated.GetWorkspaceGitCredentialRequestOptions{
		PathParams: &generated.GetWorkspaceGitCredentialPath{ID: workspaceID},
		Body:       &generated.GetWorkspaceGitCredentialBody{Protocol: fields["protocol"], Host: fields["host"]},
	})
	if errors.Is(err, context.Canceled) {
		return err
	}
	if response == nil || response.JSON200 == nil {
		return nil
	}
	basic := base64.StdEncoding.EncodeToString(
		[]byte(response.JSON200.Username + ":" + response.JSON200.Password),
	)
	_, err = fmt.Fprintf(stdout,
		"capability[]=authtype\nauthtype=Basic\ncredential=%s\nephemeral=1\n\n", basic)
	return err
}
