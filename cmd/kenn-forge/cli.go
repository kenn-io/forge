package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/forge/internal/cli/ctl"
	"go.kenn.io/forge/internal/cli/ghcli"
	"go.kenn.io/forge/internal/cli/githubappcli"
	"go.kenn.io/forge/internal/cli/serve"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/kit/cliargs"
)

type cliExitError struct {
	code int
	err  error
}

func (e *cliExitError) Error() string { return e.err.Error() }

type cliOptions struct {
	Stdin                 io.Reader
	Stdout                io.Writer
	Stderr                io.Writer
	RunServer             serve.Runner
	DaemonRunner          daemonCommandRunner
	FleetRunner           fleetCommandRunner
	FleetSetupRunner      fleetSetupCommandRunner
	ReadInteractiveSecret func(string) (string, error)
}

func newRootCommand(opts cliOptions) *cobra.Command {
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.RunServer == nil {
		opts.RunServer = runServer
	}
	if opts.DaemonRunner == nil {
		deps := defaultDaemonLifecycleDeps()
		// The question goes to stderr, so a redirected stderr would hide it
		// while the command waits for an answer.
		if isTerminal(opts.Stdin) && isTerminal(opts.Stderr) {
			deps.confirm = func(question string) (bool, error) {
				return confirmYesNo(opts.Stdin, opts.Stderr, question, "restart confirmation")
			}
		}
		opts.DaemonRunner = newDaemonLifecycle(deps)
	}
	root := &cobra.Command{
		Use:               "kenn-forge",
		Short:             "Local-first maintainer console",
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	root.SetIn(opts.Stdin)
	root.SetOut(opts.Stdout)
	root.SetErr(opts.Stderr)
	ctl.RegisterCommands(root, ctl.Options{
		Stdout: opts.Stdout,
		Stderr: opts.Stderr,
		APICommandFactory: func(request ctl.APIRequest) *cobra.Command {
			return newAPIVerbCommand(opts.Stdin, opts.Stdout, request)
		},
	})

	root.AddCommand(
		newDevboxCommand(opts.RunServer),
		newEmbeddingsCommand(opts.Stdin, opts.Stdout, opts.Stderr, defaultLocalEmbeddingDeps()),
		newVersionCommand(opts.Stdout),
		newConfigCommand(opts.Stdout),
		newRemoteCommand(),
		newDocsCommand(opts.Stdout),
		newArchiveCommand(opts.Stdout, time.Now),
		newAgentCommand(loadMCPQuickstart, opts.DaemonRunner),
		newAgentHookCommand(opts.Stdin, opts.Stdout),
		newGitCredentialCommand(opts.Stdin, opts.Stdout),
		newHealthcheckCommand(),
		newDaemonCommand(opts.DaemonRunner),
		newFleetCommand(fleetCLIOptions{
			Stdin: opts.Stdin, Stdout: opts.Stdout, Stderr: opts.Stderr,
			Runner:                opts.FleetRunner,
			SetupRunner:           opts.FleetSetupRunner,
			ReadInteractiveSecret: opts.ReadInteractiveSecret,
			StdinIsTerminal:       isTerminal(opts.Stdin),
		}),
		newMCPCommand(opts.Stdout, loadMCPQuickstart),
		newTerminalCommand(opts.Stdout),
		ghcli.NewCommand(),
		githubappcli.NewCommand(opts.Stdout),
		newPtyOwnerCommand(),
		newACPOwnerCommand(),
		newACPHostCommand(),
		serve.NewCommand(opts.RunServer),
	)
	cliargs.RefuseExtra(root)
	return root
}

// cliArgs routes an executable named gh, such as a gh symlink to kenn-forge,
// to the gh subcommand so the shim needs no separate binary.
func cliArgs(argv []string) []string {
	name := strings.ToLower(filepath.Base(argv[0]))
	if strings.TrimSuffix(name, ".exe") == ghcli.CommandName {
		return append([]string{ghcli.CommandName}, argv[1:]...)
	}
	return argv[1:]
}

func runCLI(args []string, stdout io.Writer) error {
	cmd := newRootCommand(cliOptions{Stdout: stdout})
	cmd.SetArgs(normalizeSingleDashLongFlags(args))
	return cmd.Execute()
}

// normalizeSingleDashLongFlags preserves the long-flag spelling used by the
// shipped command docs and scripts before the CLI moved from flag to pflag.
// Native one-letter shorthands and everything after -- retain their meaning.
// gh arguments belong to the GitHub CLI and are passed through untouched.
func normalizeSingleDashLongFlags(args []string) []string {
	normalized := append([]string(nil), args...)
	if len(normalized) > 0 && normalized[0] == ghcli.CommandName {
		return normalized
	}
	for i, arg := range normalized {
		if arg == "--" {
			break
		}
		if len(arg) <= 2 || arg[0] != '-' || arg[1] == '-' {
			continue
		}
		if arg[2] == '=' || !isASCIILetter(arg[1]) {
			continue
		}
		normalized[i] = "--" + arg[1:]
	}
	return normalized
}

func isASCIILetter(value byte) bool {
	return value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z'
}

func newVersionCommand(stdout io.Writer) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print kenn-forge build information",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return writeVersion(stdout, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "render output as JSON")
	return cmd
}

