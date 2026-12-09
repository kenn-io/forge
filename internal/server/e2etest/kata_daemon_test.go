package e2etest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/kata"
)

func TestKataLocalDaemonChallengeIsReportedDownE2E(t *testing.T) { //nolint:paralleltest // t.Setenv writes KATA_HOME, KATA_AUTH_TOKEN, KATA_DB
	assert := assert.New(t)
	require := require.New(t)

	var mu sync.Mutex
	authorizations := []string{}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authorizations = append(authorizations, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("ETag", `"upstream"`)
		w.Header().Set("WWW-Authenticate", `Bearer realm="kata"`)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"Authentication required"}`))
	}))
	defer daemon.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_AUTH_TOKEN", "")
	t.Setenv("KATA_DB", "")
	writeKataE2ECatalog(t, home, `
active_daemon = "local"

[[daemon]]
name = "local"
local = true
`)
	writeKataE2ERuntimeRecord(t, daemon.URL)
	srv, _ := setupTestServer(t)
	forge := httptest.NewServer(srv)
	defer forge.Close()

	client, err := apiclient.New(forge.URL)
	require.NoError(err)
	roster, err := client.HTTP.ListKataDaemonsWithResponse(t.Context())
	require.NoError(err)
	require.Equal(http.StatusOK, roster.StatusCode, string(roster.Body))
	require.NotNil(roster.JSON200)
	require.NotNil(roster.JSON200.Daemons)
	require.Len(roster.JSON200.Daemons, 1)
	localDaemon := roster.JSON200.Daemons[0]
	assert.Equal("local", localDaemon.ID)
	assert.Equal("none", localDaemon.Auth)
	assert.Equal("down", localDaemon.Health)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal([]string{""}, authorizations)
}

func TestKataLocalDaemonTokenEnvIsNotUsedForNarrowReadsE2E(t *testing.T) { //nolint:paralleltest // t.Setenv writes KATA_HOME, KATA_AUTH_TOKEN, KATA_DB, KENN_FORGE_KATA_MISSING_TOKEN
	assert := assert.New(t)
	require := require.New(t)

	var mu sync.Mutex
	authorizations := []string{}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authorizations = append(authorizations, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.URL.Path == "/api/v1/ui/references" {
			_, _ = w.Write([]byte(`{"issues":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"api_schema_version":"0.10.0"}`))
	}))
	defer daemon.Close()

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_AUTH_TOKEN", "")
	t.Setenv("KATA_DB", "")
	t.Setenv("KENN_FORGE_KATA_MISSING_TOKEN", "")
	writeKataE2ECatalog(t, home, `
active_daemon = "local"

[[daemon]]
name = "local"
local = true
token_env = "KENN_FORGE_KATA_MISSING_TOKEN"
`)
	writeKataE2ERuntimeRecord(t, daemon.URL)
	srv, _ := setupTestServer(t)
	forge := httptest.NewServer(srv)
	defer forge.Close()

	client, err := apiclient.New(forge.URL)
	require.NoError(err)
	roster, err := client.HTTP.ListKataDaemonsWithResponse(t.Context())
	require.NoError(err)
	require.Equal(http.StatusOK, roster.StatusCode, string(roster.Body))
	require.NotNil(roster.JSON200)
	require.NotNil(roster.JSON200.Daemons)
	require.Len(roster.JSON200.Daemons, 1)
	localDaemon := roster.JSON200.Daemons[0]
	assert.Equal("local", localDaemon.ID)
	assert.Equal("none", localDaemon.Auth)
	assert.Equal("connected", localDaemon.Health)

	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		forge.URL+"/api/v1/kata/daemons/local/references?q=task",
		http.NoBody,
	)
	require.NoError(err)
	req.Header.Set("Authorization", "Bearer caller-secret")
	resp, err := forge.Client().Do(req)
	require.NoError(err)
	defer resp.Body.Close()
	assert.Equal(http.StatusOK, resp.StatusCode)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal([]string{"", ""}, authorizations)
}

func writeKataE2ECatalog(t *testing.T, home string, body string) {
	t.Helper()

	require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(body), 0o600))
}

func writeKataE2ERuntimeRecord(t *testing.T, address string) {
	t.Helper()

	runtimeDir, err := kata.RuntimeDir()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(runtimeDir, 0o700))
	rec := kata.RuntimeRecord{
		PID:       os.Getpid(),
		Address:   address,
		StartedAt: time.Now().UTC(),
	}
	body, err := json.Marshal(rec)
	require.NoError(t, err)
	path := filepath.Join(runtimeDir, "daemon."+strconv.Itoa(rec.PID)+".json")
	require.NoError(t, os.WriteFile(path, body, 0o600))
}

func TestKataLocalFallbackListsSearchesAndLinksWithoutCatalogE2E(t *testing.T) { //nolint:paralleltest // t.Setenv writes KATA_HOME, KATA_AUTH_TOKEN, KATA_DB
	assert := assert.New(t)
	require := require.New(t)

	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/health":
			_, _ = w.Write([]byte(`{"api_schema_version":"0.10.4"}`))
		case "/api/v1/ui/references":
			q := r.URL.Query()
			if uid := q.Get("issue_uid"); uid != "" && uid != "01ARZ3NDEKTSV4RRFFQ69G5FAV" {
				_, _ = w.Write([]byte(`{"issues":[]}`))
				return
			}
			if text := q.Get("q"); text != "" && !strings.Contains("renew passport", strings.ToLower(text)) {
				_, _ = w.Write([]byte(`{"issues":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"issues":[{"uid":"01ARZ3NDEKTSV4RRFFQ69G5FAV","project_uid":"project-a","project_name":"Project A","short_id":"A-1","qualified_id":"project-a:A-1","title":"Renew passport","status":"open"}]}`))
		case "/api/v1/issues/01ARZ3NDEKTSV4RRFFQ69G5FAV":
			_, _ = w.Write([]byte(`{"issue":{"uid":"01ARZ3NDEKTSV4RRFFQ69G5FAV","project_uid":"project-a","title":"Renew passport"},"comments":[],"links":[],"labels":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer daemon.Close()

	// No config.toml: a fresh Kata install writes no catalog entry.
	t.Setenv("KATA_HOME", t.TempDir())
	t.Setenv("KATA_AUTH_TOKEN", "")
	t.Setenv("KATA_DB", "")
	writeKataE2ERuntimeRecord(t, daemon.URL)
	srv, database := setupTestServer(t)
	forge := httptest.NewServer(srv)
	defer forge.Close()
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "workspace-a", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey:    "workspace-a",
		GitHeadRef: "feature", WorkspaceBranch: "feature",
		WorktreePath: t.TempDir(), TmuxSession: "workspace-a", Status: "ready",
	}))

	search, err := forge.Client().Get(forge.URL + "/api/v1/kata/daemons/local/references?q=passport")
	require.NoError(err)
	defer search.Body.Close()
	body, err := io.ReadAll(search.Body)
	require.NoError(err)
	require.Equal(http.StatusOK, search.StatusCode, string(body))
	assert.Contains(string(body), "Renew passport")

	unrelated, err := forge.Client().Get(forge.URL + "/api/v1/kata/daemons/local/references?q=zebra")
	require.NoError(err)
	defer unrelated.Body.Close()
	body, err = io.ReadAll(unrelated.Body)
	require.NoError(err)
	require.Equal(http.StatusOK, unrelated.StatusCode, string(body))
	assert.NotContains(string(body), "Renew passport")

	other, err := forge.Client().Post(
		forge.URL+"/api/v1/workspaces/workspace-a/kata-links", "application/json",
		strings.NewReader(`{"daemon_id":"local","project_uid":"project-a","issue_uid":"01ARZ3NDEKTSV4RRFFQ69G5FAW"}`),
	)
	require.NoError(err)
	defer other.Body.Close()
	assert.NotEqual(http.StatusOK, other.StatusCode)

	type linksBody struct {
		Links []struct {
			DaemonID     string `json:"daemon_id"`
			ProjectUID   string `json:"project_uid"`
			IssueUID     string `json:"issue_uid"`
			DirectLinkID *int64 `json:"direct_link_id"`
		} `json:"links"`
	}
	getLinks := func() linksBody {
		resp, err := forge.Client().Get(forge.URL + "/api/v1/workspaces/workspace-a/kata-links")
		require.NoError(err)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(err)
		require.Equal(http.StatusOK, resp.StatusCode, string(raw))
		var out linksBody
		require.NoError(json.Unmarshal(raw, &out), string(raw))
		return out
	}
	require.Empty(getLinks().Links)

	link, err := forge.Client().Post(
		forge.URL+"/api/v1/workspaces/workspace-a/kata-links", "application/json",
		strings.NewReader(`{"daemon_id":"local","project_uid":"project-a","issue_uid":"01ARZ3NDEKTSV4RRFFQ69G5FAV"}`),
	)
	require.NoError(err)
	defer link.Body.Close()
	body, err = io.ReadAll(link.Body)
	require.NoError(err)
	require.Equal(http.StatusOK, link.StatusCode, string(body))

	linked := getLinks()
	require.Len(linked.Links, 1)
	assert.Equal("local", linked.Links[0].DaemonID)
	assert.Equal("project-a", linked.Links[0].ProjectUID)
	assert.Equal("01ARZ3NDEKTSV4RRFFQ69G5FAV", linked.Links[0].IssueUID)
	require.NotNil(linked.Links[0].DirectLinkID)
	assert.Positive(*linked.Links[0].DirectLinkID)
}
