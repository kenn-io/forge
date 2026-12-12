package kata

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/platform"
)

func verifiedGitHubRepoIdentity(host, owner, name string) db.RepoIdentity {
	identity := db.GitHubRepoIdentity(host, owner, name)
	identity.Key = platform.RepositoryIDKey(reposeed.SyntheticID(identity))
	return identity
}

func setupWorkspaceTestServerWithConfigContent(
	t *testing.T, cfgContent string, mock *mockGH, broadcasts ...func(workspaceapi.Event) uint64,
) (*Server, *db.DB, string) {
	t.Helper()
	var broadcast func(workspaceapi.Event) uint64
	if len(broadcasts) > 0 {
		broadcast = broadcasts[0]
	}
	return setupTestServerWithConfigContentAndOptions(
		t, cfgContent, mock,
		ServerOptions{
			HostCheckAllowLoopbackAnyPort:      true,
			WorktreeDir:                        t.TempDir(),
			DisableWorkspaceBackgroundMonitors: true,
			Broadcast:                          broadcast,
		},
	)
}

func setupKataWorkspaceReferenceDaemon(t *testing.T, reference kataIssueReference) {
	t.Helper()
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"api_schema_version":"0.10.0"}`))
			return
		}
		assert.Equal(t, "/api/v1/ui/references", r.URL.Path)
		assert.Equal(t, []string{reference.UID}, r.URL.Query()["issue_uid"])
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"issues": []kataIssueReference{reference},
		}))
	}))
	t.Cleanup(daemon.Close)
	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataProxyCatalog(t, home, `
[[daemon]]
name = "desktop"
url = "`+daemon.URL+`"
`)
}

func TestKataWorkspaceTargetAutomaticMapping(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	cloneDir := t.TempDir()
	require.NoError(os.WriteFile(
		filepath.Join(cloneDir, ".kata.toml"),
		[]byte("[project]\nuid = \"project-kata\"\n"),
		0o644,
	))
	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
worktree_base_path = %q
`, cloneDir)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata",
		ProjectName: "Kata",
		IssueUID:    "issue-kata-1",
		ShortID:     "task-123",
		QualifiedID: "Kata#task-123",
		Title:       "Fix widget",
	})
	require.NoError(err)
	assert.True(resp.Available)
	require.NotNil(resp.Repo)
	assert.Equal("github", resp.Repo.Provider)
	assert.Equal("github.com", resp.Repo.PlatformHost)
	assert.Equal("acme", resp.Repo.Owner)
	assert.Equal("widget", resp.Repo.Name)
	assert.Equal(db.WorkspaceItemTypeKataTask, resp.ItemType)
	assert.Equal(db.KataWorkspaceItemKey(db.WorkspaceKataMetadata{
		DaemonID:   "desktop",
		ProjectUID: "project-kata",
		IssueUID:   "issue-kata-1",
	}), resp.ItemKey)
	assert.Nil(resp.ExistingWorkspace)
}

func TestKataWorkspaceTargetAutomaticMappingFromProjectIdentity(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	cloneDir := t.TempDir()
	require.NoError(os.WriteFile(
		filepath.Join(cloneDir, ".kata.toml"),
		[]byte("[project]\nidentity = \"github.com/acme/widget\"\n"),
		0o644,
	))
	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
worktree_base_path = %q
`, cloneDir)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "github.com/acme/widget",
		ProjectName: "widget",
		IssueUID:    "issue-kata-1",
		ShortID:     "task-123",
		Title:       "Fix widget",
	})
	require.NoError(err)
	assert.True(resp.Available)
	require.NotNil(resp.Repo)
	assert.Equal("acme", resp.Repo.Owner)
	assert.Equal("widget", resp.Repo.Name)
}

func TestKataWorkspaceTargetIdentityDoesNotOverrideUID(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	cloneDir := t.TempDir()
	require.NoError(os.WriteFile(
		filepath.Join(cloneDir, ".kata.toml"),
		[]byte("[project]\nuid = \"project-local\"\nidentity = \"project-kata\"\nname = \"Widget\"\n"),
		0o644,
	))
	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
worktree_base_path = %q
`, cloneDir)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata",
		ProjectName: "widget",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.False(resp.Available)
	assert.Nil(resp.Repo)
}

func TestKataWorkspaceTargetAutomaticMappingFromProjectName(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	cloneDir := t.TempDir()
	require.NoError(os.WriteFile(
		filepath.Join(cloneDir, ".kata.toml"),
		[]byte("[project]\nname = \"Widget\"\n"),
		0o644,
	))
	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
worktree_base_path = %q
`, cloneDir)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata-opaque",
		ProjectName: "widget",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.True(resp.Available)
	require.NotNil(resp.Repo)
	assert.Equal("acme", resp.Repo.Owner)
	assert.Equal("widget", resp.Repo.Name)
	assert.Equal(db.KataWorkspaceItemKey(db.WorkspaceKataMetadata{
		DaemonID:   "desktop",
		ProjectUID: "project-kata-opaque",
		IssueUID:   "issue-kata-1",
	}), resp.ItemKey)
}

func TestKataWorkspaceTargetUnavailableWhenProjectNameMatchesButIdentifierDiffers(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	cloneDir := t.TempDir()
	require.NoError(os.WriteFile(
		filepath.Join(cloneDir, ".kata.toml"),
		[]byte("[project]\nuid = \"other-project\"\nname = \"Widget\"\n"),
		0o644,
	))
	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
worktree_base_path = %q
`, cloneDir)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata",
		ProjectName: "Widget",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.False(resp.Available)
	assert.Nil(resp.Repo)
}

func TestKataWorkspaceTargetNameFallbackResolvesWithUnrelatedIdentityClone(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	nameOnlyClone := t.TempDir()
	identityClone := t.TempDir()
	require.NoError(os.WriteFile(
		filepath.Join(nameOnlyClone, ".kata.toml"),
		[]byte("[project]\nname = \"Widget\"\n"),
		0o644,
	))
	require.NoError(os.WriteFile(
		filepath.Join(identityClone, ".kata.toml"),
		[]byte("[project]\nuid = \"other-project\"\nname = \"Other\"\n"),
		0o644,
	))
	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
worktree_base_path = %q

[[repos]]
owner = "acme"
name = "other"
worktree_base_path = %q
`, nameOnlyClone, identityClone)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "other"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata-opaque",
		ProjectName: "Widget",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.True(resp.Available)
	require.NotNil(resp.Repo)
	assert.Equal("acme", resp.Repo.Owner)
	assert.Equal("widget", resp.Repo.Name)
}

func TestKataWorkspaceTargetAutomaticMappingFromTrackedRepoName(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "kenn-forge"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "kenn-forge"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kenn-forge",
		ProjectName: "kenn-forge",
		IssueUID:    "issue-kata-1",
		ShortID:     "task-123",
		Title:       "Fix workspace affordance",
	})
	require.NoError(err)
	assert.True(resp.Available)
	require.NotNil(resp.Repo)
	assert.Equal("github", resp.Repo.Provider)
	assert.Equal("github.com", resp.Repo.PlatformHost)
	assert.Equal("acme", resp.Repo.Owner)
	assert.Equal("kenn-forge", resp.Repo.Name)
	assert.Equal(db.WorkspaceItemTypeKataTask, resp.ItemType)
	assert.Equal(db.KataWorkspaceItemKey(db.WorkspaceKataMetadata{
		DaemonID:   "desktop",
		ProjectUID: "project-kenn-forge",
		IssueUID:   "issue-kata-1",
	}), resp.ItemKey)
}

func TestKataWorkspaceTargetAutomaticMappingFromRegisteredProject(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091
`, &mockGH{})
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "kata"))
	require.NoError(err)
	projectPath := t.TempDir()
	_, err = database.CreateProject(t.Context(), db.CreateProjectInput{
		DisplayName: "Kata",
		LocalPath:   projectPath,
		RepoID:      sql.NullInt64{Int64: repoID, Valid: true},
	})
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata",
		ProjectName: "Kata",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)

	assert.True(resp.Available)
	require.NotNil(resp.Repo)
	assert.Equal("acme", resp.Repo.Owner)
	assert.Equal("kata", resp.Repo.Name)
	resolution, err := srv.resolveKataWorkspaceRepoResolution(t.Context(), db.WorkspaceKataMetadata{
		DaemonID: "desktop", ProjectUID: "project-kata", ProjectName: "Kata",
	})
	require.NoError(err)
	assert.Equal("mapped", resolution.Status)
	assert.Equal(projectPath, resolution.Target.BasePath)
}

