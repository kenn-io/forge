package settingstest

import (
	"encoding/json"
	"fmt"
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

	repo := filepath.Join(gitfixture.ScratchDir(t), "repo")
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

	valid, _, message := decode(gitfixture.ScratchDir(t))
	assert.False(valid)
	assert.Equal("Not a git repository", message)

	valid, _, message = decode(filepath.Join(t.TempDir(), "missing"))
	assert.False(valid)
	assert.Equal("Directory not found", message)
}

func TestFilesystemRepositories(t *testing.T) {
	home := gitfixture.ScratchDir(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	srv, database := servertest.SetupTestServer(t)
	ts := httptest.NewServer(srv)
	defer ts.Close()
	type listing struct {
		HomeDir      string `json:"home_dir"`
		Repositories []struct {
			Name      string `json:"name"`
			LocalPath string `json:"local_path"`
			Added     bool   `json:"added"`
		} `json:"repositories"`
		SearchedDirs []string `json:"searched_dirs"`
	}
	list := func() (body listing) {
		resp := serverfake.HttpDo(t, ts, http.MethodGet, "/api/v1/filesystem/repositories", nil)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
		return body
	}
	// An empty home lists nothing and still names every searched folder.
	empty := list()
	assert.Empty(t, empty.Repositories)
	assert.Equal(t, []string{
		filepath.Join(home, "code"),
		filepath.Join(home, "src"),
		filepath.Join(home, "projects"),
		filepath.Join(home, "dev"),
		filepath.Join(home, "repos"),
		filepath.Join(home, "git"),
		filepath.Join(home, "Developer"),
		filepath.Join(home, "Documents", "GitHub"),
		filepath.Join(home, "OneDrive", "Documents", "GitHub"),
		filepath.Join(home, "source", "repos"),
		filepath.Join(home, "worktrees"),
		filepath.Join(home, "workspace"),
		filepath.Join(home, "Workspace"),
		filepath.Join(home, "Projects"),
		filepath.Join(home, "Code"),
		filepath.Join(home, "IdeaProjects"),
		filepath.Join(home, "PycharmProjects"),
		filepath.Join(home, "WebstormProjects"),
		filepath.Join(home, "GolandProjects"),
		filepath.Join(home, "AndroidStudioProjects"),
		filepath.Join(home, "conductor", "workspaces"),
		filepath.Join(home, ".codex", "worktrees"),
		filepath.Join(home, ".cursor", "worktrees"),
		filepath.Join(home, ".t3", "worktrees"),
	}, empty.SearchedDirs)

	physical, err := filepath.EvalSymlinks(gitfixture.ScratchDir(t))
	require.NoError(t, err)
	code := filepath.Join(home, "code")
	require.NoError(t, os.Symlink(physical, code))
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
	// Repositories one folder deeper or in the newer roots are listed;
	// hidden folders and a third level aren't.
	nested := func(parts ...string) string {
		path := filepath.Join(append([]string{home}, parts...)...)
		require.NoError(t, os.MkdirAll(path, 0o755))
		gitfixture.Run(t, path, "init", "--initial-branch=main")
		path, err := filepath.EvalSymlinks(path)
		require.NoError(t, err)
		return path
	}
	delta := nested("Documents", "GitHub", "delta")
	zeta := nested("source", "repos", "zeta")
	epsilon := nested("code", "org", "epsilon")
	nested("code", "org", "plain", "deep")
	require.NoError(t, os.MkdirAll(filepath.Join(code, "plain"), 0o755))
	eta := nested("OneDrive", "Documents", "GitHub", "eta")
	// Linked worktrees resolve to their main checkout, including added projects.
	submodule := setupDiscoveryWorktrees(t, home, code, epsilon)
	_, err = database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "alpha", LocalPath: filepath.Join(code, "alpha")})
	require.NoError(t, err)
	custom := filepath.Join(home, "custom")
	require.NoError(t, os.MkdirAll(custom, 0o755))
	_, err = database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "custom", LocalPath: custom})
	require.NoError(t, err)
	stale, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "stale", LocalPath: filepath.Join(home, "missing")})
	require.NoError(t, err)
	require.NoError(t, database.MarkProjectStale(t.Context(), stale.ID, time.Now()))
	expected := map[string]struct {
		path  string
		added bool
	}{
		"alpha":     {filepath.Join(code, "alpha"), true},
		"beta":      {filepath.Join(physical, "beta"), false},
		"bare":      {filepath.Join(physical, "bare"), false},
		"custom":    {custom, true},
		"gamma":     {developerRepo, false},
		"delta":     {delta, false},
		"zeta":      {zeta, false},
		"epsilon":   {epsilon, false},
		"eta":       {eta, false},
		"submodule": {submodule, false},
	}
	for i, root := range []string{
		"worktrees", "workspace", "Workspace", "Projects", "Code", "IdeaProjects",
		"PycharmProjects", "WebstormProjects", "GolandProjects", "AndroidStudioProjects",
		"conductor/workspaces", ".codex/worktrees", ".cursor/worktrees", ".t3/worktrees",
	} {
		for _, depth := range []string{"", "group"} {
			name := fmt.Sprintf("repo-%d-%s", i, depth)
			path := nested(root, depth, name)
			expected[name] = struct {
				path  string
				added bool
			}{path, false}
		}
	}
	found := list()
	assert.Equal(t, home, found.HomeDir)
	require.Len(t, found.Repositories, len(expected))
	for _, repo := range found.Repositories {
		want, ok := expected[repo.Name]
		require.True(t, ok, "unexpected repository %q", repo.Name)
		assert.Equal(t, want.path, repo.LocalPath)
		assert.Equal(t, want.added, repo.Added)
		delete(expected, repo.Name)
	}
	assert.Empty(t, expected)
	// Discovery only reads files, so it works without git on PATH.
	t.Setenv("PATH", "")
	assert.Equal(t, found, list())
}

func setupDiscoveryWorktrees(t *testing.T, home, code, epsilon string) string {
	t.Helper()
	commit := func(dir string) {
		gitfixture.Run(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com",
			"commit", "--allow-empty", "-m", "initial")
	}
	commit(epsilon)
	gitfixture.Run(t, epsilon, "worktree", "add", filepath.Join(home, "code", "worktrees", "fix-login"))
	gitfixture.Run(t, epsilon, "worktree", "add", filepath.Join(home, "code", ".worktrees", "wt"))
	for i, root := range []string{".codex/worktrees", ".t3/worktrees", "worktrees"} {
		gitfixture.Run(t, epsilon, "worktree", "add", filepath.Join(home, root, fmt.Sprintf("linked-%d", i)))
	}
	commit(filepath.Join(code, "alpha"))
	gitfixture.Run(t, filepath.Join(code, "alpha"), "worktree", "add", filepath.Join(home, "worktrees", "added-linked"))
	commit(filepath.Join(code, "beta"))
	gitfixture.Run(t, filepath.Join(code, "beta"), "push", filepath.Join(code, "bare"), "main")
	gitfixture.Run(t, filepath.Join(code, "bare"), "worktree", "add", filepath.Join(home, "worktrees", "bare-linked"), "main")
	parent := gitfixture.ScratchDir(t)
	gitfixture.Run(t, parent, "init", "--initial-branch=main")
	gitfixture.Run(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", filepath.Join(code, "beta"), "submodule")
	submodule, err := filepath.EvalSymlinks(filepath.Join(parent, "submodule"))
	require.NoError(t, err)
	require.NoError(t, os.Symlink(submodule, filepath.Join(home, "worktrees", "submodule")))
	return submodule
}
