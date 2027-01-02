package localruntime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	shellquote "github.com/kballard/go-shellquote"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/kit/safefileio"
)

type tmuxEnvPolicy struct {
	preserveShellEnv bool
}

type tmuxPaneEnvironment struct {
	keys        []string
	paneCommand string
	commandEnv  []string
	// clientEnv feeds tmux client processes. It is derived from the
	// policy environment before caller-supplied launch extras are
	// applied: extras come from API request bodies and reach only the
	// pane via the env-file handoff, never the tmux client, whose
	// environment can seed the server's retained global environment or
	// steer socket resolution.
	clientEnv []string
	// paneLocalKeys are captured from the pane's own environment before
	// the env file is sourced and re-applied after the env -i wipe, so
	// tmux's per-pane variables survive the sanitized handoff.
	paneLocalKeys []string
}

var (
	tmuxAgentEnvPolicy = tmuxEnvPolicy{}
	tmuxShellEnvPolicy = tmuxEnvPolicy{preserveShellEnv: true}
)

func (p tmuxEnvPolicy) paneEnvironment(
	baseEnv []string,
	command []string,
	extraStripVars []string,
) tmuxPaneEnvironment {
	return paneEnvironmentFromEnv(
		p.environment(baseEnv, extraStripVars), command,
	)
}

// paneEnvironmentWithExtra applies the policy to baseEnv and then appends
// caller-supplied variables, which always reach the pane even when the
// policy's allowlist would drop them. Keys must be shell identifiers; the
// caller validates them.
func (p tmuxEnvPolicy) paneEnvironmentWithExtra(
	baseEnv []string,
	command []string,
	extraStripVars []string,
	extraEnv map[string]string,
) tmuxPaneEnvironment {
	env := p.environment(baseEnv, extraStripVars)
	clientEnv := append(slices.Clone(env), "TERM=xterm-256color")
	pane := paneEnvironmentFromEnvWithPaneLocals(env, extraEnv, command, nil)
	pane.clientEnv = clientEnv
	return pane
}

func paneEnvironmentFromEnv(
	env []string,
	command []string,
) tmuxPaneEnvironment {
	return paneEnvironmentFromEnvWithPaneLocals(env, nil, command, nil)
}

func paneEnvironmentFromEnvWithPaneLocals(
	env []string,
	extraEnv map[string]string,
	command []string,
	paneLocals []string,
) tmuxPaneEnvironment {
	// The xterm.js default replaces the daemon's TERM, and an agent's
	// configured variables, TERM included, apply over it.
	envWithTerm := procutil.MergeEnvironment(procutil.MergeEnvironment(
		slices.Clone(env), map[string]string{"TERM": "xterm-256color"},
	), extraEnv)
	keys := tmuxEnvironmentKeys(envWithTerm)
	parts := make([]string, 0, len(keys)+len(paneLocals)+4)
	parts = append(parts, "exec", "env", "-i")
	for _, key := range keys {
		parts = append(parts, key+"=\"${"+key+"-}\"")
	}
	// Pane-local re-applications come last so they win over the
	// file-sourced values; TERM falls back to the xterm.js default when
	// the pane somehow carries none.
	for _, key := range paneLocals {
		if key == "TERM" {
			if _, configured := extraEnv[key]; configured {
				continue
			}
			parts = append(parts,
				"TERM=\"${"+paneLocalCaptureVar(key)+":-xterm-256color}\"")
			continue
		}
		parts = append(parts, key+"=\"${"+paneLocalCaptureVar(key)+"-}\"")
	}
	parts = append(parts, shellCommand(command))
	return tmuxPaneEnvironment{
		keys:          keys,
		paneCommand:   strings.Join(parts, " "),
		commandEnv:    envWithTerm,
		clientEnv:     envWithTerm,
		paneLocalKeys: slices.Clone(paneLocals),
	}
}

func paneLocalCaptureVar(key string) string {
	return "__kenn_forge_pane_" + key
}

func (p tmuxEnvPolicy) keys(extraStripVars []string) []string {
	return p.paneEnvironment(os.Environ(), nil, extraStripVars).keys
}

