package gitclone

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCloneNeedsMaintenanceThresholds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		setup          func(t *testing.T, cloneDir string)
		packLimit      int
		looseThreshold int
		want           bool
	}{
		{
			name:           "empty directory needs no maintenance",
			setup:          func(*testing.T, string) {},
			packLimit:      2,
			looseThreshold: 256,
			want:           false,
		},
		{
			name: "packs at limit do not trigger",
			setup: func(t *testing.T, cloneDir string) {
				t.Helper()
				packDir := filepath.Join(cloneDir, "objects", "pack")
				require.NoError(t, os.MkdirAll(packDir, 0o755))
				for i := range 2 {
					name := fmt.Sprintf("pack-%d.pack", i)
					require.NoError(t, os.WriteFile(filepath.Join(packDir, name), nil, 0o644))
				}
			},
			packLimit:      2,
			looseThreshold: 256,
			want:           false,
		},
		{
			name: "packs above limit trigger",
			setup: func(t *testing.T, cloneDir string) {
				t.Helper()
				packDir := filepath.Join(cloneDir, "objects", "pack")
				require.NoError(t, os.MkdirAll(packDir, 0o755))
				for i := range 3 {
					name := fmt.Sprintf("pack-%d.pack", i)
					require.NoError(t, os.WriteFile(filepath.Join(packDir, name), nil, 0o644))
				}
			},
			packLimit:      2,
			looseThreshold: 256,
			want:           true,
		},
		{
			name: "kept packs do not count toward auto pack limit",
			setup: func(t *testing.T, cloneDir string) {
				t.Helper()
				packDir := filepath.Join(cloneDir, "objects", "pack")
				require.NoError(t, os.MkdirAll(packDir, 0o755))
				for i := range 4 {
					stem := fmt.Sprintf("pack-%d", i)
					require.NoError(t, os.WriteFile(filepath.Join(packDir, stem+".pack"), nil, 0o644))
					if i < 2 {
						require.NoError(t, os.WriteFile(filepath.Join(packDir, stem+".keep"), nil, 0o644))
					}
				}
			},
			packLimit:      2,
			looseThreshold: 256,
			want:           false,
		},
		{
			name: "loose bucket at limit ignores dot and temp entries",
			setup: func(t *testing.T, cloneDir string) {
				t.Helper()
				bucketDir := filepath.Join(cloneDir, "objects", "17")
				require.NoError(t, os.MkdirAll(bucketDir, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(bucketDir, "aaaa"), nil, 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(bucketDir, "tmp_obj_123"), nil, 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(bucketDir, ".hidden"), nil, 0o644))
			},
			packLimit:      50,
			looseThreshold: 256, // ceil(256/256) = 1
			want:           false,
		},
		{
			name: "loose bucket above limit triggers",
			setup: func(t *testing.T, cloneDir string) {
				t.Helper()
				bucketDir := filepath.Join(cloneDir, "objects", "17")
				require.NoError(t, os.MkdirAll(bucketDir, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(bucketDir, "aaaa"), nil, 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(bucketDir, "bbbb"), nil, 0o644))
			},
			packLimit:      50,
			looseThreshold: 256, // ceil(256/256) = 1
			want:           true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cloneDir := t.TempDir()
			tt.setup(t, cloneDir)
			assert.Equal(t, tt.want, cloneNeedsMaintenance(cloneDir, tt.packLimit, tt.looseThreshold))
		})
	}
}

