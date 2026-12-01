package gitclone

import (
	"context"
	"errors"
	"fmt"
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
	for _, line := range strings.Split(err.Error(), "\n") {
		var candidate string
		if _, tail, ok := strings.Cut(line, "error: fetching ref refs/"); ok {
			if ref, _, ok := strings.Cut(tail, " failed: reference already exists"); ok && ref != "" {
				candidate = filepath.Join("refs", filepath.FromSlash(ref)) + ".lock"
			}
		} else if _, tail, ok := strings.Cut(line, "Unable to create '"); ok {
			if path, suffix, ok := strings.Cut(tail, "'"); ok && strings.HasPrefix(suffix, ": File exists") {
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
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", false
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false
	}
	parentRel, err := filepath.Rel(root, parent)
	if err != nil || parentRel == ".." || strings.HasPrefix(parentRel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return path, true
}

func removeAbandonedRefLocks(ctx context.Context, dir string, paths []string) bool {
	type candidate struct {
		path    string
		info    os.FileInfo
		changed time.Time
	}
	locks := make([]candidate, 0, len(paths))
	var newest time.Time
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		changed, ok := lockChangeTime(info)
		if !ok || changed.IsZero() {
			return false
		}
		locks = append(locks, candidate{path, info, changed})
		if changed.After(newest) {
			newest = changed
		}
	}
	if !noPossibleGitWriter(ctx, dir, newest) {
		return false
	}
	for _, lock := range locks {
		after, err := os.Lstat(lock.path)
		if err != nil || !os.SameFile(lock.info, after) || !after.Mode().IsRegular() || ctx.Err() != nil {
			return false
		}
		afterChanged, ok := lockChangeTime(after)
		if !ok || !lock.changed.Equal(afterChanged) {
			return false
		}
		if err := os.Remove(lock.path); err != nil {
			slog.Warn("failed to remove abandoned git ref lock", "path", lock.path, "err", err)
			return false
		}
		slog.Warn("removed abandoned git ref lock", "path", lock.path)
	}
	return true
}

// A process whose start is not clearly later than the file change may have
// made the lock. Unknown process details leave the lock untouched.
func noPossibleGitWriter(ctx context.Context, dir string, changed time.Time) bool {
	pids, err := process.PidsWithContext(ctx)
	if err != nil {
		return false
	}
	for _, pid := range pids {
		if ctx.Err() != nil {
			return false
		}
		p := &process.Process{Pid: pid}
		name, err := p.NameWithContext(ctx)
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
		if name == "git" && gitProcessIsObjectReader(ctx, p) {
			continue
		}
		if name == "git" && gitCloneUsesOtherDestination(ctx, p, dir) {
			continue
		}
		other, err := gitProcessUsesOtherRepository(ctx, p, dir)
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

// A clone with an explicit destination and no Git-directory override writes
// its refs in that destination. Unknown clone options remain indeterminate.
func gitCloneUsesOtherDestination(ctx context.Context, p *process.Process, dir string) bool {
	args, err := p.CmdlineSliceWithContext(ctx)
	if err != nil || len(args) == 0 {
		return false
	}
	args = args[1:]
	globalArgs, err := gitRepositoryOptions(args)
	if err != nil {
		return false
	}
	cwd, err := p.CwdWithContext(ctx)
	if err != nil || cwd == "" {
		return false
	}
	for i := 0; i < len(globalArgs); i++ {
		var nextDir string
		switch {
		case globalArgs[i] == "-C":
			i++
			nextDir = globalArgs[i]
		case strings.HasPrefix(globalArgs[i], "-C"):
			nextDir = strings.TrimPrefix(globalArgs[i], "-C")
		default:
			return false
		}
		if filepath.IsAbs(nextDir) {
			cwd = nextDir
		} else {
			cwd = filepath.Join(cwd, nextDir)
		}
	}
	env, err := p.EnvironWithContext(ctx)
	if err != nil {
		return false
	}
	for _, value := range env {
		key, _, _ := strings.Cut(value, "=")
		switch strings.ToUpper(key) {
		case "GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE":
			return false
		}
	}
	for len(args) > 0 {
		arg := args[0]
		if !strings.HasPrefix(arg, "-") {
			break
		}
		args = args[1:]
		if arg == "-c" || arg == "-C" || arg == "--git-dir" || arg == "--work-tree" {
			if len(args) == 0 {
				return false
			}
			args = args[1:]
		}
	}
	if len(args) == 0 || args[0] != "clone" {
		return false
	}
	args = args[1:]
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			break
		}
		switch arg {
		case "--mirror", "--bare", "--no-local", "--local", "--no-hardlinks", "--quiet", "-q", "--verbose", "-v", "--no-checkout", "--no-tags", "--single-branch", "--no-single-branch":
		default:
			return false
		}
	}
	if len(args) != 2 {
		return false
	}
	destination := args[1]
	if !filepath.IsAbs(destination) {
		destination = filepath.Join(cwd, destination)
	}
	destination, err = filepath.EvalSymlinks(destination)
	if err != nil {
		return false
	}
	current, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	// A clone rooted at either path could create or replace the other.
	for _, pair := range [][2]string{{destination, current}, {current, destination}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err != nil {
			return false
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return false
		}
	}
	return true
}

// cat-file only reads objects, including its long-lived batch modes.
func gitProcessIsObjectReader(ctx context.Context, p *process.Process) bool {
	args, err := p.CmdlineSliceWithContext(ctx)
	if err != nil || len(args) == 0 {
		return false
	}
	args = args[1:]
	if _, err := gitRepositoryOptions(args); err != nil {
		return false
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-C", "-c", "--git-dir", "--work-tree":
			i++
		default:
			if !strings.HasPrefix(args[i], "-") {
				return args[i] == "cat-file"
			}
		}
	}
	return false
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

func gitProcessUsesOtherRepository(ctx context.Context, p *process.Process, dir string) (bool, error) {
	args, err := p.CmdlineSliceWithContext(ctx)
	if err != nil || len(args) == 0 {
		return false, errors.New("git process arguments unavailable")
	}
	globalArgs, err := gitRepositoryOptions(args[1:])
	if err != nil {
		return false, err
	}
	env, err := p.EnvironWithContext(ctx)
	if err != nil {
		return false, errors.New("git process environment unavailable")
	}
	runner := newGitRunner()
	runner.StripEnv = false
	runner.NullGlobalConfig = false
	runner.NoSystemConfig = false
	runner.Env = slices.DeleteFunc(runner.Env, func(value string) bool {
		key, _, _ := strings.Cut(value, "=")
		key = strings.ToUpper(key)
		return strings.HasPrefix(key, "GIT_") || key == "HOME" || key == "XDG_CONFIG_HOME" || key == "USERPROFILE" || key == "HOMEDRIVE" || key == "HOMEPATH"
	})
	for _, value := range env {
		key, _, ok := strings.Cut(value, "=")
		if !ok {
			continue
		}
		key = strings.ToUpper(key)
		switch {
		case key == "HOME" || key == "XDG_CONFIG_HOME" || key == "USERPROFILE" || key == "HOMEDRIVE" || key == "HOMEPATH" || key == "GIT_DIR" || key == "GIT_COMMON_DIR" || key == "GIT_WORK_TREE" || key == "GIT_CEILING_DIRECTORIES" || key == "GIT_DISCOVERY_ACROSS_FILESYSTEM" || strings.HasPrefix(key, "GIT_CONFIG"):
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
func gitRepositoryOptions(args []string) ([]string, error) {
	var result []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			break
		}
		switch {
		case arg == "-C" || arg == "-c" || arg == "--git-dir" || arg == "--work-tree":
			i++
			if i >= len(args) {
				return nil, errors.New("incomplete git option")
			}
			if arg == "-c" {
				keep, ok := repositoryConfigOption(args[i])
				if !ok {
					return nil, errors.New("git configuration may affect repository discovery")
				}
				if !keep {
					continue
				}
			}
			result = append(result, arg, args[i])
		case strings.HasPrefix(arg, "-c"):
			keep, ok := repositoryConfigOption(strings.TrimPrefix(arg, "-c"))
			if !ok {
				return nil, errors.New("git configuration may affect repository discovery")
			}
			if keep {
				result = append(result, arg)
			}
		case strings.HasPrefix(arg, "--git-dir=") || strings.HasPrefix(arg, "--work-tree=") || strings.HasPrefix(arg, "-C"):
			result = append(result, arg)
		case arg == "--no-optional-locks" || arg == "--no-pager" || arg == "-p" || arg == "--paginate" || arg == "-P" || arg == "--no-replace-objects" || arg == "--no-lazy-fetch" || arg == "--no-advice" || arg == "--exec-path" || strings.HasPrefix(arg, "--exec-path=") || arg == "--literal-pathspecs" || arg == "--glob-pathspecs" || arg == "--noglob-pathspecs" || arg == "--icase-pathspecs":
			// This flag cannot change repository discovery.
		default:
			name, _, _ := strings.Cut(arg, "=")
			if strings.HasPrefix(name, "--") && len(name) <= 40 && strings.Trim(name, "-abcdefghijklmnopqrstuvwxyz") == "" {
				return nil, fmt.Errorf("git global option %s is indeterminate", name)
			}
			return nil, errors.New("git process option is indeterminate")
		}
	}
	return result, nil
}

func repositoryConfigOption(value string) (keep, known bool) {
	key, _, _ := strings.Cut(value, "=")
	key = strings.ToLower(key)
	switch {
	case key == "core.worktree" || key == "core.bare" || key == "extensions.worktreeconfig" || key == "safe.directory":
		return true, true
	case strings.HasPrefix(key, "core.") || strings.HasPrefix(key, "extensions.") || strings.HasPrefix(key, "include.") || strings.HasPrefix(key, "includeif.") || strings.HasPrefix(key, "safe."):
		switch key {
		case "core.askpass", "core.alternaterefscommand", "core.fsmonitor", "core.hookspath", "core.quotepath", "core.filemode", "core.ignorecase", "core.autocrlf", "core.eol", "core.safecrlf", "core.pager", "core.editor", "core.abbrev", "core.symlinks", "core.trustctime", "core.preloadindex", "core.untrackedcache", "safe.barerepository":
			return false, true
		}
		return false, false
	default:
		return false, true
	}
}