func tmuxEnvironmentKeys(env []string) []string {
	keysByName := make(map[string]struct{}, len(env))
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		key := kv[:eq]
		if !procutil.IsShellIdentifier(key) {
			continue
		}
		// Reserved handoff-internal names must never be sourced from
		// the env file: the cleanup trap removes the file paths they
		// hold, so an API-supplied override could aim rm at arbitrary
		// caller-selected paths.
		if strings.HasPrefix(key, "__kenn_forge") {
			continue
		}
		keysByName[key] = struct{}{}
	}

	keys := make([]string, 0, len(keysByName))
	for key := range keysByName {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (p tmuxEnvPolicy) environment(
	baseEnv []string,
	extraStripVars []string,
) []string {
	return p.environmentForOS(baseEnv, extraStripVars, runtime.GOOS)
}

func (p tmuxEnvPolicy) environmentForOS(
	baseEnv []string,
	extraStripVars []string,
	goos string,
) []string {
	if p.preserveShellEnv {
		env := sessionEnvironment(baseEnv, extraStripVars)
		if locale := shellCharacterLocaleDefault(env, goos); locale != "" {
			return append(env, "LC_CTYPE="+locale)
		}
		return env
	}
	return tmuxSessionEnvironment(baseEnv, extraStripVars)
}

type tmuxLauncher struct {
	EnvironmentDir  string
	TmuxCommand     []string
	Session         string
	CWD             string
	Pane            tmuxPaneEnvironment
	OwnerMarker     string
	LaunchID        string
	HideStatus      bool
	TmuxMouse       bool
	Graphics        bool
	ConfigureServer bool
}

type tmuxLaunchResult struct {
	AttachCommand []string
	Created       bool
}

func (l tmuxLauncher) prepare(ctx context.Context) (tmuxLaunchResult, error) {
	if l.Session == "" {
		return tmuxLaunchResult{}, errors.New("tmux session is empty")
	}
	exists, err := l.sessionExists(ctx)
	if err != nil {
		return tmuxLaunchResult{}, err
	}
	if exists {
		res, alive, err := l.prepareExisting(ctx)
		if err != nil {
			return tmuxLaunchResult{}, err
		}
		if alive {
			return res, nil
		}
	}

	paneCommand, cleanupEnvFile, err := l.newSessionPaneCommand()
	if err != nil {
		return tmuxLaunchResult{}, err
	}
	created := false
	defer func() {
		if !created {
			cleanupEnvFile()
		}
	}()
	out, err := l.output(ctx, l.newSessionCommand(paneCommand))
	if err != nil {
		if retryErr := l.validateExistingAfterCreateRace(ctx); retryErr == nil {
			res, alive, existingErr := l.prepareExisting(ctx)
			if existingErr != nil {
				return tmuxLaunchResult{}, existingErr
			}
			if alive {
				return res, nil
			}
		}
		return tmuxLaunchResult{}, fmt.Errorf("tmux new-session: %w", err)
	}
	windowRemainOffArgs, deadPaneKillArgs := TmuxPostCreatePaneCleanupArgs(l.Session, out)
	if len(windowRemainOffArgs) > 0 {
		if err := l.run(ctx, append(slices.Clone(l.TmuxCommand), windowRemainOffArgs...)); err != nil && !IsTmuxTargetGone(err) {
			return tmuxLaunchResult{}, l.cleanupNewSessionAfterError(
				ctx, "configure tmux initial window lifecycle", err,
			)
		}
	}
	if l.ConfigureServer {
		if err := l.run(ctx, l.globalPassthroughCommand()); err != nil {
			return tmuxLaunchResult{}, l.cleanupNewSessionAfterError(
				ctx, "configure global tmux passthrough", err,
			)
		}
		if err := l.run(ctx, l.sixelCommand()); err != nil {
			return tmuxLaunchResult{}, l.cleanupNewSessionAfterError(
				ctx, "configure tmux SIXEL", err,
			)
		}
		if err := l.run(ctx, l.tmuxMouseCommand()); err != nil {
			return tmuxLaunchResult{}, l.cleanupNewSessionAfterError(
				ctx, "configure tmux mouse", err,
			)
		}
	}
	if err := l.run(ctx, l.clipboardCommand()); err != nil {
		return tmuxLaunchResult{}, l.cleanupNewSessionAfterError(ctx, "configure tmux clipboard", err)
	}
	if l.Graphics && !l.ConfigureServer {
		if err := l.run(ctx, l.passthroughCommand()); err != nil {
			return tmuxLaunchResult{}, l.cleanupNewSessionAfterError(
				ctx, "configure tmux passthrough", err,
			)
		}
	}
	if l.HideStatus {
		if err := l.run(ctx, l.hideStatusCommand()); err != nil {
			return tmuxLaunchResult{}, l.cleanupNewSessionAfterError(
				ctx, "hide tmux status", err,
			)
		}
	}
	if len(deadPaneKillArgs) > 0 {
		if err := l.run(ctx, append(slices.Clone(l.TmuxCommand), deadPaneKillArgs...)); err != nil && !IsTmuxTargetGone(err) {
			return tmuxLaunchResult{}, l.cleanupNewSessionAfterError(
				ctx, "clean up dead tmux initial panes", err,
			)
		}
	}
	created = true
	return tmuxLaunchResult{
		AttachCommand: l.attachSessionCommand(),
		Created:       true,
	}, nil
}

func (l tmuxLauncher) prepareExisting(ctx context.Context) (tmuxLaunchResult, bool, error) {
	if err := l.validateOwner(ctx); err != nil {
		return tmuxLaunchResult{}, false, err
	}
	if err := l.replaceLaunchMarker(ctx); err != nil {
		return tmuxLaunchResult{}, false, err
	}
	deadPaneKillArgs, err := l.applySessionLifecycle(ctx)
	if err != nil {
		return tmuxLaunchResult{}, false, err
	}
	if l.ConfigureServer {
		if err := l.run(ctx, l.globalPassthroughCommand()); err != nil {
			return tmuxLaunchResult{}, false, fmt.Errorf("configure global tmux passthrough: %w", err)
		}
		if err := l.run(ctx, l.sixelCommand()); err != nil {
			return tmuxLaunchResult{}, false, fmt.Errorf("configure tmux SIXEL: %w", err)
		}
		if err := l.run(ctx, l.tmuxMouseCommand()); err != nil {
			return tmuxLaunchResult{}, false, fmt.Errorf("configure tmux mouse: %w", err)
		}
	}
	if err := l.run(ctx, l.clipboardCommand()); err != nil {
		return tmuxLaunchResult{}, false, fmt.Errorf("configure tmux clipboard: %w", err)
	}
	if l.Graphics && !l.ConfigureServer {
		if err := l.run(ctx, l.passthroughCommand()); err != nil {
			return tmuxLaunchResult{}, false, fmt.Errorf("configure tmux passthrough: %w", err)
		}
	}
	if len(deadPaneKillArgs) > 0 {
		if err := l.run(ctx, append(slices.Clone(l.TmuxCommand), deadPaneKillArgs...)); err != nil && !IsTmuxTargetGone(err) {
			return tmuxLaunchResult{}, false, fmt.Errorf("clean up dead tmux session panes: %w", err)
		}
		stillExists, err := l.sessionExists(ctx)
		if err != nil {
			return tmuxLaunchResult{}, false, err
		}
		if !stillExists {
			return tmuxLaunchResult{}, false, nil
		}
	}
	return tmuxLaunchResult{AttachCommand: l.attachSessionCommand()}, true, nil
}

func (l tmuxLauncher) cleanupNewSessionAfterError(
	ctx context.Context,
	operation string,
	cause error,
) error {
	cleanupCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		5*time.Second,
	)
	defer cancel()
	if err := l.run(cleanupCtx, l.killSessionCommand()); err != nil {
		return fmt.Errorf(
			"%s: %w; cleanup new tmux session: %w",
			operation, cause, err,
		)
	}
	return fmt.Errorf("%s: %w", operation, cause)
}