func TestKataWorkspaceTargetRegisteredProjectsWithDifferentCheckoutsAreAmbiguous(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091
`, &mockGH{})
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "kata"))
	require.NoError(err)
	for _, localPath := range []string{t.TempDir(), t.TempDir()} {
		_, err = database.CreateProject(t.Context(), db.CreateProjectInput{
			DisplayName: "Kata",
			LocalPath:   localPath,
			RepoID:      sql.NullInt64{Int64: repoID, Valid: true},
		})
		require.NoError(err)
	}

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata",
		ProjectName: "Kata",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)

	assert.False(resp.Available)
	assert.Nil(resp.Repo)
}

func TestCreateKataWorkspaceUsesRegisteredProjectCheckout(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	projectPath, _, platformHost := setupHTTPWorktreeBaseForServerTest(t, "feature")
	setupKataWorkspaceReferenceDaemon(t, kataIssueReference{
		UID: "issue-kata-1", ProjectUID: "project-kata", ProjectName: "Widget",
		ShortID: "task-123", QualifiedID: "Widget#task-123", Title: "Use registered checkout", Status: "open",
	})

	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[tmux]
command = ["sh", "-c", "exit 0"]
`, &mockGH{})
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity(platformHost, "acme", "widget"))
	require.NoError(err)
	_, err = database.CreateProject(t.Context(), db.CreateProjectInput{
		DisplayName: "Widget",
		LocalPath:   projectPath,
		RepoID:      sql.NullInt64{Int64: repoID, Valid: true},
	})
	require.NoError(err)
	rr := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", map[string]any{
		"daemon_id":    "desktop",
		"project_uid":  "project-kata",
		"project_name": "Widget",
		"issue_uid":    "issue-kata-1",
		"short_id":     "task-123",
		"title":        "Use registered checkout",
	})
	require.Equal(http.StatusAccepted, rr.Code, rr.Body.String())
	var created workspaceapi.WorkspaceResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&created))

	var stored *db.Workspace
	require.Eventually(func() bool {
		stored, err = database.GetWorkspace(t.Context(), created.ID)
		return err == nil && stored != nil && stored.Status == "ready"
	}, 10*time.Second, 25*time.Millisecond)
	privateTmuxArgs := append(
		append([]string{}, kataAPITestTmuxCommand[1:]...),
		"has-session", "-t", stored.TmuxSession,
	)
	require.NoError(procutil.CommandContext(
		t.Context(), kataAPITestTmuxCommand[0], privateTmuxArgs...,
	).Run())
	require.Error(procutil.CommandContext(
		t.Context(), "tmux", "has-session", "-t", stored.TmuxSession,
	).Run())
	commonDir := strings.TrimSpace(gitOutput(t, stored.WorktreePath, "rev-parse", "--git-common-dir"))
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(stored.WorktreePath, commonDir)
	}
	commonDir, err = filepath.EvalSymlinks(commonDir)
	require.NoError(err)
	wantCommonDir, err := filepath.EvalSymlinks(filepath.Join(projectPath, ".git"))
	require.NoError(err)
	assert.Equal(wantCommonDir, commonDir)
}

func TestKataManualMappingRejectsHistoricalUnconfiguredRepo(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[kata_projects]]
project_uid = "project-kata"
provider = "github"
platform_host = "github.com"
repo_path = "acme/old"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "old"))
	require.NoError(err)

	resolution, err := srv.resolveKataWorkspaceRepoResolution(t.Context(), db.WorkspaceKataMetadata{
		DaemonID: "desktop", ProjectUID: "project-kata", ProjectName: "Kata",
	})
	require.NoError(err)
	assert.Equal("invalid", resolution.Status)
	assert.Equal("manual_global", resolution.Source)
}

func TestKataMappingTargetsIncludeConfiguredRepositories(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "exact"

[[repos]]
owner = "acme"
name = "glob-*"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "glob-match"))
	require.NoError(err)

	targets, err := srv.kataMappingTargets(t.Context())
	require.NoError(err)
	require.Len(targets, 2)
	assert.Equal("acme/exact", targets[0].Repo.RepoPath)
	assert.Equal("acme/glob-match", targets[1].Repo.RepoPath)
}

func TestKataProjectMappingsReportsManualRegisteredProjectTarget(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/health" {
			_, _ = w.Write([]byte(`{"ok":true,"api_schema_version":"0.10.0"}`))
			return
		}
		if r.URL.Path != "/api/v1/projects" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"projects":[
			{"id":7,"uid":"project-kata","name":"Kata"},
			{"id":8,"uid":"project-unmapped","name":"Unmapped"}
		]}`))
	}))
	t.Cleanup(daemon.Close)
	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataProxyCatalog(t, home, `
[[daemon]]
name = "desktop"
url = "`+daemon.URL+`"
`)
	srv, database, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[kata_projects]]
daemon_id = "desktop"
project_uid = "project-kata"
provider = "github"
platform_host = "github.com"
repo_path = "acme/kenn-forge"
`, &mockGH{})
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "kenn-forge"))
	require.NoError(err)
	_, err = database.CreateProject(t.Context(), db.CreateProjectInput{
		DisplayName: "Kenn Forge",
		LocalPath:   t.TempDir(),
		RepoID:      sql.NullInt64{Int64: repoID, Valid: true},
	})
	require.NoError(err)

	rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/project-mappings", nil)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	assert.Contains(rr.Header().Values("Vary"), kataDaemonHeaderName)
	var resp kataProjectMappingsResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&resp))
	require.Len(resp.Projects, 2)
	assert.Equal("mapped", resp.Projects[0].Status)
	assert.Equal("manual_daemon", resp.Projects[0].Source)
	require.NotNil(resp.Projects[0].Repo)
	assert.Equal("acme/kenn-forge", resp.Projects[0].Repo.RepoPath)
	assert.Equal("unmapped", resp.Projects[1].Status)
	require.Len(resp.Targets, 1)
	assert.Equal("Kenn Forge", resp.Targets[0].DisplayName)
	assert.Equal("acme/kenn-forge", resp.Targets[0].Repo.RepoPath)
}

