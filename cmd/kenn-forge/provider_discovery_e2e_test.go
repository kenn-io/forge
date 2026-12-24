package main

import (
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/procutil"
)

func TestStartupRetriesPausedGitLabGlobE2E(t *testing.T) {
	t.Parallel()
	bin := forgeProgram(t, programSettings{})
	root := t.TempDir()
	started := make(chan struct{})
	var attempts atomic.Int32
	var recovered atomic.Bool
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/projects/group/first") {
			attempt := attempts.Add(1)
			if attempt == 1 {
				close(started)
			}
			// Two rounds show that startup keeps retrying. Each waits a real second.
			if attempt <= 2 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			recovered.Store(true)
		}
		if strings.Contains(r.URL.Path, "/groups/group/projects") {
			if !recovered.Load() {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = io.WriteString(w, `[{"id":42,"path":"repo-new","path_with_namespace":"group/repo-new","name":"repo-new"}]`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/projects/42") || strings.HasSuffix(r.URL.Path, "/projects/group/repo-new") {
			_, _ = io.WriteString(w, `{"id":42,"path":"repo-new","path_with_namespace":"group/repo-new","name":"repo-new"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/projects/group/first") || strings.HasSuffix(r.URL.Path, "/projects/41") {
			_, _ = io.WriteString(w, `{"id":41,"path":"first","path_with_namespace":"group/first","name":"first"}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(upstream.Close)
	certPath := filepath.Join(root, "provider-cert.pem")
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: upstream.Certificate().Raw}), 0o600))
	cfgPath := filepath.Join(root, "config.toml")
	port := reserveFreePort(t)
	writeMinimalConfig(t, cfgPath, filepath.Join(root, "data"), port)
	contents, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	host := upstream.Listener.Addr().String()
	contents = append(contents, fmt.Appendf(nil, `
[[repos]]
platform = "gitlab"
platform_host = %q
owner = "group"
name = "first"
token_env = "TEST_GITLAB_DISCOVERY_TOKEN"

[[repos]]
platform = "gitlab"
platform_host = %q
owner = "group"
name = "repo-*"
token_env = "TEST_GITLAB_DISCOVERY_TOKEN"
`, host, host)...)
	require.NoError(t, os.WriteFile(cfgPath, contents, 0o600))
	process := procutil.CommandContext(t.Context(), bin, "serve", "--config", cfgPath)
	process.Stdout = os.Stderr
	process.Stderr = os.Stderr
	process.Env = programEnv(
		t, filepath.Join(root, "home"),
		"TEST_GITLAB_DISCOVERY_TOKEN=token", "SSL_CERT_FILE="+certPath,
	)
	require.NoError(t, process.Start())
	t.Cleanup(func() { _ = process.Process.Signal(syscall.SIGTERM); _ = process.Wait() })
	select {
	case <-started:
	case <-time.After(60 * time.Second):
		require.FailNow(t, "provider discovery did not start")
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/api/v1/repos", port)
	require.Eventually(t, func() bool {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if err != nil {
			return false
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return false
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		return err == nil && response.StatusCode == http.StatusOK && strings.Contains(string(body), `"repo-new"`)
	}, 15*time.Second, 100*time.Millisecond)
}
