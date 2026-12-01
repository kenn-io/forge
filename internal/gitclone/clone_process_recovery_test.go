//go:build integration

package gitclone

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/process"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

func TestIntegrationRecoveryIgnoresCloneInAnotherDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX reference-transaction hook")
	}
	remote, work := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	t.Cleanup(mgr.Wait)
	ctx := t.Context()
	require.NoError(t, mgr.EnsureClone(ctx, "github", "github.com", "acme", "widget", remote))
	clone, err := mgr.ClonePath("github", "github.com", "acme", "widget")
	require.NoError(t, err)
	otherRemote, _ := setupTestRepo(t)
	gate := t.TempDir()
	started, release := filepath.Join(gate, "started"), filepath.Join(gate, "release")
	hook := "#!/bin/sh\nif [ \"$1\" = prepared ]; then\n: > '" + started + "'\nwhile [ ! -f '" + release + "' ]; do sleep 0.01; done\nfi\n"
	require.NoError(t, os.WriteFile(filepath.Join(gate, "reference-transaction"), []byte(hook), 0o700))
	dest := filepath.Join(t.TempDir(), "other.git")
	cwd := t.TempDir()
	done := make(chan error, 1)
	cmd := gitsafe.Runner().Command(ctx, cwd, "-c", "core.hooksPath="+gate, "clone", "--mirror", "--no-local", "--", otherRemote, dest)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Start())
	go func() {
		err := cmd.Wait()
		if err != nil {
			err = fmt.Errorf("other clone: %w: %s", err, stderr.String())
		}
		done <- err
	}()
	var once sync.Once
	unblock := func() { once.Do(func() { _ = os.WriteFile(release, nil, 0o600) }) }
	t.Cleanup(func() { unblock(); <-done })
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil }, 10*time.Second, 10*time.Millisecond)
	p, err := process.NewProcessWithContext(ctx, int32(cmd.Process.Pid))
	require.NoError(t, err)
	assert.False(t, gitCloneUsesOtherDestination(ctx, p, dest))
	assert.True(t, gitCloneUsesOtherDestination(ctx, p, clone))
	want := commitAndPush(t, work, "new.txt", "new\n", "new")
	lock := filepath.Join(clone, "refs/remotes/origin/main.lock")
	require.NoError(t, os.WriteFile(lock, nil, 0o644))
	fetchErr := mgr.EnsureClone(ctx, "github", "github.com", "acme", "widget", remote)
	unblock()
	cloneErr := <-done
	done <- nil
	require.NoError(t, fetchErr)
	assert.NoError(t, cloneErr)
	assert.NoFileExists(t, lock)
	assert.Equal(t, want, gitSHA(t, clone, "refs/remotes/origin/main"))
}