func TestKataProjectMappingsRequiresConnectedHealthBeforeProjectsRead(t *testing.T) {
	assert := assert.New(t)
	var projectCalls int
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		projectCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"projects":[]}`))
	}))
	t.Cleanup(daemon.Close)
	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataProxyCatalog(t, home, `
[[daemon]]
name = "desktop"
url = "`+daemon.URL+`"
`)
	srv, _ := setupTestServer(t)

	rr := doJSON(t, srv, http.MethodGet, "/api/v1/kata/project-mappings", nil)
	require.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
	problem := decodeProblem(t, rr)
	assert.Equal(httpapi.CodeServiceUnavailable, problem.Code)
	assert.Equal("down", problem.Details["health"])
	assert.Zero(projectCalls)
}

func TestKataWorkspaceTargetTrackedRepoNameFallbackRequiresOneMatch(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "kenn-forge"

[[repos]]
owner = "forks"
name = "kenn-forge"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "kenn-forge"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "forks", "kenn-forge"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kenn-forge",
		ProjectName: "kenn-forge",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.False(resp.Available)
	assert.Nil(resp.Repo)
}

func TestKataWorkspaceTargetTrackedRepoNameFallbackRequiresTrackedRepo(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, _, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "kenn-forge"
`, &mockGH{})

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kenn-forge",
		ProjectName: "kenn-forge",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.False(resp.Available)
	assert.Nil(resp.Repo)
}

func TestKataWorkspaceTargetAutomaticMappingFromGlobTrackedRepoName(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "kenn-*"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "kenn-forge"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "middle-earth"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kenn-forge",
		ProjectName: "kenn-forge",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.True(resp.Available)
	require.NotNil(resp.Repo)
	assert.Equal("github", resp.Repo.Provider)
	assert.Equal("github.com", resp.Repo.PlatformHost)
	assert.Equal("acme", resp.Repo.Owner)
	assert.Equal("kenn-forge", resp.Repo.Name)
	assert.Equal(db.WorkspaceItemTypeKataTask, resp.ItemType)
}

func TestKataWorkspaceTargetGlobTrackedRepoNameFallbackRequiresOneMatch(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "kenn-*"

[[repos]]
owner = "forks"
name = "kenn-*"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "kenn-forge"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "forks", "kenn-forge"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kenn-forge",
		ProjectName: "kenn-forge",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.False(resp.Available)
	assert.Nil(resp.Repo)
}

func TestKataWorkspaceTargetTrackedRepoNameFallbackCombinesExactAndGlobMatches(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "kenn-forge"

[[repos]]
owner = "forks"
name = "kenn-*"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "kenn-forge"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "forks", "kenn-forge"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kenn-forge",
		ProjectName: "kenn-forge",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.False(resp.Available)
	assert.Nil(resp.Repo)
}

func TestKataWorkspaceTargetAutomaticMappingFromProjectUIDWhenIdentityPresent(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	cloneDir := t.TempDir()
	require.NoError(os.WriteFile(
		filepath.Join(cloneDir, ".kata.toml"),
		[]byte("[project]\nuid = \"project-kata\"\nidentity = \"github.com/acme/widget\"\nname = \"Widget\"\n"),
		0o644,
	))
	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
worktree_base_path = %q
`, cloneDir)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata",
		ProjectName: "widget",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.True(resp.Available)
	require.NotNil(resp.Repo)
	assert.Equal("acme", resp.Repo.Owner)
	assert.Equal("widget", resp.Repo.Name)
}

func TestReadKataProjectTOMLRejectsSymlink(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	// The symlink points at a perfectly valid TOML file: without the
	// regular-file guard os.ReadFile would happily follow it, which is the
	// vector for pointing .kata.toml at /dev/zero or another huge file.
	target := filepath.Join(dir, "payload.toml")
	require.NoError(os.WriteFile(target, []byte("[project]\nuid = \"project-kata\"\n"), 0o644))
	require.NoError(os.Symlink(target, filepath.Join(dir, ".kata.toml")))

	_, ok := readKataProjectTOML(dir)
	assert.False(ok, "symlinked .kata.toml must not be read")
}

func TestReadKataProjectTOMLRejectsOversizedFile(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	// Valid TOML that simply exceeds the cap, so rejection can only come from
	// the size guard and not from a decode failure.
	oversized := "[project]\nuid = \"" + strings.Repeat("a", maxKataProjectTOMLBytes) + "\"\n"
	require.NoError(os.WriteFile(filepath.Join(dir, ".kata.toml"), []byte(oversized), 0o644))

	_, ok := readKataProjectTOML(dir)
	assert.False(ok, "oversized .kata.toml must be rejected")
}

func TestReadKataProjectTOMLReadsRegularFile(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	require.NoError(os.WriteFile(
		filepath.Join(dir, ".kata.toml"),
		[]byte("[project]\nuid = \"project-kata\"\nidentity = \"github.com/acme/widget\"\nname = \"Widget\"\n"),
		0o644,
	))

	project, ok := readKataProjectTOML(dir)
	require.True(ok)
	assert.Equal("project-kata", project.UID)
	assert.Equal("Widget", project.Name)
}

func TestReadKataProjectTOMLLegacyIdentity(t *testing.T) {
	for _, identity := range []string{"acme/Widget", "acme:Widget", "Widget"} {
		t.Run(identity, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".kata.toml"), []byte("[project]\nidentity = \""+identity+"\"\n"), 0o644))
			project, ok := readKataProjectTOML(dir)
			require.True(t, ok)
			assert.Equal(t, "Widget", project.Name)
			assert.False(t, project.hasIdentifier())
		})
	}
}

func TestKataWorkspaceTargetUnavailableWhenAutomaticMappingAmbiguous(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	firstClone := t.TempDir()
	secondClone := t.TempDir()
	require.NoError(os.WriteFile(
		filepath.Join(firstClone, ".kata.toml"),
		[]byte("[project]\nuid = \"project-kata\"\nname = \"Widget\"\n"),
		0o644,
	))
	require.NoError(os.WriteFile(
		filepath.Join(secondClone, ".kata.toml"),
		[]byte("[project]\nuid = \"project-kata\"\nname = \"Other\"\n"),
		0o644,
	))
	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
worktree_base_path = %q

[[repos]]
owner = "acme"
name = "other"
worktree_base_path = %q
`, firstClone, secondClone)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "other"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata",
		ProjectName: "Widget",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.False(resp.Available)
	assert.Nil(resp.Repo)
	encoded, err := json.Marshal(resp)
	require.NoError(err)
	var wire map[string]any
	require.NoError(json.Unmarshal(encoded, &wire))
	assert.Equal("ambiguous", wire["resolution_status"])
	assert.Equal("configured_clone", wire["resolution_source"])
	assert.Equal(
		"Multiple repositories match this Kata project. Choose one in Settings, Kata mappings.",
		wire["unavailable_reason"],
	)
}