// replaceLaunchMarker rewrites @forge_launch when this launch adopts an
// already-existing backend. The creator's rollback kills by launch marker as a
// fallback when no live manager entry remains, so an adopted backend must stop
// matching the creator's generation or a stale rollback after the adopting
// attachment detaches would kill work the adopter durably recorded.
func (l tmuxLauncher) replaceLaunchMarker(ctx context.Context) error {
	if l.LaunchID == "" {
		return nil
	}
	command := append(
		slices.Clone(l.TmuxCommand),
		"set-option", "-q", "-t", TmuxSessionTarget(l.Session), "@forge_launch", l.LaunchID,
	)
	if err := l.run(ctx, command); err != nil {
		return fmt.Errorf("replace tmux launch marker: %w", err)
	}
	return nil
}

func (l tmuxLauncher) validateExistingAfterCreateRace(
	ctx context.Context,
) error {
	exists, err := l.sessionExists(ctx)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("tmux session %q still absent", l.Session)
	}
	return l.validateOwner(ctx)
}

func (l tmuxLauncher) sessionExists(ctx context.Context) (bool, error) {
	err := l.run(ctx, l.hasSessionCommand())
	if err == nil {
		return true, nil
	}
	if tmuxErr, ok := errors.AsType[tmuxCommandError](err); ok && isTmuxSessionAbsent(tmuxErr.stderr, tmuxErr.err) {
		return false, nil
	}
	return false, fmt.Errorf("tmux has-session: %w", err)
}

