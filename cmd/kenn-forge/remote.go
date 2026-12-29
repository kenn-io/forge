package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/spf13/cobra"
	"go.kenn.io/forge/internal/config"
)

type remoteDocument struct {
	Version int `json:"version"`
	config.Remote
}

func newRemoteCommand() *cobra.Command {
	var path string
	cmd := &cobra.Command{Use: "remote", Short: "Manage the saved Forge client connection"}
	cmd.PersistentFlags().StringVar(&path, "config", config.DefaultConfigPath(), "path to config file")
	var configureJSON, showJSON bool
	configure := &cobra.Command{
		Use:     "configure",
		Short:   "Replace the saved remote from a version 1 JSON document on stdin",
		Example: `  echo '{"version":1,"url":"https://forge.example.test","token_env":"FORGE_BEARER"}' | kenn-forge remote configure`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			remote, err := readRemoteDocument(cmd.InOrStdin())
			if err != nil {
				return &cliExitError{2, err}
			}
			if err := config.SaveRemote(path, remote); err != nil {
				return err
			}
			if configureJSON {
				return showRemote(cmd.OutOrStdout(), remote, true)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "Saved remote", remote.URL)
			return err
		},
	}
	configure.Flags().BoolVar(&configureJSON, "json", false, "print the saved connection as JSON")
	show := &cobra.Command{
		Use:   "show",
		Short: "Show the saved remote with the bearer token redacted",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			remote, err := config.LoadRemote(path)
			if err != nil {
				return err
			}
			return showRemote(cmd.OutOrStdout(), remote, showJSON)
		},
	}
	show.Flags().BoolVar(&showJSON, "json", false, "print compact JSON")
	cmd.AddCommand(configure, show, &cobra.Command{
		Use:   "remove",
		Short: "Remove the saved remote if present",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return config.SaveRemote(path, nil)
		},
	})
	return cmd
}

func readRemoteDocument(r io.Reader) (*config.Remote, error) {
	const limit = 16 << 10
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("remote configuration exceeds 16 KiB")
	}
	var doc remoteDocument
	if json.Unmarshal(data, &doc, json.RejectUnknownMembers(true)) != nil || doc.Version != 1 {
		return nil, errors.New("expected a version 1 remote configuration JSON document")
	}
	// A JSON null decodes to a Go zero value, which would silently drop
	// a credential source or disable certificate pinning.
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, errors.New("expected a JSON object")
	}
	for _, field := range fields {
		if field == nil || field == "" {
			return nil, errors.New("omit unused remote settings instead of sending null or empty strings")
		}
	}
	if argv, ok := fields["credential_provider"].([]any); ok && slices.Contains(argv, nil) {
		return nil, errors.New("credential_provider arguments must be strings")
	}
	if err := doc.Validate(); err != nil {
		return nil, err
	}
	return &doc.Remote, nil
}

func showRemote(w io.Writer, remote *config.Remote, asJSON bool) error {
	if remote == nil {
		if asJSON {
			return json.MarshalWrite(w, nil)
		}
		_, err := fmt.Fprintln(w, "No remote configured.")
		return err
	}
	doc := remoteDocument{Version: 1, Remote: *remote}
	if doc.Token != "" {
		doc.Token = "[redacted]"
	}
	if asJSON {
		return json.MarshalWrite(w, doc)
	}
	return json.MarshalEncode(jsontext.NewEncoder(w, jsontext.WithIndent("  ")), doc)
}
