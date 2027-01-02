package db

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func createDiscoveryTestProject(t *testing.T, d *DB, name string) *Project {
	t.Helper()
	p, err := d.CreateProject(t.Context(), CreateProjectInput{
		DisplayName: name,
		LocalPath:   filepath.Join(t.TempDir(), name),
	})
	require.NoError(t, err)
	return p
}

func mustListWorktrees(t *testing.T, d *DB, projectID string) []ProjectWorktree {
	t.Helper()
	wts, err := d.ListProjectWorktrees(t.Context(), projectID)
	require.NoError(t, err)
	return wts
}

func worktreeByPath(t *testing.T, wts []ProjectWorktree, path string) ProjectWorktree {
	t.Helper()
	for _, w := range wts {
		if w.Path == path {
			return w
		}
	}
	require.Failf(t, "worktree not found",
		"worktree %s not found among %d rows", path, len(wts))
	return ProjectWorktree{}
}

func mustGetProject(t *testing.T, d *DB, projectID string) *Project {
	t.Helper()
	p, err := d.GetProjectByID(t.Context(), projectID)
	require.NoError(t, err)
	return p
}

// TestReconcileProjectInventory_DiscoversLinkedWorktreeAndProjectFacts verifies
// a discovery pass surfaces a linked worktree without explicit registration and
// refreshes the project's repository kind and default branch.
func TestReconcileProjectInventory_DiscoversLinkedWorktreeAndProjectFacts(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)

	project := createDiscoveryTestProject(t, d, "alpha")
	wtPath := filepath.Join(t.TempDir(), "wt-feature")

	require.NoError(d.ReconcileProjectInventory(ctx, project.ID, ProjectInventory{
		RepositoryKind: "bare",
		DefaultBranch:  "develop",
		Worktrees:      []DiscoveredWorktree{{Path: wtPath, Branch: "feature/x"}},
	}, now))

	refreshed := mustGetProject(t, d, project.ID)
	require.Equal("bare", refreshed.RepositoryKind)
	require.Equal("develop", refreshed.DefaultBranch)
	require.False(refreshed.IsStale)

	wts := mustListWorktrees(t, d, project.ID)
	require.Len(wts, 1)
	require.Equal(wtPath, wts[0].Path)
	require.Equal("feature/x", wts[0].Branch)
	require.False(wts[0].IsStale)
}

// TestReconcileProjectInventory_PreservesWorktreeIDAndTmuxLink verifies that
// re-discovering the same path keeps the row's id (so linked tmux sessions
// survive the ON DELETE CASCADE) while refreshing its branch.
func TestReconcileProjectInventory_PreservesWorktreeIDAndTmuxLink(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)

	project := createDiscoveryTestProject(t, d, "beta")
	wtPath := filepath.Join(t.TempDir(), "wt-1")

	require.NoError(d.ReconcileProjectInventory(ctx, project.ID, ProjectInventory{
		RepositoryKind: "standard",
		DefaultBranch:  "main",
		Worktrees:      []DiscoveredWorktree{{Path: wtPath, Branch: "feature/a"}},
	}, now))

	first := mustListWorktrees(t, d, project.ID)
	require.Len(first, 1)
	worktreeID := first[0].ID

	require.NoError(d.UpsertProjectWorktreeTmuxSession(ctx, &ProjectWorktreeTmuxSession{
		WorktreeID:  worktreeID,
		SessionKey:  "sess-key-1",
		TargetKey:   "codex",
		SessionName: "mm-beta-1",
		CreatedAt:   now,
	}))

	require.NoError(d.ReconcileProjectInventory(ctx, project.ID, ProjectInventory{
		RepositoryKind: "standard",
		DefaultBranch:  "main",
		Worktrees:      []DiscoveredWorktree{{Path: wtPath, Branch: "feature/b"}},
	}, now.Add(time.Minute)))

	second := mustListWorktrees(t, d, project.ID)
	require.Len(second, 1)
	require.Equal(worktreeID, second[0].ID, "stable path keeps the row id")
	require.Equal("feature/b", second[0].Branch, "branch refreshes on rediscovery")

	sessions, err := d.ListProjectWorktreeTmuxSessions(ctx, worktreeID)
	require.NoError(err)
	require.Len(sessions, 1, "tmux session link survives reconcile")
	require.Equal("sess-key-1", sessions[0].SessionKey)
}

