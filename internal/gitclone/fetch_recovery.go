package gitclone

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

type fetchDiagnosticLocaleKey struct{}

// withFetchLock retries only the exact lock Git reported, after ruling out
// active Git writers. The clone lock coordinates Forge's own fetches.
func withFetchLock(ctx context.Context, dir string, fetch func(context.Context) ([]byte, error)) ([]byte, error) {
	return withCloneWorktreeLock(ctx, dir, func() ([]byte, error) {
		return WithFetchLockRecoveryLocked(ctx, dir, fetch)
	})
}

// WithFetchLockRecoveryLocked runs a fetch and recovers reported abandoned
// locks. The caller must hold the managed clone's repository lock.
func WithFetchLockRecoveryLocked(ctx context.Context, dir string, fetch func(context.Context) ([]byte, error)) ([]byte, error) {
	fetchCtx := context.WithValue(ctx, fetchDiagnosticLocaleKey{}, true)
	out, err := fetch(fetchCtx)
	if err == nil || ctx.Err() != nil {
		return out, err
	}
	locks, ok := reportedRefLocks(dir, err)
	if !ok || !removeAbandonedRefLocks(ctx, dir, locks) {
		return out, err
	}
	return fetch(fetchCtx)
}

func reportedRefLocks(dir string, err error) ([]string, bool) {
	var locks []string
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(err.Error(), "\n") {
		var candidate string
		if _, tail, ok := strings.Cut(line, "error: fetching ref refs/"); ok {
			if ref, _, ok := strings.Cut(tail, " failed: reference already exists"); ok && ref != "" {
				candidate = filepath.Join("refs", filepath.FromSlash(ref)) + ".lock"
			}
		} else if _, tail, ok := strings.Cut(line, "Unable to create '"); ok {
			if path, _, ok := strings.Cut(tail, "': File exists"); ok {
				candidate = filepath.FromSlash(path)
			}
		}
		if candidate == "" {
			continue
		}
		lock, ok := checkedLockPath(dir, candidate)
		if !ok {
			return nil, false
		}
		if !seen[lock] {
			locks = append(locks, lock)
			seen[lock] = true
		}
	}
	return locks, len(locks) > 0
}

func checkedLockPath(dir, path string) (string, bool) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	path = filepath.Clean(path)
	rel, err := filepath.Rel(dir, path)
	if err != nil || !strings.HasSuffix(rel, ".lock") || (rel != "packed-refs.lock" && !strings.HasPrefix(rel, "refs"+string(filepath.Separator))) {
		return "", false
	}
	return path, true
}

func removeAbandonedRefLocks(ctx context.Context, dir string, paths []string) bool {
	locks := make([]string, 0, len(paths))
	var newest time.Time
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		changed := info.ModTime()
		locks = append(locks, path)
		if changed.After(newest) {
			newest = changed
		}
	}
	if !noPossibleGitWriter(ctx, dir, newest) {
		return false
	}
	for _, path := range locks {
		if err := os.Remove(path); err != nil {
			slog.Warn("failed to remove abandoned git ref lock", "path", path, "err", err)
			return false
		}
		slog.Warn("removed abandoned git ref lock", "path", path)
	}
	return true
}

// listProcesses, readProcessName, and readShortProcessName are replaced by
// tests, which must not depend on the processes other programs happen to run.
var (
	listProcesses        = process.PidsWithContext
	readProcessName      = func(ctx context.Context, p *process.Process) (string, error) { return p.NameWithContext(ctx) }
	readShortProcessName = shortProcessName
)

func processNameForLockCheck(ctx context.Context, p *process.Process) (string, error) {
	name, err := readProcessName(ctx, p)
	if err == nil && strings.TrimSpace(name) != "" && name != "." {
		return name, nil
	}
	if shortName, ok := readShortProcessName(p.Pid); ok {
		return shortName, nil
	}
	return name, err
}

