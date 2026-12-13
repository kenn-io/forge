package githubappcli

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/githubapp/ui"
	"go.kenn.io/forge/internal/testutil/secrettest"
)

// TestFlowServerServesEmbeddedAssetsAndFlowContract pins the loopback
// server's browser surface: the setup page and flow contract are only
// reachable through the per-flow setup URL, and the hand-off contract
// only exists once a create flow has been prepared.
func TestFlowServerServesEmbeddedAssetsAndFlowContract(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	flow, err := newFlowServer(t.Context(), io.Discard)
	require.NoError(err)
	t.Cleanup(flow.Close)

	// The root always answers with a usable HTML page: the built
	// Svelte app when the dist was embedded by `make build`, or an
	// explicit "rebuild with make build" explanation when only the
	// committed stub is present (plain go test / go build).
	resp := doGet(t, nil, flow.localBase+"/")
	_ = resp.Body.Close()
	assert.Equal(http.StatusNotFound, resp.StatusCode)

	resp = doGet(t, nil, flow.setupURL())
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NoError(err)
	assert.Equal(http.StatusOK, resp.StatusCode)
	assert.Contains(resp.Header.Get("Content-Type"), "text/html")
	if ui.HasBuiltApp() {
		assert.Contains(string(body), `<div id="app">`)
	} else {
		assert.Contains(string(body), "make build")
	}

	// Before a flow is prepared there is nothing to hand to GitHub.
	resp = doGet(t, nil, flow.localBase+"/flow.json")
	_ = resp.Body.Close()
	assert.Equal(http.StatusNotFound, resp.StatusCode)

	resp = doGet(t, nil, flow.setupURL()+"flow.json")
	_ = resp.Body.Close()
	assert.Equal(http.StatusNotFound, resp.StatusCode)

	flow.setFlow("https://example.test/settings/apps/new?state=s", `{"name":"x"}`, "x", "github.com")
	resp = doGet(t, nil, flow.localBase+"/flow.json")
	_ = resp.Body.Close()
	assert.Equal(http.StatusNotFound, resp.StatusCode)

	resp = doGet(t, nil, flow.setupURL()+"flow.json")
	defer resp.Body.Close()
	assert.Equal(http.StatusOK, resp.StatusCode)
	assert.Equal("application/json", resp.Header.Get("Content-Type"))

	// A callback with a wrong state must be rejected, and a good one
	// must land the browser on the setup page's done view.
	resp = doGet(t, nil, flow.localBase+flow.callbackPath+"?code=c&state=wrong")
	_ = resp.Body.Close()
	assert.Equal(http.StatusBadRequest, resp.StatusCode)

	resp = doGet(t, nil, flow.localBase+flow.callbackPath+"?code=c")
	_ = resp.Body.Close()
	assert.Equal(http.StatusBadRequest, resp.StatusCode)

	noRedirect := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp = doGet(t, noRedirect, flow.localBase+flow.callbackPath+"?code=c&state="+flow.state)
	_ = resp.Body.Close()
	assert.Equal(http.StatusFound, resp.StatusCode)
	assert.Equal(flow.setupURL()+"?step=done", resp.Header.Get("Location"))
	assert.Equal("c", <-flow.codeCh)

	// Once the callback consumed the flow, re-serving the manifest
	// would let a refreshed create tab auto-submit again and register
	// a second app nothing records.
	resp = doGet(t, nil, flow.setupURL()+"flow.json")
	_ = resp.Body.Close()
	assert.Equal(http.StatusNotFound, resp.StatusCode,
		"flow.json must die once the callback consumed the flow")
}

func doGet(t *testing.T, client *http.Client, rawURL string) *http.Response {
	t.Helper()
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	return resp
}