func (l tmuxLauncher) validateOwner(ctx context.Context) error {
	if l.OwnerMarker == "" {
		return nil
	}
	out, err := l.output(ctx, l.showOwnerCommand())
	if err != nil {
		return fmt.Errorf("tmux show owner: %w", err)
	}
	if strings.TrimSpace(string(out)) != l.OwnerMarker {
		return fmt.Errorf("tmux session %q is not owned by this manager", l.Session)
	}
	return nil
}

func (l tmuxLauncher) run(ctx context.Context, command []string) error {
	_, err := l.output(ctx, command)
	return err
}

func (l tmuxLauncher) output(
	ctx context.Context,
	command []string,
) ([]byte, error) {
	if len(command) == 0 || command[0] == "" {
		return nil, errors.New("tmux command is empty")
	}
	cmd := procutil.CommandContext(ctx, command[0], command[1:]...)
	// The pane command receives its environment through the env-file
	// handoff; the tmux client itself gets only the non-secret
	// allowlist of the pre-extras policy environment, because a client
	// that spawns the server seeds the server's permanently retained
	// global environment and its TMUX_TMPDIR steers socket resolution.
	cmd.Env = tmuxSessionEnvironment(l.Pane.clientEnv, nil)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := procutil.Run(ctx, cmd, "tmux subprocess capacity")
	if err != nil {
		return nil, tmuxCommandError{
			err:    err,
			stderr: slices.Clone(stderr.Bytes()),
		}
	}
	return stdout.Bytes(), nil
}

type tmuxCommandError struct {
	err    error
	stderr []byte
}

func (e tmuxCommandError) Error() string {
	msg := strings.TrimSpace(string(e.stderr))
	if msg == "" {
		return e.err.Error()
	}
	return e.err.Error() + ": " + msg
}

func (e tmuxCommandError) Unwrap() error {
	return e.err
}

func (l tmuxLauncher) newSessionPaneCommand() (string, func(), error) {
	return paneHandoffCommand(l.EnvironmentDir, l.Pane)
}

// NewTmuxPaneHandoff builds the pane shell-command that delivers env to
// the pane's process through a self-deleting env file, keeping values
// out of tmux argv and out of the tmux server's retained environment.
// tmux's per-pane variables (TERM, TMUX, TMUX_PANE) are preserved from
// the pane's own environment so the base terminal's shell keeps nesting
// detection and tmux's terminal capabilities. The returned cleanup
// removes the handoff files; call it when the pane was never started.
func NewTmuxPaneHandoff(
	dir string, env []string, command []string,
) (string, func(), error) {
	return paneHandoffCommand(dir, paneEnvironmentFromEnvWithPaneLocals(
		env, nil, command, []string{"TERM", "TMUX", "TMUX_PANE"},
	))
}

func paneHandoffCommand(dir string, pane tmuxPaneEnvironment) (string, func(), error) {
	argv, cleanup, err := paneHandoffArgv(dir, pane)
	if err != nil {
		return "", nil, err
	}
	return shellCommand(argv), cleanup, nil
}

func paneHandoffArgv(dir string, pane tmuxPaneEnvironment) ([]string, func(), error) {
	if dir == "" {
		dir = os.Getenv("KENN_FORGE_TMUX_ENV_DIR")
	}
	if dir == "" {
		dir = filepath.Join(config.DefaultDataDir(), "tmux-env")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create tmux handoff directory: %w", err)
	}
	path, err := writeTmuxPaneEnvironment(dir, pane.commandEnv, pane.keys)
	if err != nil {
		return nil, nil, fmt.Errorf("write tmux pane environment: %w", err)
	}
	// tmux parses shell-command with its default shell, which may not be
	// POSIX-compatible. Keep the POSIX handoff in a script run by /bin/sh.
	scriptPath, err := writeTmuxPaneScript(
		dir, path, pane.paneCommand, pane.paneLocalKeys,
	)
	if err != nil {
		_ = os.Remove(path)
		return nil, nil, fmt.Errorf("write tmux pane script: %w", err)
	}
	cleanup := func() {
		_ = os.Remove(path)
		_ = os.Remove(scriptPath)
	}
	return []string{"/bin/sh", scriptPath}, cleanup, nil
}