func TestKataWorkspaceTargetTOMLAmbiguityBlocksTrackedRepoNameFallback(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	firstClone := t.TempDir()
	secondClone := t.TempDir()
	require.NoError(os.WriteFile(
		filepath.Join(firstClone, ".kata.toml"),
		[]byte("[project]\nuid = \"project-kata\"\nname = \"Widget\"\n"),
		0o644,
	))
	require.NoError(os.WriteFile(
		filepath.Join(secondClone, ".kata.toml"),
		[]byte("[project]\nuid = \"project-kata\"\nname = \"Other\"\n"),
		0o644,
	))
	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
worktree_base_path = %q

[[repos]]
owner = "acme"
name = "other"
worktree_base_path = %q

[[repos]]
owner = "acme"
name = "kenn-forge"
`, firstClone, secondClone)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "other"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "kenn-forge"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata",
		ProjectName: "kenn-forge",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.False(resp.Available)
	assert.Nil(resp.Repo)
}

func TestKataWorkspaceTargetUnavailableWhenProjectNameMappingAmbiguous(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	firstClone := t.TempDir()
	secondClone := t.TempDir()
	for _, cloneDir := range []string{firstClone, secondClone} {
		require.NoError(os.WriteFile(
			filepath.Join(cloneDir, ".kata.toml"),
			[]byte("[project]\nname = \"Widget\"\n"),
			0o644,
		))
	}
	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
worktree_base_path = %q

[[repos]]
owner = "acme"
name = "other"
worktree_base_path = %q
`, firstClone, secondClone)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "other"))
	require.NoError(err)

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata-opaque",
		ProjectName: "Widget",
		IssueUID:    "issue-kata-1",
	})
	require.NoError(err)
	assert.False(resp.Available)
	assert.Nil(resp.Repo)
}

func TestKataWorkspaceTargetUnavailableWhenMappingMissing(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, _, _ := setupTestServerWithConfig(t)
	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata",
		ProjectName: "Kata",
		IssueUID:    "issue-kata-1",
		ShortID:     "task-123",
		Title:       "Fix widget",
	})
	require.NoError(err)
	assert.False(resp.Available)
	assert.Nil(resp.Repo)
	assert.Nil(resp.ExistingWorkspace)
	encoded, err := json.Marshal(resp)
	require.NoError(err)
	var wire map[string]any
	require.NoError(json.Unmarshal(encoded, &wire))
	assert.Equal("unmapped", wire["resolution_status"])
	assert.NotContains(wire, "resolution_source")
	assert.Equal(
		"Link Kata to a repository in Settings, Kata mappings.",
		wire["unavailable_reason"],
	)
	unnamed, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID: "desktop", ProjectUID: "project-kata", ProjectName: "  ", IssueUID: "issue-kata-1",
	})
	require.NoError(err)
	assert.Equal("Link this project to a repository in Settings, Kata mappings.", unnamed.UnavailableReason)
}

func TestKataWorkspaceTargetManualMappingReturnsExistingWorkspace(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"

[[kata_projects]]
daemon_id = "desktop"
project_uid = "project-kata"
provider = "github"
platform_host = "github.com"
repo_path = "acme/widget"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	itemKey := db.KataWorkspaceItemKey(db.WorkspaceKataMetadata{
		DaemonID:   "desktop",
		ProjectUID: "project-kata",
		IssueUID:   "issue-kata-1",
	})
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID:              "ws-kata-existing",
		Platform:        "github",
		PlatformHost:    "github.com",
		RepoOwner:       "acme",
		RepoName:        "widget",
		ItemType:        db.WorkspaceItemTypeKataTask,
		ItemKey:         itemKey,
		GitHeadRef:      "kenn-forge/kata/task-123-fix-widget",
		WorkspaceBranch: "kenn-forge/kata/task-123-fix-widget",
		WorktreePath:    "/tmp/ws-kata-existing",
		TmuxSession:     "kenn-forge-ws-kata-existing",
		Status:          "ready",
		KataMetadata: &db.WorkspaceKataMetadata{
			DaemonID:    "desktop",
			ProjectUID:  "project-kata",
			ProjectName: "Kata",
			IssueUID:    "issue-kata-1",
			ShortID:     "task-123",
			Title:       "Fix widget",
		},
	}))

	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kata",
		ProjectName: "Kata",
		IssueUID:    "issue-kata-1",
		ShortID:     "task-123",
		Title:       "Fix widget",
	})
	require.NoError(err)
	assert.True(resp.Available)
	require.NotNil(resp.ExistingWorkspace)
	assert.Equal("ws-kata-existing", resp.ExistingWorkspace.ID)
	assert.Equal("ready", resp.ExistingWorkspace.Status)
}

func TestKataWorkspaceTargetReusesWorkspaceAfterTaskMovesProjects(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"

[[kata_projects]]
daemon_id = "desktop"
project_uid = "project-old"
provider = "github"
platform_host = "github.com"
repo_path = "acme/widget"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID:           "ws-kata-moved",
		Platform:     "github",
		PlatformHost: "github.com",
		RepoOwner:    "acme",
		RepoName:     "widget",
		ItemType:     db.WorkspaceItemTypeKataTask,
		ItemKey: db.KataWorkspaceItemKey(db.WorkspaceKataMetadata{
			DaemonID: "desktop", ProjectUID: "project-old", IssueUID: "issue-stable",
		}),
		GitHeadRef:      "kenn-forge/kata/task-123-fix-widget",
		WorkspaceBranch: "kenn-forge/kata/task-123-fix-widget",
		WorktreePath:    "/tmp/ws-kata-moved",
		TmuxSession:     "kenn-forge-ws-kata-moved",
		Status:          "ready",
		KataMetadata: &db.WorkspaceKataMetadata{
			DaemonID: "desktop", ProjectUID: "project-old", IssueUID: "issue-stable",
		},
	}))

	metadata := db.WorkspaceKataMetadata{
		DaemonID: "desktop", ProjectUID: "project-new", IssueUID: "issue-stable",
	}
	resp, err := srv.kataWorkspaceTargetForMetadata(t.Context(), metadata)
	require.NoError(err)
	assert.True(resp.Available)
	require.NotNil(resp.ExistingWorkspace)
	assert.Equal("ws-kata-moved", resp.ExistingWorkspace.ID)

	created := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", map[string]any{
		"daemon_id": "desktop", "project_uid": "project-new", "issue_uid": "issue-stable",
	})
	require.Equal(http.StatusAccepted, created.Code, created.Body.String())
	var body workspaceapi.WorkspaceResponse
	require.NoError(json.NewDecoder(created.Body).Decode(&body))
	assert.False(body.Created)
	assert.Equal("ws-kata-moved", body.ID)
}

