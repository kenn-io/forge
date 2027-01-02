package fleetapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
)

// seedRepoWithWorktree creates a git repo with one empty commit and a single
// linked worktree on branch, returning the repo root and the worktree path.
func seedRepoWithWorktree(t *testing.T, branch, worktreeName string) (string, string) {
	t.Helper()
	repoDir := t.TempDir()
	runGit(t, repoDir, "init", "-q")
	runGit(t, repoDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
		"commit", "--allow-empty", "-m", "init")
	wtDir := filepath.Join(t.TempDir(), worktreeName)
	runGit(t, repoDir, "worktree", "add", "-b", branch, wtDir)
	return repoDir, wtDir
}

func TestDiscoverProjectInventory_StandardRepoSurfacesLinkedWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	require := require.New(t)
	repoDir, wtDir := seedRepoWithWorktree(t, "feature/live", "wtA")

	inv, err := discoverProjectInventory(t.Context(), repoDir)
	require.NoError(err)
	require.Equal("standard", inv.RepositoryKind)
	require.Equal("main", inv.DefaultBranch)

	// The root checkout is a first-class worktree row (first, as git
	// reports it), followed by the linked worktree.
	require.Len(inv.Worktrees, 2)
	require.Equal("main", inv.Worktrees[0].Branch)
	require.Equal(filepath.Base(repoDir), filepath.Base(inv.Worktrees[0].Path))
	require.Equal("feature/live", inv.Worktrees[1].Branch)
	require.Equal(filepath.Base(wtDir), filepath.Base(inv.Worktrees[1].Path))
}

func TestDiscoverProjectInventory_BareRepoKind(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	require := require.New(t)
	bareDir := filepath.Join(t.TempDir(), "repo.git")
	require.NoError(os.MkdirAll(bareDir, 0o755))
	runGit(t, bareDir, "init", "--bare", "-q")

	inv, err := discoverProjectInventory(t.Context(), bareDir)
	require.NoError(err)
	require.Equal("bare", inv.RepositoryKind)
	require.Empty(inv.Worktrees)
}

func TestDiscoverProjectInventory_MissingRepoErrors(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	_, err := discoverProjectInventory(t.Context(), filepath.Join(t.TempDir(), "not-a-repo"))
	require.Error(t, err)
}

// TestRegisterProject_ImmediatelyDiscoversWorktrees verifies the register
// handler runs a discovery pass synchronously, so a project's linked worktrees
// and repository facts are present the moment registration returns.
func TestRegisterProject_ImmediatelyDiscoversWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	require := require.New(t)
	ctx := t.Context()

	srv, database := setupTestServer(t)
	ts := httptest.NewServer(srv.localHandler())
	defer ts.Close()

	repoDir, _ := seedRepoWithWorktree(t, "feature/live", "wtB")

	body := mustMarshal(t, map[string]any{"local_path": repoDir})
	resp := httpDo(t, ts, http.MethodPost, "/api/v1/projects", body)
	t.Cleanup(func() {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	})
	require.Equal(http.StatusCreated, resp.StatusCode)
	var registered map[string]any
	require.NoError(json.NewDecoder(resp.Body).Decode(&registered))
	resp.Body.Close()
	projectID, _ := registered["id"].(string)
	require.NotEmpty(projectID)

	project, err := database.GetProjectByID(ctx, projectID)
	require.NoError(err)
	require.Equal("standard", project.RepositoryKind)
	require.Equal("main", project.DefaultBranch)
	require.False(project.IsStale)

	wts, err := database.ListProjectWorktrees(ctx, projectID)
	require.NoError(err)
	require.Len(wts, 2, "root checkout and linked worktree both get rows")
	branches := []string{wts[0].Branch, wts[1].Branch}
	require.ElementsMatch([]string{"main", "feature/live"}, branches)
	require.False(wts[0].IsStale)
	require.False(wts[1].IsStale)
}