func writeTmuxPaneScript(
	dir string, envPath string, paneCommand string, paneLocals []string,
) (string, error) {
	file, err := safefileio.CreatePrivateTemp(dir, "kenn-forge-tmux-pane-*")
	if err != nil {
		return "", err
	}
	path := file.Name()

	// Capture pane-local values before the env file overwrites them.
	captures := make([]string, 0, len(paneLocals))
	for _, key := range paneLocals {
		captures = append(
			captures, paneLocalCaptureVar(key)+"=\"${"+key+"-}\"",
		)
	}
	content := strings.Join(append(captures, []string{
		"__kenn_forge_env_file=" + shellCommand([]string{envPath}),
		"__kenn_forge_script_file=" + shellCommand([]string{path}),
		`__kenn_forge_cleanup_tmux_files() { /bin/rm -f "$__kenn_forge_env_file" "$__kenn_forge_script_file"; }`,
		`trap __kenn_forge_cleanup_tmux_files EXIT`,
		`if [ ! -r "$__kenn_forge_env_file" ]; then exit 127; fi`,
		`. "$__kenn_forge_env_file"`,
		`__kenn_forge_cleanup_tmux_files`,
		`trap - EXIT`,
		`unset -f __kenn_forge_cleanup_tmux_files`,
		`unset __kenn_forge_env_file`,
		`unset __kenn_forge_script_file`,
		paneCommand,
	}...), "\n")
	if _, err := file.WriteString(content); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if _, err := file.WriteString("\n"); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func writeTmuxPaneEnvironment(dir string, env []string, keys []string) (string, error) {
	values := make(map[string]string, len(env))
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		values[kv[:eq]] = kv[eq+1:]
	}

	var content strings.Builder
	for _, key := range keys {
		if !procutil.IsShellIdentifier(key) {
			continue
		}
		content.WriteString("export ")
		content.WriteString(key)
		content.WriteByte('=')
		content.WriteString(shellCommand([]string{values[key]}))
		content.WriteByte('\n')
	}

	// This short-lived handoff keeps preserved values out of tmux argv. The
	// file is 0600 and cleaned on tmux launch failure and pane shell exit, but
	// it is not intended to be a same-user sandbox boundary.
	file, err := safefileio.CreatePrivateTemp(dir, "kenn-forge-tmux-env-*")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if _, err := file.WriteString(content.String()); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func (l tmuxLauncher) hasSessionCommand() []string {
	return append(slices.Clone(l.TmuxCommand), "has-session", "-t", "="+l.Session)
}

func (l tmuxLauncher) showOwnerCommand() []string {
	return append(
		slices.Clone(l.TmuxCommand),
		"show-options", "-qv", "-t", TmuxSessionTarget(l.Session), "@forge_owner",
	)
}

func (l tmuxLauncher) newSessionCommand(paneCommand string) []string {
	target := TmuxSessionTarget(l.Session)
	command := append(slices.Clone(l.TmuxCommand), "new-session")
	command = append(command, "-E", "-d", "-s", l.Session)
	if l.CWD != "" {
		command = append(command, "-c", l.CWD)
	}
	command = append(command, paneCommand, ";")
	command = append(command, TmuxNewSessionLifecycleOptionArgs(l.Session, l.ConfigureServer)...)
	if l.OwnerMarker != "" {
		command = append(
			command,
			";", "set-option", "-q", "-t", target,
			"@forge_owner", l.OwnerMarker,
		)
	}
	if l.LaunchID != "" {
		command = append(
			command,
			";", "set-option", "-q", "-t", target,
			"@forge_launch", l.LaunchID,
		)
	}
	return command
}

// TmuxSessionTarget returns an exact session-only tmux target ("=<session>:").
// The "=" prevents prefix matching and the trailing ":" keeps option commands
// from matching a window with the same name in another session.
func TmuxSessionTarget(session string) string {
	return "=" + session + ":"
}

const tmuxPostCreatePaneListFormat = "#{window_id}:#{window_linked}:#{remain-on-exit}:#{pane_id}:#{pane_dead}"

// TmuxPostCreatePaneCleanupArgs parses the list-panes output emitted for
// session and returns follow-up tmux command chains for:
//  1. unlinked windows/panes whose effective remain-on-exit is still not off
//     (covering inactive windows after a user hook, local window overrides on
//     dedicated servers, and pane-level remain-on-exit overrides), and
//  2. unlinked panes that already died before remain-on-exit was turned off.
//
// Every follow-up command re-checks both session_name and window_linked == 0
// at mutation time so Forge never mutates or kills a window linked or moved
// into an unowned session.
func TmuxPostCreatePaneCleanupArgs(session string, listPanesOutput []byte) (windowRemainOffArgs, deadPaneKillArgs []string) {
	seenWindows := make(map[string]struct{})
	ownedUnlinkedGuard := "#{&&:#{==:#{session_name}," + session + "},#{==:#{window_linked},0}}"
	ownedDeadGuard := "#{&&:" + ownedUnlinkedGuard + ",#{pane_dead}}"
	for line := range strings.SplitSeq(string(listPanesOutput), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) != 5 {
			continue
		}
		windowID, linked, remainOnExit, paneID, paneDead := parts[0], parts[1], parts[2], parts[3], parts[4]
		if !strings.HasPrefix(windowID, "@") || !strings.HasPrefix(paneID, "%") || linked != "0" {
			continue
		}
		needsRemainOff := remainOnExit != "off"
		if needsRemainOff {
			if _, ok := seenWindows[windowID]; !ok {
				seenWindows[windowID] = struct{}{}
				if len(windowRemainOffArgs) > 0 {
					windowRemainOffArgs = append(windowRemainOffArgs, ";")
				}
				windowRemainOffArgs = append(
					windowRemainOffArgs,
					"if-shell", "-t", windowID, "-F", ownedUnlinkedGuard,
					"set-option -q -w -t "+windowID+" remain-on-exit off",
				)
			}
			if len(windowRemainOffArgs) > 0 {
				windowRemainOffArgs = append(windowRemainOffArgs, ";")
			}
			windowRemainOffArgs = append(
				windowRemainOffArgs,
				"if-shell", "-t", paneID, "-F", ownedUnlinkedGuard,
				"set-option -q -p -u -t "+paneID+" remain-on-exit",
			)
		}
		if paneDead == "1" || needsRemainOff {
			if len(deadPaneKillArgs) > 0 {
				deadPaneKillArgs = append(deadPaneKillArgs, ";")
			}
			deadPaneKillArgs = append(
				deadPaneKillArgs,
				"if-shell", "-t", paneID, "-F", ownedDeadGuard,
				"kill-pane -t "+paneID,
			)
		}
	}
	return windowRemainOffArgs, deadPaneKillArgs
}