func TestCreateKataWorkspaceSerializesConcurrentCrossProjectReuse(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	setupKataWorkspaceReferenceDaemon(t, kataIssueReference{
		UID: "issue-stable", ProjectUID: "project-new", ProjectName: "Widget",
		ShortID: "task-123", QualifiedID: "Widget#task-123", Title: "Concurrent task", Status: "open",
	})
	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"

[[kata_projects]]
daemon_id = "desktop"
project_uid = "project-old"
provider = "github"
platform_host = "github.com"
repo_path = "acme/widget"

[[kata_projects]]
daemon_id = "desktop"
project_uid = "project-new"
provider = "github"
platform_host = "github.com"
repo_path = "acme/widget"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	const requestCount = 16
	requestBodies := make(map[string][]byte, 2)
	for _, projectUID := range []string{"project-old", "project-new"} {
		body, marshalErr := json.Marshal(map[string]any{
			"daemon_id": "desktop", "project_uid": projectUID, "issue_uid": "issue-stable",
		})
		require.NoError(marshalErr)
		requestBodies[projectUID] = body
	}
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, requestCount)
	var group sync.WaitGroup
	for i := range requestCount {
		group.Go(func() {
			<-start
			projectUID := "project-old"
			if i%2 == 1 {
				projectUID = "project-new"
			}
			request := httptest.NewRequestWithContext(t.Context(),
				http.MethodPost,
				"/api/v1/kata/workspaces",
				bytes.NewReader(requestBodies[projectUID]),
			)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			srv.ServeHTTP(response, request)
			responses <- response
		})
	}
	close(start)
	group.Wait()
	close(responses)

	workspaceIDs := map[string]struct{}{}
	for response := range responses {
		require.Equal(http.StatusAccepted, response.Code, response.Body.String())
		var body workspaceapi.WorkspaceResponse
		require.NoError(json.NewDecoder(response.Body).Decode(&body))
		workspaceIDs[body.ID] = struct{}{}
	}
	assert.Len(workspaceIDs, 1)
	workspaces, err := database.ListWorkspaces(t.Context())
	require.NoError(err)
	assert.Len(workspaces, 1)
}

func TestCreateKataWorkspaceDoesNotRequireProviderIssue(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	events := make(chan workspaceapi.Event, 4)
	setupKataWorkspaceReferenceDaemon(t, kataIssueReference{
		UID: "issue-kata-1", ProjectUID: "project-kata", ProjectName: "Kata",
		ShortID: "task-123", QualifiedID: "Kata#task-123", Title: "Fix widget", Status: "open",
	})
	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"

[[kata_projects]]
project_uid = "project-kata"
provider = "github"
platform_host = "github.com"
repo_path = "acme/widget"
`, &mockGH{}, func(event workspaceapi.Event) uint64 {
		events <- event
		return 1
	})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	rr := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", map[string]any{
		"daemon_id":    "desktop",
		"project_uid":  "project-kata",
		"project_name": "Kata",
		"issue_uid":    "issue-kata-1",
		"short_id":     "task-123",
		"qualified_id": "Kata#task-123",
		"title":        "Fix widget",
	})
	require.Equal(http.StatusAccepted, rr.Code, rr.Body.String())

	var created workspaceapi.WorkspaceResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&created))
	select {
	case event := <-events:
		assert.Equal("workspace_created", event.Type)
		assert.Equal(map[string]any{"id": created.ID, "created": true}, event.Data)
	case <-time.After(time.Second):
		require.FailNow("timed out waiting for workspace creation event")
	}
	assert.Equal(db.WorkspaceItemTypeKataTask, created.ItemType)
	assert.Equal(db.KataWorkspaceItemKey(db.WorkspaceKataMetadata{
		DaemonID:   "desktop",
		ProjectUID: "project-kata",
		IssueUID:   "issue-kata-1",
	}), created.ItemKey)
	assert.Contains(created.GitHeadRef, "kenn-forge/kata/task-123-")
	assert.Contains(created.GitHeadRef, "-fix-widget")
	require.NotNil(created.Kata)
	assert.Equal("desktop", created.Kata.DaemonID)
	assert.Equal("issue-kata-1", created.Kata.IssueUID)
	// The workspace list renders the bubble label, display name, and search
	// haystack from these fields, so assert the full identity round-trips on
	// the wire rather than trusting a hand-written frontend fixture.
	assert.Equal("project-kata", created.Kata.ProjectUID)
	assert.Equal("Kata", created.Kata.ProjectName)
	assert.Equal("task-123", created.Kata.ShortID)
	assert.Equal("Kata#task-123", created.Kata.QualifiedID)
	assert.Equal("Fix widget", created.Kata.Title)
}

func TestCreateKataWorkspaceUsesCanonicalMovedTaskMetadata(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	daemonCalls := 0
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"api_schema_version":"0.10.0"}`))
			return
		}
		daemonCalls++
		assert.Equal("/api/v1/ui/references", r.URL.Path)
		assert.Equal([]string{"issue-moved"}, r.URL.Query()["issue_uid"])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"issues":[{"uid":"issue-moved","project_uid":"project-new","project_name":"New Project","short_id":"new-7","qualified_id":"New Project#new-7","title":"Canonical title","status":"open"}]}`))
	}))
	t.Cleanup(daemon.Close)
	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataProxyCatalog(t, home, `
[[daemon]]
name = "desktop"
url = "`+daemon.URL+`"
`)

	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "old-repo"

[[repos]]
owner = "acme"
name = "new-repo"

[[kata_projects]]
daemon_id = "desktop"
project_uid = "project-old"
provider = "github"
platform_host = "github.com"
repo_path = "acme/old-repo"

[[kata_projects]]
daemon_id = "desktop"
project_uid = "project-new"
provider = "github"
platform_host = "github.com"
repo_path = "acme/new-repo"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "old-repo"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "new-repo"))
	require.NoError(err)

	rr := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", map[string]any{
		"daemon_id":    "desktop",
		"project_uid":  "project-old",
		"project_name": "Old Project",
		"issue_uid":    "issue-moved",
		"short_id":     "old-1",
		"qualified_id": "Old Project#old-1",
		"title":        "Stale title",
	})
	require.Equal(http.StatusAccepted, rr.Code, rr.Body.String())
	var created workspaceapi.WorkspaceResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&created))

	assert.Equal(1, daemonCalls)
	assert.Equal("acme/new-repo", created.Repo.RepoPath)
	assert.Equal(db.KataWorkspaceItemKey(db.WorkspaceKataMetadata{
		DaemonID: "desktop", ProjectUID: "project-new", IssueUID: "issue-moved",
	}), created.ItemKey)
	require.NotNil(created.Kata)
	assert.Equal("project-new", created.Kata.ProjectUID)
	assert.Equal("New Project", created.Kata.ProjectName)
	assert.Equal("new-7", created.Kata.ShortID)
	assert.Equal("New Project#new-7", created.Kata.QualifiedID)
	assert.Equal("Canonical title", created.Kata.Title)
}

func TestCreateKataWorkspaceRejectsDeletedTask(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"api_schema_version":"0.10.0"}`))
			return
		}
		assert.Equal("/api/v1/ui/references", r.URL.Path)
		assert.Equal([]string{"issue-deleted"}, r.URL.Query()["issue_uid"])
		http.NotFound(w, r)
	}))
	t.Cleanup(daemon.Close)
	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataProxyCatalog(t, home, `
[[daemon]]
name = "desktop"
url = "`+daemon.URL+`"
`)

	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"