// TestFleetWorktreeDiscoverer_StaleThenReappear verifies a removed worktree is
// marked stale on the next pass and clears when the path returns.
func TestFleetWorktreeDiscoverer_StaleThenReappear(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	require := require.New(t)
	ctx := t.Context()

	srv, database := setupTestServer(t)
	repoDir, wtDir := seedRepoWithWorktree(t, "feature/live", "wtC")

	project, err := database.CreateProject(ctx, db.CreateProjectInput{
		DisplayName: "stale-repo",
		LocalPath:   repoDir,
	})
	require.NoError(err)

	findByPath := func(rows []db.ProjectWorktree, path string) *db.ProjectWorktree {
		for i := range rows {
			if filepath.Base(rows[i].Path) == filepath.Base(path) {
				return &rows[i]
			}
		}
		return nil
	}

	srv.fleetWorktreeDiscoverer.refreshProject(ctx, project.ID, repoDir)
	live, err := database.ListProjectWorktrees(ctx, project.ID)
	require.NoError(err)
	require.Len(live, 2, "root row plus the linked worktree")
	linked := findByPath(live, wtDir)
	require.NotNil(linked)
	require.False(linked.IsStale)
	worktreeID := linked.ID

	runGit(t, repoDir, "worktree", "remove", wtDir)
	srv.fleetWorktreeDiscoverer.refreshProject(ctx, project.ID, repoDir)
	gone, err := database.ListProjectWorktrees(ctx, project.ID)
	require.NoError(err)
	require.Len(gone, 2, "removed worktree row is kept, not deleted")
	linked = findByPath(gone, wtDir)
	require.NotNil(linked)
	require.True(linked.IsStale)
	require.Equal(worktreeID, linked.ID)
	root := findByPath(gone, repoDir)
	require.NotNil(root)
	require.False(root.IsStale, "the root row never goes stale while the project exists")

	runGit(t, repoDir, "worktree", "add", wtDir, "feature/live")
	srv.fleetWorktreeDiscoverer.refreshProject(ctx, project.ID, repoDir)
	back, err := database.ListProjectWorktrees(ctx, project.ID)
	require.NoError(err)
	require.Len(back, 2)
	linked = findByPath(back, wtDir)
	require.NotNil(linked)
	require.False(linked.IsStale, "reappeared worktree clears its stale flag")
	require.Equal(worktreeID, linked.ID)
}

