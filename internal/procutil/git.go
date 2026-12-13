package procutil

import (
	"os"

	gitcmd "go.kenn.io/kit/git/cmd"
)

// Copies share kit's safe.directory checks. Kit rechecks the files on each
// command and consults Git for includes and changes of environment.
var gitDefaults = gitcmd.New().WithEnv(nil)

// GitRunner takes a fresh environment snapshot for each operation. Only the
// defaults are shared, so credentials and command options stay with the caller.
func GitRunner() gitcmd.Runner {
	runner := gitDefaults
	runner.Env = os.Environ()
	return runner
}
