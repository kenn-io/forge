package kata

import (
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	katacatalog "go.kenn.io/forge/internal/kata"
)

type trackedKataServer struct {
	target         string
	newConnections atomic.Int64
}

func (s *trackedKataServer) connState(_ net.Conn, state http.ConnState) {
	if state == http.StateNew {
		s.newConnections.Add(1)
	}
}

func startTrackedKataUnixServer(t *testing.T, handler http.Handler) *trackedKataServer {
	t.Helper()
	t.Setenv("TMPDIR", "/tmp") // Keep Unix socket paths below macOS' length limit.
	socketPath := filepath.Join(t.TempDir(), "kata.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socketPath)
	require.NoError(t, err)

	tracked := &trackedKataServer{target: "unix://" + socketPath}
	server := &http.Server{Handler: handler, ConnState: tracked.connState}
	done := make(chan struct{})
	go func() {
		_ = server.Serve(listener)
		close(done)
	}()
	t.Cleanup(func() {
		require.NoError(t, server.Close())
		<-done
	})
	return tracked
}

func TestKataProjectMappingsReusesUnixConnection(t *testing.T) {
	require := require.New(t)

	upstream := startTrackedKataUnixServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/health" {
			_, _ = w.Write([]byte(`{"ok":true,"api_schema_version":"0.10.0"}`))
			return
		}
		if r.URL.Path != "/api/v1/projects" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"projects":[{"uid":"project-example","name":"Example Project"}]}`))
	}))

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataProxyCatalog(t, home, `
[[daemon]]
name = "desktop"
url = "`+upstream.target+`"
`)
	srv, _ := setupTestServer(t)

	for range 2 {
		rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/project-mappings", nil)
		require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	}

	require.Equal(int64(1), upstream.newConnections.Load())
}

func TestKataDaemonClientsReuseTCPConnection(t *testing.T) {
	tracked := &trackedKataServer{}
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"uid":"` + testKataIssueUID + `"}`))
	}))
	upstream.Config.ConnState = tracked.connState
	upstream.Start()
	t.Cleanup(upstream.Close)

	handler := New(Deps{})
	for _, id := range []string{"first", "second"} {
		daemon := katacatalog.Daemon{ID: id, URL: upstream.URL}
		client, baseURL, err := handler.kataDaemonHTTPClient(daemon)
		require.NoError(t, err)
		detail, err := (&kataDaemonClient{
			daemon: daemon, client: client, baseURL: strings.TrimSuffix(baseURL, "/"),
		}).IssueDetail(t.Context(), testKataIssueUID)
		require.NoError(t, err)
		assert.JSONEq(t, `{"uid":"`+testKataIssueUID+`"}`, string(detail))
	}

	assert.Equal(t, int64(1), tracked.newConnections.Load())
}