func TestFetchCompactsPackfilesAndRespectsCooldown(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()

	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	commitTestRun(t, root, "git", "init", "--bare", "--initial-branch=main", remote)

	work := filepath.Join(root, "work")
	commitTestRun(t, root, "git", "clone", remote, work)
	commitTestRun(t, work, "git", "config", "user.email", "alice@test.com")
	commitTestRun(t, work, "git", "config", "user.name", "Alice")

	pushCommit := func(name, body string) {
		t.Helper()
		require.NoError(os.WriteFile(filepath.Join(work, name), []byte(body), 0o644))
		commitTestRun(t, work, "git", "add", name)
		commitTestRun(t, work, "git", "commit", "-m", "add "+name)
		commitTestRun(t, work, "git", "push", "origin", "main")
	}

	pushCommit("init.txt", "v0\n")

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	mgr := New(filepath.Join(root, "clones"), nil)
	mgr.gcAutoPackLimit = 2
	mgr.gcAutoLooseThreshold = 6700
	mgr.gcCooldown = time.Hour
	mgr.gcNow = func() time.Time { return now }
	t.Cleanup(mgr.Wait)

	require.NoError(mgr.EnsureClone(ctx, "github", "example.com", "acme", "widgets", remote))
	clonePath, err := mgr.ClonePath("github", "example.com", "acme", "widgets")
	require.NoError(err)

	addPacks := func(prefix string, count int) {
		t.Helper()
		for i := range count {
			pushCommit(fmt.Sprintf("%s-%d.txt", prefix, i), fmt.Sprintf("body-%s-%d\n", prefix, i))
			commitTestRun(t, clonePath, "git", "fetch", "--prune", "--no-tags", "origin")
			commitTestRun(t, clonePath, "git", "repack", "-d")
		}
	}

	// Below threshold (2 packs <= limit 2): maintenance does not run or start cooldown.
	addPacks("below", 1)
	require.Equal(2, countPackFilesInClone(t, clonePath))
	require.NoError(mgr.EnsureClone(ctx, "github", "example.com", "acme", "widgets", remote))
	assert.Equal(2, countPackFilesInClone(t, clonePath))
	assert.False(mgr.maintenanceCoolingDown(clonePath, now, mgr.gcCooldown))

	// Exceed threshold (3 packs > limit 2): EnsureClone fetch triggers synchronous git gc --auto.
	addPacks("first", 1)
	require.Equal(3, countPackFilesInClone(t, clonePath))
	require.NoError(mgr.EnsureClone(ctx, "github", "example.com", "acme", "widgets", remote))
	assert.Equal(1, countPackFilesInClone(t, clonePath))
	assert.True(mgr.maintenanceCoolingDown(clonePath, now, mgr.gcCooldown))

	// Exceed threshold again within cooldown: maintenance is deferred.
	now = now.Add(30 * time.Minute)
	addPacks("cooldown", 2)
	require.Equal(3, countPackFilesInClone(t, clonePath))
	require.NoError(mgr.EnsureClone(ctx, "github", "example.com", "acme", "widgets", remote))
	assert.Equal(3, countPackFilesInClone(t, clonePath))

	// After cooldown elapses: maintenance compacts again.
	now = now.Add(31 * time.Minute)
	require.NoError(mgr.EnsureClone(ctx, "github", "example.com", "acme", "widgets", remote))
	assert.Equal(1, countPackFilesInClone(t, clonePath))
}

func TestMaybeRunMaintenanceRecordsCooldownOnFailure(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()

	cloneDir := t.TempDir()
	commitTestRun(t, cloneDir, "git", "init", "--bare", "--initial-branch=main", cloneDir)

	// Seed 3 corrupt/empty .pack files above packLimit=2 so git gc fails
	// deterministically without breaking the caller.
	packDir := filepath.Join(cloneDir, "objects", "pack")
	require.NoError(os.MkdirAll(packDir, 0o755))
	for i := range 3 {
		require.NoError(os.WriteFile(
			filepath.Join(packDir, fmt.Sprintf("pack-%040d.pack", i)),
			[]byte("not-a-valid-pack"),
			0o644,
		))
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	mgr := New(t.TempDir(), nil)
	mgr.gcAutoPackLimit = 2
	mgr.gcCooldown = time.Hour
	mgr.gcNow = func() time.Time { return now }

	mgr.maybeRunMaintenance(ctx, cloneDir)
	assert.True(mgr.maintenanceCoolingDown(cloneDir, now, mgr.gcCooldown))
}

func countPackFilesInClone(t *testing.T, clonePath string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(clonePath, "objects", "pack"))
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".pack") {
			count++
		}
	}
	return count
}
