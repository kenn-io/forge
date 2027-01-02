package gitclone

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/process"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestHelperHoldProcess(t *testing.T) {
	if os.Getenv("KENN_FORGE_HOLD_PROCESS") != "1" {
		return
	}
	_, _ = os.Stdout.WriteString("ready\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func startHeldProcessInDir(t *testing.T, dir string) int32 {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	cmd := procutil.CommandContext(t.Context(), exe, "-test.run=^TestHelperHoldProcess$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "KENN_FORGE_HOLD_PROCESS=1")
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "ready\n", line)
	return int32(cmd.Process.Pid)
}

func TestGitRepositoryOptions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		want    []string
		invalid bool
	}{
		{"ignored globals", []string{"--no-pager", "-p", "--paginate", "-P", "--no-replace-objects", "--no-lazy-fetch", "--no-advice", "--exec-path=/tools", "--no-optional-locks", "--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs", "status"}, nil, false},
		{"locations", []string{"-C", "/repo", "--git-dir=/git", "--work-tree", "/work", "-c", "user.name=Fixture", "-ccustom.option=value", "fetch"}, []string{"--git-dir=/git", "--work-tree", "/work"}, false},
		{"unknown global", []string{"--unknown-option=private-value", "status"}, nil, true},
		{"incomplete location", []string{"-C"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := gitRepositoryOptions(tc.args)
			if tc.invalid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestFetchLockRecoveryFallsBackToShortProcessName(t *testing.T) {
	origList := listProcesses
	origName := readProcessName
	origShort := readShortProcessName
	t.Cleanup(func() {
		listProcesses = origList
		readProcessName = origName
		readShortProcessName = origShort
	})

	for _, tc := range []struct {
		name        string
		shortName   string
		shortOK     bool
		wantRemoved bool
	}{
		{
			name:        "non-git long process name falls back to p_comm and recovers lock",
			shortName:   "mobileactivatio",
			shortOK:     true,
			wantRemoved: true,
		},
		{
			name:        "git helper prefix in short name stays fail-closed",
			shortName:   "git-credential-o",
			shortOK:     true,
			wantRemoved: false,
		},
		{
			name:        "missing short name stays fail-closed",
			shortName:   "",
			shortOK:     false,
			wantRemoved: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(gitfixture.ScratchDir(t), "repo.git")
			gitfixture.Run(t, filepath.Dir(dir), "init", "--bare", dir)
			heldPID := startHeldProcessInDir(t, dir)

			lockPath := filepath.Join(dir, "refs", "remotes", "origin", "main.lock")
			require.NoError(t, os.MkdirAll(filepath.Dir(lockPath), 0o755))
			require.NoError(t, os.WriteFile(lockPath, nil, 0o644))
			// Set lock mtime after heldPID started so heldPID could have
			// created it if classified as a git process.
			future := time.Now().Add(time.Minute)
			require.NoError(t, os.Chtimes(lockPath, future, future))

			listProcesses = func(context.Context) ([]int32, error) {
				return []int32{heldPID}, nil
			}
			readProcessName = func(context.Context, *process.Process) (string, error) {
				return "", errors.New("operation not permitted")
			}
			readShortProcessName = func(pid int32) (string, bool) {
				assert.Equal(t, heldPID, pid)
				return tc.shortName, tc.shortOK
			}

			attempts := 0
			out, err := WithFetchLockRecoveryLocked(t.Context(), dir, func(context.Context) ([]byte, error) {
				attempts++
				if attempts == 1 {
					return nil, errors.New("fatal: Unable to create '" + lockPath + "': File exists.")
				}
				return []byte("fetched"), nil
			})

			if tc.wantRemoved {
				require.NoError(t, err)
				assert.Equal(t, []byte("fetched"), out)
				assert.Equal(t, 2, attempts)
				assert.NoFileExists(t, lockPath)
				return
			}
			require.Error(t, err)
			assert.Equal(t, 1, attempts)
			assert.FileExists(t, lockPath)
		})
	}
}
