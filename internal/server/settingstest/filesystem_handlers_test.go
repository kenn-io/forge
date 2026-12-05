package settingstest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	servertest "go.kenn.io/forge/internal/testutil/servertest"
)

// TestFilesystemComplete covers GET /api/v1/filesystem/complete: directory
// completions for a partial path, used by project-registration UIs to browse
// the daemon's local filesystem.
func TestFilesystemComplete(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)

	srv, _ := servertest.SetupTestServer(t)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	root := t.TempDir()
	require.NoError(os.MkdirAll(filepath.Join(root, "projects"), 0o755))
	require.NoError(os.MkdirAll(filepath.Join(root, "proto"), 0o755))
	require.NoError(os.MkdirAll(filepath.Join(root, "other"), 0o755))
	require.NoError(os.WriteFile(
		filepath.Join(root, "profile.txt"), []byte("x"), 0o644,
	))

	decode := func(partial string) []string {
		resp := serverfake.HttpDo(t, ts, http.MethodGet,
			"/api/v1/filesystem/complete?path="+url.QueryEscape(partial), nil)
		t.Cleanup(func() {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
		})
		require.Equal(http.StatusOK, resp.StatusCode)
		var body struct {
			Completions []string `json:"completions"`
		}
		require.NoError(json.NewDecoder(resp.Body).Decode(&body))
		resp.Body.Close()
		return body.Completions
	}

	// Prefix completion matches directories only, never files.
	completions := decode(filepath.Join(root, "pro"))
	assert.ElementsMatch([]string{
		filepath.Join(root, "projects") + "/",
		filepath.Join(root, "proto") + "/",
	}, completions)

	// A trailing slash lists every directory inside.
	completions = decode(root + "/")
	assert.Len(completions, 3)

	// Nonexistent and unreadable paths complete to nothing, not errors.
	completions = decode(filepath.Join(root, "missing", "x"))
	assert.Empty(completions)
}

// TestFilesystemValidateRepo covers GET /api/v1/filesystem/validate-repo:
// resolving an arbitrary path to a registerable repository root.
func TestFilesystemValidateRepo(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	require := require.New(t)
	assert := assert.New(t)

	srv, _ := servertest.SetupTestServer(t)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	repo := filepath.Join(t.TempDir(), "repo")
	require.NoError(os.MkdirAll(repo, 0o755))
	gitfixture.Run(t, repo, "init", "--initial-branch=main")
	gitfixture.Run(t, repo, "config", "user.email", "test@example.com")
	gitfixture.Run(t, repo, "config", "user.name", "Test User")
	gitfixture.Run(t, repo, "commit", "--allow-empty", "-m", "initial")
	require.NoError(os.MkdirAll(filepath.Join(repo, "subdir"), 0o755))

	decode := func(path string) (bool, string, string) {
		resp := serverfake.HttpDo(t, ts, http.MethodGet,
			"/api/v1/filesystem/validate-repo?path="+url.QueryEscape(path), nil)
		t.Cleanup(func() {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
		})
		require.Equal(http.StatusOK, resp.StatusCode)
		var body struct {
			IsValid  bool   `json:"is_valid"`
			RootPath string `json:"root_path"`
			Message  string `json:"message"`
		}
		require.NoError(json.NewDecoder(resp.Body).Decode(&body))
		resp.Body.Close()
		return body.IsValid, body.RootPath, body.Message
	}

	valid, rootPath, _ := decode(repo)
	assert.True(valid)
	assert.Equal(filepath.Base(repo), filepath.Base(rootPath))

	// A subdirectory inside the checkout resolves to the repository root
	// so it cannot register as its own project.
	valid, rootPath, _ = decode(filepath.Join(repo, "subdir"))
	assert.True(valid)
	assert.Equal(filepath.Base(repo), filepath.Base(rootPath))

	valid, _, message := decode(t.TempDir())
	assert.False(valid)
	assert.Equal("Not a git repository", message)

	valid, _, message = decode(filepath.Join(t.TempDir(), "missing"))
	assert.False(valid)
	assert.Equal("Directory not found", message)
}

