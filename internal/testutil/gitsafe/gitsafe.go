// Package gitsafe isolates test binaries from developer and system Git state.
package gitsafe

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	gitcmd "go.kenn.io/kit/git/cmd"
	gitenv "go.kenn.io/kit/git/env"

	"go.kenn.io/forge/internal/procutil"
)

// SharedConfig is the global Git config every test shares. A push into a local
// bare repository runs receive-pack without the pusher's -c options, and
// receive-pack would otherwise start a detached `git maintenance run --auto`
// that can outlive the test and race its temporary-directory cleanup.
const SharedConfig = "[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n"

// PrepareProcess isolates Git commands and their children for the process lifetime.
// It keeps HOME and XDG_CONFIG_HOME because the e2e server expands
// user-supplied ~ paths through them. Empty scratch ignore and attributes
// files replace the ones Git would otherwise find under XDG_CONFIG_HOME.
// Call it before starting concurrent work that reads or changes the environment.
// Cleanup removes the scratch directory; it does not restore the environment.
func PrepareProcess() (cleanup func() error, err error) {
	root, err := os.MkdirTemp("", "kenn-forge-git-process-*")
	if err != nil {
		return nil, fmt.Errorf("create isolated Git directory: %w", err)
	}
	unsetInheritedGitEnv()
	if err := configureProcessGit(root); err != nil {
		return nil, errors.Join(err, os.RemoveAll(root))
	}
	return func() error { return os.RemoveAll(root) }, nil
}

