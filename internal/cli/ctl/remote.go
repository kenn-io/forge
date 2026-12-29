package ctl

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonclient"
)

const RemoteCommandMarker = "forge.io/remote-command"

// RemoteClient selects the HTTP target for API commands and MCP. A nil
// client leaves discovery to the command's normal local path.
func RemoteClient(flags *pflag.FlagSet, path string, timeout time.Duration) (*daemonclient.Client, error) {
	local, _ := flags.GetBool("local")
	if local {
		if flags.Changed("server") || flags.Changed("token") {
			return nil, errors.New("--local cannot be combined with --server or --token")
		}
		return nil, nil
	}
	server := strings.TrimSpace(os.Getenv("KENN_FORGE_SERVER"))
	token := os.Getenv("KENN_FORGE_TOKEN")
	if flags.Changed("server") {
		override, _ := flags.GetString("server")
		override = strings.TrimSpace(override)
		if server != "" && !sameBaseURL(server, override) {
			// The environment token belongs to the environment's server.
			token = ""
		}
		server = override
	}
	if flags.Changed("token") {
		token, _ = flags.GetString("token")
		if token == "" {
			return nil, errors.New("--token cannot be empty")
		}
	}

	saved, err := config.LoadRemote(path)
	// Naming the same server explicitly must not bypass a broken pin.
	if err != nil && (server == "" || (saved != nil && sameBaseURL(server, saved.URL))) {
		return nil, err
	}
	if server != "" && (saved == nil || !sameBaseURL(server, saved.URL)) {
		// Preserve discovery for an explicit local daemon URL. Never take a
		// token, trust anchor or HTTP exception to a different base URL.
		if token == "" && strings.HasPrefix(server, "http://") {
			if daemon, err := daemonclient.Discover(path, timeout); err == nil && matchesDaemon(server, daemon.BaseURL) {
				daemon.Client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
				return &daemon, nil
			}
		}
		saved = &config.Remote{URL: server}
	}
	if saved == nil {
		if flags.Changed("token") {
			return nil, errors.New("--token requires --server or a saved remote")
		}
		return nil, nil
	}
	if token != "" {
		saved.Token, saved.TokenEnv, saved.TokenFile, saved.CredentialProvider = token, "", "", nil
	}
	return daemonclient.NewRemote(*saved, path, timeout)
}

func sameBaseURL(a, b string) bool {
	return strings.TrimRight(a, "/") == strings.TrimRight(b, "/")
}
