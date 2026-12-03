package main

import (
	"encoding/json"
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
	bin := buildForge(t)
	root := t.TempDir()
	var pauseUntil, listedAt atomic.Int64
	var initialRequests atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/projects/group/first") {
			now := time.Now().UnixNano()
			if pauseUntil.CompareAndSwap(0, now+int64(3*time.Second)) {
				initialRequests.Add(1)
				w.Header().Set("Retry-After", "3")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			if now < pauseUntil.Load() {
				initialRequests.Add(1)
			}
		}
		if strings.Contains(r.URL.Path, "/groups/group/projects") {
			listedAt.CompareAndSwap(0, time.Now().UnixNano())
			_, _ = io.WriteString(w, `[{"id":42,"path":"repo-new","path_with_namespace":"group/repo-new","name":"repo-new"}]`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/projects/42") || strings.HasSuffix(r.URL.Path, "/projects/group/repo-new") {
			_, _ = io.WriteString(w, `{"id":42,"path":"repo-new","path_with_namespace":"group/repo-new","name":"repo-new"}`)
			return
		}
		if strings.Contains(r.URL.Path, "/projects/") && !strings.HasSuffix(r.URL.Path, "/issues") && !strings.HasSuffix(r.URL.Path, "/merge_requests") {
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
	process.Env = append(os.Environ(), "KENN_FORGE_LOG_LEVEL=warn", "TEST_GITLAB_DISCOVERY_TOKEN=token", "SSL_CERT_FILE="+certPath)
	require.NoError(t, process.Start())
	t.Cleanup(func() { _ = process.Process.Signal(syscall.SIGTERM); _ = process.Wait() })
	statusURL := fmt.Sprintf("http://127.0.0.1:%d/api/v1/sync/status", port)
	require.Eventually(t, func() bool {
		until := pauseUntil.Load()
		if until == 0 || time.Now().UnixNano() >= until {
			return false
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, statusURL, nil)
		if err != nil {
			return false
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return false
		}
		var status struct {
			Running   bool       `json:"running"`
			LastRunAt *time.Time `json:"last_run_at"`
		}
		err = json.NewDecoder(response.Body).Decode(&status)
		_ = response.Body.Close()
		return err == nil && response.StatusCode == http.StatusOK && !status.Running && status.LastRunAt != nil
	}, 6*time.Second, 50*time.Millisecond)
	require.EqualValues(t, 1, initialRequests.Load())
	require.Zero(t, listedAt.Load())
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
	}, 10*time.Second, 100*time.Millisecond)
	require.EqualValues(t, 1, initialRequests.Load())
	require.Positive(t, pauseUntil.Load())
	require.GreaterOrEqual(t, listedAt.Load(), pauseUntil.Load())
}