[[kata_projects]]
daemon_id = "desktop"
project_uid = "project-old"
provider = "github"
platform_host = "github.com"
repo_path = "acme/widget"
`, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	rr := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", map[string]any{
		"daemon_id": "desktop", "project_uid": "project-old", "issue_uid": "issue-deleted",
	})
	assert.Equal(http.StatusNotFound, rr.Code, rr.Body.String())
	workspaces, err := database.ListWorkspaces(t.Context())
	require.NoError(err)
	assert.Empty(workspaces)
}

func TestCreateKataWorkspaceFromGlobTrackedRepoName(t *testing.T) {
	testCreateKataWorkspaceFromTrackedRepoName(t, "kenn-*")
}

func TestCreateKataWorkspaceFromExactTrackedRepoName(t *testing.T) {
	testCreateKataWorkspaceFromTrackedRepoName(t, "kenn-forge")
}

func testCreateKataWorkspaceFromTrackedRepoName(t *testing.T, configuredRepoName string) {
	t.Helper()

	assert := assert.New(t)
	require := require.New(t)
	setupKataWorkspaceReferenceDaemon(t, kataIssueReference{
		UID: "issue-kata-1", ProjectUID: "project-kenn-forge", ProjectName: "kenn-forge",
		ShortID: "task-123", QualifiedID: "kenn-forge#task-123", Title: "Fix workspace affordance", Status: "open",
	})

	cfg := fmt.Sprintf(`
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = %q
`, configuredRepoName)
	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "kenn-forge"))
	require.NoError(err)

	metadata := db.WorkspaceKataMetadata{
		DaemonID:    "desktop",
		ProjectUID:  "project-kenn-forge",
		ProjectName: "kenn-forge",
		IssueUID:    "issue-kata-1",
		ShortID:     "task-123",
		Title:       "Fix workspace affordance",
	}
	rr := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", map[string]any{
		"daemon_id":    metadata.DaemonID,
		"project_uid":  metadata.ProjectUID,
		"project_name": metadata.ProjectName,
		"issue_uid":    metadata.IssueUID,
		"short_id":     metadata.ShortID,
		"title":        metadata.Title,
	})
	require.Equal(http.StatusAccepted, rr.Code, rr.Body.String())

	var created workspaceapi.WorkspaceResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&created))
	assert.Equal("github", created.Repo.Provider)
	assert.Equal("github.com", created.Repo.PlatformHost)
	assert.Equal("acme", created.Repo.Owner)
	assert.Equal("kenn-forge", created.Repo.Name)
	assert.Equal("acme/kenn-forge", created.Repo.RepoPath)
	assert.Equal(db.WorkspaceItemTypeKataTask, created.ItemType)
	assert.Equal(db.KataWorkspaceItemKey(metadata), created.ItemKey)
	require.NotNil(created.Kata)
	assert.Equal(metadata.ProjectUID, created.Kata.ProjectUID)
	assert.Equal(metadata.IssueUID, created.Kata.IssueUID)

	stored, err := database.GetWorkspaceByItemKeyForProvider(
		t.Context(),
		"github",
		"github.com",
		"acme",
		"kenn-forge",
		db.WorkspaceItemTypeKataTask,
		db.KataWorkspaceItemKey(metadata),
	)
	require.NoError(err)
	require.NotNil(stored)
	assert.Equal("acme", stored.RepoOwner)
	assert.Equal("kenn-forge", stored.RepoName)
}

func TestCreateKataWorkspaceReusesExistingScopedTaskWorkspace(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	events := make(chan workspaceapi.Event, 8)
	setupKataWorkspaceReferenceDaemon(t, kataIssueReference{
		UID: "issue-kata-1", ProjectUID: "project-kata", ProjectName: "Kata",
		ShortID: "task-123", QualifiedID: "Kata#task-123", Title: "Fix widget", Status: "open",
	})
	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"

[[kata_projects]]
project_uid = "project-kata"
provider = "github"
platform_host = "github.com"
repo_path = "acme/widget"
`, &mockGH{}, func(event workspaceapi.Event) uint64 {
		events <- event
		return 1
	})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)

	body := map[string]any{
		"daemon_id":    "desktop",
		"project_uid":  "project-kata",
		"project_name": "Kata",
		"issue_uid":    "issue-kata-1",
		"short_id":     "task-123",
		"title":        "Fix widget",
	}
	first := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", body)
	require.Equal(http.StatusAccepted, first.Code, first.Body.String())
	var created workspaceapi.WorkspaceResponse
	require.NoError(json.NewDecoder(first.Body).Decode(&created))
	assert.True(created.Created, "the fresh create response must mark itself as newly created")

	second := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", body)
	require.Equal(http.StatusAccepted, second.Code, second.Body.String())
	var reused workspaceapi.WorkspaceResponse
	require.NoError(json.NewDecoder(second.Body).Decode(&reused))
	assert.False(reused.Created, "a reused existing workspace must not be marked as newly created")
	for {
		select {
		case event := <-events:
			data, ok := event.Data.(map[string]any)
			if event.Type != "workspace_created" || !ok || data["created"] != false {
				continue
			}
			assert.Equal(reused.ID, data["id"])
			goto reuseEventObserved
		case <-time.After(time.Second):
			require.FailNow("timed out waiting for reused workspace event")
		}
	}

reuseEventObserved:

	assert.Equal(created.ID, reused.ID)
	assert.Equal(created.ItemKey, reused.ItemKey)
	assert.Equal(db.KataWorkspaceItemKey(db.WorkspaceKataMetadata{
		DaemonID:   "desktop",
		ProjectUID: "project-kata",
		IssueUID:   "issue-kata-1",
	}), reused.ItemKey)
}

func TestKataWorkspaceTargetLocalProject(t *testing.T) {
	srv, database, _ := setupTestServerWithConfig(t)
	projectPath := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectPath, ".kata.toml"), []byte("version = 1\n[project]\nname = \"Kata\"\n"), 0o644))
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Other", LocalPath: projectPath})
	require.NoError(t, err)
	resolution, err := srv.resolveKataWorkspaceRepoResolution(t.Context(), db.WorkspaceKataMetadata{DaemonID: "desktop", ProjectUID: "project-kata", ProjectName: "Kata"})
	require.NoError(t, err)
	require.Equal(t, "mapped", resolution.Status)
	require.Equal(t, project.LocalPath, resolution.Target.BasePath)
	metadata := db.WorkspaceKataMetadata{DaemonID: "desktop", ProjectUID: "project-kata", ProjectName: "Kata", IssueUID: "issue-kata"}
	target, err := srv.kataWorkspaceTargetForMetadata(t.Context(), metadata)
	require.NoError(t, err)
	require.True(t, target.Available)
	require.Nil(t, target.Repo)
	require.Equal(t, db.KataWorkspaceItemKey(metadata), target.ItemKey)
}

func TestKataWorkspaceTargetLocalProjectLegacyIdentity(t *testing.T) {
	srv, database, _ := setupTestServerWithConfig(t)
	projectPath := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectPath, ".kata.toml"), []byte("version = 1\n[project]\nidentity = \"acme/Widget\"\n"), 0o644))
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Unrelated", LocalPath: projectPath})
	require.NoError(t, err)
	resolution, err := srv.resolveKataWorkspaceRepoResolution(t.Context(), db.WorkspaceKataMetadata{DaemonID: "desktop", ProjectUID: "project-widget", ProjectName: "Widget"})
	require.NoError(t, err)
	require.Equal(t, "mapped", resolution.Status)
	require.Equal(t, project.LocalPath, resolution.Target.BasePath)
}