func newConfigCommand(stdout io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Read kenn-forge configuration"}
	var configPath string
	read := &cobra.Command{
		Use:   "read KEY",
		Short: "Read a configuration value",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return readConfigValue(configPath, args[0], stdout)
		},
	}
	read.Flags().StringVar(&configPath, "config", config.DefaultConfigPath(), "path to config file")
	cmd.AddCommand(read)
	return cmd
}

func newAgentHookCommand(stdin io.Reader, stdout io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "agent-hook", Short: "Receive and install agent lifecycle hooks"}
	var agent, configPath, source string
	run := &cobra.Command{
		Use:   "run",
		Short: "Receive one agent lifecycle hook",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return receiveAgentHook(cmd.Context(), agent, configPath, source, stdin, stdout)
		},
	}
	run.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error { return nil })
	run.Flags().StringVar(&agent, "agent", "", "agent hook integration")
	run.Flags().StringVar(&configPath, "config", config.DefaultConfigPath(), "kenn-forge config path")
	run.Flags().StringVar(&source, "source", "", "hook source marker")
	run.Flags().Func("home", "kenn-forge home selected at install", func(home string) error {
		return os.Setenv("KENN_FORGE_DATA_DIR", home)
	})
	cmd.AddCommand(run)

	for _, action := range []string{"install", "uninstall", "status"} {
		var actionConfigPath, actionAgent, binary string
		var dryRun, replace bool
		leaf := &cobra.Command{
			Use:   action,
			Short: action + " kenn-forge agent lifecycle hooks",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if action == "status" {
					return agentHookStatus(actionConfigPath, actionAgent, binary, stdout)
				}
				return installAgentHooks(action, actionConfigPath, actionAgent, binary, dryRun, replace, stdout)
			},
		}
		leaf.Flags().StringVar(&actionConfigPath, "config", config.DefaultConfigPath(), "kenn-forge config path")
		leaf.Flags().StringVar(&actionAgent, "agent", "", "agent hook integration (empty selects all)")
		leaf.Flags().StringVar(&binary, "binary", "", "kenn-forge binary path used by installed hooks")
		if action != "status" {
			leaf.Flags().BoolVar(&dryRun, "dry-run", false, "preview changes without writing")
			leaf.Flags().BoolVar(&replace, "replace", false, "also change hooks that run kenn-forge but that it has no record of writing")
		} else {
			leaf.Short = "Inspect agent hook registration"
		}
		cmd.AddCommand(leaf)
	}
	return cmd
}

func newPtyOwnerCommand() *cobra.Command {
	var root, session, cwd, commandJSON, keepEnv string
	cmd := &cobra.Command{
		Use:    "pty-owner",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPtyOwner(root, session, cwd, commandJSON, keepEnv)
		},
	}
	cmd.Flags().StringVar(&root, "root", "", "pty owner state root")
	cmd.Flags().StringVar(&session, "session", "", "session name")
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory")
	cmd.Flags().StringVar(&commandJSON, "command-json", "", "JSON command argv")
	cmd.Flags().StringVar(&keepEnv, "keep-env", "", "comma-separated variables to keep from this environment after credential stripping")
	return cmd
}
