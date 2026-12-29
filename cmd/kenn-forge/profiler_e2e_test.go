package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/cli/serve"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/forge/internal/telemetry"
)

func TestServeStartsProfilerListenerE2E(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	root := t.TempDir()
	homeDir := filepath.Join(root, "home")
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(homeDir, 0o700))
	require.NoError(os.MkdirAll(dataDir, 0o700))
	t.Setenv("KENN_FORGE_HOME", homeDir)

	cfgPath := filepath.Join(root, "config.toml")
	// Config validation requires a non-zero port; bindListeners binds an
	// ephemeral loopback listener directly so the test never races on a
	// pre-reserved port.
	installFailingGitHubCLI(t)
	writeMinimalConfig(t, cfgPath, dataDir, 8091)

	type readyAddrs struct {
		app      string
		profiler string
	}
	readyCh := make(chan readyAddrs, 1)
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	rootCmd := newRootCommand(cliOptions{
		RunServer: func(opts serve.Options) error {
			return runServe(runCtx, opts, serveRuntimeDeps{
				newReporter: func(telemetry.Options) telemetry.Client {
					return telemetry.DisabledReporter()
				},
				bindListeners: func(*config.Config) (net.Listener, net.Listener, error) {
					ln, err := (&net.ListenConfig{}).Listen(runCtx, "tcp", "127.0.0.1:0")
					if err != nil {
						return nil, nil, err
					}
					return ln, nil, nil
				},
				onProfilerReady: func(appAddr, profilerAddr string) {
					readyCh <- readyAddrs{app: appAddr, profiler: profilerAddr}
					<-runCtx.Done()
				},
			}, nil)
		},
	})
	rootCmd.SetArgs([]string{
		"serve",
		"--config", cfgPath,
		"--pprof-addr", "127.0.0.1:0",
	})

	var runErr error
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		runErr = rootCmd.Execute()
	}()
	t.Cleanup(func() {
		cancel()
		<-doneCh
	})

	var addrs readyAddrs
	select {
	case addrs = <-readyCh:
	case <-doneCh:
		require.NoError(runErr, "serve exited before listeners became ready")
		require.FailNow("serve exited before signaling readiness")
	case <-t.Context().Done():
		require.FailNow("context canceled while waiting for serve readiness")
	}

	require.FileExists(runtimelock.MetadataPath(dataDir))
	require.NotEmpty(addrs.profiler)

	client := &http.Client{}
	t.Cleanup(client.CloseIdleConnections)

	healthBody := getHTTPBody(t, client, "http://"+addrs.app+"/livez")
	profilerURL := "http://" + addrs.profiler
	profilerBody := getHTTPBody(t, client, profilerURL+"/debug/pprof/")

	assert.Contains(healthBody, `"status":"ok"`)
	assert.Contains(profilerBody, "Types of profiles available")

	_, profilerPort, err := net.SplitHostPort(addrs.profiler)
	require.NoError(err)

	assert.Equal(
		http.StatusForbidden,
		profilerStatus(
			t,
			client,
			profilerURL+"/debug/pprof/",
			"localhost:"+profilerPort,
			nil,
		),
	)
	assert.Equal(
		http.StatusForbidden,
		profilerStatus(
			t,
			client,
			profilerURL+"/debug/pprof/",
			"",
			map[string]string{"Sec-Fetch-Site": "cross-site"},
		),
	)
	assert.Equal(
		http.StatusForbidden,
		profilerStatus(
			t,
			client,
			profilerURL+"/debug/pprof/",
			"",
			map[string]string{"Origin": "http://example.com"},
		),
	)
	assert.Equal(
		http.StatusForbidden,
		profilerStatus(
			t,
			client,
			profilerURL+"/debug/pprof/",
			"",
			map[string]string{
				"User-Agent": "Mozilla/5.0 AppleWebKit/537.36 Chrome/125.0.0.0 Safari/537.36",
			},
		),
	)
	assert.Equal(
		http.StatusBadRequest,
		profilerStatus(
			t,
			client,
			profilerURL+"/debug/pprof/profile?seconds=31",
			"",
			nil,
		),
	)
	assert.Equal(
		http.StatusBadRequest,
		profilerStatus(
			t,
			client,
			profilerURL+"/debug/pprof/heap?seconds=31",
			"",
			nil,
		),
	)

	cancel()
	<-doneCh
	require.NoError(runErr)
	assert.NoFileExists(runtimelock.MetadataPath(dataDir))
}

func profilerStatus(
	t *testing.T,
	client *http.Client,
	url string,
	host string,
	headers map[string]string,
) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	if host != "" {
		req.Host = host
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	return resp.StatusCode
}

func getHTTPBody(
	t *testing.T,
	client *http.Client,
	url string,
) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "GET %s: %s", url, body)
	return string(body)
}