func configureProcessGit(root string) error {
	excludesFile := filepath.Join(root, "excludes")
	attributesFile := filepath.Join(root, "attributes")
	for _, path := range []string{excludesFile, attributesFile} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			return fmt.Errorf("create global %s file: %w", filepath.Base(path), err)
		}
	}
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`)
	return configureGit(root, SharedConfig+"[core]\n"+
		"\texcludesFile = \""+quote.Replace(excludesFile)+"\"\n"+
		"\tattributesFile = \""+quote.Replace(attributesFile)+"\"\n")
}

// RunIsolatedMain runs a package's tests with one portable Git config that
// carries only SharedConfig.
// The setup is shared by the test binary so Git-heavy suites do not create a
// new config directory for every test or command, which is costly on Windows.
//
// A test that reruns its binary as a helper process runs this again in the
// child. Such helpers often end with os.Exit inside a test, which skips the
// child's cleanup, so the child nests its directory in its parent's, which the
// parent removes.
func RunIsolatedMain(m *testing.M) int {
	root, err := os.MkdirTemp(os.Getenv(testRootEnv), "kenn-forge-git-test-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create isolated Git test directory: %v\n", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(root) }()
	if err := os.Setenv(testRootEnv, root); err != nil {
		fmt.Fprintf(os.Stderr, "set %s: %v\n", testRootEnv, err)
		return 1
	}

	if err := configureGitForTests(root); err != nil {
		fmt.Fprintf(os.Stderr, "configure isolated Git test environment: %v\n", err)
		return 1
	}
	return m.Run()
}

// testRootEnv names the RunIsolatedMain directory to helper processes.
const testRootEnv = "KENN_FORGE_GIT_TEST_ROOT"

// TestRoot returns the RunIsolatedMain directory, which outlives every test in
// the process. It is empty outside RunIsolatedMain.
func TestRoot() string { return os.Getenv(testRootEnv) }

func configureGitForTests(root string) error {
	unsetInheritedGitEnv()
	if err := PinGoDirectories(); err != nil {
		return err
	}

	xdgConfigHome := filepath.Join(root, "xdg")
	if err := os.MkdirAll(xdgConfigHome, 0o755); err != nil {
		return fmt.Errorf("create XDG config directory: %w", err)
	}
	if err := setEnv(map[string]string{
		"HOME":            root,
		"XDG_CONFIG_HOME": xdgConfigHome,
		// A mise shim looks for its tools under HOME. Without these it installs
		// them again into the empty one and runs the developer's install hooks.
		"MISE_AUTO_INSTALL": "false",
		"MISE_NO_HOOKS":     "1",
	}); err != nil {
		return err
	}
	return configureGit(root, SharedConfig)
}

func configureGit(root, config string) error {
	// Git for Windows cannot reliably use NUL as GIT_CONFIG_GLOBAL; a regular
	// file works on every platform.
	globalConfig := filepath.Join(root, "global.gitconfig")
	if err := os.WriteFile(globalConfig, []byte(config), 0o600); err != nil {
		return fmt.Errorf("create global config: %w", err)
	}
	return setEnv(map[string]string{
		"GIT_CONFIG_GLOBAL":   globalConfig,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_TERMINAL_PROMPT": "0",
	})
}

func setEnv(values map[string]string) error {
	for key, value := range values {
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("set %s: %w", key, err)
		}
	}
	return nil
}

// PinGoDirectories keeps go commands that tests run on the developer's go env
// file, module cache, and build cache. Go derives those from HOME and
// XDG_CONFIG_HOME, which the isolation replaces; module cache files are
// read-only, so a cache downloaded under the isolated HOME outlives its cleanup.
//
// It runs no go command when all of them are set. A TestMain that replaces HOME
// itself pins them first, and go would leave a telemetry process behind that
// still writes under the new HOME while TestMain removes it.
func PinGoDirectories() error {
	names := []string{"GOENV", "GOPATH", "GOMODCACHE", "GOCACHE"}
	if !slices.ContainsFunc(names, func(name string) bool { return os.Getenv(name) == "" }) {
		return nil
	}
	out, err := procutil.Command("go", append([]string{"env", "-json"}, names...)...).Output()
	if errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read go directories: %w", err)
	}
	var dirs map[string]string
	if err := json.Unmarshal(out, &dirs); err != nil {
		return fmt.Errorf("decode go directories: %w", err)
	}
	for key, value := range dirs {
		if value == "" {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("set %s: %w", key, err)
		}
	}
	return nil
}

// Runner returns a real Git runner bound to the isolated process config.
// RunIsolatedMain or PrepareProcess owns that setup.
func Runner() gitcmd.Runner {
	return gitcmd.Runner{
		Env:                         isolatedCommandEnv(os.Environ()),
		DisableSafeDirectoryForward: true,
	}
}

// MutableRunner returns a runner with a per-test writable global config. Use
// it only when the behavior under test intentionally changes global config;
// ordinary Git tests should use the package-shared Runner.
func MutableRunner(tb testing.TB) gitcmd.Runner {
	tb.Helper()
	root := tb.TempDir()
	globalConfig := filepath.Join(root, "global.gitconfig")
	require.NoError(tb, os.WriteFile(globalConfig, []byte(SharedConfig), 0o600))
	xdgConfigHome := filepath.Join(root, "xdg")
	require.NoError(tb, os.Mkdir(xdgConfigHome, 0o755))

	return gitcmd.Runner{
		Env: replaceEnvValues(gitenv.StripAll(os.Environ()), map[string]string{
			"GIT_CONFIG_GLOBAL":   globalConfig,
			"GIT_CONFIG_NOSYSTEM": "1",
			"GIT_TERMINAL_PROMPT": "0",
			"HOME":                root,
			"XDG_CONFIG_HOME":     xdgConfigHome,
		}),
		DisableSafeDirectoryForward: true,
	}
}

// UserConfigRunner returns a runner that finds global Git config the way a
// user's Git does, through HOME and XDG_CONFIG_HOME, for tests of default
// config discovery. home and xdgConfigHome must be test-owned temporary
// directories; system config stays disabled. Use MutableRunner when the
// test only needs writable global config.
func UserConfigRunner(tb testing.TB, home, xdgConfigHome string) gitcmd.Runner {
	tb.Helper()
	require.NotEmpty(tb, home, "UserConfigRunner needs a test-owned HOME")
	return gitcmd.Runner{
		Env: replaceEnvValues(gitenv.StripAll(os.Environ()), map[string]string{
			"GIT_CONFIG_NOSYSTEM": "1",
			"GIT_TERMINAL_PROMPT": "0",
			"HOME":                home,
			"XDG_CONFIG_HOME":     xdgConfigHome,
		}),
		DisableSafeDirectoryForward: true,
	}
}

func isolatedCommandEnv(base []string) []string {
	replacements := make(map[string]string)
	for _, key := range []string{
		"GIT_CONFIG_GLOBAL",
		"GIT_CONFIG_NOSYSTEM",
		"GIT_TERMINAL_PROMPT",
		"HOME",
		"XDG_CONFIG_HOME",
	} {
		if value, ok := os.LookupEnv(key); ok {
			replacements[key] = value
		}
	}
	return replaceEnvValues(gitenv.StripAll(base), replacements)
}

func replaceEnvValues(base []string, replacements map[string]string) []string {
	out := make([]string, 0, len(base)+len(replacements))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := replacements[strings.ToUpper(key)]; replaced {
			continue
		}
		out = append(out, entry)
	}
	for key, value := range replacements {
		out = append(out, key+"="+value)
	}
	return out
}

func unsetInheritedGitEnv() {
	full := os.Environ()
	kept := make(map[string]struct{}, len(full))
	for _, entry := range gitenv.StripAll(full) {
		if name, _, ok := strings.Cut(entry, "="); ok {
			kept[name] = struct{}{}
		}
	}
	for _, entry := range full {
		name, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, keep := kept[name]; !keep {
			_ = os.Unsetenv(name)
		}
	}
}
