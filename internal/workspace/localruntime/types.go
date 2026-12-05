package localruntime

type LaunchTargetKind string

const (
	LaunchTargetAgent      LaunchTargetKind = "agent"
	LaunchTargetACP        LaunchTargetKind = "acp"
	LaunchTargetT3Code     LaunchTargetKind = "t3code"
	LaunchTargetShell      LaunchTargetKind = "shell"
	LaunchTargetPlainShell LaunchTargetKind = "plain_shell"
	// LaunchTargetCommand marks sessions launched from a caller-supplied command
	// line via EnsureCommandSessionAndPersist rather than a configured target.
	LaunchTargetCommand LaunchTargetKind = "command"
)

type LaunchTarget struct {
	DisableForgeTools bool             `json:"disable_forge_tools,omitempty"`
	Key               string           `json:"key"`
	Label             string           `json:"label"`
	Kind              LaunchTargetKind `json:"kind"`
	Source            string           `json:"source"`
	Command           []string         `json:"command,omitempty"`
	Available         bool             `json:"available"`
	DisabledReason    string           `json:"disabled_reason,omitempty"`
	// Env sets environment variables for the agent's process. It may carry
	// credentials, so it never leaves the daemon with the target list.
	Env map[string]string `json:"-"`
}

func (k LaunchTargetKind) IsAgent() bool {
	return k == LaunchTargetAgent || k == LaunchTargetACP || k == LaunchTargetT3Code
}
