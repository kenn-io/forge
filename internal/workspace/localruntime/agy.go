package localruntime

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	gitcmd "go.kenn.io/kit/git/cmd"
	gitworktree "go.kenn.io/kit/git/worktree"
)

const agyWorktreeProbeTimeout = 5 * time.Second

// agyBoolFlags are boolean flags on the root `agy` command that do not consume
// a separate following argument.
var agyBoolFlags = map[string]struct{}{
	"-c":                             {},
	"--continue":                     {},
	"-continue":                      {},
	"--dangerously-skip-permissions": {},
	"-dangerously-skip-permissions":  {},
	"--disable-slash-commands":       {},
	"-disable-slash-commands":        {},
	"--new-project":                  {},
	"-new-project":                   {},
	"--remote-agent":                 {},
	"-remote-agent":                  {},
	"--remote-control":               {},
	"-remote-control":                {},
	"--sandbox":                      {},
	"-sandbox":                       {},
	"-h":                             {},
	"--help":                         {},
	"-help":                          {},
	"-v":                             {},
	"--version":                      {},
	"-version":                       {},
}

// appendNativeInitialMessage appends a CLI prompt argument for terminal agents
// whose startup dialogs or raw-mode initialization can swallow pasted input.
// The bool reports whether the opening prompt was attached to the command.
func appendNativeInitialMessage(command []string, message string) ([]string, bool) {
	if message == "" || len(command) == 0 {
		return command, false
	}
	if strings.EqualFold(strings.TrimSuffix(filepath.Base(command[0]), ".exe"), "claude") {
		return append(slices.Clone(command), "--", message), true
	}
	return appendAgyInitialMessage(command, message)
}

func appendAgyInitialMessage(command []string, message string) ([]string, bool) {
	if !isInteractiveAgyCommand(command) {
		return command, false
	}
	for _, arg := range command[1:] {
		if arg == "--" || isAgyPromptOrPrintFlag(arg) {
			return command, false
		}
	}
	return append(slices.Clone(command), "--prompt-interactive="+message), true
}

func isAgyPromptOrPrintFlag(arg string) bool {
	key, _, _ := strings.Cut(arg, "=")
	switch key {
	case "-i", "--prompt-interactive", "-prompt-interactive",
		"-p", "--print", "-print", "--prompt", "-prompt":
		return true
	default:
		return false
	}
}

func isAgyValueFlag(key string) bool {
	switch key {
	case "--add-dir", "-add-dir",
		"--agent", "-agent",
		"--conversation", "-conversation", "-r", "--resume", "-resume",
		"--effort", "-effort",
		"-i", "--prompt-interactive", "-prompt-interactive",
		"--input-format", "-input-format",
		"--json-schema", "-json-schema",
		"--log-file", "-log-file",
		"--mode", "-mode",
		"--model", "-model",
		"--output-format", "-output-format",
		"-p", "--print", "-print", "--prompt", "-prompt",
		"--print-timeout", "-print-timeout",
		"--project", "-project",
		"--settings", "-settings":
		return true
	default:
		return false
	}
}

// isInteractiveAgyCommand recognizes direct interactive `agy` commands
// (including absolute shims). Interactive `agy` accepts no positional
// arguments, so any non-flag token indicates a subcommand such as `acp` or
// `conversations`.
func isInteractiveAgyCommand(command []string) bool {
	if len(command) == 0 || !isAllowedExecutableToken(command[0]) {
		return false
	}
	if !strings.EqualFold(strings.TrimSuffix(filepath.Base(command[0]), ".exe"), "agy") {
		return false
	}
	args := command[1:]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return len(args) == i+1
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			return false
		}
		key, _, inline := strings.Cut(arg, "=")
		if inline {
			continue
		}
		if _, isBool := agyBoolFlags[key]; isBool {
			continue
		}
		if i+1 < len(args) && (isAgyValueFlag(key) || !strings.HasPrefix(args[i+1], "-")) {
			i++
		}
	}
	return true
}

func isAllowedExecutableToken(token string) bool {
	return token != "" && (token == filepath.Base(token) || filepath.IsAbs(token))
}