func TestWritePrivateKeyRejectsHostileSlugs(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	configPath := filepath.Join(t.TempDir(), "config.toml")
	// The slug comes from the manifest conversion response; a
	// compromised GHES host must not steer the key write outside the
	// config directory.
	for _, slug := range []string{
		"../evil", "a/b", "a\\b", "..", ".", "", "a..b/../c", "-leading", "trailing-",
	} {
		_, err := writePrivateKey(io.Discard, configPath, "github.com", slug, "pem")
		require.Error(err, "slug %q must be rejected", slug)
	}
	_, err := writePrivateKey(io.Discard, configPath, "../up", "kenn-forge-ok", "pem")
	require.Error(err, "hostile host must be rejected")

	path, err := writePrivateKey(io.Discard, configPath, "github.com", "kenn-forge-3f9a2c", "pem-bytes")
	require.NoError(err)
	assert.True(filepath.IsAbs(path), "key path %q must be absolute", path)
	assert.Equal(filepath.Dir(configPath), filepath.Dir(path))

	// Slugs are only unique per host; same slug on another host must
	// land in a different file instead of overwriting the first key.
	other, err := writePrivateKey(io.Discard, configPath, "ghe.example.com", "kenn-forge-3f9a2c", "pem-2")
	require.NoError(err)
	assert.NotEqual(path, other, "per-host keys must not collide")
}

// TestWritePrivateKeyPreservesConfigDirMode pins that an existing config
// directory, which may be shared, is never chmodded; the user is warned.
func TestWritePrivateKeyPreservesConfigDirMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not restrict access on Windows")
	}
	require := require.New(t)
	assert := assert.New(t)
	dir := secrettest.Dir(t)
	require.NoError(os.Chmod(dir, 0o775))

	var out bytes.Buffer
	path, err := writePrivateKey(&out, filepath.Join(dir, "config.toml"), "github.com", "app", "pem-bytes")
	require.NoError(err)
	assert.FileExists(path)
	assert.Contains(out.String(), "fix its permissions")
	info, err := os.Stat(dir)
	require.NoError(err)
	assert.Equal(os.FileMode(0o775), info.Mode().Perm())
}

// TestWritePrivateKeyKeepsUnreadableKey pins that a key the daemon would
// reject is kept, since GitHub returns it only once, and reported.
func TestWritePrivateKeyKeepsUnreadableKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not restrict access on Windows")
	}
	require := require.New(t)
	assert := assert.New(t)
	parent := secrettest.Dir(t)
	dir := filepath.Join(parent, "config")
	require.NoError(os.Mkdir(dir, 0o700))
	require.NoError(os.Chmod(parent, 0o775))

	var out bytes.Buffer
	path, err := writePrivateKey(&out, filepath.Join(dir, "config.toml"), "github.com", "app", "pem-bytes")
	require.NoError(err)
	assert.FileExists(path)
	assert.Contains(out.String(), "parent directory is writable by group or others")
}

// TestWritePrivateKeyErrorsOmitPath pins that key write failures, which can
// reach logs, do not say where keys live.
func TestWritePrivateKeyErrorsOmitPath(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := secrettest.Dir(t)
	configPath := filepath.Join(dir, "config.toml")
	_, err := writePrivateKey(io.Discard, configPath, "github.com", "app", "pem")
	require.NoError(err)

	_, err = writePrivateKey(io.Discard, configPath, "github.com", "app", "pem")
	require.Error(err)
	require.ErrorContains(err, "github-app-github.com-app.pem already exists")
	assert.NotContains(err.Error(), dir)

	// A file where the config directory belongs fails before the key write.
	blocker := filepath.Join(dir, "blocker")
	require.NoError(os.WriteFile(blocker, nil, 0o600))
	_, err = writePrivateKey(io.Discard, filepath.Join(blocker, "config.toml"), "github.com", "app", "pem")
	require.Error(err)
	assert.NotContains(err.Error(), dir)

	// A name too long for the filesystem fails in the key write itself.
	_, err = writePrivateKey(io.Discard, configPath, "github.com", strings.Repeat("a", 300), "pem")
	require.Error(err)
	assert.NotContains(err.Error(), dir)
}