// TmuxNewSessionLifecycleOptionArgs returns the options Forge applies
// atomically during new-session so user ~/.tmux.conf defaults cannot kill a
// new detached session, redirect clients on destroy, or leave dead panes. On
// Forge's dedicated server (configureServer=true) it sets the global window
// option remain-on-exit off so initial and future windows close on exit without
// installing any hooks. On shared user servers it only sets remain-on-exit on
// the active window when window_linked == 0 so a user after-new-session hook
// selecting a linked dashboard window is never mutated. In both modes it ends
// with list-panes filtered by session_name so the caller can repair any
// inactive unlinked windows or panes that exited during a blocking
// after-new-session hook.
func TmuxNewSessionLifecycleOptionArgs(session string, configureServer bool) []string {
	target := TmuxSessionTarget(session)
	args := []string{
		"set-option", "-q", "-t", target, "destroy-unattached", "off", ";",
		"set-option", "-q", "-t", target, "detach-on-destroy", "on", ";",
	}
	if configureServer {
		args = append(args, "set-option", "-q", "-g", "-w", "remain-on-exit", "off")
	} else {
		args = append(
			args,
			"if-shell", "-t", target, "-F", "#{==:#{window_linked},0}",
			"set-option -q -w -t "+target+" remain-on-exit off",
		)
	}
	return append(
		args,
		";", "list-panes", "-a",
		"-f", "#{==:#{session_name},"+session+"}",
		"-F", tmuxPostCreatePaneListFormat,
	)
}