// reuseAgyWorkspaceTrust carries existing Antigravity CLI workspace trust into
// sibling worktrees via a session-only `--settings` override, without modifying
// `~/.gemini/antigravity-cli/settings.json` or extending trust to child
// directories or untrusted repositories.
//
// Trust is reused only when the user has already trusted:
//   - a symlink resolving to the exact same physical directory as cwd, or
//   - when allowSiblingTrust is true, a live sibling git worktree or a
//     previously trusted sibling worktree in the same Forge repository worktree
//     directory.
func reuseAgyWorkspaceTrust(
	ctx context.Context,
	command, env []string,
	cwd string,
	worktreeRoots []string,
	allowSiblingTrust bool,
) ([]string, error) {
	if !isInteractiveAgyCommand(command) {
		return command, nil
	}
	canonCwd := evalSymlinksOrClean(cwd)
	if canonCwd == "" || !filepath.IsAbs(canonCwd) {
		return command, nil
	}
	settingsPath := agySettingsPath(env)
	if settingsPath == "" {
		return command, nil
	}
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return command, nil
		}
		return command, fmt.Errorf("read agy settings: %w", err)
	}
	var settings struct {
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return command, fmt.Errorf("parse agy settings: %w", err)
	}
	if len(settings.TrustedWorkspaces) == 0 {
		return command, nil
	}

	trusted := make([]string, 0, len(settings.TrustedWorkspaces))
	for _, raw := range settings.TrustedWorkspaces {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			continue
		}
		// agy already trusts cwd directly when the exact canonical path is in settings.json.
		if exactPathMatch(trimmed, canonCwd) {
			return command, nil
		}
		trusted = append(trusted, canonicalizeTrustedPath(trimmed))
	}
	if len(trusted) == 0 {
		return command, nil
	}

	if !agyWorkspaceInheritsTrust(ctx, canonCwd, trusted, worktreeRoots, allowSiblingTrust) {
		return command, nil
	}
	return injectAgyTrustedWorkspaceSetting(command, cwd, canonCwd)
}

func agyWorkspaceInheritsTrust(
	ctx context.Context,
	canonCwd string,
	trusted []string,
	worktreeRoots []string,
	allowSiblingTrust bool,
) bool {
	for _, entry := range trusted {
		// Honor an existing entry that resolves to the exact same physical
		// directory (such as a symlink). Never inherit from parent directories:
		// agy itself matches trustedWorkspaces strictly, and a trusted ancestor
		// would bypass the fork-PR trust boundary.
		if samePath(entry, canonCwd) {
			return true
		}
	}
	if !allowSiblingTrust {
		return false
	}
	if repoDir, ok := forgeRepoWorktreeDir(canonCwd, worktreeRoots); ok {
		for _, entry := range trusted {
			if samePath(filepath.Dir(entry), repoDir) {
				return true
			}
		}
	}
	gitCtx, cancel := context.WithTimeout(ctx, agyWorktreeProbeTimeout)
	defer cancel()
	output, err := gitcmd.New().Output(gitCtx, canonCwd, "worktree", "list", "--porcelain")
	if err != nil {
		return false
	}
	for _, wt := range gitworktree.ParsePorcelain(string(output)) {
		if wt.Bare || wt.Prunable || wt.Path == "" {
			continue
		}
		wtPath := evalSymlinksOrClean(wt.Path)
		if samePath(wtPath, canonCwd) {
			continue
		}
		for _, entry := range trusted {
			if samePath(entry, wtPath) {
				return true
			}
		}
	}
	return false
}

// forgeRepoWorktreeDir returns the per-repository parent directory when
// canonCwd is a Forge-managed worktree leaf inside one of worktreeRoots.
// Forge partitions worktrees by repository at `<root>/<owner>/<repo>/<item>`
// (execution workers on github.com) or `<root>/<platform>/<host>/<owner>/<repo>/<item>`,
// so a worktree leaf is always at least three path components below the root.
func forgeRepoWorktreeDir(canonCwd string, worktreeRoots []string) (string, bool) {
	for _, root := range worktreeRoots {
		canonRoot := evalSymlinksOrClean(root)
		if canonRoot == "" || !filepath.IsAbs(canonRoot) {
			continue
		}
		rel, ok := strictRelPath(canonRoot, canonCwd)
		if !ok {
			continue
		}
		if strings.Count(rel, string(filepath.Separator)) >= 2 {
			return filepath.Dir(canonCwd), true
		}
	}
	return "", false
}

