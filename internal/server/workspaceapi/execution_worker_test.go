package workspaceapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/devbox"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/platform"
)

func TestExecutionWorkerLocalProjectRoutes(t *testing.T) {
	t.Parallel()
	database := dbtest.Open(t)
	repo := gitfixture.NewRepository(t, false)
	manager := workspacetest.NewManager(t, database, t.TempDir())
	manager.SetExecutionWorker(config.ExecutionWorker{Enabled: true, CommitName: "Developer", CommitEmail: "developer@example.com", BrokerSocket: filepath.Join(t.TempDir(), "broker.sock")}, "/opt/example/forge")
	handler := New(Deps{DB: database, Workspaces: manager, ExecutionWorker: config.ExecutionWorker{Enabled: true, BrokerSocket: filepath.Join(t.TempDir(), "broker.sock")}})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(t, handler.Shutdown(ctx))
	})
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	handler.RegisterExecution(api)
	handler.RegisterWorker(api)
	request := func(method, path string, body any) *httptest.ResponseRecorder {
		payload, err := json.Marshal(body)
		require.NoError(t, err)
		r := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	registered := request(http.MethodPost, "/projects", map[string]any{"local_path": repo.Dir, "display_name": "site"})
	require.Equal(t, http.StatusCreated, registered.Code, registered.Body.String())
	var project struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(registered.Body.Bytes(), &project))
	require.NotEmpty(t, project.ID)
	listed := request(http.MethodGet, "/projects", nil)
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
	assert.Contains(t, listed.Body.String(), project.ID)
	created := request(http.MethodPost, "/projects/"+project.ID+"/workspaces", map[string]any{"branch": "feature"})
	require.Equal(t, http.StatusAccepted, created.Code, created.Body.String())
	assert.Contains(t, created.Body.String(), project.ID)
	var createdWorkspace struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createdWorkspace))
	require.NotEmpty(t, createdWorkspace.ID)
	require.Eventually(t, func() bool {
		ws, err := database.GetWorkspace(t.Context(), createdWorkspace.ID)
		return err == nil && ws != nil && ws.Status == "ready"
	}, 10*time.Second, 50*time.Millisecond)
	push := request(http.MethodPost, "/workspaces/"+createdWorkspace.ID+"/push", nil)
	assert.Equal(t, http.StatusBadRequest, push.Code, push.Body.String())
	provider := request(http.MethodPost, "/worker/workspaces", map[string]any{
		"repository": map[string]any{"provider": "gitlab", "platform_host": "gitlab.com", "owner": "acme", "name": "site", "clone_url": "", "default_branch": "main"},
		"branch":     "feature", "reuse_existing_branch": false,
	})
	assert.Equal(t, http.StatusBadRequest, provider.Code, provider.Body.String())
	provider = request(http.MethodPost, "/worker/workspaces", map[string]any{
		"repository": map[string]any{"provider": "github", "platform_host": "github.com", "owner": "acme", "name": "site", "clone_url": "", "default_branch": "main"},
		"branch":     "feature", "reuse_existing_branch": false,
	})
	assert.Equal(t, http.StatusForbidden, provider.Code, provider.Body.String())
}

// serveWorkerCredential answers broker credential requests on a Unix socket
// with a credential for the given integer GitHub repository ID.
func serveWorkerCredential(t *testing.T, repositoryID int64) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "forge-broker-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "broker.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(devbox.Credential{
				Token: "fixture-token", ExpiresAt: time.Now().Add(time.Hour),
				Writable: true, GitHubUserID: 1234, RepositoryID: repositoryID,
				DefaultBranch: "main",
			}))
		}),
		ReadHeaderTimeout: time.Second,
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return socket
}

func TestAdmitWorkerRepositoryUsesIntegerRepositoryID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		suppliedRepoID int64
		wantAdmitted   bool
	}{
		{name: "matching supplied id", suppliedRepoID: 4242, wantAdmitted: true},
		{name: "no supplied id", wantAdmitted: true},
		{name: "different supplied id", suppliedRepoID: 5151},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			database := dbtest.Open(t)
			handler := New(Deps{
				DB: database,
				ExecutionWorker: config.ExecutionWorker{
					Enabled: true, GitHubUserID: 1234,
					BrokerSocket: serveWorkerCredential(t, 4242),
				},
				EnrichmentDisabled: true,
			})
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
				defer cancel()
				require.NoError(handler.Shutdown(ctx))
			})

			credential, err := handler.admitWorkerRepository(t.Context(), db.WorkspaceLaunchRepository{
				Provider: "github", PlatformHost: "github.com",
				Key: platform.RepositoryIDKey(tt.suppliedRepoID), Owner: "acme", Name: "widget",
			})

			entry, lookupErr := database.GetRepositoryByProviderID(t.Context(), platform.RepositoryIdentity{
				Provider: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(4242),
			})
			require.NoError(lookupErr)
			if !tt.wantAdmitted {
				var problem *httpapi.ProblemError
				require.ErrorAs(err, &problem)
				assert.Equal(http.StatusBadRequest, problem.Status)
				assert.Nil(entry, "a rejected repository must not be recorded")
				return
			}
			require.NoError(err)
			assert.Equal(int64(4242), credential.RepositoryID)
			require.NotNil(entry)
			assert.Equal("acme", entry.Repository.Owner)
			assert.Equal("widget", entry.Repository.Name)
			assert.Equal("main", entry.Repository.DefaultBranch)
		})
	}
}