func TestKataWorkspaceLocalProjectNameUsesExactCase(t *testing.T) {
	upper := t.TempDir()
	lower := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(upper, ".kata.toml"), []byte("version = 1\n[project]\nname = \"Foo\"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(lower, ".kata.toml"), []byte("version = 1\n[project]\nname = \"foo\"\n"), 0o644))
	projects := []db.Project{{LocalPath: upper}, {LocalPath: lower}}
	_, matches := kataAutomaticWorkspaceRepoByRegisteredProjects(projects[:1], "project-foo", "foo", true)
	require.Zero(t, matches)
	target, matches := kataAutomaticWorkspaceRepoByRegisteredProjects(projects, "project-foo", "foo", true)
	require.Equal(t, 1, matches)
	require.Equal(t, lower, target.BasePath)
	projects[0].PlatformIdentity = &db.PlatformIdentity{Platform: "github", Host: "github.com", Owner: "acme", Name: "repository"}
	_, matches = kataAutomaticWorkspaceRepoByRegisteredProjects(projects[:1], "project-foo", "foo", false)
	require.Equal(t, 1, matches)
}

func TestKataWorkspaceLocalProjectUIDRequiresSelectedName(t *testing.T) {
	for _, tc := range []struct {
		name, binding string
		want          string
	}{
		{name: "missing name", binding: "", want: "unmapped"},
		{name: "different name", binding: "name = \"Other\"\n", want: "unmapped"},
		{name: "different case", binding: "name = \"widget\"\n", want: "unmapped"},
		{name: "matching name", binding: "name = \"Widget\"\n", want: "mapped"},
		{name: "legacy matching name", binding: "identity = \"acme/Widget\"\n", want: "mapped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, database, _ := setupTestServerWithConfig(t)
			path := t.TempDir()
			content := "version = 1\n[project]\nuid = \"project-widget\"\n" + tc.binding
			require.NoError(t, os.WriteFile(filepath.Join(path, ".kata.toml"), []byte(content), 0o644))
			_, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Unrelated", LocalPath: path})
			require.NoError(t, err)
			resolution, err := srv.resolveKataWorkspaceRepoResolution(t.Context(), db.WorkspaceKataMetadata{DaemonID: "desktop", ProjectUID: "project-widget", ProjectName: "Widget"})
			require.NoError(t, err)
			require.Equal(t, tc.want, resolution.Status)
		})
	}
}

func TestKataWorkspaceTargetLocalProjectRequiresVersionOne(t *testing.T) {
	for _, tc := range []struct {
		name, version, binding, status string
	}{
		{"missing name", "", "name = \"Widget\"", "unmapped"},
		{"zero name", "version = 0\n", "name = \"Widget\"", "unmapped"},
		{"one name", "version = 1\n", "name = \"Widget\"", "mapped"},
		{"missing uid", "", "uid = \"project-widget\"\nname = \"Widget\"", "unmapped"},
		{"zero uid", "version = 0\n", "uid = \"project-widget\"\nname = \"Widget\"", "unmapped"},
		{"one uid", "version = 1\n", "uid = \"project-widget\"\nname = \"Widget\"", "mapped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, database, _ := setupTestServerWithConfig(t)
			path := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(path, ".kata.toml"), []byte(tc.version+"[project]\n"+tc.binding+"\n"), 0o644))
			_, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Unrelated", LocalPath: path})
			require.NoError(t, err)
			result, err := srv.resolveKataWorkspaceRepoResolution(t.Context(), db.WorkspaceKataMetadata{DaemonID: "desktop", ProjectUID: "project-widget", ProjectName: "Widget"})
			require.NoError(t, err)
			assert.Equal(t, tc.status, result.Status)
		})
	}
}

func TestCreateKataWorkspaceFromLocalProject(t *testing.T) {
	setupKataWorkspaceReferenceDaemon(t, kataIssueReference{
		UID: "issue-local", ProjectUID: "project-local", ProjectName: "Widget",
		ShortID: "task-123", Title: "Fix widget", Status: "open",
	})
	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, `
sync_interval = "5m"
host = "127.0.0.1"
port = 8091
`, &mockGH{})
	projectPath := gitfixture.ScratchDir(t)
	runGit(t, projectPath, "init", "--initial-branch=main")
	runGit(t, projectPath, "config", "user.email", "test@example.com")
	runGit(t, projectPath, "config", "user.name", "Test")
	runGit(t, projectPath, "commit", "--allow-empty", "-m", "initial")
	require.NoError(t, os.WriteFile(filepath.Join(projectPath, ".kata.toml"), []byte("version = 1\n[project]\nname = \"Widget\"\n"), 0o644))
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: projectPath})
	require.NoError(t, err)
	request := map[string]any{"daemon_id": "desktop", "project_uid": "project-local", "issue_uid": "issue-local"}
	response := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", request)
	require.Equal(t, http.StatusAccepted, response.Code, response.Body.String())
	var created workspaceapi.WorkspaceResponse
	require.NoError(t, json.NewDecoder(response.Body).Decode(&created))
	require.Equal(t, project.ID, created.ProjectID)
	require.Equal(t, db.WorkspaceItemTypeKataTask, created.ItemType)
	require.NotNil(t, created.Kata)
	require.Equal(t, "issue-local", created.Kata.IssueUID)
	target, err := srv.kataWorkspaceTargetForMetadata(t.Context(), db.WorkspaceKataMetadata{DaemonID: "desktop", ProjectUID: "project-local", IssueUID: "issue-local"})
	require.NoError(t, err)
	require.Nil(t, target.Repo)
	require.NotNil(t, target.ExistingWorkspace)
	require.Equal(t, created.ID, target.ExistingWorkspace.ID)
	var stored *db.Workspace
	require.Eventually(t, func() bool {
		stored, err = database.GetWorkspace(t.Context(), created.ID)
		return err == nil && stored != nil && stored.Status == "ready"
	}, 10*time.Second, 25*time.Millisecond)
	commonDir := gitOutput(t, stored.WorktreePath, "rev-parse", "--git-common-dir")
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(stored.WorktreePath, commonDir)
	}
	actual, err := filepath.EvalSymlinks(commonDir)
	require.NoError(t, err)
	expected, err := filepath.EvalSymlinks(filepath.Join(projectPath, ".git"))
	require.NoError(t, err)
	require.Equal(t, expected, actual)
	worktreeBinding := filepath.Join(stored.WorktreePath, ".kata.toml")
	contents, err := os.ReadFile(worktreeBinding)
	require.NoError(t, err)
	require.Equal(t, "version = 1\n[project]\nname = \"Widget\"\n", string(contents))
	require.NoError(t, os.WriteFile(worktreeBinding, []byte("user edit"), 0o644))
	again := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", request)
	require.Equal(t, http.StatusAccepted, again.Code, again.Body.String())
	var reused workspaceapi.WorkspaceResponse
	require.NoError(t, json.NewDecoder(again.Body).Decode(&reused))
	require.Equal(t, created.ID, reused.ID)
	require.False(t, reused.Created)
	contents, err = os.ReadFile(worktreeBinding)
	require.NoError(t, err)
	require.Equal(t, "user edit", string(contents))
}