func injectAgyTrustedWorkspaceSetting(command []string, cwd, canonCwd string) ([]string, error) {
	if len(command) == 0 {
		return command, nil
	}
	outerEnd := len(command)
	settingsIdx := -1
	settingsInline := false
	for i := 1; i < len(command); i++ {
		arg := command[i]
		if arg == "--" {
			outerEnd = i
			break
		}
		if key, _, inline := strings.Cut(arg, "="); key == "--settings" || key == "-settings" {
			if inline {
				settingsIdx = i
				settingsInline = true
			} else if i+1 < len(command) {
				settingsIdx = i
				settingsInline = false
				i++
			}
		}
	}
	if settingsIdx >= 0 {
		var rawValue string
		if settingsInline {
			_, rawValue, _ = strings.Cut(command[settingsIdx], "=")
		} else {
			rawValue = command[settingsIdx+1]
		}
		merged, err := mergeAgySettingsTrustedWorkspace(rawValue, cwd, canonCwd)
		if err != nil {
			return command, err
		}
		updated := slices.Clone(command)
		if settingsInline {
			flagName, _, _ := strings.Cut(updated[settingsIdx], "=")
			updated[settingsIdx] = flagName + "=" + merged
		} else {
			updated[settingsIdx+1] = merged
		}
		return updated, nil
	}

	payload, err := json.Marshal(struct {
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
	}{
		TrustedWorkspaces: []string{canonCwd},
	})
	if err != nil {
		return command, fmt.Errorf("encode agy settings override: %w", err)
	}
	updated := make([]string, 0, len(command)+2)
	updated = append(updated, command[:outerEnd]...)
	updated = append(updated, "--settings", string(payload))
	updated = append(updated, command[outerEnd:]...)
	return updated, nil
}

func mergeAgySettingsTrustedWorkspace(rawValue, cwd, canonCwd string) (string, error) {
	trimmed := strings.TrimSpace(rawValue)
	var data []byte
	if strings.HasPrefix(trimmed, "{") {
		data = []byte(trimmed)
	} else {
		path := trimmed
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read configured agy --settings file: %w", err)
		}
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return "", fmt.Errorf("parse configured agy --settings JSON: %w", err)
	}
	if obj == nil {
		obj = make(map[string]any, 1)
	}
	var workspaces []string
	if existing, ok := obj["trustedWorkspaces"]; ok && existing != nil {
		items, ok := existing.([]any)
		if !ok {
			return "", errors.New("configured agy --settings trustedWorkspaces is not an array")
		}
		workspaces = make([]string, 0, len(items)+1)
		for _, item := range items {
			s, ok := item.(string)
			if !ok {
				return "", errors.New("configured agy --settings trustedWorkspaces contains non-string entry")
			}
			workspaces = append(workspaces, s)
		}
	}
	if !slices.ContainsFunc(workspaces, func(entry string) bool { return samePath(entry, canonCwd) }) {
		workspaces = append(workspaces, canonCwd)
	}
	obj["trustedWorkspaces"] = workspaces
	encoded, err := json.Marshal(obj)
	if err != nil {
		return "", fmt.Errorf("encode merged agy --settings JSON: %w", err)
	}
	return string(encoded), nil
}

func agySettingsPath(env []string) string {
	home := envHomeDir(env)
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

func envHomeDir(env []string) string {
	key := "HOME"
	if runtime.GOOS == "windows" {
		key = "USERPROFILE"
	}
	home := ""
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(v) == "" {
			continue
		}
		if (runtime.GOOS == "windows" && strings.EqualFold(k, key)) || k == key {
			home = v
		}
	}
	return home
}

func evalSymlinksOrClean(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

func canonicalizeTrustedPath(path string) string {
	cleaned := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	// Previously trusted worktrees may have been deleted after merge, while
	// their repository directory still exists (and on macOS may sit behind a
	// symlinked temp or home prefix).
	parent := filepath.Dir(cleaned)
	if parent != cleaned {
		if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Join(filepath.Clean(resolvedParent), filepath.Base(cleaned))
		}
	}
	return cleaned
}

func exactPathMatch(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func strictRelPath(base, target string) (string, bool) {
	base = filepath.Clean(base)
	target = filepath.Clean(target)
	if !filepath.IsAbs(base) || !filepath.IsAbs(target) {
		return "", false
	}
	if runtime.GOOS == "windows" {
		base = strings.ToLower(base)
		target = strings.ToLower(target)
	}
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}