func TestFilesystemRepositories(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	physical, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	code := filepath.Join(home, "code")
	if err := os.Symlink(physical, code); err != nil {
		require.NoError(t, os.MkdirAll(code, 0o755))
		physical, err = filepath.EvalSymlinks(code)
		require.NoError(t, err)
	}
	for _, name := range []string{"alpha", "beta", "bare"} {
		path := filepath.Join(code, name)
		require.NoError(t, os.MkdirAll(path, 0o755))
		if name == "bare" {
			gitfixture.Run(t, path, "init", "--bare")
		} else {
			gitfixture.Run(t, path, "init", "--initial-branch=main")
		}
	}
	developerRepo := filepath.Join(home, "Developer", "gamma")
	require.NoError(t, os.MkdirAll(developerRepo, 0o755))
	gitfixture.Run(t, developerRepo, "init", "--initial-branch=main")
	developerRepo, err = filepath.EvalSymlinks(developerRepo)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(code, "plain"), 0o755))
	srv, database := servertest.SetupTestServer(t)
	_, err = database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "alpha", LocalPath: filepath.Join(code, "alpha")})
	require.NoError(t, err)
	custom := filepath.Join(home, "custom")
	require.NoError(t, os.MkdirAll(custom, 0o755))
	_, err = database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "custom", LocalPath: custom})
	require.NoError(t, err)
	stale, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "stale", LocalPath: filepath.Join(home, "missing")})
	require.NoError(t, err)
	require.NoError(t, database.MarkProjectStale(t.Context(), stale.ID, time.Now()))
	ts := httptest.NewServer(srv)
	defer ts.Close()
	resp := serverfake.HttpDo(t, ts, http.MethodGet, "/api/v1/filesystem/repositories", nil)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var body struct {
		Repositories []struct {
			Name      string `json:"name"`
			LocalPath string `json:"local_path"`
			Added     bool   `json:"added"`
		} `json:"repositories"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Len(t, body.Repositories, 5)
	var names []string
	for _, repo := range body.Repositories {
		names = append(names, repo.Name)
		if repo.Name == "alpha" {
			assert.Equal(t, filepath.Join(code, "alpha"), repo.LocalPath)
		} else if repo.Name == "custom" {
			assert.Equal(t, custom, repo.LocalPath)
		} else if repo.Name == "gamma" {
			assert.Equal(t, developerRepo, repo.LocalPath)
		} else {
			assert.Equal(t, filepath.Join(physical, repo.Name), repo.LocalPath)
		}
		assert.Equal(t, repo.Name == "alpha" || repo.Name == "custom", repo.Added)
	}
	assert.ElementsMatch(t, []string{"alpha", "beta", "bare", "custom", "gamma"}, names)
}

func TestFilesystemValidationRejectsRelativePath(t *testing.T) {
	srv, database := servertest.SetupTestServer(t)
	ts := httptest.NewServer(srv)
	defer ts.Close()
	resp := serverfake.HttpDo(t, ts, http.MethodGet, "/api/v1/filesystem/validate-repo?path=.", nil)
	defer resp.Body.Close()
	var body struct {
		IsValid bool `json:"is_valid"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	assert.False(t, body.IsValid)
	post := serverfake.HttpDo(t, ts, http.MethodPost, "/api/v1/projects", []byte(`{"local_path":"."}`))
	defer post.Body.Close()
	assert.Equal(t, http.StatusBadRequest, post.StatusCode)
	projects, err := database.ListProjects(t.Context())
	require.NoError(t, err)
	assert.Empty(t, projects)
}

func TestRestoredProjectReconciledOnRegistration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(home, "code", "restored")
	require.NoError(t, os.MkdirAll(path, 0o755))
	gitfixture.Run(t, path, "init", "--initial-branch=main")
	srv, database := servertest.SetupTestServer(t)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "restored", LocalPath: path})
	require.NoError(t, err)
	require.NoError(t, database.MarkProjectStale(t.Context(), project.ID, time.Now()))
	ts := httptest.NewServer(srv)
	defer ts.Close()
	payload, err := json.Marshal(map[string]string{"local_path": path})
	require.NoError(t, err)
	resp := serverfake.HttpDo(t, ts, http.MethodPost, "/api/v1/projects", payload)
	defer resp.Body.Close()
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	resp = serverfake.HttpDo(t, ts, http.MethodGet, "/api/v1/filesystem/repositories", nil)
	defer resp.Body.Close()
	var body struct {
		Repositories []struct {
			Added bool `json:"added"`
		} `json:"repositories"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Len(t, body.Repositories, 1)
	assert.True(t, body.Repositories[0].Added)
}