// A process whose start is not clearly later than the file change may have
// made the lock. Unknown process details leave the lock untouched.
func noPossibleGitWriter(ctx context.Context, dir string, changed time.Time) bool {
	pids, err := listProcesses(ctx)
	if err != nil {
		return false
	}
	for _, pid := range pids {
		if ctx.Err() != nil {
			return false
		}
		p := &process.Process{Pid: pid}
		name, err := processNameForLockCheck(ctx, p)
		if err != nil || strings.TrimSpace(name) == "" || name == "." {
			if gone(ctx, p) {
				continue
			}
			return false
		}
		name = strings.TrimSuffix(strings.ToLower(name), ".exe")
		if name != "git" && !strings.HasPrefix(name, "git-") {
			continue
		}
		started, err := p.CreateTimeWithContext(ctx)
		if err != nil || started <= 0 {
			if gone(ctx, p) {
				continue
			}
			return false
		}
		// Linux's boot-time clock is reported in whole seconds. Allow for
		// that rounding when comparing it with filesystem timestamps.
		if time.UnixMilli(started).After(changed.Add(time.Second)) {
			continue
		}
		args, err := p.CmdlineSliceWithContext(ctx)
		if err != nil || len(args) == 0 {
			if gone(ctx, p) {
				continue
			}
			return false
		}
		globalArgs, command, err := gitRepositoryOptions(args[1:])
		if err == nil && name == "git" && (command == "cat-file" || command == "clone") {
			continue
		}
		var other bool
		if err == nil {
			other, err = gitProcessUsesOtherRepository(ctx, p, dir, globalArgs)
		}
		if err != nil || !other {
			if gone(ctx, p) {
				continue
			}
			slog.Warn("ref lock recovery deferred for active git process", "pid", p.Pid, "reason", err)
			return false
		}
	}
	return ctx.Err() == nil
}

func gone(ctx context.Context, p *process.Process) bool {
	exists, err := process.PidExistsWithContext(ctx, p.Pid)
	if err == nil && !exists {
		return true
	}
	status, err := p.StatusWithContext(ctx)
	if err == nil && slices.Contains(status, process.Zombie) {
		return true
	}
	running, err := p.IsRunningWithContext(ctx)
	return err == nil && !running
}

func gitProcessUsesOtherRepository(ctx context.Context, p *process.Process, dir string, globalArgs []string) (bool, error) {
	env, err := p.EnvironWithContext(ctx)
	if err != nil {
		return false, errors.New("git process environment unavailable")
	}
	runner := newGitRunner()
	runner.StripEnv = false
	runner.Env = slices.DeleteFunc(runner.Env, func(value string) bool {
		key, _, _ := strings.Cut(value, "=")
		key = strings.ToUpper(key)
		return strings.HasPrefix(key, "GIT_")
	})
	for _, value := range env {
		key, _, ok := strings.Cut(value, "=")
		if !ok {
			continue
		}
		key = strings.ToUpper(key)
		switch key {
		case "GIT_DIR", "GIT_COMMON_DIR", "GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM":
			runner.Env = append(runner.Env, value)
		}
	}
	cwd, err := p.CwdWithContext(ctx)
	if err != nil || cwd == "" {
		return false, errors.New("git process directory unavailable")
	}
	globalArgs = append(globalArgs, "rev-parse", "--path-format=absolute", "--git-common-dir")
	out, _, err := runGitCommand(ctx, runner, cwd, nil, globalArgs...)
	if err != nil {
		return false, errors.New("git process repository lookup failed")
	}
	other, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		return false, errors.New("git process repository path unavailable")
	}
	current, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false, errors.New("managed clone path unavailable")
	}
	otherInfo, err := os.Stat(other)
	if err != nil {
		return false, errors.New("git process repository path unavailable")
	}
	currentInfo, err := os.Stat(current)
	if err != nil {
		return false, errors.New("managed clone path unavailable")
	}
	return !os.SameFile(otherInfo, currentInfo), nil
}

// gitRepositoryOptions retains Git's global location and config options. An
// unknown option may affect discovery, so it is never treated as unrelated.
func gitRepositoryOptions(args []string) ([]string, string, error) {
	var result []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			return result, arg, nil
		}
		switch {
		case arg == "-c" || arg == "-C":
			i++
			if i >= len(args) {
				return nil, "", errors.New("incomplete git option")
			}
		case arg == "--git-dir" || arg == "--work-tree":
			i++
			if i >= len(args) {
				return nil, "", errors.New("incomplete git option")
			}
			result = append(result, arg, args[i])
		case strings.HasPrefix(arg, "-c"):
			// Configuration does not change the common Git directory.
		case strings.HasPrefix(arg, "--git-dir=") || strings.HasPrefix(arg, "--work-tree="):
			result = append(result, arg)
		case arg == "--no-optional-locks" || arg == "--no-pager" || arg == "-p" || arg == "--paginate" || arg == "-P" || arg == "--no-replace-objects" || arg == "--no-lazy-fetch" || arg == "--no-advice" || arg == "--exec-path" || strings.HasPrefix(arg, "--exec-path=") || arg == "--literal-pathspecs" || arg == "--glob-pathspecs" || arg == "--noglob-pathspecs" || arg == "--icase-pathspecs":
			// This flag cannot change repository discovery.
		default:
			return nil, "", errors.New("git process option is indeterminate")
		}
	}
	return result, "", nil
}