// TestReconcileProjectInventory_StaleAndReappear verifies a worktree absent from
// a pass is marked stale (not deleted) and clears its stale flag — keeping its
// id — when the path reappears.
func TestReconcileProjectInventory_StaleAndReappear(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)

	project := createDiscoveryTestProject(t, d, "gamma")
	wtPath := filepath.Join(t.TempDir(), "wt-vanishing")
	inv := ProjectInventory{
		RepositoryKind: "standard",
		DefaultBranch:  "main",
		Worktrees:      []DiscoveredWorktree{{Path: wtPath, Branch: "feature/x"}},
	}

	require.NoError(d.ReconcileProjectInventory(ctx, project.ID, inv, now))
	original := worktreeByPath(t, mustListWorktrees(t, d, project.ID), wtPath)
	require.False(original.IsStale)

	require.NoError(d.ReconcileProjectInventory(ctx, project.ID, ProjectInventory{
		RepositoryKind: "standard",
		DefaultBranch:  "main",
	}, now.Add(time.Minute)))
	stale := worktreeByPath(t, mustListWorktrees(t, d, project.ID), wtPath)
	require.True(stale.IsStale, "missing worktree is marked stale, not deleted")
	require.Equal(original.ID, stale.ID)

	require.NoError(d.ReconcileProjectInventory(ctx, project.ID, inv, now.Add(2*time.Minute)))
	revived := worktreeByPath(t, mustListWorktrees(t, d, project.ID), wtPath)
	require.False(revived.IsStale, "reappeared worktree clears its stale flag")
	require.Equal(original.ID, revived.ID)
}

// TestMarkProjectStaleThenReconcileClears verifies a failed discovery marks the
// project stale and a later successful pass clears it.
func TestMarkProjectStaleThenReconcileClears(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)

	project := createDiscoveryTestProject(t, d, "delta")
	require.False(mustGetProject(t, d, project.ID).IsStale)

	require.NoError(d.MarkProjectStale(ctx, project.ID, now))
	require.True(mustGetProject(t, d, project.ID).IsStale)

	require.NoError(d.ReconcileProjectInventory(ctx, project.ID, ProjectInventory{
		RepositoryKind: "standard",
		DefaultBranch:  "main",
	}, now.Add(time.Minute)))
	require.False(mustGetProject(t, d, project.ID).IsStale)
}

func TestReconcileProjectInventory_FallbackDefaultBranchPreservesStoredValue(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	d := openTestDB(t)
	ctx := t.Context()
	now := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)

	stated, err := d.CreateProject(ctx, CreateProjectInput{
		DisplayName:   "stated",
		LocalPath:     filepath.Join(t.TempDir(), "stated"),
		DefaultBranch: "trunk",
	})
	require.NoError(err)

	require.NoError(d.ReconcileProjectInventory(ctx, stated.ID, ProjectInventory{
		RepositoryKind:        "standard",
		DefaultBranch:         "main",
		DefaultBranchFallback: true,
		LocalBranches:         []string{"main", "trunk"},
	}, now))
	require.Equal("trunk", mustGetProject(t, d, stated.ID).DefaultBranch,
		"inferred guesses must not overwrite an explicitly registered default branch")

	empty := createDiscoveryTestProject(t, d, "empty")
	require.NoError(d.ReconcileProjectInventory(ctx, empty.ID, ProjectInventory{
		RepositoryKind:        "standard",
		DefaultBranch:         "master",
		DefaultBranchFallback: true,
		LocalBranches:         []string{"master"},
	}, now))
	require.Equal("master", mustGetProject(t, d, empty.ID).DefaultBranch,
		"inferred default fills an empty default branch")

	require.NoError(d.ReconcileProjectInventory(ctx, empty.ID, ProjectInventory{
		RepositoryKind:        "standard",
		DefaultBranch:         "main",
		DefaultBranchFallback: true,
		LocalBranches:         []string{"main"},
	}, now.Add(time.Minute)))
	require.Equal("main", mustGetProject(t, d, empty.ID).DefaultBranch,
		"renaming an inferred default branch updates the stored value")

	custom := createDiscoveryTestProject(t, d, "custom")
	require.NoError(d.ReconcileProjectInventory(ctx, custom.ID, ProjectInventory{
		RepositoryKind:            "standard",
		DefaultBranch:             "trunk",
		DefaultBranchFallback:     true,
		DefaultBranchWeakFallback: true,
		LocalBranches:             []string{"trunk"},
	}, now))
	require.Equal("trunk", mustGetProject(t, d, custom.ID).DefaultBranch)

	require.NoError(d.ReconcileProjectInventory(ctx, custom.ID, ProjectInventory{
		RepositoryKind:            "standard",
		DefaultBranch:             "work",
		DefaultBranchFallback:     true,
		DefaultBranchWeakFallback: true,
		LocalBranches:             []string{"trunk", "work"},
	}, now.Add(time.Minute)))
	require.Equal("trunk", mustGetProject(t, d, custom.ID).DefaultBranch,
		"weak checkout fallback keeps an inferred default branch while it still exists")

	require.NoError(d.ReconcileProjectInventory(ctx, custom.ID, ProjectInventory{
		RepositoryKind:            "standard",
		DefaultBranch:             "develop",
		DefaultBranchFallback:     true,
		DefaultBranchWeakFallback: true,
		LocalBranches:             []string{"develop"},
	}, now.Add(2*time.Minute)))
	require.Equal("develop", mustGetProject(t, d, custom.ID).DefaultBranch,
		"weak checkout fallback updates when the previously inferred branch is gone")

	require.NoError(d.ReconcileProjectInventory(ctx, stated.ID, ProjectInventory{
		RepositoryKind: "standard",
		DefaultBranch:  "trunk",
	}, now.Add(3*time.Minute)))
	require.Equal("trunk", mustGetProject(t, d, stated.ID).DefaultBranch,
		"authoritative confirmation of the same branch preserves explicit provenance")

	require.NoError(d.ReconcileProjectInventory(ctx, stated.ID, ProjectInventory{
		RepositoryKind:        "standard",
		DefaultBranch:         "main",
		DefaultBranchFallback: true,
		LocalBranches:         []string{"main", "trunk"},
	}, now.Add(4*time.Minute)))
	require.Equal("trunk", mustGetProject(t, d, stated.ID).DefaultBranch,
		"later inferred guesses still respect explicit provenance after origin/HEAD is removed")

	require.NoError(d.ReconcileProjectInventory(ctx, stated.ID, ProjectInventory{
		RepositoryKind: "standard",
		DefaultBranch:  "debian/latest",
	}, now.Add(5*time.Minute)))
	require.Equal("debian/latest", mustGetProject(t, d, stated.ID).DefaultBranch,
		"authoritative remote HEAD updates the default branch")
}

