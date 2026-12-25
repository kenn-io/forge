package fleet

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/kit/pathenv"
)

// probeCommandTimeout bounds each version-probe subprocess. Probe runs while
// building snapshot responses, so a hung wrapper or blocked executable must
// not hang the snapshot endpoints.
const probeCommandTimeout = 5 * time.Second

// Probe inspects the local host for tool availability and derives the
// capability set advertised in fleet snapshots. It is pure detection:
// it shells out to git/gh/tmux with version flags and never mutates
// state. Command capabilities are derived from dependency presence. Each
// probe command runs under ctx with a short timeout and the shared
// subprocess limiter.
//
// tmuxCmd is the configured tmux command and argv prefix (e.g.
// ["tmux", "-L", "kenn-forge"] or a wrapper such as ["systemd-run",
// "--user", "--scope", "tmux"]). An empty slice falls back to
// config.DefaultTmuxCommand, so a server with a custom tmux.command is
// not misreported as lacking tmux and does not have its session
// operations disabled in the snapshot.
//
// terminalBackend is the multiplexer the host gives new workspaces, and
// rexEndpoint its Rex socket override. Rex is probed either way, so a hub can
// show which hosts are ready before one switches.
func Probe(ctx context.Context, tmuxCmd []string, terminalBackend, rexEndpoint string) Capabilities {
	tmuxCmd = tmuxCommandOrDefault(tmuxCmd)
	// The four probes are independent, so run them together: snapshot
	// latency is then the slowest probe rather than their sum.
	var (
		tmuxVersion string
		rexStatus   localruntime.RexStatus
		deps        DependencyCapabilities
		wg          sync.WaitGroup
	)
	wg.Go(func() { tmuxVersion, deps.Tmux = probeTmux(ctx, tmuxCmd) })
	wg.Go(func() { deps.Git = commandSucceeds(ctx, "git", "--version") })
	wg.Go(func() { deps.Gh = commandSucceeds(ctx, "gh", "--version") })
	wg.Go(func() {
		rexStatus = localruntime.ProbeRex(ctx, rexEndpoint)
		deps.Rex = rexStatus.State == localruntime.RexStateReady
	})
	wg.Wait()

	return Capabilities{
		Commands:     commandsForDeps(deps),
		Dependencies: deps,
		Features: FeatureCapabilities{
			ResourceMetrics: false,
			SetupHook:       false,
			TeardownHook:    false,
			MoshAttach:      false,
			TmuxVersion:     tmuxVersion,
			RexVersion:      rexStatus.Version,
			TerminalBackend: terminalBackend,
		},
	}
}

// commandsForDeps derives the command-capability set from detected tool
// dependencies. It is pure (no I/O), so the derivation rules can be
// table-tested across every dependency combination without depending on
// which tools happen to be installed on the test machine.
func commandsForDeps(deps DependencyCapabilities) CommandCapabilities {
	git, gh, tmux := deps.Git, deps.Gh, deps.Tmux
	return CommandCapabilities{
		WorktreeCreate:   git,
		WorktreeImportPR: git && gh,
		WorktreeDelete:   git,
		SessionEnsure:    tmux,
		SessionKill:      tmux,
		RepositoryClone:  git,
		ProjectAdd:       git,
		ProjectRemove:    true,
	}
}

// commandSucceeds reports whether executable is on PATH and exits 0 for
// the given version-probe arguments within the probe timeout. git and
// gh probes keep the daemon environment: their installations may depend
// on it, and version probes spawn no environment-retaining server.
func commandSucceeds(ctx context.Context, executable string, args ...string) bool {
	if _, err := pathenv.LookPath(executable); err != nil {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeCommandTimeout)
	defer cancel()
	cmd := procutil.CommandContext(probeCtx, executable, args...)
	return procutil.Run(probeCtx, cmd, "fleet capability probe") == nil
}

// tmuxCommandOrDefault returns tmuxCmd, or config.DefaultTmuxCommand when it
// is empty or its executable is blank, mirroring
// (*config.Config).TmuxCommand's default.
func tmuxCommandOrDefault(tmuxCmd []string) []string {
	if len(tmuxCmd) == 0 || tmuxCmd[0] == "" {
		return config.DefaultTmuxCommand()
	}
	return tmuxCmd
}

// probeTmux reads availability and version in one invocation, using the same
// sanitized environment as other Forge-issued tmux commands.
func probeTmux(ctx context.Context, tmuxCmd []string) (string, bool) {
	if _, err := pathenv.LookPath(tmuxCmd[0]); err != nil {
		return "", false
	}
	args := append(slices.Clone(tmuxCmd[1:]), "-V")
	probeCtx, cancel := context.WithTimeout(ctx, probeCommandTimeout)
	defer cancel()
	cmd := procutil.CommandContext(probeCtx, tmuxCmd[0], args...)
	cmd.Env = localruntime.TmuxClientEnvironment(os.Environ(), nil)
	out, err := procutil.Output(probeCtx, cmd, "fleet capability probe")
	if err != nil {
		return "", false
	}
	fields := strings.Fields(string(out)) // e.g. ["tmux", "3.4"]
	if len(fields) < 2 {
		return "", true
	}
	return fields[1], true
}
