package main

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"

	"github.com/spf13/cobra"
	"go.kenn.io/forge/internal/apiclient/health"
)

func newHealthcheckCommand() *cobra.Command {
	var host, port string
	cmd := &cobra.Command{
		Use:   "healthcheck",
		Short: "Exit 0 when the server is ready",
		Long: `Request /healthz and exit 0 when the server is ready.

Container health checks can run this command directly. It reads no
configuration file, so pass --host and --port when a flag or the
configuration file sets the listen address.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkHealth(cmd.Context(), net.JoinHostPort(host, port)); err != nil {
				return fmt.Errorf("healthcheck: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&host, "host", "127.0.0.1", "server IP")
	cmd.Flags().StringVar(&port, "port", cmp.Or(os.Getenv("KENN_FORGE_PORT"), "8091"), "server port")
	return cmd
}

func checkHealth(ctx context.Context, authority string) error {
	client, err := health.NewDefaultClient("http://" + authority)
	if err != nil {
		return err
	}
	// A proxy cannot reach this machine's own listener.
	direct := &http.Client{Transport: &http.Transport{Proxy: nil}}
	resp, err := client.GetHealthzRaw(ctx, direct, func(_ context.Context, req *http.Request) error {
		// trust_reverse_proxy rejects requests that name no forwarded host.
		req.Header.Set("X-Forwarded-Host", authority)
		return nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("server returned %s", resp.Status)
	}
	return nil
}