func TestMigration125PreservesExistingProjectDefaultBranches(t *testing.T) {
	t.Parallel()

	require := require.New(t)
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "upgrade-125.db")

	raw := migrateToVersionForTest(t, path, 124)
	_, err := raw.ExecContext(ctx, `
		INSERT INTO forge_projects (id, display_name, local_path, default_branch)
		VALUES ('p-trunk', 'trunk-proj', '/tmp/trunk-proj', 'trunk'),
		       ('p-empty', 'empty-proj', '/tmp/empty-proj', '')`)
	require.NoError(err)
	require.NoError(raw.Close())

	d, err := Open(path)
	require.NoError(err)
	t.Cleanup(func() { require.NoError(d.Close()) })

	now := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)
	require.NoError(d.ReconcileProjectInventory(ctx, "p-trunk", ProjectInventory{
		RepositoryKind:        "standard",
		DefaultBranch:         "main",
		DefaultBranchFallback: true,
		LocalBranches:         []string{"main", "trunk"},
	}, now))
	require.Equal("trunk", mustGetProject(t, d, "p-trunk").DefaultBranch,
		"pre-upgrade non-empty default_branch must not be overwritten by inferred guesses")

	require.NoError(d.ReconcileProjectInventory(ctx, "p-empty", ProjectInventory{
		RepositoryKind:        "standard",
		DefaultBranch:         "master",
		DefaultBranchFallback: true,
		LocalBranches:         []string{"master"},
	}, now))
	require.NoError(d.ReconcileProjectInventory(ctx, "p-empty", ProjectInventory{
		RepositoryKind:        "standard",
		DefaultBranch:         "main",
		DefaultBranchFallback: true,
		LocalBranches:         []string{"main"},
	}, now.Add(time.Minute)))
	require.Equal("main", mustGetProject(t, d, "p-empty").DefaultBranch,
		"pre-upgrade empty default_branch stays inferred and tracks renames")

	require.NoError(d.ReconcileProjectInventory(ctx, "p-trunk", ProjectInventory{
		RepositoryKind: "standard",
		DefaultBranch:  "debian/latest",
	}, now.Add(2*time.Minute)))
	require.Equal("debian/latest", mustGetProject(t, d, "p-trunk").DefaultBranch,
		"authoritative remote HEAD still heals pre-upgrade defaults")
}
