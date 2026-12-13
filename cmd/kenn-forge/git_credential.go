package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/spf13/cobra"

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
		return nil
	}
	req, err := generated.NewGetWorkspaceGitCredentialRequest(ctx, daemon.BaseURL+"/api/v1", &generated.GetWorkspaceGitCredentialRequestOptions{
		PathParams: &generated.GetWorkspaceGitCredentialPath{ID: workspaceID},
		Body:       &generated.GetWorkspaceGitCredentialBody{Protocol: fields["protocol"], Host: fields["host"]},
	})
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := daemon.Client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var credential generated.GetWorkspaceGitCredentialResponse
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, 64<<10), &credential); err != nil {
		return fmt.Errorf("read git credential: %w", err)
	}
	_, err = fmt.Fprintf(stdout, "username=%s\npassword=%s\n\n", credential.Username, credential.Password)
	return err
}
