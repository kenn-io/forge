package launchargs

import (
	"path/filepath"
	"slices"
	"strings"
)

// AppendInitialMessage appends a CLI prompt argument for terminal agents
// whose startup dialogs or raw-mode initialization can swallow pasted input.
// The bool reports whether the opening prompt was attached to the command.
func AppendInitialMessage(command []string, message string) ([]string, bool) {
	if message == "" || len(command) == 0 {
		return command, false
	}
	if strings.EqualFold(strings.TrimSuffix(filepath.Base(command[0]), ".exe"), "claude") {
		return append(slices.Clone(command), "--", message), true
	}
	return appendAgyInitialMessage(command, message)
}