func TestDiscoverProjectInventory_SlashDefaultBranchProtectedFromDelete(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	require := require.New(t)
	ctx := t.Context()

	repoDir := t.TempDir()
	runGit(t, repoDir, "init", "-q", "-b", "work")
	runGit(t, repoDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
		"commit", "--allow-empty", "-m", "init")
	wtDir := filepath.Join(t.TempDir(), "wt-debian")
	runGit(t, repoDir, "worktree", "add", "-b", "debian/latest", wtDir)
	runGit(t, wtDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
		"commit", "--allow-empty", "-m", "unpushed")
	runGit(t, repoDir, "update-ref", "refs/remotes/origin/debian/latest", "refs/heads/debian/latest")
	runGit(t, repoDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/debian/latest")

	inv, err := discoverProjectInventory(ctx, repoDir)
	require.NoError(err)
	require.Equal("debian/latest", inv.DefaultBranch)
	require.False(inv.DefaultBranchFallback)

	srv, database := setupTestServer(t)
	ts := httptest.NewServer(srv.localHandler())
	defer ts.Close()

	body := mustMarshal(t, map[string]any{"local_path": repoDir})
	resp := httpDo(t, ts, http.MethodPost, "/api/v1/projects", body)
	require.Equal(http.StatusCreated, resp.StatusCode)
	var registered map[string]any
	require.NoError(json.NewDecoder(resp.Body).Decode(&registered))
	require.NoError(resp.Body.Close())
	projectID, _ := registered["id"].(string)

	project, err := database.GetProjectByID(ctx, projectID)
	require.NoError(err)
	require.Equal("debian/latest", project.DefaultBranch)

	wts, err := database.ListProjectWorktrees(ctx, projectID)
	require.NoError(err)
	var linkedID string
	for _, wt := range wts {
		if wt.Branch == "debian/latest" {
			linkedID = wt.ID
		}
	}
	require.NotEmpty(linkedID)

	delBody := mustMarshal(t, map[string]any{"remove_from_disk": true, "remove_branch": true})
	delResp := httpDo(t, ts, http.MethodPost, "/api/v1/projects/"+projectID+"/worktrees/"+linkedID+"/delete", delBody)
	var problem map[string]any
	require.NoError(json.NewDecoder(delResp.Body).Decode(&problem))
	require.NoError(delResp.Body.Close())
	require.Equal(http.StatusConflict, delResp.StatusCode)
	require.Equal("branchProtected", problem["code"])
	require.DirExists(wtDir)
	runGit(t, repoDir, "show-ref", "--verify", "--quiet", "refs/heads/debian/latest")
}

func TestRegisterProject_WithoutOriginHeadPreservesStatedAndPrefersMainOverHead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := t.Context()

	t.Run("stated default branch survives discovery and git switch", func(t *testing.T) {
		require := require.New(t)
		repoDir := t.TempDir()
		runGit(t, repoDir, "init", "-q", "-b", "trunk")
		runGit(t, repoDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
			"commit", "--allow-empty", "-m", "init")
		runGit(t, repoDir, "checkout", "-b", "work")
		wtDir := filepath.Join(t.TempDir(), "wt-trunk")
		runGit(t, repoDir, "worktree", "add", wtDir, "trunk")
		runGit(t, wtDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
			"commit", "--allow-empty", "-m", "unpushed")

		srv, database := setupTestServer(t)
		ts := httptest.NewServer(srv.localHandler())
		defer ts.Close()

		body := mustMarshal(t, map[string]any{
			"local_path":     repoDir,
			"default_branch": "trunk",
		})
		resp := httpDo(t, ts, http.MethodPost, "/api/v1/projects", body)
		require.Equal(http.StatusCreated, resp.StatusCode)
		var registered map[string]any
		require.NoError(json.NewDecoder(resp.Body).Decode(&registered))
		require.NoError(resp.Body.Close())
		projectID, _ := registered["id"].(string)

		project, err := database.GetProjectByID(ctx, projectID)
		require.NoError(err)
		require.Equal("trunk", project.DefaultBranch)

		runGit(t, repoDir, "checkout", "-b", "other")
		srv.fleetWorktreeDiscoverer.refreshProject(ctx, projectID, repoDir)
		project, err = database.GetProjectByID(ctx, projectID)
		require.NoError(err)
		require.Equal("trunk", project.DefaultBranch)

		wts, err := database.ListProjectWorktrees(ctx, projectID)
		require.NoError(err)
		var trunkWTID string
		for _, wt := range wts {
			if wt.Branch == "trunk" {
				trunkWTID = wt.ID
			}
		}
		require.NotEmpty(trunkWTID)

		delBody := mustMarshal(t, map[string]any{"remove_from_disk": true, "remove_branch": true})
		delResp := httpDo(t, ts, http.MethodPost, "/api/v1/projects/"+projectID+"/worktrees/"+trunkWTID+"/delete", delBody)
		var problem map[string]any
		require.NoError(json.NewDecoder(delResp.Body).Decode(&problem))
		require.NoError(delResp.Body.Close())
		require.Equal(http.StatusConflict, delResp.StatusCode)
		require.Equal("branchProtected", problem["code"])
		require.DirExists(wtDir)
		runGit(t, repoDir, "show-ref", "--verify", "--quiet", "refs/heads/trunk")
	})

	t.Run("prefers main over checked-out branch when origin/HEAD is absent", func(t *testing.T) {
		require := require.New(t)
		repoDir := t.TempDir()
		runGit(t, repoDir, "init", "-q", "-b", "main")
		runGit(t, repoDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
			"commit", "--allow-empty", "-m", "init")
		runGit(t, repoDir, "checkout", "-b", "work")

		inv, err := discoverProjectInventory(ctx, repoDir)
		require.NoError(err)
		require.Equal("main", inv.DefaultBranch)
		require.True(inv.DefaultBranchFallback)
	})

	t.Run("bare repository HEAD is authoritative over main and protects linked worktree", func(t *testing.T) {
		require := require.New(t)
		seedDir := t.TempDir()
		runGit(t, seedDir, "init", "-q", "-b", "trunk")
		runGit(t, seedDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
			"commit", "--allow-empty", "-m", "init")
		runGit(t, seedDir, "branch", "main", "trunk")

		bareDir := filepath.Join(t.TempDir(), "bare.git")
		runGit(t, seedDir, "clone", "--bare", seedDir, bareDir)
		runGit(t, bareDir, "symbolic-ref", "HEAD", "refs/heads/trunk")
		wtDir := filepath.Join(t.TempDir(), "wt-trunk")
		runGit(t, bareDir, "worktree", "add", wtDir, "trunk")

		inv, err := discoverProjectInventory(ctx, bareDir)
		require.NoError(err)
		require.Equal("trunk", inv.DefaultBranch)
		require.False(inv.DefaultBranchFallback)

		srv, _ := setupTestServer(t)
		ts := httptest.NewServer(srv.localHandler())
		defer ts.Close()

		body := mustMarshal(t, map[string]any{"local_path": bareDir})
		resp := httpDo(t, ts, http.MethodPost, "/api/v1/projects", body)
		require.Equal(http.StatusCreated, resp.StatusCode)
		var registered map[string]any
		require.NoError(json.NewDecoder(resp.Body).Decode(&registered))
		require.NoError(resp.Body.Close())
		projectID, _ := registered["id"].(string)

		wts, err := srv.db.ListProjectWorktrees(ctx, projectID)
		require.NoError(err)
		var trunkWTID string
		for _, wt := range wts {
			if wt.Branch == "trunk" {
				trunkWTID = wt.ID
			}
		}
		require.NotEmpty(trunkWTID)

		delBody := mustMarshal(t, map[string]any{"remove_from_disk": true, "remove_branch": true})
		delResp := httpDo(t, ts, http.MethodPost, "/api/v1/projects/"+projectID+"/worktrees/"+trunkWTID+"/delete", delBody)
		var problem map[string]any
		require.NoError(json.NewDecoder(delResp.Body).Decode(&problem))
		require.NoError(delResp.Body.Close())
		require.Equal(http.StatusConflict, delResp.StatusCode)
		require.Equal("branchProtected", problem["code"])
		require.DirExists(wtDir)
		runGit(t, bareDir, "show-ref", "--verify", "--quiet", "refs/heads/trunk")
	})

	t.Run("handles ambiguous tag sharing branch name main", func(t *testing.T) {
		require := require.New(t)
		repoDir := t.TempDir()
		runGit(t, repoDir, "init", "-q", "-b", "main")
		runGit(t, repoDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
			"commit", "--allow-empty", "-m", "init")
		runGit(t, repoDir, "tag", "main")
		runGit(t, repoDir, "checkout", "-b", "work")

		inv, err := discoverProjectInventory(ctx, repoDir)
		require.NoError(err)
		require.Equal("main", inv.DefaultBranch)
		require.True(inv.DefaultBranchFallback)
	})

	t.Run("empty repository prefers unborn HEAD over init.defaultBranch", func(t *testing.T) {
		require := require.New(t)
		repoDir := t.TempDir()
		runGit(t, repoDir, "init", "-q", "-b", "trunk")
		runGit(t, repoDir, "config", "init.defaultBranch", "main")

		inv, err := discoverProjectInventory(ctx, repoDir)
		require.NoError(err)
		require.Equal("trunk", inv.DefaultBranch)
		require.True(inv.DefaultBranchFallback)
	})

	t.Run("uses unique non-origin remote HEAD without overriding explicit or bare defaults", func(t *testing.T) {
		require := require.New(t)
		repoDir := t.TempDir()
		runGit(t, repoDir, "init", "-q", "-b", "main")
		runGit(t, repoDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
			"commit", "--allow-empty", "-m", "init")
		runGit(t, repoDir, "branch", "trunk", "main")
		runGit(t, repoDir, "update-ref", "refs/remotes/upstream/trunk", "refs/heads/trunk")
		runGit(t, repoDir, "symbolic-ref", "refs/remotes/upstream/HEAD", "refs/remotes/upstream/trunk")

		inv, err := discoverProjectInventory(ctx, repoDir)
		require.NoError(err)
		require.Equal("trunk", inv.DefaultBranch)
		require.True(inv.DefaultBranchFallback)

		// Explicitly registered default branch must survive an auxiliary fork's HEAD.
		explicitDir := t.TempDir()
		runGit(t, explicitDir, "init", "-q", "-b", "trunk")
		runGit(t, explicitDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
			"commit", "--allow-empty", "-m", "init")
		runGit(t, explicitDir, "branch", "main", "trunk")
		runGit(t, explicitDir, "update-ref", "refs/remotes/fork/main", "refs/heads/main")
		runGit(t, explicitDir, "symbolic-ref", "refs/remotes/fork/HEAD", "refs/remotes/fork/main")
		runGit(t, explicitDir, "checkout", "-b", "work")
		wtTrunk := filepath.Join(t.TempDir(), "wt-explicit-trunk")
		runGit(t, explicitDir, "worktree", "add", wtTrunk, "trunk")

		srv, database := setupTestServer(t)
		ts := httptest.NewServer(srv.localHandler())
		defer ts.Close()

		resp := httpDo(t, ts, http.MethodPost, "/api/v1/projects", mustMarshal(t, map[string]any{
			"local_path":     explicitDir,
			"default_branch": "trunk",
		}))
		require.Equal(http.StatusCreated, resp.StatusCode)
		var registered map[string]any
		require.NoError(json.NewDecoder(resp.Body).Decode(&registered))
		require.NoError(resp.Body.Close())
		projectID, _ := registered["id"].(string)

		proj, err := database.GetProjectByID(ctx, projectID)
		require.NoError(err)
		require.Equal("trunk", proj.DefaultBranch)

		wts, err := database.ListProjectWorktrees(ctx, projectID)
		require.NoError(err)
		var trunkWTID string
		for _, wt := range wts {
			if wt.Branch == "trunk" {
				trunkWTID = wt.ID
			}
		}
		require.NotEmpty(trunkWTID)
		delResp := httpDo(t, ts, http.MethodPost, "/api/v1/projects/"+projectID+"/worktrees/"+trunkWTID+"/delete",
			mustMarshal(t, map[string]any{"remove_from_disk": true, "remove_branch": true}))
		var problem map[string]any
		require.NoError(json.NewDecoder(delResp.Body).Decode(&problem))
		require.NoError(delResp.Body.Close())
		require.Equal(http.StatusConflict, delResp.StatusCode)
		require.Equal("branchProtected", problem["code"])
		require.DirExists(wtTrunk)

		// Bare repository HEAD must also win over an auxiliary fork's HEAD.
		bareDir := filepath.Join(t.TempDir(), "bare-fork.git")
		runGit(t, explicitDir, "clone", "--bare", explicitDir, bareDir)
		runGit(t, bareDir, "symbolic-ref", "HEAD", "refs/heads/trunk")
		runGit(t, bareDir, "update-ref", "refs/remotes/fork/main", "refs/heads/main")
		runGit(t, bareDir, "symbolic-ref", "refs/remotes/fork/HEAD", "refs/remotes/fork/main")

		bareInv, err := discoverProjectInventory(ctx, bareDir)
		require.NoError(err)
		require.Equal("trunk", bareInv.DefaultBranch)
		require.False(bareInv.DefaultBranchFallback)
	})

	t.Run("renaming inferred master to main updates default branch and protects main", func(t *testing.T) {
		require := require.New(t)
		repoDir := t.TempDir()
		runGit(t, repoDir, "init", "-q", "-b", "master")
		runGit(t, repoDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
			"commit", "--allow-empty", "-m", "init")

		srv, database := setupTestServer(t)
		ts := httptest.NewServer(srv.localHandler())
		defer ts.Close()

		resp := httpDo(t, ts, http.MethodPost, "/api/v1/projects", mustMarshal(t, map[string]any{
			"local_path": repoDir,
		}))
		require.Equal(http.StatusCreated, resp.StatusCode)
		var registered map[string]any
		require.NoError(json.NewDecoder(resp.Body).Decode(&registered))
		require.NoError(resp.Body.Close())
		projectID, _ := registered["id"].(string)

		proj, err := database.GetProjectByID(ctx, projectID)
		require.NoError(err)
		require.Equal("master", proj.DefaultBranch)

		runGit(t, repoDir, "branch", "-m", "master", "main")
		runGit(t, repoDir, "checkout", "-b", "work")
		wtMain := filepath.Join(t.TempDir(), "wt-renamed-main")
		runGit(t, repoDir, "worktree", "add", wtMain, "main")

		srv.fleetWorktreeDiscoverer.refreshProject(ctx, projectID, repoDir)
		proj, err = database.GetProjectByID(ctx, projectID)
		require.NoError(err)
		require.Equal("main", proj.DefaultBranch)

		wts, err := database.ListProjectWorktrees(ctx, projectID)
		require.NoError(err)
		var mainWTID string
		for _, wt := range wts {
			if wt.Branch == "main" {
				mainWTID = wt.ID
			}
		}
		require.NotEmpty(mainWTID)
		delResp := httpDo(t, ts, http.MethodPost, "/api/v1/projects/"+projectID+"/worktrees/"+mainWTID+"/delete",
			mustMarshal(t, map[string]any{"remove_from_disk": true, "remove_branch": true}))
		var problem map[string]any
		require.NoError(json.NewDecoder(delResp.Body).Decode(&problem))
		require.NoError(delResp.Body.Close())
		require.Equal(http.StatusConflict, delResp.StatusCode)
		require.Equal("branchProtected", problem["code"])
		require.DirExists(wtMain)
		runGit(t, repoDir, "show-ref", "--verify", "--quiet", "refs/heads/main")
	})

	t.Run("explicit default survives authoritative confirmation followed by origin removal", func(t *testing.T) {
		require := require.New(t)
		repoDir := t.TempDir()
		runGit(t, repoDir, "init", "-q", "-b", "main")
		runGit(t, repoDir, "-c", "user.email=t@e.st", "-c", "user.name=Tester",
			"commit", "--allow-empty", "-m", "init")
		runGit(t, repoDir, "branch", "trunk", "main")
		runGit(t, repoDir, "update-ref", "refs/remotes/origin/main", "refs/heads/main")
		runGit(t, repoDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
		runGit(t, repoDir, "checkout", "-b", "work")
		wtMain := filepath.Join(t.TempDir(), "wt-explicit-main")
		runGit(t, repoDir, "worktree", "add", wtMain, "main")

		srv, database := setupTestServer(t)
		ts := httptest.NewServer(srv.localHandler())
		defer ts.Close()

		resp := httpDo(t, ts, http.MethodPost, "/api/v1/projects", mustMarshal(t, map[string]any{
			"local_path":     repoDir,
			"default_branch": "main",
		}))
		require.Equal(http.StatusCreated, resp.StatusCode)
		var registered map[string]any
		require.NoError(json.NewDecoder(resp.Body).Decode(&registered))
		require.NoError(resp.Body.Close())
		projectID, _ := registered["id"].(string)

		// Remove origin/HEAD and add an auxiliary fork pointing at trunk.
		runGit(t, repoDir, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
		runGit(t, repoDir, "update-ref", "refs/remotes/fork/trunk", "refs/heads/trunk")
		runGit(t, repoDir, "symbolic-ref", "refs/remotes/fork/HEAD", "refs/remotes/fork/trunk")
		srv.fleetWorktreeDiscoverer.refreshProject(ctx, projectID, repoDir)

		proj, err := database.GetProjectByID(ctx, projectID)
		require.NoError(err)
		require.Equal("main", proj.DefaultBranch)

		wts, err := database.ListProjectWorktrees(ctx, projectID)
		require.NoError(err)
		var mainWTID string
		for _, wt := range wts {
			if wt.Branch == "main" {
				mainWTID = wt.ID
			}
		}
		require.NotEmpty(mainWTID)
		delResp := httpDo(t, ts, http.MethodPost, "/api/v1/projects/"+projectID+"/worktrees/"+mainWTID+"/delete",
			mustMarshal(t, map[string]any{"remove_from_disk": true, "remove_branch": true}))
		var problem map[string]any
		require.NoError(json.NewDecoder(delResp.Body).Decode(&problem))
		require.NoError(delResp.Body.Close())
		require.Equal(http.StatusConflict, delResp.StatusCode)
		require.Equal("branchProtected", problem["code"])
		require.DirExists(wtMain)
	})
}
