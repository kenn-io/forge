package localruntime

import (
	"maps"
	"slices"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/kit/pathenv"
)

type lookPathFunc func(string) (string, error)

var builtinAgents = []LaunchTarget{
	{
		Key: "codex", Label: "Codex", Kind: LaunchTargetAgent,
		Source: "builtin", Command: []string{"codex"},
	},
	{
		Key: "claude", Label: "Claude", Kind: LaunchTargetAgent,
		Source: "builtin", Command: []string{"claude"},
	},
	{
		Key: "pi", Label: "Pi", Kind: LaunchTargetAgent,
		Source: "builtin", Command: []string{"pi"},
	},
	{
		Key: "gemini", Label: "Gemini", Kind: LaunchTargetAgent,
		Source: "builtin", Command: []string{"gemini"},
	},
	{
		Key: "opencode", Label: "opencode", Kind: LaunchTargetAgent,
		Source: "builtin", Command: []string{"opencode"},
	},
	{
		Key: "aider", Label: "aider", Kind: LaunchTargetAgent,
		Source: "builtin", Command: []string{"aider"},
	},
	{
		Key: "t3code", Label: "T3 Code", Kind: LaunchTargetT3Code,
		Source: "builtin", Command: []string{"t3"},
	},
}

func ResolveLaunchTargets(
	agents []config.Agent,
	tmuxCommand []string,
	lookPath lookPathFunc,
) []LaunchTarget {
	if lookPath == nil {
		lookPath = pathenv.LookPath
	}

	targets := make([]LaunchTarget, 0, len(agents)+len(builtinAgents)+2)
	seen := make(map[string]struct{}, len(agents)+len(builtinAgents))

	for _, agent := range agents {
		if isSystemLaunchTargetKey(agent.Key) {
			continue
		}
		target := LaunchTarget{
			Key:               agent.Key,
			DisableForgeTools: agent.DisableForgeTools,
			Label:             agent.Label,
			Kind:              LaunchTargetAgent,
			Source:            "config",
			Command:           slices.Clone(agent.Command),
			Env:               maps.Clone(agent.Env),
		}
		switch agent.Protocol {
		case "acp":
			target.Kind = LaunchTargetACP
		case "t3code":
			target.Kind = LaunchTargetT3Code
		}
		if agent.EnabledOrDefault() {
			target.Available = true
		} else {
			target.DisabledReason = "disabled by config"
		}
		targets = append(targets, target)
		seen[target.Key] = struct{}{}
	}

	for _, builtin := range builtinAgents {
		if _, ok := seen[builtin.Key]; ok {
			continue
		}
		target := refreshBuiltinAvailability(cloneTarget(builtin), lookPath)
		targets = append(targets, target)
		seen[target.Key] = struct{}{}
	}

	targets = append(targets, shellTarget(tmuxCommand, lookPath))
	targets = append(targets, LaunchTarget{
		Key:       "plain_shell",
		Label:     "Shell",
		Kind:      LaunchTargetPlainShell,
		Source:    "system",
		Available: true,
	})
	return targets
}

func refreshBuiltinAvailability(target LaunchTarget, lookPath lookPathFunc) LaunchTarget {
	if target.Source != "builtin" {
		return target
	}
	if target.Kind == LaunchTargetT3Code {
		// ApplyT3CodeAvailability decides from the host's T3 Code server, whose
		// t3 CLI need not be on PATH.
		target.Available = true
		target.DisabledReason = ""
		return target
	}
	if _, err := lookPath(target.Command[0]); err != nil {
		target.Available = false
		target.DisabledReason = target.Command[0] + " not found on PATH"
	} else {
		target.Available = true
		target.DisabledReason = ""
	}
	return target
}

// ApplyT3CodeAvailability marks enabled T3 Code targets unavailable unless
// check confirms the host's T3 Code server is running. A nil check means the
// host has no T3 Code integration.
func ApplyT3CodeAvailability(targets []LaunchTarget, check func() (bool, string)) {
	for i := range targets {
		if targets[i].Kind != LaunchTargetT3Code || !targets[i].Available {
			continue
		}
		ok, reason := false, "T3 Code integration is not configured"
		if check != nil {
			ok, reason = check()
		}
		if !ok {
			targets[i].Available = false
			targets[i].DisabledReason = reason
		}
	}
}

func shellTarget(
	tmuxCommand []string,
	lookPath lookPathFunc,
) LaunchTarget {
	command := slices.Clone(tmuxCommand)
	if len(command) == 0 {
		command = config.DefaultTmuxCommand()
	}
	target := LaunchTarget{
		Key: "shell", Label: "Shell", Kind: LaunchTargetShell,
		Source: "system", Command: command,
	}
	if command[0] == "" {
		target.DisabledReason = "tmux command is empty"
		return target
	}
	if _, err := lookPath(command[0]); err != nil {
		target.DisabledReason = command[0] + " not found on PATH"
		return target
	}
	target.Available = true
	return target
}

func isSystemLaunchTargetKey(key string) bool {
	return key == string(LaunchTargetShell) ||
		key == string(LaunchTargetPlainShell) ||
		key == "tmux"
}

func cloneTarget(target LaunchTarget) LaunchTarget {
	target.Command = slices.Clone(target.Command)
	return target
}
