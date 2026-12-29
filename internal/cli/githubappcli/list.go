package githubappcli

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/kit/tui/termtext"
)

type appStatus struct {
	Host                string `json:"host"`
	Role                string `json:"role"`
	AppID               int64  `json:"app_id"`
	Slug                string `json:"slug"`
	Owner               string `json:"owner,omitempty"`
	OwnerType           string `json:"owner_type,omitempty"`
	InstallationID      int64  `json:"installation_id,omitempty"`
	InstallationAccount string `json:"installation_account,omitempty"`
	RateLimit           int    `json:"rate_limit,omitempty"`
	RateRemaining       int    `json:"rate_remaining,omitempty"`
	RateResetsAt        string `json:"rate_resets_at,omitempty"`
	Error               string `json:"error,omitempty"`
}

func newListCommand(env *appEnv) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List configured apps with installation and rate-limit state",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runWithInterrupt(cmd, func(ctx context.Context) error {
				return runList(ctx, asJSON, env)
			})
		},
	}
	registerConfigFlag(cmd, env)
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON instead of a table")
	registerTestFlags(cmd, env)
	return cmd
}

func runList(ctx context.Context, asJSON bool, env *appEnv) error {
	cfg, err := env.loadConfig()
	if err != nil {
		return err
	}
	if len(cfg.GitHubApps) == 0 {
		fmt.Fprintln(env.stdout,
			"no github apps configured; run \"kenn-forge github-app create\" to add one")
		return nil
	}

	statuses := make([]appStatus, 0, len(cfg.GitHubApps))
	for _, app := range cfg.GitHubApps {
		status := appStatus{
			Host:                app.Host,
			Role:                app.Role,
			AppID:               app.AppID,
			Slug:                app.Slug,
			Owner:               app.Owner,
			OwnerType:           app.OwnerType,
			InstallationID:      app.InstallationID,
			InstallationAccount: app.InstallationAccount,
		}
		if status.Role == "" {
			status.Role = config.GitHubAppRoleSync
		}
		if err := env.fillLiveStatus(ctx, cfg, app, &status); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			status.Error = err.Error()
		}
		statuses = append(statuses, status)
	}

	if asJSON {
		enc := jsontext.NewEncoder(env.stdout, jsontext.WithIndentPrefix(""), jsontext.WithIndent("  "))
		return json.MarshalEncode(enc, statuses)
	}
	rows := [][]string{{"HOST", "ROLE", "APP ID", "SLUG", "OWNER", "INSTALLATION", "ACCOUNT", "RATE (CORE)", "STATUS"}}
	for _, s := range statuses {
		rate, owner, install, account := "-", "-", "-", "-"
		if s.Owner != "" {
			owner = s.Owner
		}
		if s.InstallationID != 0 {
			install = strconv.FormatInt(s.InstallationID, 10)
		}
		if s.InstallationAccount != "" {
			account = s.InstallationAccount
		}
		if s.RateLimit > 0 {
			rate = fmt.Sprintf("%d/%d resets %s", s.RateRemaining, s.RateLimit, s.RateResetsAt)
		}
		status := "ok"
		if s.Error != "" {
			status = s.Error
		} else if s.InstallationID == 0 {
			status = "not installed"
		}
		rows = append(rows, []string{
			s.Host, s.Role, strconv.FormatInt(s.AppID, 10), s.Slug, owner, install, account, rate, status,
		})
	}
	return termtext.WriteTable(env.stdout, rows)
}

// fillLiveStatus queries GitHub for the app's current installation
// and, when installed, the rate budget of a freshly minted token.
// Sync installations limited to selected repositories are checked against
// the configured repos: a manually edited or restored config can carry an
// installation the CLI never verified, and surfacing the gap here beats
// discovering it as sync-time 404s. Archive installations intentionally allow
// partial coverage and use normal routes elsewhere.
func (env *appEnv) fillLiveStatus(
	ctx context.Context, cfg *config.Config, app config.GitHubAppConfig, status *appStatus,
) error {
	client := env.apiClient(app.Host)
	jwt, err := appJWT(app, env.now())
	if err != nil {
		return err
	}
	if _, err := client.GetApp(ctx, jwt); err != nil {
		return err
	}
	if app.InstallationID == 0 {
		return nil
	}
	token, err := client.CreateInstallationToken(ctx, jwt, app.InstallationID, nil)
	if err != nil {
		return err
	}
	rate, err := client.CoreRateLimit(ctx, token.Token)
	if err != nil {
		return err
	}
	status.RateLimit = rate.Limit
	status.RateRemaining = rate.Remaining
	status.RateResetsAt = time.Unix(rate.Reset, 0).UTC().Format(time.RFC3339)

	installs, err := client.ListInstallations(ctx, jwt)
	if err != nil {
		return err
	}
	for _, install := range installs {
		if install.ID != app.InstallationID ||
			strings.EqualFold(install.RepositorySelection, "all") {
			continue
		}
		accessible, err := client.ListInstallationRepositories(ctx, token.Token)
		if err != nil {
			return err
		}
		if app.Role != config.GitHubAppRoleArchive {
			if missing := missingSelectedRepos(
				cfg, app.Host, install.Account.Login, accessible,
			); len(missing) > 0 {
				return fmt.Errorf(
					"installation does not cover %s; edit its repository access on GitHub",
					strings.Join(missing, ", "),
				)
			}
		}
	}
	return nil
}