// TmuxSessionLifecycleOptionArgs returns the session-level lifecycle options
// Forge applies to an existing owned session. Window-scoped remain-on-exit is
// applied separately only to unlinked windows so Forge never mutates a window
// linked into an unowned session.
func TmuxSessionLifecycleOptionArgs(session string, configureServer bool) []string {
	target := TmuxSessionTarget(session)
	args := []string{
		"set-option", "-q", "-t", target, "destroy-unattached", "off", ";",
		"set-option", "-q", "-t", target, "detach-on-destroy", "on",
	}
	if configureServer {
		args = append(args, ";", "set-option", "-q", "-g", "-w", "remain-on-exit", "off")
	}
	return args
}

// TmuxSessionPaneListArgs returns the list-panes command arguments used to
// inspect unlinked windows and already-dead panes inside an exact session.
func TmuxSessionPaneListArgs(session string) []string {
	return []string{
		"list-panes", "-a",
		"-f", "#{==:#{session_name}," + session + "}",
		"-F", tmuxPostCreatePaneListFormat,
	}
}

// IsTmuxTargetGone reports whether a tmux follow-up command failed only because
// the target pane, window, session, or server had already exited.
func IsTmuxTargetGone(err error) bool {
	if err == nil {
		return true
	}
	var stderr []byte
	if tmuxErr, ok := errors.AsType[tmuxCommandError](err); ok {
		stderr = tmuxErr.stderr
	} else {
		stderr = []byte(err.Error())
	}
	if isTmuxSessionAbsent(stderr, err) {
		return true
	}
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exitErr.ExitCode() != 1 {
		return false
	}
	msg := string(stderr)
	return strings.Contains(msg, "can't find pane") ||
		strings.Contains(msg, "can't find window")
}

func (l tmuxLauncher) applySessionLifecycle(ctx context.Context) ([]string, error) {
	if err := l.run(ctx, append(slices.Clone(l.TmuxCommand), TmuxSessionLifecycleOptionArgs(l.Session, l.ConfigureServer)...)); err != nil {
		return nil, fmt.Errorf("configure tmux session lifecycle: %w", err)
	}
	out, err := l.output(ctx, append(slices.Clone(l.TmuxCommand), TmuxSessionPaneListArgs(l.Session)...))
	if err != nil {
		return nil, fmt.Errorf("list tmux session panes: %w", err)
	}
	windowArgs, deadPaneKillArgs := TmuxPostCreatePaneCleanupArgs(l.Session, out)
	if len(windowArgs) > 0 {
		if err := l.run(ctx, append(slices.Clone(l.TmuxCommand), windowArgs...)); err != nil && !IsTmuxTargetGone(err) {
			return nil, fmt.Errorf("configure tmux window lifecycle: %w", err)
		}
	}
	return deadPaneKillArgs, nil
}

func (l tmuxLauncher) hideStatusCommand() []string {
	return append(
		slices.Clone(l.TmuxCommand),
		"set-option", "-q", "-t", TmuxSessionTarget(l.Session), "status", "off",
	)
}

func (l tmuxLauncher) passthroughCommand() []string {
	value := "off"
	if l.Graphics {
		value = "on"
	}
	return append(
		slices.Clone(l.TmuxCommand),
		"set-option", "-q", "-p", "-t", TmuxSessionTarget(l.Session),
		"allow-passthrough", value,
	)
}

func (l tmuxLauncher) globalPassthroughCommand() []string {
	value := "off"
	if l.Graphics {
		value = "on"
	}
	return append(
		slices.Clone(l.TmuxCommand),
		"set-option", "-q", "-g", "allow-passthrough", value,
	)
}

func (l tmuxLauncher) sixelCommand() []string {
	command := append(
		slices.Clone(l.TmuxCommand), "set-option", "-q", "-s",
	)
	if !l.Graphics {
		return append(command, "-u", "terminal-features[100]")
	}
	return append(command, "terminal-features[100]", "xterm-256color:sixel")
}

// Applications need "on": tmux's default "external" drops their OSC 52 writes.
func (l tmuxLauncher) clipboardCommand() []string {
	return append(slices.Clone(l.TmuxCommand), TmuxClipboardArgs(l.TmuxCommand, l.ConfigureServer)...)
}