func TestKataWorkspaceLocalProjectNameAmbiguityAndIdentity(t *testing.T) {
	srv, database, _ := setupTestServerWithConfig(t)
	first := t.TempDir()
	second := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(first, ".kata.toml"), []byte("version = 1\n[project]\nname = \"Widget\"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(second, ".kata.toml"), []byte("version = 1\n[project]\nname = \"Widget\"\n"), 0o644))
	_, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: first})
	require.NoError(t, err)
	_, err = database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: second})
	require.NoError(t, err)
	metadata := db.WorkspaceKataMetadata{DaemonID: "desktop", ProjectUID: "project-local", ProjectName: "Widget"}
	resolution, err := srv.resolveKataWorkspaceRepoResolution(t.Context(), metadata)
	require.NoError(t, err)
	require.Equal(t, "ambiguous", resolution.Status)
	require.Equal(t, "Multiple local projects match this Kata project. Remove the extra ones.", unavailableKataWorkspaceTarget(resolution.Status, resolution.Source, "Widget").UnavailableReason)
	require.NoError(t, os.WriteFile(filepath.Join(second, ".kata.toml"), []byte("version = 1\n[project]\nuid = \"another-project\"\nname = \"Widget\"\n"), 0o644))
	resolution, err = srv.resolveKataWorkspaceRepoResolution(t.Context(), metadata)
	require.NoError(t, err)
	require.Equal(t, "mapped", resolution.Status)
	require.Equal(t, first, resolution.Target.BasePath)
}

func TestCreateKataWorkspaceMissingMappingNamesSettings(t *testing.T) {
	setupKataWorkspaceReferenceDaemon(t, kataIssueReference{UID: "issue-missing", ProjectUID: "project-missing", ProjectName: "Widget"})
	srv, _, _ := setupWorkspaceTestServerWithConfigContent(t, "sync_interval = \"5m\"\nhost = \"127.0.0.1\"\nport = 8091\n", &mockGH{})
	response := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", map[string]any{"daemon_id": "desktop", "project_uid": "project-missing", "issue_uid": "issue-missing"})
	require.Equal(t, http.StatusNotFound, response.Code)
	require.Contains(t, response.Body.String(), "Link Widget to a repository in Settings, Kata mappings.")
}

func TestReadKataProjectTOMLRejectsNewerVersion(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".kata.toml"), []byte("version = 2\n[project]\nname = \"Widget\"\n"), 0o644))
	_, ok := readKataProjectTOML(dir)
	require.False(t, ok)
	srv, database, _ := setupTestServerWithConfigContent(t, "sync_interval = \"5m\"\nhost = \"127.0.0.1\"\nport = 8091\n", &mockGH{})
	_, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: dir})
	require.NoError(t, err)
	resolution, err := srv.resolveKataWorkspaceRepoResolution(t.Context(), db.WorkspaceKataMetadata{ProjectUID: "project-widget", ProjectName: "Widget"})
	require.NoError(t, err)
	require.Equal(t, "unmapped", resolution.Status)
	providerDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(providerDir, ".kata.toml"), []byte("version = 2\n[project]\nname = \"Widget\"\n"), 0o644))
	repoID, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(t, err)
	_, err = database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: providerDir, RepoID: sql.NullInt64{Int64: repoID, Valid: true}})
	require.NoError(t, err)
	resolution, err = srv.resolveKataWorkspaceRepoResolution(t.Context(), db.WorkspaceKataMetadata{ProjectUID: "project-widget", ProjectName: "Widget"})
	require.NoError(t, err)
	require.Equal(t, "unmapped", resolution.Status)
}

func TestKataProjectMappingsReportsLocalProjectPath(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/health" {
			_, _ = w.Write([]byte(`{"ok":true,"api_schema_version":"0.10.0"}`))
			return
		}
		_, _ = w.Write([]byte(`{"projects":[{"id":7,"uid":"project-widget","name":"Widget"}]}`))
	}))
	t.Cleanup(daemon.Close)
	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeKataProxyCatalog(t, home, "[[daemon]]\nname = \"desktop\"\nurl = \""+daemon.URL+"\"\n")
	srv, database, _ := setupTestServerWithConfig(t)
	projectPath := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectPath, ".kata.toml"), []byte("version = 1\n[project]\nname = \"Widget\"\n"), 0o644))
	_, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: projectPath})
	require.NoError(t, err)
	response := doJSON(t, srv, http.MethodGet, "/api/v1/kata/project-mappings", nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var body kataProjectMappingsResponse
	require.NoError(t, json.NewDecoder(response.Body).Decode(&body))
	require.Len(t, body.Projects, 1)
	require.Equal(t, "local_project", body.Projects[0].Source)
	require.Equal(t, projectPath, body.Projects[0].ProjectPath)
	require.Nil(t, body.Projects[0].Repo)
}

func TestCreateKataWorkspaceNonGitProjectExplainsFailure(t *testing.T) {
	setupKataWorkspaceReferenceDaemon(t, kataIssueReference{UID: "issue-local", ProjectUID: "project-local", ProjectName: "Widget", ShortID: "task-123"})
	srv, database, _ := setupWorkspaceTestServerWithConfigContent(t, "sync_interval = \"5m\"\nhost = \"127.0.0.1\"\nport = 8091\n", &mockGH{})
	projectPath := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectPath, ".kata.toml"), []byte("version = 1\n[project]\nname = \"Widget\"\n"), 0o644))
	_, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: projectPath})
	require.NoError(t, err)
	response := doJSON(t, srv, http.MethodPost, "/api/v1/kata/workspaces", map[string]any{"daemon_id": "desktop", "project_uid": "project-local", "issue_uid": "issue-local"})
	require.Equal(t, http.StatusInternalServerError, response.Code)
	require.Contains(t, response.Body.String(), "check that "+projectPath+" is an accessible Git repository")
}

func TestKataWorkspaceCreateErrorStatus(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{workspace.ErrWorkspaceDuplicate, http.StatusConflict},
		{workspace.ErrWorkspaceNotFound, http.StatusNotFound},
		{workspace.ErrInvalidBranchName, http.StatusBadRequest},
	} {
		err := kataWorkspaceCreateError(fmt.Errorf("create: %w", tc.err))
		var problem huma.StatusError
		require.ErrorAs(t, err, &problem)
		require.Equal(t, tc.status, problem.GetStatus())
	}
}

func TestKataWorkspaceTrackedRepoRejectsNewerProjectFile(t *testing.T) {
	cloneDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cloneDir, ".kata.toml"), []byte("version = 2\n[project]\nname = \"Widget\"\n"), 0o644))
	cfg := fmt.Sprintf("sync_interval = \"5m\"\nhost = \"127.0.0.1\"\nport = 8091\n[[repos]]\nowner = \"acme\"\nname = \"widget\"\nworktree_base_path = %q\n", cloneDir)
	srv, database, _ := setupTestServerWithConfigContent(t, cfg, &mockGH{})
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(t, err)
	resolution, err := srv.resolveKataWorkspaceRepoResolution(t.Context(), db.WorkspaceKataMetadata{ProjectUID: "project-widget", ProjectName: "Widget"})
	require.NoError(t, err)
	require.Equal(t, "unmapped", resolution.Status)
}

func TestKataWorkspaceDoesNotMatchUnrelatedLocalProjectByName(t *testing.T) {
	srv, database, _ := setupTestServerWithConfigContent(t, "sync_interval = \"5m\"\nhost = \"127.0.0.1\"\nport = 8091\n", &mockGH{})
	_, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: t.TempDir()})
	require.NoError(t, err)
	resolution, err := srv.resolveKataWorkspaceRepoResolution(t.Context(), db.WorkspaceKataMetadata{DaemonID: "desktop", ProjectUID: "project-widget", ProjectName: "Widget"})
	require.NoError(t, err)
	require.Equal(t, "unmapped", resolution.Status)
}