// TmuxClipboardArgs repairs stock drag bindings for Forge-owned sessions.
// Shared servers keep their clipboard setting and customized bindings.
func TmuxClipboardArgs(command []string, configureServer bool) []string {
	if len(command) == 0 {
		command = config.DefaultTmuxCommand()
	}
	client := shellquote.Join(command...) + " -S #{q:socket_path}"
	args := []string{}
	if configureServer {
		args = append(args, "set-option", "-s", "set-clipboard", "on", ";")
	}
	for _, table := range []string{"copy-mode", "copy-mode-vi"} {
		// Native copy output can be discarded while tmux redraws the pane.
		// load-buffer -w writes directly to the client that made the selection.
		// copy-pipe owns the selection buffer on older tmux versions; pipe leaks it.
		// Remove the temporary delivery buffer to preserve normal paste history.
		pipe := client + ` load-buffer -w -t #{q:client_name} -b "forge-clipboard-$$" -; ` +
			`if [ -n #{q:copy-command} ]; then ` + client + ` save-buffer -b "forge-clipboard-$$" - | /bin/sh -c #{q:copy-command}; fi; ` +
			client + ` delete-buffer -b "forge-clipboard-$$"`
		native := "send-keys -X copy-pipe-and-cancel"
		binding := "bind-key -T " + table + " MouseDragEnd1Pane "
		// tmux 3.7+ aligns list-keys columns with repeated spaces, so normalize
		// runs of spaces/tabs using POSIX sh builtins (no external tools, which
		// keeps working when PATH is empty).
		stock := `IFS=' 	'; set -f; set -- $(` + client + ` list-keys -T ` + table + ` MouseDragEnd1Pane); [ "$*" = ` + shellquote.Join(binding+native) + ` ]`
		reliable := "send-keys -X copy-pipe-and-cancel " + strconv.Quote(pipe)
		guarded := binding + "if-shell -F " + strconv.Quote("#{&&:#{@forge_owner},#{!=:#{set-clipboard},off}}") + " " + strconv.Quote(reliable) + " " + strconv.Quote(native)
		args = append(args, "if-shell", stock, guarded, ";")
	}
	return args[:len(args)-1]
}

func (l tmuxLauncher) tmuxMouseCommand() []string {
	value := "off"
	if l.TmuxMouse {
		value = "on"
	}
	return append(
		slices.Clone(l.TmuxCommand),
		"set-option", "-q", "-g", "mouse", value,
	)
}

func (l tmuxLauncher) killSessionCommand() []string {
	return append(
		slices.Clone(l.TmuxCommand), "kill-session", "-t", "="+l.Session,
	)
}

func (l tmuxLauncher) attachSessionCommand() []string {
	return tmuxAttachSessionCommand(l.TmuxCommand, l.Session)
}

func tmuxAttachSessionCommand(command []string, session string) []string {
	// Kenn Forge may run as a service without locale variables. Force UTF-8 so
	// tmux does not replace non-ASCII terminal output with underscores.
	// -E disables update-environment: a pane can widen that server
	// option, and without -E the next attach would copy the attach
	// client's variables into the session environment.
	return append(
		slices.Clone(command),
		"-u", "attach-session", "-E", "-t", "="+session,
	)
}

func shellCommand(command []string) string {
	return shellquote.Join(command...)
}

func tmuxSessionEnvironment(env []string, extraStrip []string) []string {
	sanitized := sessionEnvironment(env, extraStrip)
	out := make([]string, 0, len(sanitized))
	for _, kv := range sanitized {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		key := kv[:eq]
		if shouldAllowTmuxSessionVar(key) {
			out = append(out, kv)
		}
	}
	return out
}

func shouldAllowTmuxSessionVar(key string) bool {
	return shouldAllowTmuxSessionVarFold(key, runtime.GOOS == "windows")
}

// shouldAllowTmuxSessionVarFold admits by exact name on case-sensitive
// platforms; on Windows, where environment names resolve
// case-insensitively, "Path" is PATH and folding is correct. Admission
// must stay exact elsewhere or unrelated variables such as a Unix
// "editor" would enter tmux's retained environment.
func shouldAllowTmuxSessionVarFold(key string, fold bool) bool {
	if fold {
		return config.IsTmuxNonSecretEnvVar(key)
	}
	return config.IsTmuxNonSecretEnvVarExact(key)
}
